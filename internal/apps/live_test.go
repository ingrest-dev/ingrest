package apps

import (
	"context"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/events"
)

func TestLiveEventFilter(t *testing.T) {
	for _, c := range []struct {
		data any
		want bool
	}{
		{containers.ContainerEvent{Type: "container", Action: "die"}, true},
		{containers.ContainerEvent{Type: "container", Action: "destroy"}, true},
		{containers.ContainerEvent{Type: "container", Action: "start"}, true},
		{containers.ContainerEvent{Type: "container", Action: "health_status: healthy"}, false},
		{containers.ContainerEvent{Type: "container", Action: "pause"}, false},
		{containers.ContainerEvent{Type: "image", Action: "pull"}, false},
		{containers.ContainerEvent{Type: "network", Action: "destroy"}, false},
		{map[string]string{"unknown": "shape"}, true},
	} {
		if got := liveEvent(events.Event{Topic: liveTopic, Data: c.data}); got != c.want {
			t.Errorf("%+v: %v, want %v", c.data, got, c.want)
		}
	}
}

func TestLiveFollowsLifecycleEvents(t *testing.T) {
	prev := liveDelay
	liveDelay = 10 * time.Millisecond
	t.Cleanup(func() { liveDelay = prev })
	r := newDeployRig(t, nil)
	r.deploy(t)
	board := drift.New()
	broker := events.NewBroker()
	r.svc.deps.Drift, r.svc.deps.Broker = board, broker
	rel, err := r.svc.deps.Store.Q.GetAppRelease(t.Context(), r.row(t).CurrentRelease)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go r.svc.WatchLive(ctx)
	state := func() string { return r.svc.live.get(r.app.ID) }
	r.until(t, "first check", func() bool { return state() == stateAlive })
	setRunning := func(on bool) {
		r.docker.mu.Lock()
		r.docker.find(rel.Container).Running = on
		r.docker.mu.Unlock()
	}
	publish := func(action string) {
		broker.Publish(liveTopic, "event", containers.ContainerEvent{Type: "container", Action: action, Name: rel.Container})
	}
	setRunning(false)
	publish("health_status: unhealthy")
	publish("exec_die")
	time.Sleep(20 * liveDelay)
	if state() != stateAlive || len(board.List()) != 0 {
		t.Fatalf("a health event triggered a check: %s %v", state(), board.List())
	}
	publish("die")
	r.until(t, "stopped after die", func() bool { return state() == stateDown && len(board.List()) == 1 })
	setRunning(true)
	publish("start")
	r.until(t, "running after start", func() bool { return state() == stateAlive && len(board.List()) == 0 })
}

func (r apiRuntime) Container(ctx context.Context, name string) (*engine.ContainerState, error) {
	res, err := r.cli.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	if cerrdefs.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	c := res.Container
	st := &engine.ContainerState{ID: c.ID, Name: c.Name}
	if c.State != nil {
		st.Running, st.Status = c.State.Running, string(c.State.Status)
	}
	return st, nil
}
