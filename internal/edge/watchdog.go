package edge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	JobRepair   = "edge.repair"
	watchEvery  = time.Minute
	repairEvery = 10 * time.Minute
	startWait   = 30 * time.Second
	driftLoaded = "edge.loaded"
	driftHealth = "edge.health"

	unhealthyAfter = 3
)

func (m *Manager) Watch(ctx context.Context, repair func(ctx context.Context) error) {
	var repaired time.Time
	t := time.NewTicker(watchEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		m.checkLoaded(ctx)
		m.checkFiles(ctx)
		m.refreshArmor(ctx)
		down, err := m.restartIfDown(ctx)
		if !down {
			continue
		}
		if err == nil {
			slog.Warn("web server was down and has been started again")
			continue
		}
		if time.Since(repaired) < repairEvery {
			continue
		}
		repaired = time.Now()
		slog.Error("web server does not start, repairing it", "err", err)
		if err := repair(ctx); err != nil {
			slog.Error("repair web server", "err", err)
		}
	}
}

func (m *Manager) checkLoaded(ctx context.Context) {
	if !m.mu.TryLock() {
		return
	}
	defer m.mu.Unlock()
	_, _, cur, err := m.current(ctx)
	if err != nil {
		m.unhealthy, m.healthRun = 0, ""
		m.drift.Clear(driftHealth)
		return
	}
	if run := cur.ID + "/" + strconv.Itoa(cur.Restarts); run != m.healthRun {
		m.unhealthy, m.healthRun = 0, run
	}
	if err := m.Healthy(ctx); err != nil {
		if m.unhealthy++; m.unhealthy >= unhealthyAfter {
			m.drift.Set(drift.Item{Key: driftHealth, Code: "edge_unhealthy", Args: []string{textx.Clip(err.Error(), 300)}, Link: "/webserver"})
		}
		return
	}
	m.unhealthy = 0
	m.drift.Clear(driftHealth)
	want := m.currentVersion()
	got, err := m.LoadedVersion(ctx)
	if err != nil || got == "" || want == "" {
		return
	}
	if got == want {
		m.drift.Clear(driftLoaded)
		return
	}
	m.drift.Set(drift.Item{Key: driftLoaded, Code: "edge_loaded", Args: []string{got, want}, Link: "/webserver"})
}

func (m *Manager) restartIfDown(ctx context.Context) (bool, error) {
	if !m.mu.TryLock() {
		return false, nil
	}
	defer m.mu.Unlock()
	st, err := m.State(ctx)
	if err != nil || st == nil {
		return false, nil
	}
	rt, err := m.runtimes.Runtime(ctx, st.Runtime)
	if err != nil {
		return false, nil
	}
	cur, err := rt.Container(ctx, ContainerName)
	if err != nil {
		return false, nil
	}
	if up(cur) {
		if stale, err := rt.Container(ctx, prevName); err == nil && stale != nil {
			if err := rt.RemoveContainer(ctx, stale.ID); err != nil {
				slog.Warn("remove the previous web server container", "err", err)
			}
		}
		return false, nil
	}
	if back, err := m.restorePrevious(ctx, rt, st, cur); err != nil {
		return true, err
	} else if back != nil {
		cur = back
	}
	if cur != nil && !cur.Running && cur.Labels[LabelArmor] == ProfileName {
		if err := m.ensureArmor(ctx); err != nil {
			return true, err
		}
	}
	started := time.Now()
	switch {
	case cur == nil:
		err = errors.New("the web server container is missing")
	case cur.Running:
		err = fmt.Errorf("the web server container keeps restarting (%d restarts)", cur.Restarts)
	default:
		err = rt.StartContainer(ctx, cur.ID)
	}
	if err != nil {
		return true, err
	}
	wctx, cancel := context.WithTimeout(ctx, startWait)
	defer cancel()
	for {
		if m.Healthy(wctx) == nil {
			return true, nil
		}
		select {
		case <-wctx.Done():
			return true, fmt.Errorf("not healthy %s after a start", time.Since(started).Round(time.Second))
		case <-time.After(time.Second):
		}
	}
}

func (m *Manager) restorePrevious(ctx context.Context, rt engine.Runtime, st *State, cur *engine.ContainerState) (*engine.ContainerState, error) {
	prev, err := rt.Container(ctx, prevName)
	if err != nil || prev == nil || prev.Image != st.Image || (cur != nil && cur.Image == st.Image) {
		return nil, err
	}
	if cur != nil {
		if err := rt.RemoveContainer(ctx, cur.ID); err != nil {
			return nil, err
		}
	}
	if err := m.activateCommitted(ctx); err != nil {
		return nil, err
	}
	if err := rt.RenameContainer(ctx, prev.ID, ContainerName); err != nil {
		return nil, err
	}
	slog.Warn("brought back the web server container left by an interrupted image switch", "image", st.Image)
	prev.Name = ContainerName
	return prev, nil
}

func (m *Manager) activateCommitted(ctx context.Context) error {
	rows, err := m.Versions(ctx, "", keepRecords)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.Status != StatusApplied {
			continue
		}
		if r.ID == m.currentVersion() {
			return nil
		}
		if _, err := os.Stat(m.versionPath(r.ID)); err != nil {
			return err
		}
		slog.Warn("the configuration of an interrupted image switch was never committed; back to the last applied one", "version", r.ID)
		return m.activate(r.ID)
	}
	return nil
}

func (m *Manager) StartedOutdated(ctx context.Context) bool {
	m.StartIfDown(ctx)
	return m.Outdated(ctx)
}

func (m *Manager) StartIfDown(ctx context.Context) {
	switch down, err := m.restartIfDown(ctx); {
	case down && err != nil:
		slog.Error("web server is down at panel start and did not start again", "err", err)
	case down:
		slog.Warn("web server was down at panel start and has been started again")
	}
}

func (m *Manager) Repair(ctx context.Context, out io.Writer, actor string) (*State, error) {
	if m.containerMissing(ctx) {
		fmt.Fprintln(out, "the container is missing, the image stays")
		return m.Deploy(ctx, out, actor)
	}
	if m.Outdated(ctx) {
		fmt.Fprintln(out, "the container needs a new spec, the image stays")
		return m.Deploy(ctx, out, actor)
	}
	if m.Healthy(ctx) == nil {
		fmt.Fprintln(out, "the web server is healthy, nothing to repair")
		return m.State(ctx)
	}
	if err := m.armorReady(ctx); err != nil {
		return nil, err
	}
	if err := m.dropImage(ctx, out); err != nil {
		return nil, err
	}
	return m.Deploy(ctx, out, actor)
}

func (m *Manager) containerMissing(ctx context.Context) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	rt, err := m.runtime(ctx)
	if err != nil {
		return false
	}
	cur, err := rt.Container(ctx, ContainerName)
	return err == nil && cur == nil
}

func (m *Manager) dropImage(ctx context.Context, out io.Writer) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	rt, err := m.runtime(ctx)
	if err != nil {
		return err
	}
	p, ok := rt.(engine.APIProvider)
	if !ok {
		return nil
	}
	st, err := m.State(ctx)
	if err != nil || st == nil {
		return err
	}
	image := st.Image
	fmt.Fprintf(out, "removing %s to pull it again\n", image)
	if _, err := p.API().ImageRemove(ctx, image, client.ImageRemoveOptions{Force: true}); err != nil && !cerrdefs.IsNotFound(err) {
		fmt.Fprintf(out, "warning: %v\n", err)
	}
	return nil
}
