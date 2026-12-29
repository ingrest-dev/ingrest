package edge

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	KernelActive      = "active"
	KernelUnavailable = "unavailable"
	KernelError       = "error"
	KernelOff         = "off"
	KernelPending     = "pending"

	driftArmor = "edge.apparmor"
	armorWait  = 2 * time.Minute
	armorHint  = "turn the web server kernel rules off to run without them"

	parserNoMemory = 244
	armorTries     = 3
)

var ErrKernelRules = errors.New("web server kernel rules")

type EdgeKernel struct {
	State   string   `json:"state" enum:"active,pending,unavailable,error,off" doc:"pending: the rules are loaded, the running container starts under them at its next deploy"`
	Reason  string   `json:"reason,omitempty" doc:"Why the rules are not applied"`
	Whole   []string `json:"whole,omitempty" doc:"Sites that read their whole folder: variables in paths, includes or an unparsed config"`
	Denials bool     `json:"denials" doc:"Kernel denials are being read"`
}

type EdgeKernelSettings struct {
	Off bool `json:"off,omitempty" doc:"Run the web server without its kernel rules (AppArmor docker-default instead)"`
}

type Armor interface {
	Unavailable(ctx context.Context) string
	Saved() []byte
	Load(ctx context.Context, profile []byte) error
	Loaded() bool
	Unload(ctx context.Context) error
}

type armorState struct {
	reason atomic.Pointer[string]
	last   atomic.Pointer[armorInput]
}

type armorInput struct {
	hidden EdgeHidden
	reads  []SiteRead
}

func (m *Manager) SetArmor(a Armor) { m.armor = a }

func (m *Manager) armorReason(ctx context.Context) string {
	if m.armor == nil {
		return "no AppArmor support in this build"
	}
	if r := m.aa.reason.Load(); r != nil {
		return *r
	}
	reason := m.armor.Unavailable(ctx)
	if reason == "" {
		rt, err := m.runtime(ctx)
		if err != nil {
			return ""
		}
		p, ok := rt.(engine.APIProvider)
		if !ok {
			reason = "the container runtime does not report AppArmor"
		} else if info, err := p.API().Info(ctx, client.InfoOptions{}); err != nil {
			return ""
		} else if !slices.ContainsFunc(info.Info.SecurityOptions, func(o string) bool { return strings.Contains(o, "name=apparmor") }) {
			reason = "Docker runs without AppArmor"
		}
	}
	m.aa.reason.Store(&reason)
	return reason
}

func (m *Manager) armored(ctx context.Context, s Settings) bool {
	return !s.Kernel.Off && m.armorReason(ctx) == ""
}

func (m *Manager) profileFor(in armorInput) []byte {
	p := profileInput{paths: m.paths, hidden: in.hidden, reads: in.reads, readlink: os.Readlink, readdir: os.ReadDir, isDir: isDir}
	return []byte(p.render())
}

func (m *Manager) syncArmor(ctx context.Context, s Settings, reads []SiteRead) (bool, error) {
	if !m.armored(ctx, s) {
		return false, nil
	}
	in := armorInput{hidden: s.Hidden, reads: reads}
	changed, err := m.loadInput(ctx, in)
	if err != nil {
		return false, fmt.Errorf("%w: %w (%s)", ErrKernelRules, err, armorHint)
	}
	m.aa.last.Store(&in)
	m.drift.Clear(driftArmor)
	return changed, nil
}

func (m *Manager) loadInput(ctx context.Context, in armorInput) (bool, error) {
	text := m.profileFor(in)
	if bytes.Equal(text, m.armor.Saved()) && m.armor.Loaded() {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, armorWait)
	defer cancel()
	defer m.den.forget()
	return true, m.armor.Load(ctx, text)
}

func (m *Manager) armorUndo(ctx context.Context) func() error {
	if m.armor == nil {
		return func() error { return nil }
	}
	prev, text := m.aa.last.Load(), m.armor.Saved()
	return func() error {
		m.aa.last.Store(prev)
		if text == nil || bytes.Equal(text, m.armor.Saved()) {
			return nil
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), armorWait)
		defer cancel()
		defer m.den.forget()
		return m.armor.Load(ctx, text)
	}
}

