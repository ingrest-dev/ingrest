package sshd

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/netifs"
	"github.com/ingrest-dev/ingrest/internal/store"
)

var (
	ErrInvalid     = errors.New("invalid SSH settings")
	ErrNotFound    = errors.New("not found")
	ErrUnavailable = errors.New("OpenSSH server is not installed")
	ErrPending     = errors.New("an SSH listen change is waiting for confirmation")
	ErrNoPending   = errors.New("no SSH listen change is waiting for confirmation")
	ErrOverridden  = errors.New("another sshd configuration overrides ingrest settings")
	ErrNoInclude   = errors.New("sshd_config does not include sshd_config.d")
	ErrNotApplied  = errors.New("sshd did not take the change, the previous settings are back")

	includeRe = regexp.MustCompile(`(?mi)^[ \t]*Include(?:[ \t]*=[ \t]*|[ \t]+)(?:\S+[ \t]+)*\S*sshd_config\.d/`)
)

const (
	PortWindow    = 3 * time.Minute
	revertRetry   = 30 * time.Second
	maxRetry      = 30 * time.Minute
	pendingMarker = "# ingrest: listen change pending, previous "
	legacyMarker  = "# ingrest: port change pending, previous port "
	settleTime    = 5 * time.Second
)

var rootLevels = []string{"no", "prohibit-password", "yes"}

func invalid(field, format string, args ...any) error {
	return fielderr.New(ErrInvalid, field, format, args...)
}

type Settings struct {
	Port            int      `json:"port" minimum:"1" maximum:"65535"`
	ListenAddresses []string `json:"listen_addresses" maxItems:"16" doc:"Addresses sshd listens on; empty means every address of the address family"`
	AddressFamily   string   `json:"address_family" enum:"any,ipv4,ipv6,inet,inet6" doc:"any listens on IPv4 and IPv6; inet and inet6 are the old names of ipv4 and ipv6"`
	PasswordAuth    bool     `json:"password_auth" doc:"Password and keyboard-interactive logins"`
	PermitRootLogin string   `json:"permit_root_login" enum:"yes,prohibit-password,no"`
}

type SSHPending struct {
	Port              int       `json:"port" doc:"New port; sshd listens on the old and the new addresses and ports until the change is confirmed"`
	ListenAddresses   []string  `json:"listen_addresses"`
	AddressFamily     string    `json:"address_family" enum:"any,ipv4,ipv6"`
	Previous          int       `json:"previous" doc:"Port before the change"`
	PreviousAddresses []string  `json:"previous_addresses"`
	PreviousFamily    string    `json:"previous_family" enum:"any,ipv4,ipv6"`
	Deadline          time.Time `json:"deadline" doc:"Unless the change is confirmed before this time, sshd goes back to the previous addresses and port only"`
}

type Status struct {
	Available  bool                   `json:"available"`
	Managed    bool                   `json:"managed" doc:"Whether the ingrest drop-in exists"`
	Settings   Settings               `json:"settings" doc:"Effective values reported by sshd -T"`
	Ports      []int                  `json:"ports"`
	Interfaces []netifs.HostInterface `json:"interfaces" doc:"Interfaces of this server with the addresses sshd can listen on; a listen address missing here is gone from the server"`
	Pending    *SSHPending            `json:"pending,omitempty"`
	Error      string                 `json:"error,omitempty" doc:"Why the effective settings could not be read"`
}

type Paths struct {
	Config          string
	DropIn          string
	Passwd          string
	Group           string
	Shells          string
	Shadow          string
	Privsep         string
	SocketGenerator string
	Sysctl          string
	ProcSys         string
}

func DefaultPaths() Paths {
	return Paths{
		Config: "/etc/ssh/sshd_config", DropIn: "/etc/ssh/sshd_config.d/00-ingrest.conf", Passwd: "/etc/passwd", Group: "/etc/group", Shells: "/etc/shells", Shadow: "/etc/shadow", Privsep: "/run/sshd",
		SocketGenerator: "/usr/lib/systemd/system-generators/sshd-socket-generator",
		Sysctl:          "/etc/sysctl.d/60-ingrest-sshd.conf", ProcSys: "/proc/sys",
	}
}

