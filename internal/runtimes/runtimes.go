package runtimes

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/systasks"
	"github.com/ingrest-dev/ingrest/internal/updlog"
	"github.com/ingrest-dev/ingrest/internal/upstream"
)

const (
	settingsKey   = "runtimes.latest"
	checkInterval = 12 * time.Hour
	firstCheck    = 5 * time.Minute
)

var ErrUnsupported = errors.New("unsupported")

type Kind string

const (
	Docker Kind = "docker"
)

type Source string

const (
	SourceOfficial Source = "official"
	SourceDistro   Source = "distro"
	SourceOther    Source = "other"
)

type Action string

const (
	ActionInstall Action = "install"
	ActionSwitch  Action = "switch"
	ActionUpdate  Action = "update"
)

type RuntimeInstall struct {
	Kind      Kind   `json:"kind" enum:"docker"`
	Installed bool   `json:"installed"`
	Version   string `json:"version,omitempty"`
	Source    Source `json:"source,omitempty" enum:"official,distro,other" doc:"official: docker-ce from download.docker.com; distro: distribution package; other: unmanaged binary"`
	Package   string `json:"package,omitempty"`
	Method    Source `json:"method,omitempty" enum:"official,distro" doc:"How the panel installs and updates it on this OS; empty when unsupported"`
	Latest    string `json:"latest,omitempty" doc:"Newest version available through the method"`
	Action    Action `json:"action,omitempty" enum:"install,switch,update" doc:"What the install operation does now; empty when up to date or unsupported"`
	Reason    string `json:"reason,omitempty" doc:"Why the panel cannot manage it on this host"`
}

type RuntimesStatus struct {
	OS        string           `json:"os"`
	Arch      string           `json:"arch"`
	Manager   string           `json:"manager" enum:"apt,dnf,other"`
	CheckedAt *time.Time       `json:"checked_at,omitempty"`
	Error     string           `json:"error,omitempty"`
	Items     []RuntimeInstall `json:"items"`
}

type latest struct {
	Docker    string    `json:"docker,omitempty"`
	CheckedAt time.Time `json:"checked_at"`
	Error     string    `json:"error,omitempty"`
}

type Host interface {
	Output(ctx context.Context, name string, args ...string) ([]byte, error)
	Run(ctx context.Context, w io.Writer, name string, args ...string) error
	RunUnit(ctx context.Context, w io.Writer, name string, args ...string) error
	LookPath(name string) bool
}

type OSHost struct{}

var (
	aptMu   sync.Mutex
	aptPath string
)

func aptConfig() string {
	aptMu.Lock()
	defer aptMu.Unlock()
	if aptPath != "" {
		if fi, err := os.Lstat(aptPath); err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0o022 == 0 {
			if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) == os.Getuid() {
				return aptPath
			}
		}
		aptPath = ""
	}
	f, err := os.CreateTemp("", "ingrest-apt-*.conf")
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	if _, err := f.WriteString("DPkg::Lock::Timeout \"300\";\n"); err != nil {
		return ""
	}
	aptPath = f.Name()
	return aptPath
}

func hostEnv() []string {
	env := append(os.Environ(), "LANG=C", "LC_ALL=C", "DEBIAN_FRONTEND=noninteractive", "NEEDRESTART_MODE=l")
	if c := aptConfig(); c != "" {
		env = append(env, "APT_CONFIG="+c)
	}
	return env
}

func (OSHost) Output(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = hostEnv()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil && stderr.Len() > 0 {
		err = fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return out, err
}

func (OSHost) Run(ctx context.Context, w io.Writer, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = hostEnv()
	cmd.Stdout, cmd.Stderr = w, w
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return nil
}

var proxyVars = []string{"http_proxy", "https_proxy", "no_proxy", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY"}

func unitArgs(name string) []string {
	unit := []string{
		"--quiet", "--wait", "--collect", "--service-type=exec", "-p", "UMask=0022",
		"-E", "LANG=C", "-E", "LC_ALL=C", "-E", "DEBIAN_FRONTEND=noninteractive", "-E", "NEEDRESTART_MODE=l",
	}
	if c := aptConfig(); c != "" {
		unit = append(unit, "-E", "APT_CONFIG="+c)
	}
	for _, k := range proxyVars {
		if v := os.Getenv(k); v != "" {
			unit = append(unit, "-E", k+"="+v)
		}
	}
	return append(unit, name)
}

func (h OSHost) RunUnit(ctx context.Context, w io.Writer, name string, args ...string) error {
	if !h.LookPath("systemd-run") {
		return h.Run(ctx, w, name, args...)
	}
	f, err := os.CreateTemp("", "ingrest-unit-*.log")
	if err != nil {
		return err
	}
	defer func() {
		_ = f.Close()
		_ = os.Remove(f.Name())
	}()
	out := "append:" + f.Name()
	unit := append([]string{"-p", "StandardOutput=" + out, "-p", "StandardError=" + out}, unitArgs(name)...)
	done, followed := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(followed)
		follow(f, w, done)
	}()
	var own bytes.Buffer
	err = h.Run(ctx, &own, "systemd-run", append(unit, args...)...)
	close(done)
	<-followed
	_, _ = w.Write(own.Bytes())
	return err
}

func follow(f io.Reader, w io.Writer, done <-chan struct{}) {
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		_, _ = io.Copy(w, f)
		select {
		case <-done:
			_, _ = io.Copy(w, f)
			return
		case <-tick.C:
		}
	}
}

