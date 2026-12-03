package osupdates

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/runtimes"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/systasks"
	"github.com/ingrest-dev/ingrest/internal/updlog"
)

const (
	autoKey     = "osupdates.auto"
	AutoFile    = "/etc/apt/apt.conf.d/90ingrest-auto-upgrades"
	AutoLog     = "/var/log/unattended-upgrades/unattended-upgrades.log"
	JobAutoSave = "osupdates.auto.save"
	JobAutoRun  = "osupdates.auto.run"
	driftKey    = "osupdates.auto"
	markKey     = "osupdates.history_mark"
	settleTime  = 10 * time.Minute

	installTimer = "apt-daily-upgrade.timer"
	autoBinary   = "unattended-upgrade"
	autoPackage  = "unattended-upgrades"
	autoRunTime  = 2 * time.Hour
	lockRetries  = 20
	watchEvery   = 15 * time.Minute
)

var (
	ErrAutoUnsupported = errors.New("automatic updates need Debian 12, 13 or Ubuntu 24.04, 26.04")
	ErrAutoOff         = errors.New("automatic updates are off")
	busyMarkers        = []string{"could not get lock", "unable to lock", "lock can not be acquired", "lock could not be acquired", "lock file is already taken"}
	aptUnits           = []string{"apt-daily.service", "apt-daily-upgrade.service"}
	heldName           = strings.NewReplacer(".", "[.]", "+", "[+]")
	rebootTime         = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)
	autoTimers         = []string{"apt-daily.timer", installTimer}
)

const (
	ScopeSecurity = "security"
	ScopeDistro   = "distro"
	ScopeAll      = "all"
)

func ScopeOf(scope string) string {
	if scope == "" {
		return ScopeSecurity
	}
	return scope
}

type OSAutoSettings struct {
	Enabled      bool   `json:"enabled" doc:"Install updates automatically every day"`
	Scope        string `json:"scope,omitempty" enum:"security,distro,all" doc:"security (default): security origins, on Debian also stable point releases; distro: every update of the distribution, like apt upgrade over its own repositories; all: every configured repository, except docker-ce and its packages from Docker's repository"`
	Reboot       bool   `json:"reboot" doc:"Reboot on its own when an update requires it"`
	RebootTime   string `json:"reboot_time" pattern:"^([01][0-9]|2[0-3]):[0-5][0-9]$" doc:"Time of the automatic reboot, server time"`
	RemoveUnused bool   `json:"remove_unused" doc:"Remove old kernels and dependencies left by these updates"`
	Window       bool   `json:"window,omitempty" doc:"The panel runs unattended-upgrades in its maintenance window; the apt timer only refreshes package lists"`
}

type OSAutoStatus struct {
	Settings      OSAutoSettings `json:"settings"`
	Supported     bool           `json:"supported"`
	OS            string         `json:"os"`
	Installed     bool           `json:"installed" doc:"The unattended-upgrades package is present"`
	Active        bool           `json:"active" doc:"unattended-upgrades runs: by the apt timer, whoever configured it, or in the panel's maintenance window"`
	Managed       bool           `json:"managed" doc:"The panel wrote the configuration"`
	Changed       bool           `json:"changed" doc:"The panel file was edited outside the panel"`
	RebootHeld    bool           `json:"reboot_held" doc:"A scheduled reboot job exists: unattended-upgrades does not reboot on its own, whatever reboot says"`
	LastRun       *time.Time     `json:"last_run,omitempty" doc:"Last installing run; the download pass of apt-daily does not count"`
	NextRun       *time.Time     `json:"next_run,omitempty" doc:"Next firing of the system timer that installs updates"`
	LastInstalled []string       `json:"last_installed"`
	LastError     string         `json:"last_error,omitempty"`
}

type Host interface {
	Run(ctx context.Context, w io.Writer, name string, args ...string) error
	Output(ctx context.Context, name string, args ...string) ([]byte, error)
	LookPath(name string) bool
	ReadFile(path string) ([]byte, error)
	WriteFile(path string, data []byte) error
	Remove(path string) error
	ModTime(path string) (time.Time, bool)
}

type osHost struct{ runtimes.OSHost }

func (h osHost) Run(ctx context.Context, w io.Writer, name string, args ...string) error {
	return h.RunUnit(ctx, w, name, args...)
}

func (osHost) ReadFile(path string) ([]byte, error) { return os.ReadFile(path) }