type sshdConfig struct {
	Settings
	Ports       []int
	Listen      []netip.Addr
	Pubkey      bool
	KeysFiles   []string
	AllowUsers  []string
	DenyUsers   []string
	AllowGroups []string
	DenyGroups  []string
}

type Runner func(ctx context.Context, name string, args ...string) ([]byte, error)

func execRunner(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

type Service struct {
	paths    Paths
	run      Runner
	mu       sync.Mutex
	onChange func(ctx context.Context) error
	now      func() time.Time
	window   time.Duration
	retry    time.Duration
	pending  *SSHPending
	prevConf []byte
	prevErr  error
	timer    *time.Timer
	admins   func(ctx context.Context) ([]string, error)
	hasSudo  func() bool
	sudoWait time.Duration

	st            *store.Store
	board         *drift.Board
	watchMu       sync.Mutex
	expected      map[string]bool
	keyFilesMu    sync.Mutex
	keyFiles      []string
	ifaces        netifs.Source
	listeners     func() ([]Listener, error)
	v6onlyDefault func() bool
	settle        time.Duration
}

func NewService(paths Paths, run Runner) *Service {
	if run == nil {
		run = execRunner
	}
	return &Service{paths: paths, run: run, now: time.Now, window: PortWindow, retry: revertRetry, hasSudo: sudoInstalled, sudoWait: sudoWait, ifaces: netifs.List, settle: settleTime, v6onlyDefault: bindV6OnlyDefault}
}

func (s *Service) OnChange(fn func(ctx context.Context) error) { s.onChange = fn }

func (s *Service) SetListeners(fn func() ([]Listener, error)) { s.listeners = fn }

func sshdBinary() string {
	if p, err := exec.LookPath("sshd"); err == nil {
		return p
	}
	return "/usr/sbin/sshd"
}

func (s *Service) effective(ctx context.Context) (Settings, []int, error) {
	c, err := s.config(ctx)
	return c.Settings, c.Ports, err
}

func (s *Service) sshd(ctx context.Context, flag string) ([]byte, error) {
	out, err := s.run(ctx, sshdBinary(), flag)
	if err != nil && s.paths.Privsep != "" && strings.Contains(err.Error(), "Missing privilege separation directory") {
		if mkErr := os.Mkdir(s.paths.Privsep, 0o755); mkErr == nil || errors.Is(mkErr, fs.ErrExist) {
			out, err = s.run(ctx, sshdBinary(), flag)
		}
	}
	return out, err
}

func (s *Service) config(ctx context.Context) (sshdConfig, error) {
	out, err := s.sshd(ctx, "-T")
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return sshdConfig{}, ErrUnavailable
		}
		return sshdConfig{}, err
	}
	c := sshdConfig{Settings: Settings{AddressFamily: FamilyAny}, Pubkey: true, KeysFiles: []string{".ssh/authorized_keys", ".ssh/authorized_keys2"}}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		key, val, _ := strings.Cut(sc.Text(), " ")
		switch key {
		case "port":
			if p, err := strconv.Atoi(val); err == nil && !slices.Contains(c.Ports, p) {
				c.Ports = append(c.Ports, p)
			}
		case "listenaddress":
			host, _, _ := strings.Cut(val, " ")
			if ap, err := netip.ParseAddrPort(host); err == nil {
				c.Listen = append(c.Listen, ap.Addr().Unmap())
			} else if a, err := netip.ParseAddr(host); err == nil {
				c.Listen = append(c.Listen, a.Unmap())
			}
		case "addressfamily":
			if f, ok := familyOf(val); ok {
				c.AddressFamily = f
			}
		case "passwordauthentication":
			c.PasswordAuth = val == "yes"
		case "permitrootlogin":
			if val == "without-password" {
				val = "prohibit-password"
			}
			c.PermitRootLogin = val
		case "pubkeyauthentication":
			c.Pubkey = val == "yes"
		case "authorizedkeysfile":
			c.KeysFiles = strings.Fields(val)
		case "allowusers":
			c.AllowUsers = append(c.AllowUsers, strings.Fields(val)...)
		case "denyusers":
			c.DenyUsers = append(c.DenyUsers, strings.Fields(val)...)
		case "allowgroups":
			c.AllowGroups = append(c.AllowGroups, strings.Fields(val)...)
		case "denygroups":
			c.DenyGroups = append(c.DenyGroups, strings.Fields(val)...)
		}
	}
	if len(c.Ports) > 0 {
		c.Port = c.Ports[0]
	}
	c.ListenAddresses = effectiveAddrs(c.Listen, c.AddressFamily)
	return c, nil
}

