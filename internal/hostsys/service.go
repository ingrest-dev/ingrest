package hostsys

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
)

const (
	actDelay = 2 * time.Second
	factWait = 4 * time.Second
)

var ErrNoSystemd = errors.New("the panel does not run under systemd")

type EngineUse struct {
	Runtime     string `json:"runtime"`
	User        string `json:"user,omitempty"`
	Active      bool   `json:"active"`
	Containers  int    `json:"containers"`
	Running     int    `json:"running"`
	LiveRestore bool   `json:"live_restore" doc:"Containers keep running while the daemon is down"`
}

type HostServices struct {
	Host    string      `json:"host" doc:"Host name, typed to confirm a stop or a reboot"`
	Systemd bool        `json:"systemd" doc:"Runs as the systemd unit; panel and server actions need it"`
	Jobs    int         `json:"jobs" doc:"Jobs running now"`
	Sites   int         `json:"sites" doc:"Sites on this node"`
	Engines []EngineUse `json:"engines"`
}

type Deps struct {
	Engines  func(ctx context.Context) []EngineUse
	Jobs     func(ctx context.Context) int
	Sites    func(ctx context.Context) int
	Reboot   func() error
	Hostname func() string
	Root     string
	Exec     func(ctx context.Context, name string, args ...string) ([]byte, error)
	OnChange func(op string)
}

type Service struct {
	d  Deps
	mu sync.Mutex
}

func New(d Deps) *Service {
	if d.Reboot == nil {
		d.Reboot = rebootHost
	}
	if d.Hostname == nil {
		d.Hostname = LiveHostname
	}
	if d.Exec == nil {
		d.Exec = hostExec
	}
	return &Service{d: d}
}

func hostExec(ctx context.Context, name string, args ...string) ([]byte, error) {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("%s: %w: %s", name, err, bytes.TrimSpace(out))
	}
	return out, nil
}

func (s *Service) path(p string) string { return filepath.Join(s.d.Root, p) }

func (s *Service) changed(op string) {
	if s.d.OnChange != nil {
		s.d.OnChange(op)
	}
}

func (s *Service) inContainer(ctx context.Context) bool {
	_, err := s.d.Exec(ctx, "systemd-detect-virt", "--container")
	return err == nil
}

func underSystemd() bool { return os.Getenv("INVOCATION_ID") != "" }

func rebootHost() error {
	if !underSystemd() {
		return ErrNoSystemd
	}
	time.AfterFunc(actDelay, func() {
		if out, err := exec.CommandContext(context.Background(), "systemctl", "--no-block", "reboot").CombinedOutput(); err != nil {
			slog.Error("reboot", "err", err, "output", string(out))
		}
	})
	return nil
}

func (s *Service) Services(ctx context.Context) *HostServices {
	ctx, cancel := context.WithTimeout(ctx, factWait)
	defer cancel()
	out := &HostServices{Host: s.d.Hostname(), Systemd: underSystemd(), Engines: []EngineUse{}}
	if s.d.Jobs != nil {
		out.Jobs = s.d.Jobs(ctx)
	}
	if s.d.Sites != nil {
		out.Sites = s.d.Sites(ctx)
	}
	if s.d.Engines != nil {
		out.Engines = append(out.Engines, s.d.Engines(ctx)...)
	}
	return out
}
