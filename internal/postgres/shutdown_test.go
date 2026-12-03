package postgres

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

type shutBox struct {
	name, comp string
	running    bool
}

type fakeShutdownDocker struct {
	mu      sync.Mutex
	boxes   []*shutBox
	calls   []string
	failing map[string]bool
}

func (f *fakeShutdownDocker) ContainerList(_ context.Context, o client.ContainerListOptions) (client.ContainerListResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var res client.ContainerListResult
	for _, b := range f.boxes {
		if !b.running {
			continue
		}
		labels := map[string]string{}
		if b.comp != "" {
			labels[labelPG] = "id-" + b.name
			labels[labelComp] = b.comp
		}
		if _, ok := o.Filters["label"]; ok && labels[labelPG] == "" {
			continue
		}
		res.Items = append(res.Items, container.Summary{Names: []string{"/" + b.name}, Labels: labels})
	}
	return res, nil
}

func (f *fakeShutdownDocker) box(name string) *shutBox {
	for _, b := range f.boxes {
		if b.name == name {
			return b
		}
	}
	return nil
}

func (f *fakeShutdownDocker) ContainerStop(_ context.Context, name string, o client.ContainerStopOptions) (client.ContainerStopResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	server := f.box(name).comp == "postgres"
	if server && o.Signal != "" {
		return client.ContainerStopResult{}, errors.New("a server stops with its own signal")
	}
	if !server && o.Signal != poolerStopSignal {
		return client.ContainerStopResult{}, errors.New("a pooler of any spec stops with SIGINT: SIGTERM waits for every client to leave")
	}
	if server && (o.Timeout == nil || *o.Timeout < 180) {
		return client.ContainerStopResult{}, errors.New("a server needs time to finish WAL archiving")
	}
	if !server && o.Timeout != nil {
		return client.ContainerStopResult{}, errors.New("a pooler keeps its own timeout")
	}
	f.calls = append(f.calls, "stop "+name)
	f.box(name).running = false
	return client.ContainerStopResult{}, nil
}

func (f *fakeShutdownDocker) ContainerStart(_ context.Context, name string, _ client.ContainerStartOptions) (client.ContainerStartResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "start "+name)
	if f.box(name) == nil {
		return client.ContainerStartResult{}, cerrdefs.ErrNotFound
	}
	if f.failing[name] {
		return client.ContainerStartResult{}, errors.New("port is taken")
	}
	f.box(name).running = true
	return client.ContainerStartResult{}, nil
}

func (f *fakeShutdownDocker) take() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.calls
	f.calls = nil
	return out
}

func before(calls []string, first, then string) bool {
	last, earliest := -1, len(calls)
	for i, c := range calls {
		if strings.HasPrefix(c, first) {
			last = i
		}
		if strings.HasPrefix(c, then) && i < earliest {
			earliest = i
		}
	}
	return last < earliest
}

