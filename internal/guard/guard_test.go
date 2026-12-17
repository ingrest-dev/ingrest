package guard

import (
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cilium/tetragon/api/v1/tetragon"
	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/jsonstream"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/components"
	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

type fakeHost struct {
	inContainer bool
	missing     []string
}

func (fakeHost) ReadFile(string) ([]byte, error) { return []byte("6.12.0\n"), nil }

func (h fakeHost) Exists(path string) bool { return !slices.Contains(h.missing, path) }

func (h fakeHost) Run(context.Context, string, ...string) error {
	if h.inContainer {
		return nil
	}
	return errors.New("exit status 1")
}

type fakeDocker struct {
	mu        sync.Mutex
	image     bool
	pulls     int
	creates   int
	unhealthy bool
	c         *container.InspectResponse
	pullErr   error
	hang      bool
}

func (f *fakeDocker) ContainerInspect(ctx context.Context, id string, _ client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
	f.mu.Lock()
	if f.hang {
		f.mu.Unlock()
		<-ctx.Done()
		return client.ContainerInspectResult{}, ctx.Err()
	}
	defer f.mu.Unlock()
	if f.c == nil {
		return client.ContainerInspectResult{}, cerrdefs.ErrNotFound
	}
	return client.ContainerInspectResult{Container: *f.c}, nil
}

func (f *fakeDocker) ContainerCreate(_ context.Context, o client.ContainerCreateOptions) (client.ContainerCreateResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.c != nil {
		return client.ContainerCreateResult{}, errors.New("name taken")
	}
	f.creates++
	f.c = &container.InspectResponse{ID: "c1", Name: "/" + o.Name, Config: o.Config, HostConfig: o.HostConfig, State: &container.State{Status: "created"}}
	return client.ContainerCreateResult{ID: "c1"}, nil
}

func (f *fakeDocker) ContainerStart(context.Context, string, client.ContainerStartOptions) (client.ContainerStartResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.c == nil {
		return client.ContainerStartResult{}, cerrdefs.ErrNotFound
	}
	health := container.Healthy
	if f.unhealthy {
		health = container.Unhealthy
	}
	f.c.State = &container.State{Running: true, StartedAt: time.Now().UTC().Format(time.RFC3339Nano), Health: &container.Health{Status: health}}
	return client.ContainerStartResult{}, nil
}

func (f *fakeDocker) ContainerRemove(context.Context, string, client.ContainerRemoveOptions) (client.ContainerRemoveResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.c == nil {
		return client.ContainerRemoveResult{}, cerrdefs.ErrNotFound
	}
	f.c = nil
	return client.ContainerRemoveResult{}, nil
}

func (f *fakeDocker) ContainerStats(context.Context, string, client.ContainerStatsOptions) (client.ContainerStatsResult, error) {
	return client.ContainerStatsResult{Body: io.NopCloser(strings.NewReader(`{"memory_stats":{"usage":104857600,"stats":{"inactive_file":4194304}}}`))}, nil
}

func (f *fakeDocker) ImageInspect(context.Context, string, ...client.ImageInspectOption) (client.ImageInspectResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.image {
		return client.ImageInspectResult{}, cerrdefs.ErrNotFound
	}
	return client.ImageInspectResult{}, nil
}

func (f *fakeDocker) ImagePull(context.Context, string, client.ImagePullOptions) (client.ImagePullResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pulls++
	if f.pullErr != nil {
		return nil, f.pullErr
	}
	f.image = true
	return fakePull{io.NopCloser(strings.NewReader(""))}, nil
}

func (f *fakeDocker) probe(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.c == nil || f.c.State == nil || f.c.State.Health == nil {
		return errors.New("agent health: no socket")
	}
	switch f.c.State.Health.Status {
	case container.Healthy:
		return nil
	case container.Starting:
		return errInitializing
	}
	return errors.New("agent health: ERROR sensors failed")
}

func (f *fakeDocker) stop() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.c.State = &container.State{Running: false, ExitCode: 1}
}

