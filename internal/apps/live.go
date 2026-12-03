package apps

import (
	"context"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/store"
)

const (
	liveEvery  = 5 * time.Minute
	liveTopic  = "containers"
	stateGone  = "missing"
	stateDown  = "stopped"
	stateAlive = "running"
)

type liveStates struct {
	mu sync.Mutex
	m  map[string]string
}

func (l *liveStates) get(id string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.m[id]
}

func (l *liveStates) set(id, state string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.m == nil {
		l.m = map[string]string{}
	}
	if l.m[id] == state {
		return false
	}
	l.m[id] = state
	return true
}

func (l *liveStates) forget(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.m, id)
}

func (s *Service) WatchLive(ctx context.Context) {
	var evs <-chan struct{}
	if s.deps.Broker != nil {
		ch := make(chan struct{}, 1)
		go func() {
			for ev := range s.deps.Broker.Subscribe(ctx, liveTopic) {
				if !liveEvent(ev) {
					continue
				}
				select {
				case ch <- struct{}{}:
				default:
				}
			}
		}()
		evs = ch
	}
	t := time.NewTicker(liveEvery)
	defer t.Stop()
	for {
		s.checkLive(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-evs:
			select {
			case <-ctx.Done():
				return
			case <-time.After(liveDelay):
			}
		}
	}
}

var liveDelay = 2 * time.Second

var liveActions = map[string]bool{"create": true, "start": true, "restart": true, "die": true, "destroy": true, "rename": true}

func liveEvent(ev events.Event) bool {
	e, ok := ev.Data.(containers.ContainerEvent)
	if !ok {
		return true
	}
	return e.Type == "container" && liveActions[e.Action]
}

func (s *Service) checkLive(ctx context.Context) {
	rows, err := s.deps.Store.Q.ListApps(ctx, store.LocalNode)
	if err != nil {
		return
	}
	for _, app := range rows {
		key := "app." + app.ID
		if app.CurrentRelease == "" {
			s.deps.Drift.Clear(key)
			continue
		}
		if latest, err := s.deps.Store.Q.LatestAppRelease(ctx, app.ID); err == nil && (latest.Status == "queued" || latest.Status == "building" || latest.Status == "deploying") {
			continue
		}
		rel, err := s.deps.Store.Q.GetAppRelease(ctx, app.CurrentRelease)
		if err != nil || rel.Container == "" {
			continue
		}
		sp, err := s.spec(app)
		if err != nil || sp.Static() {
			continue
		}
		rt, err := s.runtimeOf(ctx, sp.Run.Runtime)
		if err != nil {
			continue
		}
		st, err := rt.Container(ctx, rel.Container)
		if err != nil {
			continue
		}
		state := stateAlive
		switch {
		case st == nil:
			state = stateGone
		case !st.Running && st.Status != "restarting":
			state = stateDown
		}
		if !s.live.set(app.ID, state) {
			continue
		}
		switch state {
		case stateAlive:
			s.deps.Drift.Clear(key)
		case stateGone:
			s.deps.Drift.Set(drift.Item{Key: key, Code: "app_missing", Args: []string{app.Name, rel.Container}, Link: "/deploy/" + app.ID})
		default:
			s.deps.Drift.Set(drift.Item{Key: key, Code: "app_stopped", Args: []string{app.Name, rel.Container}, Link: "/deploy/" + app.ID})
		}
		s.publish(app.ID, "state")
	}
}