func TestShutdownAndBootSequence(t *testing.T) {
	ctx := t.Context()
	state := filepath.Join(t.TempDir(), "postgres", shutdownState)
	d := &fakeShutdownDocker{failing: map[string]bool{}, boxes: []*shutBox{
		{name: "ingrest-pg-main", comp: "postgres", running: true},
		{name: "ingrest-pg-old", comp: "postgres", running: false},
		{name: "ingrest-pg-two", comp: "postgres", running: true},
		{name: "ingrest-pgb-main", comp: "pgbouncer", running: true},
		{name: "shop-1", running: true},
	}}
	running := func() []string {
		var out []string
		for _, b := range d.boxes {
			if b.running {
				out = append(out, b.name)
			}
		}
		return out
	}
	saved := func() []string {
		items, err := readShutdownState(state)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, it := range items {
			out = append(out, it.Name)
		}
		return out
	}
	check := func(step string, wantRunning, wantSaved []string) []string {
		t.Helper()
		calls := d.take()
		if got := running(); !slices.Equal(got, wantRunning) {
			t.Fatalf("%s: running %v, want %v", step, got, wantRunning)
		}
		if got := saved(); !slices.Equal(got, wantSaved) {
			t.Fatalf("%s: saved %v, want %v", step, got, wantSaved)
		}
		if slices.Contains(calls, "stop shop-1") || slices.Contains(calls, "start shop-1") || slices.Contains(calls, "start ingrest-pg-old") {
			t.Fatalf("%s: touched a container it does not own: %v", step, calls)
		}
		return calls
	}

	if err := BootStart(ctx, d, state, io.Discard); err != nil {
		t.Fatal(err)
	}
	check("first boot", []string{"ingrest-pg-main", "ingrest-pg-two", "ingrest-pgb-main", "shop-1"}, nil)

	if err := ShutdownStop(ctx, d, state, io.Discard); err != nil {
		t.Fatal(err)
	}
	calls := check("shutdown", []string{"shop-1"}, []string{"ingrest-pg-main", "ingrest-pg-two", "ingrest-pgb-main"})
	if !before(calls, "stop ingrest-pgb-", "stop ingrest-pg-m") || !before(calls, "stop ingrest-pgb-", "stop ingrest-pg-t") {
		t.Fatalf("servers stopped before their pooler: %v", calls)
	}

	d.failing["ingrest-pg-two"] = true
	if err := BootStart(ctx, d, state, io.Discard); err == nil {
		t.Fatal("a failed start is not reported")
	}
	calls = check("boot with a failing start", []string{"ingrest-pg-main", "ingrest-pgb-main", "shop-1"}, []string{"ingrest-pg-two"})
	if !before(calls, "start ingrest-pg-", "start ingrest-pgb-") {
		t.Fatalf("pooler started before the servers: %v", calls)
	}

	if err := ShutdownStop(ctx, d, state, io.Discard); err != nil {
		t.Fatal(err)
	}
	check("shutdown keeps the one that failed", []string{"shop-1"}, []string{"ingrest-pg-main", "ingrest-pg-two", "ingrest-pgb-main"})

	delete(d.failing, "ingrest-pg-two")
	if err := BootStart(ctx, d, state, io.Discard); err != nil {
		t.Fatal(err)
	}
	calls = check("boot after the fix", []string{"ingrest-pg-main", "ingrest-pg-two", "ingrest-pgb-main", "shop-1"}, nil)
	if !before(calls, "start ingrest-pg-", "start ingrest-pgb-") {
		t.Fatalf("pooler started before the servers: %v", calls)
	}

	if err := BootStart(ctx, d, state, io.Discard); err != nil {
		t.Fatal(err)
	}
	check("boot without a shutdown record", []string{"ingrest-pg-main", "ingrest-pg-two", "ingrest-pgb-main", "shop-1"}, nil)

	if err := ShutdownStop(ctx, d, state, io.Discard); err != nil {
		t.Fatal(err)
	}
	d.boxes = slices.DeleteFunc(d.boxes, func(b *shutBox) bool { return b.name == "ingrest-pg-two" })
	if err := BootStart(ctx, d, state, io.Discard); err != nil {
		t.Fatalf("a removed instance fails the boot: %v", err)
	}
	check("boot after an instance was removed", []string{"ingrest-pg-main", "ingrest-pgb-main", "shop-1"}, nil)

	for _, b := range d.boxes {
		if b.comp != "" {
			b.running = false
		}
	}
	if err := ShutdownStop(ctx, d, state, io.Discard); err != nil {
		t.Fatal(err)
	}
	check("shutdown with nothing to stop", []string{"shop-1"}, nil)
	if _, err := os.Stat(state); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a state file was written with nothing stopped")
	}

	if err := os.MkdirAll(filepath.Dir(state), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(state, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := BootStart(ctx, d, state, io.Discard); err == nil {
		t.Fatal("a broken state file is not reported")
	}
	if _, err := os.Stat(state); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a broken state file is kept and would fail every boot")
	}
}

func TestShutdownUnitText(t *testing.T) {
	text := ShutdownUnitText("/opt/ingrest/bin/ingrest", "/run/docker.sock", "/opt/ingrest/data/postgres/shutdown.json")
	for _, want := range []string{
		"After=docker.service containerd.service ingrest.service\n",
		"ExecStart=-/opt/ingrest/bin/ingrest postgres boot-start --socket /run/docker.sock --state /opt/ingrest/data/postgres/shutdown.json\n",
		"ExecStop=/opt/ingrest/bin/ingrest postgres shutdown-stop --socket /run/docker.sock --state /opt/ingrest/data/postgres/shutdown.json\n",
		"RemainAfterExit=yes\n",
		"WantedBy=multi-user.target\n",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("unit lacks %q:\n%s", want, text)
		}
	}
	for _, bad := range []string{"Requires=docker", "BindsTo=", "PartOf=", "Restart="} {
		if strings.Contains(text, bad) {
			t.Fatalf("unit has %q: a Docker restart would stop PostgreSQL:\n%s", bad, text)
		}
	}
}
