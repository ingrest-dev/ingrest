package fail2ban

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/runtimes"
)

const (
	DropInPath = "/etc/fail2ban/jail.d/90-ingrest.local"
	ServerPath = "/etc/fail2ban/fail2ban.d/90-ingrest.local"
	JobInstall = "fail2ban.install"

	socketPath = "/run/fail2ban/fail2ban.sock"
	ufwConf    = "/etc/ufw/ufw.conf"
	sshJail    = "sshd"
	maxBanTime = 30 * 24 * 60 * 60
	minPurge   = 24 * 60 * 60
	dropInHead = "# Managed by Ingrest, change it in the panel: Firewall, fail2ban.\n"
)

var (
	ErrNotInstalled = errors.New("fail2ban is not installed")
	ErrNotRunning   = errors.New("fail2ban is not running")
	ErrNoJail       = errors.New("no such jail")
	ErrUnsupported  = errors.New("the panel installs fail2ban only with apt")

	jailRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
)

type Fail2banSettings struct {
	MaxRetry  int  `json:"maxretry" minimum:"1" maximum:"1000" doc:"Failed logins before a ban"`
	FindTime  int  `json:"findtime" minimum:"60" maximum:"604800" doc:"Counting window in seconds"`
	BanTime   int  `json:"bantime" minimum:"60" maximum:"31536000" doc:"Ban duration in seconds"`
	Increment bool `json:"increment" doc:"Each repeat ban lasts longer, up to 30 days"`
}

func DefaultSettings() Fail2banSettings {
	return Fail2banSettings{MaxRetry: 5, FindTime: 600, BanTime: 3600, Increment: true}
}

type Fail2banBan struct {
	IP    string     `json:"ip"`
	Until *time.Time `json:"until,omitempty"`
}

type Fail2banJail struct {
	Name        string        `json:"name"`
	Failed      int           `json:"failed" doc:"Addresses with failed attempts inside the window"`
	TotalFailed int           `json:"total_failed"`
	Banned      int           `json:"banned"`
	TotalBanned int           `json:"total_banned"`
	Bans        []Fail2banBan `json:"bans"`
}

type Fail2banStatus struct {
	Installed  bool             `json:"installed"`
	CanInstall bool             `json:"can_install" doc:"The panel can install the package on this OS"`
	Running    bool             `json:"running"`
	Managed    bool             `json:"managed" doc:"The panel owns the SSH jail settings"`
	Version    string           `json:"version,omitempty"`
	Settings   Fail2banSettings `json:"settings"`
	Jails      []Fail2banJail   `json:"jails"`
	Error      string           `json:"error,omitempty"`
}

type Runner interface {
	LookPath(name string) string
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
	Install(ctx context.Context, w io.Writer) error
}

type OSRunner struct{}

func (OSRunner) LookPath(name string) string {
	path, err := exec.LookPath(name)
	if err != nil {
		return ""
	}
	return path
}

func (OSRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("%s: %w: %s", name, err, bytes.TrimSpace(out))
	}
	return out, nil
}

func (OSRunner) Install(ctx context.Context, w io.Writer) error {
	for _, args := range [][]string{
		{"update", "-qq"},
		{"install", "-y", "--no-install-recommends", "fail2ban", "python3-systemd"},
	} {
		if err := (runtimes.OSHost{}).RunUnit(ctx, w, "apt-get", args...); err != nil {
			return err
		}
	}
	return nil
}

type Paths struct {
	DropIn string
	Server string
	Socket string
	Ufw    string
}

func DefaultPaths() Paths {
	return Paths{DropIn: DropInPath, Server: ServerPath, Socket: socketPath, Ufw: ufwConf}
}

type Env struct {
	SSHPorts  func(ctx context.Context) ([]int, error)
	Protected func(ctx context.Context) ([]netip.Prefix, error)
}