func (osHost) WriteFile(path string, data []byte) error {
	return fsutil.WriteFileAtomic(path, data, 0o644)
}

func (osHost) Remove(path string) error { return os.Remove(path) }

func (osHost) ModTime(path string) (time.Time, bool) {
	fi, err := os.Stat(path)
	if err != nil {
		return time.Time{}, false
	}
	return fi.ModTime(), true
}

func (s *Service) SetDrift(d *drift.Board) { s.drift = d }

func (s *Service) SetHistory(h updlog.Recorder) { s.history = h }

func (s *Service) SetRebootHeld(f func(ctx context.Context) bool) { s.held = f }

func (s *Service) effective(ctx context.Context, in OSAutoSettings) OSAutoSettings {
	if in.Reboot && s.held != nil && s.held(ctx) {
		in.Reboot = false
	}
	return in
}

func (s *Service) ApplyHold(ctx context.Context) {
	if !autoSupported(s.osInfo()) {
		return
	}
	s.autoMu.Lock()
	defer s.autoMu.Unlock()
	saved, err := s.saved(ctx)
	if err != nil || saved == nil || !saved.Reboot {
		return
	}
	id := s.osInfo().ID
	file, err := s.host.ReadFile(AutoFile)
	if err != nil {
		return
	}
	want := RenderAuto(id, s.effective(ctx, *saved))
	if bytes.Equal(file, want) {
		return
	}
	on, off := *saved, *saved
	off.Reboot = false
	if !bytes.Equal(file, RenderAuto(id, on)) && !bytes.Equal(file, RenderAuto(id, off)) {
		return
	}
	if err := s.host.WriteFile(AutoFile, want); err != nil {
		s.log("write "+AutoFile, err)
		return
	}
	if s.onChange != nil {
		s.onChange()
	}
}

func defaultAuto() OSAutoSettings {
	return OSAutoSettings{RebootTime: "04:00", RemoveUnused: true}
}

func (s *Service) osInfo() runtimes.OSInfo {
	for _, p := range []string{"/etc/os-release", "/usr/lib/os-release"} {
		if data, err := s.host.ReadFile(p); err == nil {
			return runtimes.ParseOSRelease(data)
		}
	}
	return runtimes.OSInfo{}
}

func autoSupported(o runtimes.OSInfo) bool {
	switch o.ID {
	case "debian":
		return o.Version == "12" || o.Version == "13"
	case "ubuntu":
		return o.Version == "24.04" || o.Version == "26.04"
	}
	return false
}

func origins(id, scope string) []string {
	if scope == ScopeAll {
		return []string{"origin=*"}
	}
	var out []string
	if id == "ubuntu" {
		out = []string{
			"origin=Ubuntu,archive=${distro_codename}-security,label=Ubuntu",
			"origin=UbuntuESMApps,archive=${distro_codename}-apps-security",
			"origin=UbuntuESM,archive=${distro_codename}-infra-security",
		}
		if scope == ScopeDistro {
			out = append(out, "origin=Ubuntu,archive=${distro_codename}-updates,label=Ubuntu")
		}
		return out
	}
	out = []string{
		"origin=Debian,codename=${distro_codename},label=Debian",
		"origin=Debian,codename=${distro_codename},label=Debian-Security",
		"origin=Debian,codename=${distro_codename}-security,label=Debian-Security",
	}
	if scope == ScopeDistro {
		out = append(out, "origin=Debian,codename=${distro_codename}-updates,label=Debian")
	}
	return out
}