func (s *Service) Ports(ctx context.Context) ([]int, error) {
	_, ports, err := s.effective(ctx)
	if errors.Is(err, ErrUnavailable) {
		return nil, nil
	}
	return ports, err
}

func (s *Service) Status(ctx context.Context) (*Status, error) {
	st, ports, err := s.effective(ctx)
	out := &Status{Ports: []int{}}
	switch {
	case err == nil:
		_, statErr := os.Stat(s.paths.DropIn)
		out = &Status{Available: true, Managed: statErr == nil, Settings: st, Ports: ports, Interfaces: s.ifaces()}
		s.mu.Lock()
		if s.pending != nil {
			p := *s.pending
			out.Pending = &p
			out.Settings.Port = p.Port
			out.Settings.ListenAddresses = slices.Clone(p.ListenAddresses)
			out.Settings.AddressFamily = p.AddressFamily
		}
		s.mu.Unlock()
	case !errors.Is(err, ErrUnavailable):
		out.Error = err.Error()
	}
	if out.Interfaces == nil {
		out.Interfaces = []netifs.HostInterface{}
	}
	return out, nil
}

func dropIn(st Settings, prev *listen, socket bool) []byte {
	yes := map[bool]string{true: "yes", false: "no"}
	l := listenOf(st)
	var b []byte
	if prev != nil {
		b = marker(*prev)
		l = merge(*prev, l)
	}
	b = append(b, l.socketForm(socket).lines()...)
	return fmt.Appendf(b, "PasswordAuthentication %s\nKbdInteractiveAuthentication %s\nPermitRootLogin %s\n",
		yes[st.PasswordAuth], yes[st.PasswordAuth], st.PermitRootLogin)
}

func (s *Service) Update(ctx context.Context, st Settings) (*Status, error) {
	if st.Port < 1 || st.Port > 65535 {
		return nil, invalid("port", "must be between 1 and 65535")
	}
	if !slices.Contains(rootLevels, st.PermitRootLogin) {
		return nil, invalid("permit_root_login", "must be yes, prohibit-password or no")
	}
	if err := s.update(ctx, st); err != nil {
		return nil, err
	}
	return s.Status(ctx)
}