type Service struct {
	mu      sync.Mutex
	run     Runner
	paths   Paths
	env     Env
	binKey  binStamp
	version string
}

type binStamp struct {
	path string
	mod  time.Time
	size int64
}

func NewService(run Runner, paths Paths, env Env) *Service {
	return &Service{run: run, paths: paths, env: env}
}

const (
	clientWait = 10 * time.Second
	clientPoll = 100 * time.Millisecond
)

func (s *Service) client(ctx context.Context, args ...string) (string, error) {
	out, err := s.run.Run(ctx, "fail2ban-client", args...)
	return string(out), err
}

func (s *Service) installed() bool { return s.run.LookPath("fail2ban-client") != "" }

func (s *Service) clientVersion(ctx context.Context, path string) string {
	var key binStamp
	if path != "" {
		if fi, err := os.Stat(path); err == nil {
			key = binStamp{path: path, mod: fi.ModTime(), size: fi.Size()}
			if key == s.binKey {
				return s.version
			}
		}
	}
	out, err := s.client(ctx, "--version")
	if err != nil {
		return ""
	}
	v := parseVersion(out)
	if key.path != "" {
		s.binKey, s.version = key, v
	}
	return v
}

func (s *Service) running() bool {
	_, err := os.Stat(s.paths.Socket)
	return err == nil
}

func (s *Service) unit(ctx context.Context, check string) bool {
	_, err := s.run.Run(ctx, "systemctl", check, "--quiet", "fail2ban")
	return err == nil
}

func (s *Service) Status(ctx context.Context) (*Fail2banStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	bin := s.run.LookPath("fail2ban-client")
	st := &Fail2banStatus{Installed: bin != "", CanInstall: s.run.LookPath("apt-get") != "", Settings: DefaultSettings(), Jails: []Fail2banJail{}}
	if !st.Installed {
		return st, nil
	}
	st.Version = s.clientVersion(ctx, bin)
	file, err := os.ReadFile(s.paths.DropIn)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	st.Managed = err == nil
	st.Running = s.running()
	if st.Running {
		out, err := s.client(ctx, "status")
		if err != nil {
			st.Running = false
			st.Error = err.Error()
		} else {
			for _, name := range parseJails(out) {
				j, err := s.jail(ctx, name)
				if err != nil {
					st.Error = err.Error()
					continue
				}
				st.Jails = append(st.Jails, j)
			}
		}
	}
	switch {
	case st.Managed:
		st.Settings = parseDropIn(string(file))
	case st.Running:
		st.Settings = s.effective(ctx)
	}
	return st, nil
}

func (s *Service) jail(ctx context.Context, name string) (Fail2banJail, error) {
	out, err := s.client(ctx, "status", name)
	if err != nil {
		return Fail2banJail{}, err
	}
	j := parseJail(name, out)
	if j.Banned == 0 {
		return j, nil
	}
	if out, err := s.client(ctx, "get", name, "banip", "--with-time"); err == nil {
		if bans := parseBans(out); len(bans) > 0 {
			j.Bans = bans
		}
	}
	return j, nil
}

func (s *Service) effective(ctx context.Context) Fail2banSettings {
	out := DefaultSettings()
	number := func(key string, into *int) {
		if v, err := s.client(ctx, "get", sshJail, key); err == nil {
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				*into = n
			}
		}
	}
	number("maxretry", &out.MaxRetry)
	number("findtime", &out.FindTime)
	number("bantime", &out.BanTime)
	return out
}

func (s *Service) protected(ctx context.Context) []string {
	list, err := s.env.Protected(ctx)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, p := range list {
		if p.IsSingleIP() {
			out = append(out, p.Addr().String())
		} else {
			out = append(out, p.String())
		}
	}
	return out
}

