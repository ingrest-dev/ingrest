package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/systemd"
)

const (
	ShutdownUnit     = "ingrest-pg-shutdown.service"
	ShutdownUnitPath = "/etc/systemd/system/" + ShutdownUnit
	shutdownState    = "shutdown.json"

	shutdownServerWait = 180
)

type ShutdownDocker interface {
	ContainerList(ctx context.Context, options client.ContainerListOptions) (client.ContainerListResult, error)
	ContainerStop(ctx context.Context, container string, options client.ContainerStopOptions) (client.ContainerStopResult, error)
	ContainerStart(ctx context.Context, container string, options client.ContainerStartOptions) (client.ContainerStartResult, error)
}

type shutdownItem struct {
	Name   string `json:"name"`
	Pooler bool   `json:"pooler,omitempty"`
}

func ShutdownStatePath(data string) string { return filepath.Join(data, "postgres", shutdownState) }

func ShutdownUnitText(bin, socket, state string) string {
	args := fmt.Sprintf("--socket %s --state %s", socket, state)
	return `[Unit]
Description=Ingrest: stop managed PostgreSQL before Docker on shutdown
After=docker.service containerd.service ingrest.service

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=-` + bin + ` postgres boot-start ` + args + `
ExecStop=` + bin + ` postgres shutdown-stop ` + args + `
TimeoutStartSec=120
TimeoutStopSec=300

[Install]
WantedBy=multi-user.target
`
}

func runningManaged(ctx context.Context, cli ShutdownDocker) (poolers, servers []string, err error) {
	res, err := cli.ContainerList(ctx, client.ContainerListOptions{Filters: client.Filters{}.Add("label", labelPG).Add("status", "running")})
	if err != nil {
		return nil, nil, err
	}
	for _, c := range res.Items {
		if len(c.Names) == 0 {
			continue
		}
		name := strings.TrimPrefix(c.Names[0], "/")
		switch c.Labels[labelComp] {
		case "pgbouncer":
			poolers = append(poolers, name)
		case "postgres":
			servers = append(servers, name)
		}
	}
	slices.Sort(poolers)
	slices.Sort(servers)
	return poolers, servers, nil
}

func ShutdownStop(ctx context.Context, cli ShutdownDocker, state string, out io.Writer) error {
	poolers, servers, err := runningManaged(ctx, cli)
	if err != nil {
		return err
	}
	if len(poolers)+len(servers) == 0 {
		return nil
	}
	var saved []shutdownItem
	for _, n := range servers {
		saved = append(saved, shutdownItem{Name: n})
	}
	for _, n := range poolers {
		saved = append(saved, shutdownItem{Name: n, Pooler: true})
	}
	if prev, err := readShutdownState(state); err == nil {
		for _, it := range prev {
			if !slices.ContainsFunc(saved, func(x shutdownItem) bool { return x.Name == it.Name }) {
				saved = append(saved, it)
			}
		}
	}
	raw, err := json.Marshal(saved)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(state), 0o700); err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(state, raw, 0o600); err != nil {
		return err
	}
	return errors.Join(stopAll(ctx, cli, poolers, poolerStopSignal, nil, out), stopAll(ctx, cli, servers, "", new(shutdownServerWait), out))
}

func stopAll(ctx context.Context, cli ShutdownDocker, names []string, signal string, timeout *int, out io.Writer) error {
	var wg sync.WaitGroup
	errs := make([]error, len(names))
	for i, name := range names {
		wg.Go(func() {
			if _, err := cli.ContainerStop(ctx, name, client.ContainerStopOptions{Signal: signal, Timeout: timeout}); err != nil {
				errs[i] = fmt.Errorf("stop %s: %w", name, err)
				return
			}
			fmt.Fprintf(out, "Stopped %s\n", name)
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

func readShutdownState(state string) ([]shutdownItem, error) {
	raw, err := os.ReadFile(state)
	if err != nil {
		return nil, err
	}
	var items []shutdownItem
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	slices.SortStableFunc(items, func(a, b shutdownItem) int {
		switch {
		case a.Pooler == b.Pooler:
			return 0
		case b.Pooler:
			return -1
		}
		return 1
	})
	return items, nil
}

func BootStart(ctx context.Context, cli ShutdownDocker, state string, out io.Writer) error {
	items, err := readShutdownState(state)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errors.Join(err, os.Remove(state))
	}
	var errs []error
	var left []shutdownItem
	for _, it := range items {
		_, err := cli.ContainerStart(ctx, it.Name, client.ContainerStartOptions{})
		if cerrdefs.IsNotFound(err) {
			fmt.Fprintf(out, "Skipped %s: the container is gone\n", it.Name)
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("start %s: %w", it.Name, err))
			left = append(left, it)
			continue
		}
		fmt.Fprintf(out, "Started %s\n", it.Name)
	}
	if len(left) == 0 {
		return errors.Join(append(errs, os.Remove(state))...)
	}
	raw, _ := json.Marshal(left)
	return errors.Join(append(errs, fsutil.WriteFileAtomic(state, raw, 0o600))...)
}

var shutdownUnitPath = ShutdownUnitPath

func (s *Service) EnsureShutdownUnit(ctx context.Context) error {
	if os.Getenv("INVOCATION_ID") == "" {
		return nil
	}
	rt, err := s.pickRuntime(ctx, "docker")
	if errors.Is(err, ErrNoRuntime) {
		return nil
	}
	if err != nil {
		return err
	}
	bin, err := os.Executable()
	if err != nil {
		return err
	}
	text := ShutdownUnitText(bin, rt.Socket(), ShutdownStatePath(s.deps.Data))
	if old, err := os.ReadFile(shutdownUnitPath); err != nil || string(old) != text {
		if err := fsutil.WriteFileAtomic(shutdownUnitPath, []byte(text), 0o644); err != nil {
			return err
		}
		if err := systemd.Run(ctx, "daemon-reload"); err != nil {
			return err
		}
	}
	if err := systemd.Run(ctx, "enable", ShutdownUnit); err != nil {
		return err
	}
	return systemd.Run(ctx, "start", ShutdownUnit)
}