func (s *Service) update(ctx context.Context, st Settings) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending != nil {
		return ErrPending
	}
	cur, err := s.config(ctx)
	if err != nil {
		return err
	}
	host := s.ifaces()
	if err := cleanListen(host, &st, cur.Settings, s.wildcardSource); err != nil {
		return err
	}
	main, err := os.ReadFile(s.paths.Config)
	if err != nil {
		return err
	}
	if !includeRe.Match(main) {
		return fmt.Errorf("%w: add \"Include /etc/ssh/sshd_config.d/*.conf\" at the top of %s", ErrNoInclude, s.paths.Config)
	}
	next := cur
	next.Settings = st
	if !st.PasswordAuth && cur.PasswordAuth {
		n, err := s.loginKeys(next, "", "")
		if err != nil {
			return err
		}
		if n == 0 {
			return invalid("password_auth", "no user that can log in has a usable authorized key; add a key before disabling passwords")
		}
	}
	if st.PermitRootLogin == "no" {
		lost, why, err := s.losesAdmins(ctx, cur, next, "", "", "")
		if err != nil {
			return err
		}
		if lost {
			if cur.PermitRootLogin != "no" {
				return invalid("permit_root_login", "no terminal user with sudo rights can log in over SSH%s; add one in Terminal → Users before turning root login off", adminWhy(why))
			}
			return invalid("password_auth", "root login is off and this change leaves no terminal user with sudo rights that can log in over SSH%s", adminWhy(why))
		}
	} else if lost, err := s.losesWay(ctx, cur, next, "", "", ""); err != nil {
		return err
	} else if lost {
		field := "password_auth"
		if slices.Index(rootLevels, st.PermitRootLogin) < slices.Index(rootLevels, cur.PermitRootLogin) {
			field = "permit_root_login"
		}
		return invalid(field, "neither root nor a terminal user with sudo rights could log in over SSH; add a key for root or a terminal user first")
	}
	was := listenOf(cur.Settings)
	changed := !was.equal(listenOf(st))
	if changed && !s.reachable(st) {
		return fmt.Errorf("%w: other sshd files add listen addresses%s", ErrOverridden, s.overriders())
	}
	var prev *listen
	if changed {
		bridge := present(host, was, listenOf(st))
		prev = &bridge
	}
	old, oldErr := os.ReadFile(s.paths.DropIn)
	if err := os.MkdirAll(filepath.Dir(s.paths.DropIn), 0o755); err != nil {
		return err
	}
	socket := s.socketMode(ctx)
	if socket && s.socketTakesIPv4(ctx, st) {
		return invalid("address_family", "ssh.socket accepts IPv4 on [::]: set BindIPv6Only=ipv6-only in a drop-in for ssh.socket, or list IPv6 addresses")
	}
	want := listenOf(st)
	if prev != nil {
		want = merge(*prev, want)
	}
	want = want.socketForm(socket)
	verify := func(got sshdConfig) error {
		if got.PasswordAuth != st.PasswordAuth || got.PermitRootLogin != st.PermitRootLogin || !listensAs(got, want) {
			return fmt.Errorf("%w (effective: ports %v, addresses %v, family %s, password %t, root %s)%s",
				ErrOverridden, got.Ports, got.Listen, got.AddressFamily, got.PasswordAuth, got.PermitRootLogin, s.overriders())
		}
		return nil
	}
	if err := s.install(ctx, dropIn(st, prev, socket), changed, verify, old, oldErr, want); err != nil {
		return err
	}
	if prev != nil {
		s.prevConf, s.prevErr = old, oldErr
		if !prev.equal(was) {
			back := cur.Settings
			back.ListenAddresses, back.AddressFamily = slices.Clone(prev.Addrs), prev.Family
			s.prevConf, s.prevErr = dropIn(back, nil, socket), nil
		}
		s.pending = &SSHPending{
			Port: st.Port, ListenAddresses: slices.Clone(st.ListenAddresses), AddressFamily: st.AddressFamily,
			Previous: cur.Port, PreviousAddresses: slices.Clone(prev.Addrs), PreviousFamily: prev.Family,
			Deadline: s.now().Add(s.window).UTC().Truncate(time.Second),
		}
		s.arm(s.pending.Deadline)
	}
	return nil
}

var (
	managedKeys    = []string{"port", "listenaddress", "addressfamily", "passwordauthentication", "kbdinteractiveauthentication", "challengeresponseauthentication", "permitrootlogin"}
	cumulativeKeys = []string{"port", "listenaddress"}
)

func listenHost(v string) string {
	if ap, err := netip.ParseAddrPort(v); err == nil {
		return ap.Addr().Unmap().String()
	}
	if a, err := netip.ParseAddr(strings.Trim(v, "[]")); err == nil {
		return a.Unmap().String()
	}
	return ""
}

func (s *Service) wildcardSource(wild string) string {
	files := []string{s.paths.Config}
	others, _ := filepath.Glob(filepath.Join(filepath.Dir(s.paths.DropIn), "*.conf"))
	for _, f := range others {
		if f != s.paths.DropIn {
			files = append(files, f)
		}
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		for i, line := range strings.Split(string(data), "\n") {
			fields := strings.FieldsFunc(line, func(r rune) bool { return r == ' ' || r == '\t' || r == '=' })
			if len(fields) >= 2 && strings.EqualFold(fields[0], "ListenAddress") && listenHost(fields[1]) == wild {
				return fmt.Sprintf("%s:%d (%s)", file, i+1, strings.Join(fields, " "))
			}
		}
	}
	return ""
}