func (m *Manager) syncStored(ctx context.Context) (bool, error) {
	s, err := m.Settings(ctx)
	if err != nil {
		return false, err
	}
	if !m.armored(ctx, s) {
		return false, nil
	}
	b, _, err := m.bundle(ctx)
	if err != nil {
		return false, err
	}
	return m.syncArmor(ctx, s, b.Reads)
}

func (m *Manager) armorReady(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ensureArmor(ctx)
}

func (m *Manager) ensureArmor(ctx context.Context) error {
	_, err := m.syncStored(ctx)
	if err != nil && m.armor != nil && m.armor.Loaded() {
		slog.Warn("start the web server under its previous kernel rules", "err", err)
		m.drift.Set(drift.Item{Key: driftArmor, Code: "edge_apparmor", Args: []string{textx.Clip(err.Error(), 300)}, Link: "/webserver#files"})
		return nil
	}
	return err
}

func (m *Manager) KernelStatus(ctx context.Context) EdgeKernel {
	k := EdgeKernel{Denials: m.den.listening.Load()}
	s, err := m.Settings(ctx)
	if err != nil {
		k.State, k.Reason = KernelError, err.Error()
		return k
	}
	if s.Kernel.Off {
		k.State = KernelOff
		return k
	}
	if reason := m.armorReason(ctx); reason != "" {
		k.State, k.Reason = KernelUnavailable, reason
		return k
	}
	if st, err := m.State(ctx); err != nil || st == nil {
		k.State = KernelActive
		return k
	}
	if !m.armor.Loaded() {
		k.State, k.Reason = KernelError, "the rules are not loaded in the kernel"
		return k
	}
	k.State = KernelActive
	if in := m.aa.last.Load(); in != nil {
		k.Whole = wholeSites(in.reads)
	}
	if _, _, cur, err := m.running(ctx); err == nil && cur != nil && cur.Labels[LabelArmor] != ProfileName {
		k.State, k.Reason = KernelPending, "the web server container runs without the rules until its next deploy"
	}
	return k
}

func wholeSites(reads []SiteRead) []string {
	var out []string
	for _, r := range reads {
		if r = r.safe(); r.Whole || r.Guess {
			out = append(out, r.Site)
		}
	}
	return out
}

func (m *Manager) SetKernel(ctx context.Context, off bool, meta Meta) (EdgeKernel, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.Settings(ctx)
	if err != nil {
		return EdgeKernel{}, err
	}
	if s.Kernel.Off != off {
		s.Kernel.Off = off
		if err := m.saveKernel(ctx, s, meta); err != nil {
			return EdgeKernel{}, err
		}
	}
	return m.KernelStatus(ctx), nil
}

func (m *Manager) saveKernel(ctx context.Context, s Settings, meta Meta) error {
	save := func(ctx context.Context, q *db.Queries) error { return saveSettings(ctx, q, s) }
	st, err := m.State(ctx)
	if err != nil {
		return err
	}
	if st == nil {
		return m.st.Tx(ctx, func(q *db.Queries) error { return save(ctx, q) })
	}
	b, snapshot, err := m.bundle(ctx)
	if err != nil {
		return err
	}
	meta.Snapshot = snapshot
	_, err = m.recreate(ctx, s, b, meta, save)
	return err
}

func (m *Manager) refreshArmor(ctx context.Context) {
	if m.armor == nil || !m.mu.TryLock() {
		return
	}
	defer m.mu.Unlock()
	_, rt, cur, err := m.current(ctx)
	if err != nil || cur.Labels[LabelArmor] != ProfileName {
		return
	}
	var changed bool
	if in := m.aa.last.Load(); in != nil {
		s := Settings{Hidden: in.hidden}
		changed, err = m.syncArmor(ctx, s, in.reads)
	} else {
		changed, err = m.syncStored(ctx)
	}
	if err != nil {
		slog.Warn("load the web server kernel rules", "err", err)
		m.drift.Set(drift.Item{Key: driftArmor, Code: "edge_apparmor", Args: []string{textx.Clip(err.Error(), 300)}, Link: "/webserver#files"})
		return
	}
	if changed {
		if err := m.reload(ctx, rt, cur.ID); err != nil {
			slog.Warn("reload the web server for new kernel rules", "err", err)
		}
	}
}