func (s *Service) render(ctx context.Context, in Fail2banSettings) ([]byte, error) {
	ports, err := s.env.SSHPorts(ctx)
	if err != nil {
		return nil, err
	}
	if len(ports) == 0 {
		ports = []int{22}
	}
	list := make([]string, len(ports))
	for i, p := range ports {
		list[i] = strconv.Itoa(p)
	}
	ignore := []string{"127.0.0.1/8", "::1"}
	for _, v := range s.protected(ctx) {
		if !slices.Contains(ignore, v) {
			ignore = append(ignore, v)
		}
	}
	var b bytes.Buffer
	b.WriteString(dropInHead + "[DEFAULT]\n")
	fmt.Fprintf(&b, "ignoreip = %s\n", strings.Join(ignore, " "))
	if !s.ufwActive() {
		b.WriteString("banaction = nftables[type=multiport]\nbanaction_allports = nftables[type=allports]\n")
	}
	fmt.Fprintf(&b, "\n[%s]\nenabled = true\nbackend = systemd\nport = %s\n", sshJail, strings.Join(list, ","))
	fmt.Fprintf(&b, "maxretry = %d\nfindtime = %d\nbantime = %d\n", in.MaxRetry, in.FindTime, in.BanTime)
	if in.Increment {
		fmt.Fprintf(&b, "bantime.increment = true\nbantime.maxtime = %d\n", maxBanTime)
	} else {
		b.WriteString("bantime.increment = false\n")
	}
	return b.Bytes(), nil
}

func purgeAge(in Fail2banSettings) int {
	age := max(minPurge, in.BanTime)
	if in.Increment {
		age = max(age, maxBanTime)
	}
	return age
}

func renderServer(in Fail2banSettings) []byte {
	return fmt.Appendf(nil, "%s[Definition]\ndbpurgeage = %d\n", dropInHead, purgeAge(in))
}

func (s *Service) ufwActive() bool {
	data, err := os.ReadFile(s.paths.Ufw)
	if err != nil {
		return false
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		if strings.EqualFold(strings.TrimSpace(sc.Text()), "ENABLED=yes") {
			return true
		}
	}
	return false
}

func (s *Service) Update(ctx context.Context, in Fail2banSettings) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.installed() {
		return ErrNotInstalled
	}
	return s.apply(ctx, in, true)
}

func (s *Service) apply(ctx context.Context, in Fail2banSettings, start bool) error {
	data, err := s.render(ctx, in)
	if err != nil {
		return err
	}
	files := []struct {
		path string
		data []byte
		old  []byte
	}{{path: s.paths.DropIn, data: data}, {path: s.paths.Server, data: renderServer(in)}}
	same := true
	for i := range files {
		f := &files[i]
		if f.old, err = os.ReadFile(f.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		same = same && bytes.Equal(f.old, f.data)
	}
	if same && (s.running() || !start) {
		return nil
	}
	restore := func() error {
		var errs []error
		for _, f := range files {
			if f.old == nil {
				if err := os.Remove(f.path); err != nil && !errors.Is(err, os.ErrNotExist) {
					errs = append(errs, err)
				}
				continue
			}
			errs = append(errs, fsutil.WriteFileAtomic(f.path, f.old, 0o644))
		}
		return errors.Join(errs...)
	}
	for _, f := range files {
		if err := os.MkdirAll(filepath.Dir(f.path), 0o755); err != nil {
			return errors.Join(err, restore())
		}
		if err := fsutil.WriteFileAtomic(f.path, f.data, 0o644); err != nil {
			return errors.Join(err, restore())
		}
	}
	if !s.running() && !start {
		_, err := s.run.Run(ctx, "systemctl", "try-restart", "fail2ban")
		return err
	}
	if _, err := s.client(ctx, "--test"); err != nil {
		return errors.Join(err, restore())
	}
	if !s.running() {
		if _, err := s.run.Run(ctx, "systemctl", "enable", "--now", "fail2ban"); err != nil {
			return err
		}
		s.waitClient(ctx)
		return nil
	}
	if _, err := s.client(ctx, "reload"); err != nil {
		return errors.Join(err, restore())
	}
	_, err = s.client(ctx, "set", "dbpurgeage", strconv.Itoa(purgeAge(in)))
	return err
}

func (s *Service) Control(ctx context.Context, action string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.installed() {
		return ErrNotInstalled
	}
	var args []string
	switch action {
	case "start":
		args = []string{"enable", "--now", "fail2ban"}
	case "stop":
		args = []string{"disable", "--now", "fail2ban"}
	default:
		args = []string{"restart", "fail2ban"}
	}
	if _, err := s.run.Run(ctx, "systemctl", args...); err != nil {
		return err
	}
	if action == "stop" {
		return nil
	}
	s.waitClient(ctx)
	return nil
}

func (s *Service) waitClient(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, clientWait)
	defer cancel()
	for {
		if _, err := s.client(ctx, "ping"); err == nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(clientPoll):
		}
	}
}