func (s *Service) overriders() string {
	var found []string
	scan := func(file string, before func(i int) bool) {
		data, err := os.ReadFile(file)
		if err != nil {
			return
		}
		for i, line := range strings.Split(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) == 0 {
				continue
			}
			key, _, _ := strings.Cut(strings.ToLower(fields[0]), "=")
			if key == "match" {
				return
			}
			if slices.Contains(cumulativeKeys, key) || (before(i) && slices.Contains(managedKeys, key)) {
				found = append(found, fmt.Sprintf("%s:%d: %s", file, i+1, strings.Join(fields, " ")))
			}
		}
	}
	main, _ := os.ReadFile(s.paths.Config)
	include := len(main)
	if loc := includeRe.FindIndex(main); loc != nil {
		include = loc[0]
	}
	includeLine := strings.Count(string(main[:include]), "\n")
	scan(s.paths.Config, func(i int) bool { return i < includeLine })
	others, _ := filepath.Glob(filepath.Join(filepath.Dir(s.paths.DropIn), "*.conf"))
	for _, f := range others {
		if f != s.paths.DropIn {
			early := filepath.Base(f) < filepath.Base(s.paths.DropIn)
			scan(f, func(int) bool { return early })
		}
	}
	if len(found) == 0 {
		return ""
	}
	return "; remove or change: " + strings.Join(found, "; ")
}

func (s *Service) foreignListen() []netip.Addr {
	var out []netip.Addr
	scan := func(file string) {
		data, err := os.ReadFile(file)
		if err != nil {
			return
		}
		for _, line := range strings.Split(string(data), "\n") {
			fields := strings.FieldsFunc(line, func(r rune) bool { return r == ' ' || r == '\t' || r == '=' })
			if len(fields) == 0 {
				continue
			}
			switch strings.ToLower(fields[0]) {
			case "match":
				return
			case "listenaddress":
				if len(fields) < 2 {
					continue
				}
				if ap, err := netip.ParseAddrPort(fields[1]); err == nil {
					out = append(out, ap.Addr().Unmap())
				} else if a, err := netip.ParseAddr(strings.Trim(fields[1], "[]")); err == nil {
					out = append(out, a.Unmap())
				}
			}
		}
	}
	scan(s.paths.Config)
	others, _ := filepath.Glob(filepath.Join(filepath.Dir(s.paths.DropIn), "*.conf"))
	for _, f := range others {
		if f != s.paths.DropIn {
			scan(f)
		}
	}
	return out
}

func (s *Service) reachable(st Settings) bool {
	foreign := s.foreignListen()
	if len(foreign) == 0 {
		return true
	}
	all := append(addrsOf(st.ListenAddresses), foreign...)
	return slices.Equal(effectiveAddrs(all, st.AddressFamily), st.ListenAddresses)
}

func listensAs(got sshdConfig, want listen) bool {
	if got.AddressFamily != want.Family {
		return false
	}
	for _, p := range want.Ports {
		if !slices.Contains(got.Ports, p) {
			return false
		}
	}
	return slices.Equal(got.ListenAddresses, effectiveAddrs(addrsOf(want.Addrs), want.Family))
}

func addrsOf(list []string) []netip.Addr {
	out := make([]netip.Addr, 0, len(list))
	for _, a := range list {
		out = append(out, netip.MustParseAddr(a))
	}
	return out
}

