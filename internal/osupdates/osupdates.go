package osupdates

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/runtimes"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/systasks"
	"github.com/ingrest-dev/ingrest/internal/updlog"
)

const (
	settingsKey  = "osupdates.status"
	interval     = 24 * time.Hour
	firstCheck   = 10 * time.Minute
	checkTimeout = 10 * time.Minute
	maxPackages  = 2000
	checkRetries = 3
)

var ErrBusy = errors.New("a check is already running")

type OSPackage struct {
	Name     string `json:"name"`
	Version  string `json:"version"`
	From     string `json:"from,omitempty" doc:"Installed version"`
	Source   string `json:"source,omitempty" doc:"Repository or suite"`
	Security bool   `json:"security"`
}

type OSUpdates struct {
	Manager        string      `json:"manager" enum:"apt,dnf,none"`
	CheckedAt      *time.Time  `json:"checked_at,omitempty"`
	Total          int         `json:"total"`
	Security       int         `json:"security"`
	Packages       []OSPackage `json:"packages"`
	RebootRequired bool        `json:"reboot_required" doc:"/var/run/reboot-required exists"`
	Error          string      `json:"error,omitempty"`
	Checking       bool        `json:"checking"`
}

type Runner interface {
	LookPath(name string) bool
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
	Exists(path string) bool
}

type OSRunner struct{}

func (OSRunner) LookPath(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

func (OSRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), "LANG=C", "LC_ALL=C", "DEBIAN_FRONTEND=noninteractive")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil && stderr.Len() > 0 {
		err = fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return out, err
}

func (OSRunner) Exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

type Service struct {
	st       *store.Store
	run      Runner
	now      func() time.Time
	onChange func()
	mu       sync.Mutex
	checking bool
	upgrade  bool
	host     Host
	drift    *drift.Board
	autoMu   sync.Mutex
	lockWait time.Duration
	held     func(ctx context.Context) bool
	history  updlog.Recorder
}

func NewService(st *store.Store, run Runner, onChange func()) *Service {
	if run == nil {
		run = OSRunner{}
	}
	return &Service{st: st, run: run, now: time.Now, onChange: onChange, host: osHost{runtimes.OSHost{}}, lockWait: 15 * time.Second}
}

func (s *Service) log(msg string, err error) { slog.Warn(msg, "err", err) }

func (s *Service) manager() string {
	switch {
	case s.run.LookPath("apt-get"):
		return "apt"
	case s.run.LookPath("dnf"):
		return "dnf"
	}
	return "none"
}

func (s *Service) Status(ctx context.Context) (*OSUpdates, error) {
	out := &OSUpdates{Manager: s.manager(), Packages: []OSPackage{}}
	if _, err := store.LoadJSON(ctx, s.st.Q, settingsKey, out); err != nil {
		return nil, err
	}
	out.RebootRequired = s.run.Exists("/var/run/reboot-required")
	s.mu.Lock()
	out.Checking = s.checking
	s.mu.Unlock()
	return out, nil
}

func (s *Service) Check(ctx context.Context) (*OSUpdates, error) {
	s.mu.Lock()
	if s.checking || s.upgrade {
		s.mu.Unlock()
		return nil, ErrBusy
	}
	s.checking = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.checking = false
		s.mu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	now := s.now().UTC()
	res := OSUpdates{Manager: s.manager(), CheckedAt: &now, Packages: []OSPackage{}}
	var err error
	switch res.Manager {
	case "apt":
		res.Packages, err = s.apt(ctx)
	case "dnf":
		res.Packages, err = s.dnf(ctx)
	}
	if err != nil {
		res.Error = err.Error()
	}
	if len(res.Packages) > maxPackages {
		res.Packages = res.Packages[:maxPackages]
	}
	res.Total = len(res.Packages)
	for _, p := range res.Packages {
		if p.Security {
			res.Security++
		}
	}
	if serr := store.SaveJSON(context.WithoutCancel(ctx), s.st.Q, settingsKey, res); serr != nil {
		return nil, serr
	}
	if s.onChange != nil {
		s.onChange()
	}
	return s.Status(context.WithoutCancel(ctx))
}

func (s *Service) apt(ctx context.Context) ([]OSPackage, error) {
	var updateErr error
	for attempt := 0; attempt <= checkRetries; attempt++ {
		_, err := s.run.Run(ctx, "apt-get", "update", "-qq")
		updateErr = nil
		if err == nil {
			break
		}
		updateErr = fmt.Errorf("apt-get update: %w", err)
		if !aptBusy(err.Error()) {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(s.lockWait):
		}
	}
	out, err := s.run.Run(ctx, "apt", "list", "--upgradable")
	if err != nil {
		return nil, errors.Join(updateErr, fmt.Errorf("apt list: %w", err))
	}
	return ParseApt(out), updateErr
}

func ParseApt(out []byte) []OSPackage {
	list := []OSPackage{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		name, rest, ok := strings.Cut(line, "/")
		if !ok || name == "" || strings.Contains(name, " ") {
			continue
		}
		f := strings.Fields(rest)
		if len(f) < 2 {
			continue
		}
		p := OSPackage{Name: name, Source: f[0], Version: f[1], Security: strings.Contains(f[0], "security")}
		if _, from, ok := strings.Cut(line, "[upgradable from: "); ok {
			p.From = strings.TrimSuffix(from, "]")
		}
		list = append(list, p)
	}
	return list
}

func (s *Service) dnf(ctx context.Context) ([]OSPackage, error) {
	out, err := s.run.Run(ctx, "dnf", "-q", "check-update")
	var ee *exec.ExitError
	if err != nil && (!errors.As(err, &ee) || ee.ExitCode() != 100) {
		return nil, fmt.Errorf("dnf check-update: %w", err)
	}
	sec, _ := s.run.Run(ctx, "dnf", "-q", "updateinfo", "list", "--security")
	return ParseDnf(out, sec), nil
}

func ParseDnf(out, security []byte) []OSPackage {
	secure := map[string]bool{}
	for _, line := range strings.Split(string(security), "\n") {
		f := strings.Fields(line)
		if len(f) >= 3 {
			secure[nameOfNEVRA(f[len(f)-1])] = true
		}
	}
	list := []OSPackage{}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) != 3 || strings.HasPrefix(line, " ") || strings.EqualFold(f[0], "Obsoleting") {
			continue
		}
		name := f[0]
		if i := strings.LastIndex(name, "."); i > 0 {
			name = name[:i]
		}
		list = append(list, OSPackage{Name: name, Version: f[1], Source: f[2], Security: secure[name]})
	}
	slices.SortFunc(list, func(a, b OSPackage) int { return strings.Compare(a.Name, b.Name) })
	return list
}

func nameOfNEVRA(v string) string {
	parts := strings.Split(v, "-")
	if len(parts) < 3 {
		return v
	}
	return strings.Join(parts[:len(parts)-2], "-")
}

func (s *Service) Task(ctx context.Context) systasks.Task {
	wait := firstCheck
	if st, err := s.Status(ctx); err == nil && st.CheckedAt != nil {
		wait = max(time.Minute, interval-s.now().Sub(*st.CheckedAt))
	}
	return systasks.Task{Key: "os.updates", Every: interval, First: wait, Pausable: true, Run: func(ctx context.Context, _ bool) error {
		if s.manager() == "none" {
			return nil
		}
		_, err := s.Check(ctx)
		return err
	}}
}