func onOff(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

func RenderAuto(id string, in OSAutoSettings) []byte {
	var b bytes.Buffer
	if !in.Enabled {
		b.WriteString("APT::Periodic::Unattended-Upgrade \"0\";\n")
		return b.Bytes()
	}
	fmt.Fprintf(&b, "APT::Periodic::Update-Package-Lists \"1\";\nAPT::Periodic::Unattended-Upgrade %q;\n", periodic(in))
	b.WriteString("#clear Unattended-Upgrade::Allowed-Origins;\n#clear Unattended-Upgrade::Origins-Pattern;\n")
	b.WriteString("Unattended-Upgrade::Origins-Pattern {\n")
	scope := ScopeOf(in.Scope)
	for _, o := range origins(id, scope) {
		fmt.Fprintf(&b, "\t%q;\n", o)
	}
	b.WriteString("};\n")
	if scope == ScopeAll {
		b.WriteString("Unattended-Upgrade::Package-Blacklist {\n")
		for _, p := range runtimes.DockerPackages() {
			fmt.Fprintf(&b, "\t\"^%s$\";\n", heldName.Replace(p))
		}
		b.WriteString("};\n")
	}
	fmt.Fprintf(&b, "Unattended-Upgrade::Remove-Unused-Kernel-Packages %q;\n", onOff(in.RemoveUnused))
	fmt.Fprintf(&b, "Unattended-Upgrade::Remove-New-Unused-Dependencies %q;\n", onOff(in.RemoveUnused))
	b.WriteString("Unattended-Upgrade::Remove-Unused-Dependencies \"false\";\n")
	fmt.Fprintf(&b, "Unattended-Upgrade::Automatic-Reboot %q;\n", onOff(in.Reboot))
	if in.Reboot {
		b.WriteString("Unattended-Upgrade::Automatic-Reboot-WithUsers \"true\";\n")
		fmt.Fprintf(&b, "Unattended-Upgrade::Automatic-Reboot-Time %q;\n", in.RebootTime)
	}
	return b.Bytes()
}

func periodic(in OSAutoSettings) string {
	if in.Window {
		return "0"
	}
	return "1"
}

func windowActive(dump []byte) bool {
	v := aptValue(dump, "APT::Periodic::Update-Package-Lists")
	return v != "" && v != "0" && aptValue(dump, "APT::Periodic::Unattended-Upgrade") == "0"
}

func ValidateAuto(in OSAutoSettings) error {
	if !slices.Contains([]string{ScopeSecurity, ScopeDistro, ScopeAll}, ScopeOf(in.Scope)) {
		return errors.New("scope must be security, distro or all")
	}
	if !rebootTime.MatchString(in.RebootTime) {
		return errors.New("reboot_time must look like 04:00")
	}
	return nil
}

func (s *Service) saved(ctx context.Context) (*OSAutoSettings, error) {
	out := defaultAuto()
	found, err := store.LoadJSON(ctx, s.st.Q, autoKey, &out)
	if err != nil || !found {
		return nil, err
	}
	return &out, nil
}

func aptValue(dump []byte, key string) string {
	sc := bufio.NewScanner(bytes.NewReader(dump))
	for sc.Scan() {
		if v, ok := strings.CutPrefix(strings.TrimSpace(sc.Text()), key+" "); ok {
			return strings.Trim(strings.TrimSuffix(v, ";"), `"`)
		}
	}
	return ""
}

func aptActive(dump []byte) bool {
	for _, k := range []string{"APT::Periodic::Update-Package-Lists", "APT::Periodic::Unattended-Upgrade"} {
		if v := aptValue(dump, k); v == "" || v == "0" {
			return false
		}
	}
	return true
}

func (s *Service) AutoStatus(ctx context.Context) (*OSAutoStatus, error) {
	info := s.osInfo()
	out := &OSAutoStatus{Supported: autoSupported(info), OS: info.Pretty, Installed: s.host.LookPath(autoBinary), LastInstalled: []string{}}
	saved, err := s.saved(ctx)
	if err != nil {
		return nil, err
	}
	windowed := saved != nil && saved.Enabled && saved.Window
	if dump, err := s.host.Output(ctx, "apt-config", "dump"); err == nil {
		out.Active = out.Installed && (aptActive(dump) || (windowed && windowActive(dump)))
	}
	out.Settings = defaultAuto()
	out.Settings.Enabled = out.Active
	if saved != nil {
		out.Settings = *saved
	}
	file, err := s.host.ReadFile(AutoFile)
	out.Managed = err == nil
	out.RebootHeld = s.held != nil && s.held(ctx)
	out.Changed = saved != nil && !bytes.Equal(file, RenderAuto(info.ID, s.effective(ctx, *saved)))
	if data, err := s.host.ReadFile(AutoLog); err == nil {
		out.LastRun, out.LastInstalled, out.LastError = ParseAutoLog(data)
	}
	if out.Active && !windowed {
		out.NextRun = s.nextRun(ctx)
	}
	return out, nil
}

func (s *Service) nextRun(ctx context.Context) *time.Time {
	raw, err := s.host.Output(ctx, "env", "TZ=UTC", "systemctl", "show", "--value", "-p", "NextElapseUSecRealtime", installTimer)
	if err != nil {
		s.log("next run of "+installTimer, err)
		return nil
	}
	return parseNextRun(raw)
}

func parseNextRun(raw []byte) *time.Time {
	at, err := time.Parse("Mon 2006-01-02 15:04:05 MST", strings.TrimSpace(string(raw)))
	if err != nil {
		return nil
	}
	return &at
}

func ParseAutoLog(data []byte) (*time.Time, []string, string) {
	type block struct {
		at      time.Time
		pkgs    []string
		failure string
		dry     bool
		decided bool
	}
	var last, cur *block
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.SplitN(line, " ", 4)
		if len(f) < 4 {
			continue
		}
		if f[3] == "Starting unattended upgrades script" {
			t, err := time.ParseInLocation("2006-01-02 15:04:05", f[0]+" "+strings.SplitN(f[1], ",", 2)[0], time.Local)
			if err != nil {
				continue
			}
			if cur != nil && cur.decided && !cur.dry {
				last = cur
			}
			cur = &block{at: t, pkgs: []string{}}
			continue
		}
		if cur == nil {
			continue
		}
		if v, ok := strings.CutPrefix(f[3], "Packages that will be upgraded: "); ok {
			cur.pkgs = strings.Fields(v)
			cur.decided = true
		}
		if strings.HasPrefix(f[3], "No packages found") {
			cur.decided = true
		}
		if strings.Contains(f[3], "dry-run") {
			cur.dry = true
		}
		if f[2] == "ERROR" {
			cur.failure = f[3]
			cur.decided = true
		}
		if f[3] == "All upgrades installed" {
			cur.failure = ""
		}
	}
	if cur != nil && cur.decided && !cur.dry {
		last = cur
	}
	if last == nil {
		return nil, []string{}, ""
	}
	return &last.at, last.pkgs, last.failure
}