func (s *Service) install(ctx context.Context, data []byte, listenChanged bool, verify func(sshdConfig) error, old []byte, oldErr error, want listen) error {
	restore := func() error {
		var err error
		if oldErr != nil {
			err = os.Remove(s.paths.DropIn)
		} else {
			err = fsutil.WriteFileAtomic(s.paths.DropIn, old, 0o600)
		}
		if s.onChange != nil {
			err = errors.Join(err, s.onChange(ctx))
		}
		_, rerr := s.reload(ctx, listenChanged)
		return errors.Join(err, rerr)
	}
	if err := fsutil.WriteFileAtomic(s.paths.DropIn, data, 0o600); err != nil {
		return err
	}
	if _, err := s.sshd(ctx, "-t"); err != nil {
		return errors.Join(fmt.Errorf("%w: sshd -t: %w", ErrNotApplied, err), restore())
	}
	got, err := s.config(ctx)
	if err == nil && verify != nil {
		err = verify(got)
	}
	if err != nil {
		return errors.Join(err, restore())
	}
	if s.onChange != nil {
		if err := s.onChange(ctx); err != nil {
			return errors.Join(fmt.Errorf("update firewall for SSH: %w", err), restore())
		}
	}
	running, err := s.reload(ctx, listenChanged)
	if err != nil {
		return errors.Join(fmt.Errorf("%w: reload sshd: %w", ErrNotApplied, err), restore())
	}
	if running && listenChanged {
		if err := s.waitListening(want); err != nil {
			return errors.Join(fmt.Errorf("%w: check sshd listeners: %w", ErrNotApplied, err), restore())
		}
	}
	return nil
}

func (s *Service) arm(deadline time.Time) {
	if s.timer != nil {
		s.timer.Stop()
	}
	s.timer = time.AfterFunc(max(time.Until(deadline), 0)+50*time.Millisecond, func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.pending == nil {
			return
		}
		if s.now().Before(s.pending.Deadline) {
			s.arm(s.pending.Deadline)
			return
		}
		slog.Warn("SSH port change was not confirmed in time, restoring the previous port", "port", s.pending.Previous)
		if err := s.revertLocked(ctx); err != nil {
			slog.Error("revert SSH port", "err", err)
			if s.pending != nil {
				s.arm(s.now().Add(s.retry))
			}
		}
	})
}

func (s *Service) retryApply(delay time.Duration) {
	var t *time.Timer
	t = time.AfterFunc(delay, func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.pending != nil || s.timer != t {
			return
		}
		if err := s.applyRestored(ctx); err != nil {
			slog.Error("apply the restored SSH port", "err", err)
			s.retryApply(min(2*delay, maxRetry))
		}
	})
	s.timer = t
}

func (s *Service) Confirm(ctx context.Context) (*Status, error) {
	s.mu.Lock()
	err := s.confirmLocked(ctx)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return s.Status(ctx)
}

func (s *Service) confirmLocked(ctx context.Context) error {
	p := s.pending
	if p == nil {
		return ErrNoPending
	}
	if !s.now().Before(p.Deadline) {
		return errors.Join(ErrNoPending, s.revertLocked(ctx))
	}
	cur, err := s.config(ctx)
	if err != nil {
		return err
	}
	st := cur.Settings
	st.Port, st.ListenAddresses, st.AddressFamily = p.Port, slices.Clone(p.ListenAddresses), p.AddressFamily
	data, err := os.ReadFile(s.paths.DropIn)
	if err != nil {
		return err
	}
	socket := s.socketMode(ctx)
	if err := s.install(ctx, dropIn(st, nil, socket), true, nil, data, nil, listenOf(st).socketForm(socket)); err != nil {
		return err
	}
	s.clearPending()
	return nil
}

func (s *Service) Revert(ctx context.Context) (*Status, error) {
	s.mu.Lock()
	err := ErrNoPending
	if s.pending != nil {
		err = s.revertLocked(ctx)
	}
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return s.Status(ctx)
}