func (OSHost) LookPath(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

type Deps struct {
	Store         *store.Store
	Host          Host
	Root          string
	Client        *http.Client
	Upgradable    func(ctx context.Context) map[string]string
	RootlessUsers func(ctx context.Context) []string
	RootlessCtl   func(ctx context.Context, user, action string) error
	OnChange      func()
	Layout        func(ctx context.Context) engine.Layout
	DaemonArgs    func(ctx context.Context) (running, unit []string)
	Info          func(ctx context.Context) (engine.Info, error)
	Swarm         func(ctx context.Context) (bool, error)
	LiveRestore   func(ctx context.Context) (bool, error)
	Refresh       func()
	History       updlog.Recorder
}

type Service struct {
	d    Deps
	arch string
	now  func() time.Time

	dockerIndex  string
	dockerScript string

	mu       sync.Mutex
	checking bool
	changing int

	runner   *jobs.Runner
	accept   sync.Mutex
	apply    sync.Mutex
	restarts atomic.Int32
}

func NewService(d Deps) *Service {
	if d.Host == nil {
		d.Host = OSHost{}
	}
	if d.Root == "" {
		d.Root = "/"
	}
	if d.Client == nil {
		d.Client = &http.Client{Timeout: 10 * time.Minute}
	}
	if d.DaemonArgs == nil {
		d.DaemonArgs = func(ctx context.Context) (running, unit []string) {
			if d.Root != "/" {
				return nil, nil
			}
			return engine.DaemonArgs(ctx)
		}
	}
	if d.Layout == nil {
		d.Layout = func(ctx context.Context) engine.Layout {
			if d.Root != "/" {
				return engine.Layout{}
			}
			return engine.Detect(ctx, nil, "")
		}
	}
	if d.Info == nil {
		d.Info = func(context.Context) (engine.Info, error) { return engine.Info{}, engine.ErrNoRuntime }
	}
	if d.LiveRestore == nil {
		d.LiveRestore = func(context.Context) (bool, error) { return false, nil }
	}
	if d.Refresh == nil {
		d.Refresh = func() {}
	}
	if d.RootlessUsers == nil {
		d.RootlessUsers = func(context.Context) []string { return nil }
	}
	if d.Upgradable == nil {
		d.Upgradable = func(context.Context) map[string]string { return nil }
	}
	return &Service{
		d: d, arch: runtime.GOARCH, now: time.Now,
		dockerIndex:  upstream.DockerStatic,
		dockerScript: upstream.DockerScript,
	}
}

func (s *Service) path(p string) string { return filepath.Join(s.d.Root, p) }

func (s *Service) exists(p string) bool {
	_, err := os.Lstat(s.path(p))
	return err == nil
}

func (s *Service) OS() OSInfo {
	data, err := os.ReadFile(s.path("/etc/os-release"))
	if err != nil {
		data, _ = os.ReadFile(s.path("/usr/lib/os-release"))
	}
	return ParseOSRelease(data)
}

func (s *Service) loadLatest(ctx context.Context) (latest, error) {
	var l latest
	_, err := store.LoadJSON(ctx, s.d.Store.Q, settingsKey, &l)
	return l, err
}

func (s *Service) dockerVersion(ctx context.Context) string {
	v, _ := s.dockerVersions(ctx)
	return v
}

func (s *Service) dockerVersions(ctx context.Context) (string, string) {
	st, err := s.Status(ctx)
	if err != nil {
		return "", ""
	}
	for _, it := range st.Items {
		if it.Kind == Docker {
			return it.Version, it.Latest
		}
	}
	return "", ""
}

func (s *Service) recordInstall(ctx context.Context, run *jobs.Run, before string, err error) {
	if s.d.History == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	after, latest := s.dockerVersions(ctx)
	e := updlog.UpdateEntry{Kind: updlog.KindDocker, Object: "docker-ce", From: before, To: after, Actor: run.Actor(), JobID: run.ID()}
	if err != nil {
		e.Result, e.Error = updlog.ResultFail, err.Error()
		if after == before && latest != "" {
			e.To = latest
		}
	} else if before == after {
		return
	}
	s.d.History.Record(ctx, e)
}

func (s *Service) Status(ctx context.Context) (*RuntimesStatus, error) {
	o := s.OS()
	fam := o.Family()
	l, err := s.loadLatest(ctx)
	if err != nil {
		return nil, err
	}
	out := &RuntimesStatus{OS: o.Pretty, Arch: s.arch, Manager: string(fam), Error: l.Error, Items: []RuntimeInstall{}}
	if out.OS == "" {
		out.OS = o.ID
	}
	if !l.CheckedAt.IsZero() {
		t := l.CheckedAt
		out.CheckedAt = &t
	}
	up := s.d.Upgradable(ctx)
	out.Items = append(out.Items, s.dockerItem(ctx, o, l, up))
	return out, nil
}

func (s *Service) Check(ctx context.Context) (*RuntimesStatus, error) {
	return s.check(ctx, true)
}

func (s *Service) check(ctx context.Context, all bool) (*RuntimesStatus, error) {
	s.mu.Lock()
	if s.checking {
		s.mu.Unlock()
		return s.Status(ctx)
	}
	s.checking = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.checking = false
		s.mu.Unlock()
	}()
	prev, err := s.loadLatest(ctx)
	switch {
	case errors.Is(err, store.ErrDamaged):
		slog.Warn("the stored runtime check is damaged; checking from scratch", "err", err)
	case err != nil:
		return nil, err
	}
	l := latest{CheckedAt: s.now().UTC(), Docker: prev.Docker}
	var errs []error
	if all || s.d.Host.LookPath("dockerd") {
		if v, err := s.latestDocker(ctx); err != nil {
			errs = append(errs, fmt.Errorf("docker: %w", err))
		} else {
			l.Docker = v
		}
	}
	if err := errors.Join(errs...); err != nil {
		l.Error = err.Error()
	}
	if err := store.SaveJSON(context.WithoutCancel(ctx), s.d.Store.Q, settingsKey, l); err != nil {
		return nil, err
	}
	s.changed()
	return s.Status(ctx)
}