func (s *Service) restore(prev []byte, had bool) {
	var err error
	if had {
		err = s.host.WriteFile(AutoFile, prev)
	} else {
		err = s.host.Remove(AutoFile)
	}
	if err != nil {
		s.log("restore "+AutoFile, err)
	}
}

func (s *Service) SaveAuto(ctx context.Context, w io.Writer, in OSAutoSettings) error {
	if err := ValidateAuto(in); err != nil {
		return err
	}
	info := s.osInfo()
	if !autoSupported(info) {
		return ErrAutoUnsupported
	}
	s.autoMu.Lock()
	defer s.autoMu.Unlock()
	if in.Enabled && !s.host.LookPath(autoBinary) {
		if err := s.aptUpdate(ctx, w); err != nil {
			return err
		}
		if err := s.host.Run(ctx, w, "apt-get", "-o", "Dpkg::Use-Pty=0", "-o", "DPkg::Lock::Timeout=300", "install", "-y", "-q", autoPackage); err != nil {
			return err
		}
	}
	prev, err := s.host.ReadFile(AutoFile)
	had := err == nil
	eff := s.effective(ctx, in)
	if err := s.host.WriteFile(AutoFile, RenderAuto(info.ID, eff)); err != nil {
		return err
	}
	if err := s.verifyAuto(ctx, w, eff); err != nil {
		s.restore(prev, had)
		return err
	}
	if err := store.SaveJSON(context.WithoutCancel(ctx), s.st.Q, autoKey, in); err != nil {
		s.restore(prev, had)
		return err
	}
	s.drift.Clear(driftKey)
	if s.onChange != nil {
		s.onChange()
	}
	return nil
}

func (s *Service) verifyAuto(ctx context.Context, w io.Writer, in OSAutoSettings) error {
	dump, err := s.host.Output(ctx, "apt-config", "dump")
	if err != nil {
		return fmt.Errorf("apt-config: %w", err)
	}
	if !in.Enabled {
		if v := aptValue(dump, "APT::Periodic::Unattended-Upgrade"); v != "0" {
			return fmt.Errorf("apt still enables unattended-upgrades: %q", v)
		}
		return nil
	}
	if in.Window && !windowActive(dump) || !in.Window && !aptActive(dump) {
		return errors.New("another apt configuration overrides the panel settings")
	}
	for _, t := range autoTimers {
		if err := s.host.Run(ctx, w, "systemctl", "enable", "--now", t); err != nil {
			return err
		}
	}
	return s.waitLock(ctx, w, autoBinary, "--dry-run")
}

func (s *Service) waitLock(ctx context.Context, w io.Writer, name string, args ...string) error {
	for attempt := 0; ; attempt++ {
		var out bytes.Buffer
		err := s.host.Run(ctx, io.MultiWriter(w, &out), name, args...)
		if err == nil || attempt == lockRetries || !s.busy(ctx, out.String()) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(s.lockWait):
		}
	}
}

