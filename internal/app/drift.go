package app

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/runtimes"
	"github.com/ingrest-dev/ingrest/internal/systemd"
)

const driftNote = time.Hour

func (a *App) networkExpected(ctx context.Context, kind string) bool {
	if kind != "docker" || legacyTables() || !systemd.IsActive(ctx, "docker.service") {
		return false
	}
	raw, err := os.ReadFile(a.Runtimes.DaemonFile(ctx))
	if err != nil {
		return true
	}
	var cfg struct {
		IPTables *bool `json:"iptables"`
	}
	return json.Unmarshal(raw, &cfg) != nil || cfg.IPTables == nil || *cfg.IPTables
}

func legacyTables() bool {
	raw, err := os.ReadFile("/proc/net/ip_tables_names")
	return err == nil && len(bytes.TrimSpace(raw)) > 0
}

func (a *App) dockerInfo(ctx context.Context) (engine.Info, error) {
	rt, err := a.Engines.Runtime(ctx, engine.Docker)
	if err != nil {
		return engine.Info{}, err
	}
	return rt.Info(ctx)
}

func (a *App) dockerSwarm(ctx context.Context) (bool, error) {
	rt, err := a.Engines.Runtime(ctx, engine.Docker)
	if err != nil {
		return false, err
	}
	m, ok := rt.(engine.SwarmMember)
	if !ok {
		return false, nil
	}
	return m.InSwarm(ctx)
}

func (a *App) dockerLiveRestore(ctx context.Context) (bool, error) {
	rt, err := a.Engines.Runtime(ctx, engine.Docker)
	if err != nil {
		return false, err
	}
	l, ok := rt.(engine.LiveRestorer)
	if !ok {
		return false, nil
	}
	return l.LiveRestore(ctx)
}

func (a *App) volumesDir(ctx context.Context) string {
	i, err := a.dockerInfo(ctx)
	if err != nil || i.RootDir == "" {
		return ""
	}
	return filepath.Join(i.RootDir, "volumes")
}

func (a *App) socketChanged() {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	for os.Geteuid() == 0 {
		err := a.Edge.EnsureEdgeProxy(ctx)
		if err == nil {
			break
		}
		select {
		case <-ctx.Done():
			slog.Warn("edge proxy: follow the docker socket", "err", err)
			return
		case <-time.After(5 * time.Second):
		}
	}
	if a.publish != nil {
		a.publish(api.Change{Op: "installRuntime", Tag: "Container runtimes", Scope: "system:read"})
	}
}

func (a *App) repairNetwork(ctx context.Context, _ string) error {
	cfgs, err := a.Runtimes.EngineConfigs(ctx)
	if err != nil {
		return err
	}
	live := false
	for _, c := range cfgs {
		if c.Kind == runtimes.Docker {
			live = c.Settings.LiveRestore
		}
	}
	if !live {
		a.Drift.Set(drift.Item{Key: "network.docker", Code: "net_docker", Link: "/settings#daemons"})
		return nil
	}
	if err := systemd.Run(ctx, "restart", "docker.service"); err != nil {
		a.Drift.Set(drift.Item{Key: "network.docker", Code: "net_docker", Link: "/settings#daemons"})
		return err
	}
	a.Drift.Note(drift.Item{Key: "network.docker.restored", Code: "net_docker_restarted", Link: "/containers"}, driftNote)
	return nil
}

func (a *App) dockerRuntime(ctx context.Context) (engine.Runtime, error) {
	return a.Engines.Runtime(ctx, engine.Docker)
}