func (s *Service) Unban(ctx context.Context, jail, ip string) error {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return &fielderr.Error{Field: "ip", Msg: "IP address expected"}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.installed() {
		return ErrNotInstalled
	}
	if !s.running() {
		return ErrNotRunning
	}
	if !jailRe.MatchString(jail) {
		return ErrNoJail
	}
	out, err := s.client(ctx, "status")
	if err != nil {
		return err
	}
	if !slices.Contains(parseJails(out), jail) {
		return ErrNoJail
	}
	_, err = s.client(ctx, "set", jail, "unbanip", addr.String())
	return err
}

func (s *Service) JailOf(ctx context.Context, ip netip.Addr) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.installed() || !s.running() {
		return ""
	}
	out, err := s.client(ctx, "status")
	if err != nil {
		return ""
	}
	for _, name := range parseJails(out) {
		if j, err := s.jail(ctx, name); err == nil && slices.ContainsFunc(j.Bans, func(b Fail2banBan) bool { return b.IP == ip.String() }) {
			return name
		}
	}
	return ""
}

func (s *Service) Install(ctx context.Context, w io.Writer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.installed() {
		return nil
	}
	if s.run.LookPath("apt-get") == "" {
		return ErrUnsupported
	}
	if err := s.run.Install(ctx, w); err != nil {
		return err
	}
	return s.apply(ctx, DefaultSettings(), true)
}

func (s *Service) Refresh(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.installed() {
		return nil
	}
	if !s.running() && s.unit(ctx, "is-active") {
		s.waitClient(ctx)
	}
	file, err := os.ReadFile(s.paths.DropIn)
	switch {
	case errors.Is(err, os.ErrNotExist):
		err = nil
	case err == nil:
		err = s.apply(ctx, parseDropIn(string(file)), false)
	}
	return errors.Join(err, s.liftProtected(ctx))
}

func (s *Service) Recover(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.installed() || s.running() || !s.unit(ctx, "is-enabled") || !s.unit(ctx, "is-failed") {
		return nil
	}
	file, err := os.ReadFile(s.paths.DropIn)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := s.apply(ctx, parseDropIn(string(file)), true); err != nil {
		return err
	}
	if !s.running() {
		return errors.New("fail2ban does not answer after a start")
	}
	return nil
}

func (s *Service) liftProtected(ctx context.Context) error {
	if !s.running() {
		return nil
	}
	keep, err := s.env.Protected(ctx)
	if err != nil {
		return err
	}
	out, err := s.client(ctx, "status")
	if err != nil {
		return err
	}
	var errs []error
	for _, name := range parseJails(out) {
		j, err := s.jail(ctx, name)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, b := range j.Bans {
			addr, err := netip.ParseAddr(b.IP)
			if err != nil || !slices.ContainsFunc(keep, func(p netip.Prefix) bool { return p.Contains(addr) }) {
				continue
			}
			if _, err := s.client(ctx, "set", name, "unbanip", b.IP); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}