func (s *Service) revertLocked(ctx context.Context) error {
	var err error
	if s.prevErr != nil {
		err = os.Remove(s.paths.DropIn)
	} else {
		err = fsutil.WriteFileAtomic(s.paths.DropIn, s.prevConf, 0o600)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	s.clearPending()
	if err := s.applyRestored(ctx); err != nil {
		s.retryApply(s.retry)
		return err
	}
	return nil
}

func (s *Service) applyRestored(ctx context.Context) error {
	var err error
	if s.onChange != nil {
		err = s.onChange(ctx)
	}
	_, rerr := s.reload(ctx, true)
	return errors.Join(err, rerr)
}

func (s *Service) clearPending() {
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	s.pending, s.prevConf, s.prevErr = nil, nil, nil
}

func (s *Service) Recover(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := os.ReadFile(s.paths.DropIn)
	if err != nil || !bytes.HasPrefix(data, []byte(pendingMarker)) && !bytes.HasPrefix(data, []byte(legacyMarker)) {
		s.syncNonlocal()
		return nil
	}
	lines := strings.Split(string(data), "\n")
	prev, ok := parseMarker(lines[0])
	if !ok {
		return fmt.Errorf("unreadable pending marker in %s", s.paths.DropIn)
	}
	st := Settings{Port: prev.Ports[0], AddressFamily: prev.Family, ListenAddresses: prev.Addrs, PasswordAuth: true, PermitRootLogin: "prohibit-password"}
	for _, l := range lines[1:] {
		k, v, _ := strings.Cut(l, " ")
		switch k {
		case "PasswordAuthentication":
			st.PasswordAuth = v == "yes"
		case "PermitRootLogin":
			st.PermitRootLogin = v
		}
	}
	socket := s.socketMode(ctx)
	slog.Warn("restoring SSH listen settings from before an unconfirmed change")
	return s.install(ctx, dropIn(st, nil, socket), true, nil, data, nil, listenOf(st).socketForm(socket))
}

func (s *Service) active(ctx context.Context, unit string) bool {
	_, err := s.run(ctx, "systemctl", "is-active", "--quiet", unit)
	return err == nil
}

func (s *Service) socketReadsConfig() bool {
	if s.paths.SocketGenerator == "" {
		return false
	}
	_, err := os.Stat(s.paths.SocketGenerator)
	return err == nil
}

func (s *Service) socketMode(ctx context.Context) bool {
	return s.socketReadsConfig() && s.active(ctx, "ssh.socket")
}

func (s *Service) leaveSocket(ctx context.Context) error {
	_, enabledErr := s.run(ctx, "systemctl", "is-enabled", "--quiet", "ssh.service")
	if _, err := s.run(ctx, "systemctl", "disable", "--now", "ssh.socket"); err != nil {
		return err
	}
	_, err := s.run(ctx, "systemctl", "enable", "ssh.service")
	if err == nil {
		_, err = s.run(ctx, "systemctl", "restart", "ssh.service")
	}
	if err == nil {
		return nil
	}
	_, _ = s.run(ctx, "systemctl", "reset-failed", "ssh.service")
	var back error
	if enabledErr != nil {
		_, back = s.run(ctx, "systemctl", "disable", "ssh.service")
	}
	_, sockErr := s.run(ctx, "systemctl", "enable", "--now", "ssh.socket")
	return errors.Join(fmt.Errorf("move sshd from ssh.socket to ssh.service: %w", err), back, sockErr)
}

func (s *Service) reloadSocket(ctx context.Context, listenChanged bool) error {
	if !listenChanged {
		if !s.active(ctx, "ssh.service") {
			return nil
		}
		_, err := s.run(ctx, "systemctl", "reload", "ssh.service")
		return err
	}
	if !s.socketReadsConfig() {
		return s.leaveSocket(ctx)
	}
	if _, err := s.run(ctx, "systemctl", "daemon-reload"); err != nil {
		return err
	}
	if _, err := s.run(ctx, "systemctl", "reset-failed", "ssh.socket", "ssh.service"); err != nil {
		return err
	}
	_, err := s.run(ctx, "systemctl", "restart", "ssh.socket")
	return err
}

func (s *Service) reload(ctx context.Context, listenChanged bool) (bool, error) {
	s.syncNonlocal()
	if s.active(ctx, "ssh.socket") {
		return true, s.reloadSocket(ctx, listenChanged)
	}
	for _, unit := range []string{"ssh.service", "sshd.service"} {
		if s.active(ctx, unit) {
			_, err := s.run(ctx, "systemctl", "reload", unit)
			return true, err
		}
	}
	return false, nil
}