func (s *Service) changed() {
	if s.d.OnChange != nil {
		s.d.OnChange()
	}
}

func (s *Service) Task() systasks.Task {
	return systasks.Task{Key: "runtimes.check", Every: checkInterval, First: firstCheck, Pausable: true, Run: func(ctx context.Context, manual bool) error {
		st, err := s.check(ctx, manual)
		if err == nil && st.Error != "" {
			err = errors.New(st.Error)
		}
		return err
	}}
}

func (s *Service) get(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.d.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("GET %s: response too large", url)
	}
	return data, nil
}

var dockerTgz = regexp.MustCompile(`docker-(\d+\.\d+\.\d+)\.tgz`)

func (s *Service) latestDocker(ctx context.Context) (string, error) {
	dir := "x86_64"
	if s.arch == "arm64" {
		dir = "aarch64"
	}
	data, err := s.get(ctx, s.dockerIndex+dir+"/", 4<<20)
	if err != nil {
		return "", err
	}
	best := ""
	for _, m := range dockerTgz.FindAllSubmatch(data, -1) {
		if v := string(m[1]); compareVersions(v, best) > 0 {
			best = v
		}
	}
	if best == "" {
		return "", errors.New("no releases listed")
	}
	return best, nil
}

var versionRe = regexp.MustCompile(`(\d+)\.(\d+)\.(\d+)`)

func CleanVersion(v string) string {
	if _, rest, ok := strings.Cut(v, ":"); ok {
		v = rest
	}
	if m := versionRe.FindString(v); m != "" {
		return m
	}
	return v
}

func compareVersions(a, b string) int {
	pa, pb := versionRe.FindStringSubmatch(a), versionRe.FindStringSubmatch(b)
	switch {
	case pa == nil && pb == nil:
		return 0
	case pb == nil:
		return 1
	case pa == nil:
		return -1
	}
	for i := 1; i <= 3; i++ {
		x, _ := strconv.Atoi(pa[i])
		y, _ := strconv.Atoi(pb[i])
		if x != y {
			if x > y {
				return 1
			}
			return -1
		}
	}
	return 0
}

type pkg struct {
	Name    string
	Version string
}

func (s *Service) installed(ctx context.Context, fam Family, names ...string) []pkg {
	var out []pkg
	switch fam {
	case FamilyApt:
		raw, _ := s.d.Host.Output(ctx, "dpkg-query", append([]string{"-W", "-f", "${Package} ${db:Status-Abbrev} ${Version}\n"}, names...)...)
		for _, line := range strings.Split(string(raw), "\n") {
			f := strings.Fields(line)
			if len(f) == 3 && f[1] == "ii" {
				out = append(out, pkg{Name: f[0], Version: f[2]})
			}
		}
	case FamilyDnf:
		raw, _ := s.d.Host.Output(ctx, "rpm", append([]string{"-q", "--qf", "%{NAME} %{VERSION}-%{RELEASE}\n"}, names...)...)
		for _, line := range strings.Split(string(raw), "\n") {
			f := strings.Fields(line)
			if len(f) == 2 {
				out = append(out, pkg{Name: f[0], Version: f[1]})
			}
		}
	}
	return out
}

func firstOf(pkgs []pkg, names ...string) (pkg, bool) {
	for _, n := range names {
		for _, p := range pkgs {
			if p.Name == n {
				return p, true
			}
		}
	}
	return pkg{}, false
}

func (s *Service) binaryVersion(ctx context.Context, bin string) string {
	raw, err := s.d.Host.Output(ctx, bin, "--version")
	if err != nil {
		return ""
	}
	return CleanVersion(string(raw))
}