type fakePull struct{ io.ReadCloser }

func (fakePull) JSONMessages(context.Context) iter.Seq2[jsonstream.Message, error] {
	return func(func(jsonstream.Message, error) bool) {}
}

func (fakePull) Wait(context.Context) error { return nil }

type fixture struct {
	s      *Service
	docker *fakeDocker
	runner *jobs.Runner
	board  *drift.Board
	data   string
}

func newFixture(t *testing.T, host fakeHost) *fixture {
	t.Helper()
	st := storetest.Open(t)
	runner := jobs.NewRunner(st, events.NewBroker(), 1)
	f := &fixture{docker: &fakeDocker{}, runner: runner, board: drift.New(), data: t.TempDir()}
	f.s = NewService(Deps{
		Store: st, Runner: runner, Drift: f.board, Data: f.data, Host: host,
		Docker: func(context.Context) (Docker, error) { return f.docker, nil },
	})
	f.s.probe = f.docker.probe
	old := waitPoll
	waitPoll = 10 * time.Millisecond
	t.Cleanup(func() { waitPoll = old })
	ctx, cancel := context.WithCancel(t.Context())
	if err := runner.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		runner.Wait()
	})
	return f
}

func (f *fixture) apply(t *testing.T, enable bool) *jobs.Job {
	t.Helper()
	id, err := f.s.Submit(t.Context(), RuntimeAgentApply{Enable: enable}, "test")
	if err != nil {
		t.Fatalf("submit %v: %v", enable, err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		j, err := f.runner.Get(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if j.Done() {
			return j
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %s still %s", id, j.Status)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (f *fixture) invariants(t *testing.T, step string) {
	t.Helper()
	ctx := t.Context()
	on := f.s.Enabled(ctx)
	f.docker.mu.Lock()
	c := f.docker.c
	f.docker.mu.Unlock()
	if on != (c != nil) {
		t.Fatalf("%s: enabled=%v but container present=%v", step, on, c != nil)
	}
	_, statErr := os.Stat(filepath.Join(f.data, "guard"))
	if on == errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("%s: enabled=%v but guard dir err=%v", step, on, statErr)
	}
	if !on && len(f.board.List()) > 0 {
		t.Fatalf("%s: drift left while off: %+v", step, f.board.List())
	}
	if c != nil {
		hc := c.HostConfig
		if !hc.Privileged || hc.PidMode != "host" || hc.NetworkMode != "host" || hc.RestartPolicy.Name != container.RestartPolicyUnlessStopped {
			t.Fatalf("%s: host config %+v", step, hc)
		}
		if c.Config.Labels[labelSystem] != "true" || c.Config.Labels[labelComponent] != Component || c.Config.Image != Image {
			t.Fatalf("%s: config %+v", step, c.Config)
		}
		if slices.Contains(c.Config.Cmd, "--health-server-address") || !slices.Contains(c.Config.Cmd, "--health-server-address=") {
			t.Fatalf("%s: health server must be off: %v", step, c.Config.Cmd)
		}
		if !slices.Contains(c.Config.Cmd, "unix://"+socketInside) {
			t.Fatalf("%s: gRPC must stay on the unix socket: %v", step, c.Config.Cmd)
		}
		if _, ok := hc.Tmpfs[runInside]; !ok {
			t.Fatalf("%s: %s must be a fresh tmpfs on every start: %v", step, runInside, hc.Tmpfs)
		}
		for _, b := range hc.Binds {
			if inside := strings.Split(b, ":")[1]; inside == runInside || strings.HasPrefix(socketInside, runInside+"/") {
				t.Fatalf("%s: a host dir on %s keeps a stale %s across restarts: %v", step, runInside, pidFile, hc.Binds)
			}
		}
		if _, err := os.Stat(filepath.Join(f.data, "guard", "run", pidFile)); err == nil {
			t.Fatalf("%s: stale %s left in the socket dir", step, pidFile)
		}
	}
}

func TestAgentLifecycle(t *testing.T) {
	f := newFixture(t, fakeHost{})
	ctx := t.Context()
	f.invariants(t, "fresh")
	if st, _ := f.s.Status(ctx); st.Enabled || st.Agent.State != "absent" || st.Prereq != "" {
		t.Fatalf("fresh status %+v", st)
	}
	if p, _ := f.s.Plan(ctx, RuntimeAgentApply{Enable: false}); len(p.Blockers) != 1 || p.Blockers[0].Code != "already_off" {
		t.Fatalf("plan off while off %+v", p)
	}

	if j := f.apply(t, true); j.Status != jobs.StatusSucceeded {
		t.Fatalf("enable: %s %s", j.Status, j.Error)
	}
	f.invariants(t, "enabled")
	if f.docker.pulls != 1 || f.docker.creates != 1 {
		t.Fatalf("pulls %d creates %d", f.docker.pulls, f.docker.creates)
	}
	st, _ := f.s.Status(ctx)
	if st.Agent.State != "running" || st.Agent.MemoryBytes != 96<<20 || st.Agent.StartedAt == nil || st.Agent.Kernel != "6.12.0" {
		t.Fatalf("status after enable %+v", st.Agent)
	}
	if p, _ := f.s.Plan(ctx, RuntimeAgentApply{Enable: true}); len(p.Blockers) != 1 || p.Blockers[0].Code != "already_on" {
		t.Fatalf("plan on while on %+v", p)
	}

	f.docker.stop()
	if err := os.WriteFile(filepath.Join(f.data, "guard", "run", pidFile), []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.s.check(ctx)
	f.invariants(t, "restarted by watch")
	if items := f.board.List(); len(items) != 1 || items[0].Code != "guard_agent_down" || items[0].Args[0] != "stopped" {
		t.Fatalf("drift after a stop %+v", items)
	}
	f.s.check(ctx)
	if items := f.board.List(); len(items) != 0 {
		t.Fatalf("drift after recovery %+v", items)
	}
	if f.docker.creates != 1 {
		t.Fatalf("a restart must not recreate: %d", f.docker.creates)
	}

	setHealth := func(status container.HealthStatus) {
		f.docker.mu.Lock()
		f.docker.c.State.Health = &container.Health{Status: status}
		if status == container.Unhealthy {
			f.docker.c.State.StartedAt = time.Now().Add(-readyTimeout - time.Minute).UTC().Format(time.RFC3339Nano)
		}
		f.docker.mu.Unlock()
	}
	hang := func(checks, creates int) {
		t.Helper()
		open := len(f.board.List())
		setHealth(container.Unhealthy)
		for i := range checks - 1 {
			f.s.check(ctx)
			want := 1
			if open == 0 && i+1 < sickAlert {
				want = 0
			}
			if f.docker.creates != creates || len(f.board.List()) != want {
				t.Fatalf("check %d of a hung agent: creates %d drift %+v", i, f.docker.creates, f.board.List())
			}
		}
		f.s.check(ctx)
		if f.docker.creates != creates+1 {
			t.Fatalf("a hung agent is recreated after %d checks: %d", checks, f.docker.creates)
		}
		setHealth(container.Starting)
		f.s.check(ctx)
		if len(f.board.List()) != 1 {
			t.Fatal("a recreated agent that is still starting keeps the incident open")
		}
	}
	hang(sickChecks, 1)
	hang(sickChecks*2, 2)
	setHealth(container.Healthy)
	f.s.check(ctx)
	f.invariants(t, "recovered after hanging")
	if items := f.board.List(); len(items) != 0 {
		t.Fatalf("drift after recovery %+v", items)
	}
	hang(sickChecks*4, 3)
	setHealth(container.Healthy)
	f.s.check(ctx)
	f.s.healthy = time.Now().Add(-stableFor)
	f.s.check(ctx)
	hang(sickChecks, 4)
	setHealth(container.Healthy)
	f.s.check(ctx)
	f.docker.stop()
	f.s.check(ctx)
	if !f.s.healthy.IsZero() {
		t.Fatal("a stopped agent is not stable: the backoff must not reset on time spent down")
	}
	setHealth(container.Starting)
	f.s.check(ctx)
	if len(f.board.List()) != 1 {
		t.Fatal("a restarted agent that is still starting keeps the incident open")
	}
	setHealth(container.Healthy)
	f.s.check(ctx)
	if items := f.board.List(); len(items) != 0 {
		t.Fatalf("drift after a restart turned healthy %+v", items)
	}
	setHealth(container.Unhealthy)
	for range sickChecks<<f.s.recreates - 1 {
		f.s.check(ctx)
	}
	setHealth(container.Starting)
	f.s.check(ctx)
	setHealth(container.Unhealthy)
	f.s.check(ctx)
	if f.docker.creates != 5 {
		t.Fatalf("checks before a Docker restart do not count towards a recreate: %d", f.docker.creates)
	}
	setHealth(container.Healthy)
	f.s.check(ctx)

	f.s.Init(ctx)
	if f.docker.creates != 5 {
		t.Fatalf("init on a current agent must keep it: %d", f.docker.creates)
	}
	f.s.policies["connect.yaml"] = []byte("kind: TracingPolicy\n")
	f.s.Init(ctx)
	f.invariants(t, "policies changed")
	if f.docker.creates != 6 || f.docker.pulls != 1 {
		t.Fatalf("a policy change recreates without a pull: creates %d pulls %d", f.docker.creates, f.docker.pulls)
	}
	if _, err := os.Stat(filepath.Join(f.data, "guard", "policies", "connect.yaml")); err != nil {
		t.Fatal(err)
	}
	delete(f.s.policies, "connect.yaml")
	f.s.Init(ctx)
	if _, err := os.Stat(filepath.Join(f.data, "guard", "policies", "connect.yaml")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a dropped policy must leave the dir: %v", err)
	}

	f.docker.mu.Lock()
	f.docker.c = nil
	f.docker.mu.Unlock()
	f.s.check(ctx)
	f.invariants(t, "recreated after removal outside the panel")

	if j := f.apply(t, false); j.Status != jobs.StatusSucceeded {
		t.Fatalf("disable: %s %s", j.Status, j.Error)
	}
	f.invariants(t, "disabled")
	f.s.check(ctx)
	f.invariants(t, "watch while off")

	if j := f.apply(t, true); j.Status != jobs.StatusSucceeded {
		t.Fatalf("enable again: %s %s", j.Status, j.Error)
	}
	f.invariants(t, "enabled again")
	if f.docker.pulls != 1 {
		t.Fatalf("a present image is not pulled again: %d", f.docker.pulls)
	}
}

func TestFailedStartLeavesNothing(t *testing.T) {
	f := newFixture(t, fakeHost{})
	f.docker.unhealthy = true
	f.s.d.Docker = func(context.Context) (Docker, error) { return f.docker, nil }
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := f.s.ensureAgent(ctx, func(string, ...any) {}); err != nil {
		t.Fatal(err)
	}
	f.docker.mu.Lock()
	f.docker.c.State = &container.State{Running: false, ExitCode: 1, Error: "failed to load BPF"}
	f.docker.mu.Unlock()
	if err := f.s.waitHealthy(ctx, time.Second); err == nil || !strings.Contains(err.Error(), "failed to load BPF") {
		t.Fatalf("wait %v", err)
	}
	_ = f.s.removeAgent(ctx)
	f.invariants(t, "failed start cleaned")
}

func TestPrereqBlocksEnable(t *testing.T) {
	for _, tc := range []struct {
		name string
		host fakeHost
		arch string
		want string
	}{
		{"container", fakeHost{inContainer: true}, "amd64", "prereq_container"},
		{"btf", fakeHost{missing: []string{"/sys/kernel/btf/vmlinux"}}, "amd64", "prereq_btf"},
		{"cgroup v1", fakeHost{missing: []string{"/sys/fs/cgroup/cgroup.controllers"}}, "arm64", "prereq_cgroup"},
		{"arch", fakeHost{}, "riscv64", "prereq_arch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, tc.host)
			f.s.arch = tc.arch
			p, err := f.s.Plan(t.Context(), RuntimeAgentApply{Enable: true})
			if err != nil || len(p.Blockers) != 1 || p.Blockers[0].Code != tc.want || len(p.Changes) != 0 {
				t.Fatalf("plan %+v %v", p, err)
			}
			var be *BlockedError
			if _, err := f.s.Submit(t.Context(), RuntimeAgentApply{Enable: true}, "test"); !errors.As(err, &be) || be.Code != tc.want {
				t.Fatalf("submit %v", err)
			}
			f.invariants(t, tc.name)
		})
	}
	f := newFixture(t, fakeHost{})
	f.s.d.Docker = func(context.Context) (Docker, error) { return nil, errors.New("no docker") }
	if p, _ := f.s.Plan(t.Context(), RuntimeAgentApply{Enable: true}); len(p.Blockers) != 1 || p.Blockers[0].Code != "prereq_docker" {
		t.Fatalf("plan without docker %+v", p)
	}
}

func TestAgentFlags(t *testing.T) {
	var ancestors []string
	for _, a := range agentConfig("x").Cmd {
		if v, ok := strings.CutPrefix(a, "--enable-ancestors="); ok {
			if strings.Contains(v, ",") {
				t.Fatalf("tetragon rejects a list in one flag: %s", a)
			}
			ancestors = append(ancestors, v)
		}
	}
	if !slices.Equal(ancestors, []string{"base", "kprobe"}) {
		t.Fatalf("ancestors %v", ancestors)
	}
}

func TestTurningOffWarnsAboutOutbound(t *testing.T) {
	f := newFixture(t, fakeHost{})
	ctx := t.Context()
	if err := f.s.save(ctx, stored{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	conn := false
	f.s.d.ConnOn = func(context.Context) bool { return conn }
	notes := func() []string {
		t.Helper()
		p, err := f.s.Plan(ctx, RuntimeAgentApply{Enable: false})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, n := range p.Notes {
			out = append(out, n.Code)
		}
		return out
	}
	if slices.Contains(notes(), "conn_stops") {
		t.Fatal("no note while connection tracking is off")
	}
	conn = true
	if !slices.Contains(notes(), "conn_stops") {
		t.Fatal("turning the agent off must say that outbound connections stop")
	}
	if got := f.s.AgentState(ctx); got != "down" {
		t.Fatalf("enabled without a stream: %s", got)
	}
	if err := f.s.save(ctx, stored{}); err != nil {
		t.Fatal(err)
	}
	if got := f.s.AgentState(ctx); got != "off" {
		t.Fatalf("disabled: %s", got)
	}
}

type virtHost struct {
	fakeHost
	runs *int
	err  error
}

func (h virtHost) Run(ctx context.Context, _ string, _ ...string) error {
	*h.runs++
	if ctx.Err() != nil {
		return exec.CommandContext(context.Background(), "false").Run()
	}
	return h.err
}

func TestContainerCheckCachesOnlyAnswers(t *testing.T) {
	f := newFixture(t, fakeHost{})
	ctx := t.Context()
	runs := 0
	f.s.d.Host = virtHost{runs: &runs, err: context.DeadlineExceeded}
	f.s.inContainer(ctx)
	f.s.inContainer(ctx)
	if runs != 2 {
		t.Fatalf("a timeout is not an answer: %d runs", runs)
	}
	gone, cancel := context.WithCancel(ctx)
	cancel()
	f.s.d.Host = virtHost{runs: &runs}
	f.s.inContainer(gone)
	if runs != 3 || f.s.virtKnown {
		t.Fatalf("a run killed by its context is not an answer: %d runs", runs)
	}
	f.s.d.Host = virtHost{runs: &runs, err: exec.CommandContext(ctx, "false").Run()}
	f.s.inContainer(ctx)
	f.s.inContainer(ctx)
	if runs != 4 || f.s.inContainer(ctx) {
		t.Fatalf("exit 1 means not a container and is kept: %d runs", runs)
	}
}

func TestVerifyImageHoldsOnlyMissingImages(t *testing.T) {
	f := newFixture(t, fakeHost{})
	ctx := t.Context()
	logf := func(string, ...any) {}
	for _, step := range []struct {
		name     string
		err      error
		failed   bool
		rejected bool
	}{
		{"registry busy", errors.New("toomanyrequests"), true, false},
		{"manifest unknown", fmt.Errorf("manifest unknown: %w", cerrdefs.ErrNotFound), true, true},
		{"pulled", nil, false, false},
	} {
		f.docker.mu.Lock()
		f.docker.pullErr, f.docker.image = step.err, false
		f.docker.mu.Unlock()
		err := f.s.VerifyImage(ctx, "quay.io/cilium/tetragon:v1.9.0", logf)
		if (err != nil) != step.failed || components.IsRejected(err) != step.rejected {
			t.Fatalf("%s: %v rejected %v", step.name, err, components.IsRejected(err))
		}
	}
}

func TestHungDockerKeepsAgentPage(t *testing.T) {
	old := inspectWait
	inspectWait = 50 * time.Millisecond
	t.Cleanup(func() { inspectWait = old })
	f := newFixture(t, fakeHost{})
	ctx := t.Context()
	if j := f.apply(t, true); j.Status != jobs.StatusSucceeded {
		t.Fatalf("enable: %s %s", j.Status, j.Error)
	}
	setHang := func(on bool) {
		f.docker.mu.Lock()
		f.docker.hang = on
		f.docker.mu.Unlock()
	}
	status := func(step string) *RuntimeStatus {
		t.Helper()
		started := time.Now()
		st, err := f.s.Status(ctx)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if took := time.Since(started); took > 2*time.Second {
			t.Fatalf("%s: status took %s", step, took)
		}
		return st
	}
	for round := range 3 {
		setHang(true)
		st := status("hung")
		if !st.Enabled || st.Agent.State != "absent" || st.Agent.Error == "" {
			t.Fatalf("round %d hung status %+v", round, st.Agent)
		}
		for i := range sickChecks + 1 {
			f.s.check(ctx)
			if f.docker.creates != 1 || f.docker.pulls != 1 {
				t.Fatalf("round %d: a hung Docker must not recreate: creates %d pulls %d", round, f.docker.creates, f.docker.pulls)
			}
			want := min(1, max(0, i+2-lostChecks))
			if items := f.board.List(); len(items) != want || want == 1 && items[0].Code != "guard_agent_down" {
				t.Fatalf("round %d check %d: drift while hung %+v, want %d", round, i+1, items, want)
			}
		}
		setHang(false)
		if st := status("back"); st.Agent.State != "running" || st.Agent.Error != "" {
			t.Fatalf("round %d status after Docker came back %+v", round, st.Agent)
		}
		f.s.check(ctx)
		f.invariants(t, "docker back")
		if items := f.board.List(); len(items) != 0 {
			t.Fatalf("round %d drift after Docker came back %+v", round, items)
		}
	}
}

func TestSlowDockerBlipsRaiseNothing(t *testing.T) {
	old := inspectWait
	inspectWait = 50 * time.Millisecond
	t.Cleanup(func() { inspectWait = old })
	f := newFixture(t, fakeHost{})
	ctx := t.Context()
	if j := f.apply(t, true); j.Status != jobs.StatusSucceeded {
		t.Fatalf("enable: %s %s", j.Status, j.Error)
	}
	steps := []struct {
		hang  bool
		drift bool
	}{
		{false, false},
		{true, false},
		{true, false},
		{false, false},
		{true, false},
		{false, false},
		{true, false},
		{true, false},
		{true, true},
		{true, true},
		{false, false},
		{true, false},
		{true, false},
		{false, false},
	}
	for i, step := range steps {
		f.docker.mu.Lock()
		f.docker.hang = step.hang
		f.docker.mu.Unlock()
		f.s.check(ctx)
		items := f.board.List()
		if got := len(items) == 1 && items[0].Code == "guard_agent_down"; got != step.drift || len(items) > 1 {
			t.Fatalf("step %d hang=%v: drift %+v, want %v", i, step.hang, items, step.drift)
		}
		if f.docker.creates != 1 || f.docker.pulls != 1 {
			t.Fatalf("step %d: a slow Docker must not recreate: creates %d pulls %d", i, f.docker.creates, f.docker.pulls)
		}
		f.invariants(t, fmt.Sprintf("step %d", i))
	}
}

func TestHealthOfReadsEveryStatus(t *testing.T) {
	st := func(r tetragon.HealthStatusResult, d string) *tetragon.HealthStatus {
		return &tetragon.HealthStatus{Event: tetragon.HealthStatusType_HEALTH_STATUS_TYPE_STATUS, Status: r, Details: d}
	}
	if err := healthOf([]*tetragon.HealthStatus{st(tetragon.HealthStatusResult_HEALTH_STATUS_RUNNING, "running")}); err != nil {
		t.Fatal(err)
	}
	if err := healthOf([]*tetragon.HealthStatus{st(tetragon.HealthStatusResult_HEALTH_STATUS_INITIALIZING, "")}); !errors.Is(err, errInitializing) {
		t.Fatalf("initializing %v", err)
	}
	if err := healthOf([]*tetragon.HealthStatus{st(tetragon.HealthStatusResult_HEALTH_STATUS_RUNNING, ""), st(tetragon.HealthStatusResult_HEALTH_STATUS_ERROR, "sensor x")}); err == nil || !strings.Contains(err.Error(), "ERROR sensor x") {
		t.Fatalf("error %v", err)
	}
	if err := healthOf(nil); err == nil {
		t.Fatal("an empty reply is not healthy")
	}
}

func TestAgentStateFollowsProbeAndAge(t *testing.T) {
	f := newFixture(t, fakeHost{})
	ctx := t.Context()
	if err := f.s.ensureAgent(ctx, func(string, ...any) {}); err != nil {
		t.Fatal(err)
	}
	if cfg := f.docker.c.Config; cfg.Healthcheck != nil {
		t.Fatalf("the agent must not carry a Docker healthcheck: %+v", cfg.Healthcheck)
	}
	var probe error
	f.s.probe = func(context.Context) error { return probe }
	age := func(d time.Duration) {
		f.docker.mu.Lock()
		f.docker.c.State.StartedAt = time.Now().Add(-d).UTC().Format(time.RFC3339Nano)
		f.docker.mu.Unlock()
	}
	for _, step := range []struct {
		age   time.Duration
		probe error
		want  string
	}{
		{time.Second, errors.New("dial: no socket"), "starting"},
		{time.Second, nil, "running"},
		{readyTimeout + time.Minute, errInitializing, "starting"},
		{2*readyTimeout + time.Minute, errInitializing, "unhealthy"},
		{readyTimeout + time.Minute, errors.New("agent health: deadline exceeded"), "unhealthy"},
		{readyTimeout + time.Minute, nil, "running"},
	} {
		age(step.age)
		probe = step.probe
		a := f.s.agentState(ctx, false)
		if a.State != step.want {
			t.Fatalf("age %s probe %v: state %s, want %s", step.age, step.probe, a.State, step.want)
		}
		if step.want == "unhealthy" && a.Error != step.probe.Error() {
			t.Fatalf("unhealthy error %q", a.Error)
		}
	}
	probe = errors.New("dial: no socket")
	if err := f.s.waitHealthy(ctx, 10*time.Millisecond); err == nil || !strings.Contains(err.Error(), "no socket") {
		t.Fatalf("wait %v", err)
	}
	probe = nil
	if err := f.s.waitHealthy(ctx, time.Second); err != nil {
		t.Fatal(err)
	}
}

func TestProbeBlipRaisesNothing(t *testing.T) {
	f := newFixture(t, fakeHost{})
	ctx := t.Context()
	if j := f.apply(t, true); j.Status != jobs.StatusSucceeded {
		t.Fatalf("enable: %s %s", j.Status, j.Error)
	}
	f.docker.mu.Lock()
	f.docker.c.State.StartedAt = time.Now().Add(-readyTimeout - time.Minute).UTC().Format(time.RFC3339Nano)
	f.docker.mu.Unlock()
	var probe error
	f.s.probe = func(context.Context) error { return probe }
	blip := errors.New("agent health: deadline exceeded")
	for i, step := range []struct {
		probe error
		drift bool
	}{
		{nil, false}, {blip, false}, {nil, false}, {blip, false}, {blip, true}, {blip, true}, {nil, false}, {blip, false},
	} {
		probe = step.probe
		f.s.check(ctx)
		if got := len(f.board.List()) == 1; got != step.drift {
			t.Fatalf("step %d probe %v: drift %+v, want %v", i, step.probe, f.board.List(), step.drift)
		}
		if f.docker.creates != 1 {
			t.Fatalf("step %d: blips must not recreate: %d", i, f.docker.creates)
		}
	}
}

func TestRestartingAgentIsNotStarting(t *testing.T) {
	f := newFixture(t, fakeHost{})
	ctx := t.Context()
	if err := f.s.ensureAgent(ctx, func(string, ...any) {}); err != nil {
		t.Fatal(err)
	}
	probes := 0
	f.s.probe = func(context.Context) error { probes++; return errors.New("dial: no socket") }
	for i, restarting := range []bool{true, false, true} {
		f.docker.mu.Lock()
		f.docker.c.State.Restarting = restarting
		f.docker.c.State.StartedAt = time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano)
		f.docker.mu.Unlock()
		want := "starting"
		if restarting {
			want = "unhealthy"
		}
		probes = 0
		a := f.s.agentState(ctx, false)
		if a.State != want {
			t.Fatalf("step %d restarting %v: state %s, want %s", i, restarting, a.State, want)
		}
		if restarting && (probes != 0 || !strings.Contains(a.Error, "restarting: exit code")) {
			t.Fatalf("step %d: a restarting agent is not probed and names its exit: probes %d error %q", i, probes, a.Error)
		}
	}
	probes = 0
	f.docker.mu.Lock()
	f.docker.c.State.Restarting = true
	f.docker.mu.Unlock()
	if err := f.s.waitHealthy(ctx, 10*time.Millisecond); err == nil || !strings.Contains(err.Error(), "restarting") || probes != 0 {
		t.Fatalf("wait on a restarting agent: %v, probes %d", err, probes)
	}
}

func TestWaitHealthyGivesInitializingMoreTime(t *testing.T) {
	f := newFixture(t, fakeHost{})
	ctx := t.Context()
	if err := f.s.ensureAgent(ctx, func(string, ...any) {}); err != nil {
		t.Fatal(err)
	}
	ready := time.Now().Add(300 * time.Millisecond)
	f.s.probe = func(context.Context) error {
		if time.Now().Before(ready) {
			return errInitializing
		}
		return nil
	}
	if err := f.s.waitHealthy(ctx, 200*time.Millisecond); err != nil {
		t.Fatalf("initializing past the timeout but within its window: %v", err)
	}
	if time.Now().Before(ready) {
		t.Fatal("the wait returned before the agent was ready")
	}
	f.s.probe = func(context.Context) error { return errInitializing }
	if err := f.s.waitHealthy(ctx, 10*time.Millisecond); err == nil || !errors.Is(err, errInitializing) {
		t.Fatalf("initializing past its window: %v", err)
	}
}