func (m *Manager) unloadArmor(ctx context.Context) error {
	if m.armor == nil {
		return nil
	}
	defer m.den.forget()
	if err := m.armor.Unload(ctx); err != nil {
		return err
	}
	m.aa.last.Store(nil)
	return nil
}

func isDir(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

type HostArmor struct {
	Dir      string
	Securefs string
	Compact  string
}

func NewHostArmor() HostArmor {
	return HostArmor{Dir: "/etc/apparmor.d", Securefs: "/sys/kernel/security/apparmor", Compact: "/proc/sys/vm/compact_memory"}
}

func (h HostArmor) file() string { return filepath.Join(h.Dir, ProfileName) }

func (h HostArmor) Unavailable(ctx context.Context) string {
	if _, err := os.Stat(filepath.Join(h.Securefs, "profiles")); err != nil {
		if virt := containerVirt(ctx); virt != "" {
			return "the panel runs in a container (" + virt + ")"
		}
		if on, _ := os.ReadFile("/sys/module/apparmor/parameters/enabled"); strings.TrimSpace(string(on)) != "Y" {
			return "AppArmor is off in the kernel"
		}
		return "securityfs is not mounted"
	}
	if _, err := parser(); err != nil {
		return "apparmor_parser is missing: install the apparmor package"
	}
	return ""
}

func containerVirt(ctx context.Context) string {
	out, _ := exec.CommandContext(ctx, "systemd-detect-virt", "--container").Output()
	if v := strings.TrimSpace(string(out)); v != "none" {
		return v
	}
	return ""
}

func parser() (string, error) {
	if p, err := exec.LookPath("apparmor_parser"); err == nil {
		return p, nil
	}
	for _, p := range []string{"/usr/sbin/apparmor_parser", "/sbin/apparmor_parser"} {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	return "", errors.New("apparmor_parser not found")
}

func (h HostArmor) Saved() []byte {
	data, _ := os.ReadFile(h.file())
	return data
}

func (h HostArmor) Load(ctx context.Context, profile []byte) error {
	bin, err := parser()
	if err != nil {
		return err
	}
	tmp := filepath.Join(h.Dir, "."+ProfileName+".new")
	if err := os.WriteFile(tmp, profile, 0o600); err != nil {
		return err
	}
	if err := h.replace(ctx, bin, tmp); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, h.file())
}

func (h HostArmor) replace(ctx context.Context, bin, file string) error {
	for try := 1; ; try++ {
		out, err := exec.CommandContext(ctx, bin, "-r", file).CombinedOutput()
		if err == nil {
			return nil
		}
		err = fmt.Errorf("apparmor_parser: %w: %s", err, textx.Clip(strings.TrimSpace(string(out)), 500))
		var exit *exec.ExitError
		if try == armorTries || !errors.As(err, &exit) || exit.ExitCode() != parserNoMemory {
			return err
		}
		if cerr := os.WriteFile(h.Compact, []byte("1"), 0o200); cerr != nil {
			slog.Debug("compact the memory for the web server kernel rules", "err", cerr)
		}
	}
}

func (h HostArmor) Loaded() bool {
	f, err := os.Open(filepath.Join(h.Securefs, "profiles"))
	if err != nil {
		return false
	}
	defer f.Close()
	found := 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		name, _, _ := strings.Cut(sc.Text(), " (")
		if name == ProfileName || name == WorkerProfileName {
			found++
		}
	}
	return found == 2
}

func (h HostArmor) Unload(ctx context.Context) error {
	if _, err := os.Stat(h.file()); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if bin, err := parser(); err == nil && h.Loaded() {
		if out, err := exec.CommandContext(ctx, bin, "-R", h.file()).CombinedOutput(); err != nil {
			return fmt.Errorf("apparmor_parser: %w: %s", err, textx.Clip(strings.TrimSpace(string(out)), 500))
		}
	}
	return os.Remove(h.file())
}