func (s *Service) busy(ctx context.Context, out string) bool {
	return aptBusy(out) || strings.TrimSpace(out) == "" && s.aptRunning(ctx)
}

func (s *Service) aptRunning(ctx context.Context) bool {
	out, err := s.host.Output(ctx, "systemctl", append([]string{"show", "--value", "-p", "ActiveState"}, aptUnits...)...)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(strings.Fields(string(out)), func(st string) bool {
		return st == "active" || st == "activating" || st == "deactivating"
	})
}

func aptBusy(text string) bool {
	text = strings.ToLower(text)
	return slices.ContainsFunc(busyMarkers, func(m string) bool { return strings.Contains(text, m) })
}

func (s *Service) aptUpdate(ctx context.Context, w io.Writer) error {
	return s.waitLock(ctx, w, "apt-get", "-o", "Dpkg::Use-Pty=0", "update", "-q")
}

func (s *Service) RunAuto(ctx context.Context, w io.Writer) error {
	if !s.host.LookPath(autoBinary) {
		return ErrAutoOff
	}
	ctx, cancel := context.WithTimeout(ctx, autoRunTime)
	defer cancel()
	if err := s.upgradeOnly(func() error {
		if err := s.aptUpdate(ctx, w); err != nil {
			return err
		}
		return s.waitLock(ctx, w, autoBinary, "-v")
	}); err != nil {
		return err
	}
	if _, err := s.Check(context.WithoutCancel(ctx)); err != nil && !errors.Is(err, ErrBusy) {
		return err
	}
	return nil
}

func (s *Service) upgradeOnly(fn func() error) error {
	s.mu.Lock()
	s.upgrade = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.upgrade = false
		s.mu.Unlock()
	}()
	return fn()
}

func (s *Service) refresh(ctx context.Context) error {
	at, ok := s.host.ModTime(AutoLog)
	if !ok {
		return nil
	}
	st, err := s.Status(ctx)
	if err != nil {
		return err
	}
	if st.Checking || st.CheckedAt == nil || !at.After(*st.CheckedAt) {
		return nil
	}
	if _, err := s.Check(ctx); err != nil && !errors.Is(err, ErrBusy) {
		return err
	}
	return nil
}

func (s *Service) AutoTask() systasks.Task {
	return systasks.Task{Key: "os.auto", Every: watchEvery, First: time.Minute, Pausable: true, Run: func(ctx context.Context, _ bool) error {
		if s.manager() != "apt" {
			return nil
		}
		s.ApplyHold(ctx)
		s.watchAuto(ctx)
		s.recordRun(ctx)
		return s.refresh(ctx)
	}}
}

func (s *Service) watchAuto(ctx context.Context) {
	st, err := s.AutoStatus(ctx)
	if err != nil {
		s.log("auto updates status", err)
		return
	}
	if st.Changed {
		s.drift.Set(drift.Item{Key: driftKey, Code: "os_auto", Args: []string{AutoFile}, Link: "/updates?settings=os"})
		return
	}
	s.drift.Clear(driftKey)
}

func (s *Service) recordRun(ctx context.Context) {
	if s.history == nil {
		return
	}
	at, ok := s.host.ModTime(AutoLog)
	if !ok || s.now().Sub(at) < settleTime {
		return
	}
	data, err := s.host.ReadFile(AutoLog)
	if err != nil {
		return
	}
	last, pkgs, failure := ParseAutoLog(data)
	if last == nil {
		return
	}
	raw, err := s.st.Q.GetSetting(ctx, markKey)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		s.log("os history mark", err)
		return
	}
	if mark, err := time.Parse(time.RFC3339, raw); err == nil && !last.After(mark) {
		return
	}
	if len(pkgs) > 0 || failure != "" {
		e := updlog.UpdateEntry{At: *last, Kind: updlog.KindOS, Object: "packages", To: strings.Join(pkgs, " "), Actor: "auto"}
		if failure != "" {
			e.Result, e.Error = updlog.ResultFail, failure
		}
		s.history.Record(ctx, e)
	}
	if err := s.st.Q.SetSetting(ctx, db.SetSettingParams{Key: markKey, Value: last.UTC().Format(time.RFC3339), UpdatedAt: store.Now()}); err != nil {
		s.log("os history mark", err)
	}
}
