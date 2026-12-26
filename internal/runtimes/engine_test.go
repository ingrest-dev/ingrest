package runtimes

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
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func TestSaveDockerMerge(t *testing.T) {
	host := &fakeHost{path: map[string]bool{"dockerd": true}, out: map[string]string{"dockerd --validate": "configuration OK", "systemctl is-active docker": "active\n"}}
	s := newTestService(t, "ID=debian\n", host, nil)
	file := filepath.Join(s.d.Root, dockerDaemonFile)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(`{"data-root":"/srv/docker","log-opts":{"tag":"{{.Name}}","max-size":"5m"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	c, err := s.EngineConfigs(ctx)
	if err != nil || c[0].Settings.LogMaxSize != "5m" || !slices.Equal(c[0].Extra, []string{"data-root"}) {
		t.Fatalf("config %+v %v", c, err)
	}
	in := EngineUpdate{Settings: EngineSettings{DNS: []string{" 1.1.1.1 "}, RegistryMirrors: []string{"https://mirror.gcr.io/"}, LiveRestore: true, LogMaxSize: "10m", LogMaxFile: 3}}
	res, err := s.SaveDocker(ctx, in, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Reloaded || res.Restarted || !slices.Contains(res.Changed, "dns") || !res.Config.RestartRequired {
		t.Errorf("result %+v", res)
	}
	var doc map[string]any
	raw, _ := os.ReadFile(file)
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	opts := doc["log-opts"].(map[string]any)
	if doc["data-root"] != "/srv/docker" || opts["tag"] != "{{.Name}}" || opts["max-size"] != "10m" || opts["max-file"] != "3" || doc["live-restore"] != true {
		t.Errorf("daemon.json %s", raw)
	}
	if mirrors := doc["registry-mirrors"].([]any); mirrors[0] != "https://mirror.gcr.io" {
		t.Errorf("mirrors %v", mirrors)
	}
	if bak, _ := os.ReadFile(filepath.Join(s.d.Root, dockerDaemonFile+backupSuffix)); !strings.Contains(string(bak), "5m") {
		t.Errorf("backup %s", bak)
	}
	host.runs = nil
	in.Restart = true
	s.mark(1)
	in.Settings.LogMaxFile = 4
	if _, err := s.SaveDocker(ctx, in, io.Discard); !errors.Is(err, ErrBusy) || len(host.runs) != 0 {
		t.Fatalf("a restart beside a Docker job: %v %v", err, host.runs)
	}
	if raw2, _ := os.ReadFile(file); string(raw2) != string(raw) {
		t.Fatal("a refused restart wrote daemon.json")
	}
	s.mark(-1)
	in.Settings.LogMaxFile = 3
	if _, err := s.SaveDocker(ctx, in, io.Discard); err != nil || !slices.Contains(host.runs, "systemctl restart docker") {
		t.Fatalf("restart %v %v", host.runs, err)
	}
	if c, _ := s.EngineConfigs(ctx); c[0].RestartRequired {
		t.Error("restart still pending")
	}
	in = EngineUpdate{Settings: EngineSettings{AddressPools: []AddressPool{{Base: "10.200.0.0/16", Size: 24}, {Base: "10.200.5.0/24", Size: 24}}}}
	var fe *fielderr.Error
	if _, err := s.SaveDocker(ctx, in, io.Discard); !errors.As(err, &fe) || fe.Field != "settings.address_pools[1].base" {
		t.Errorf("overlap %v", err)
	}
	delete(host.out, "dockerd --validate")
	in = EngineUpdate{Settings: EngineSettings{DNS: []string{"9.9.9.9"}}}
	if _, err := s.SaveDocker(ctx, in, io.Discard); !errors.Is(err, ErrInvalid) {
		t.Errorf("validate %v", err)
	}
	if raw2, _ := os.ReadFile(file); string(raw2) != string(raw) {
		t.Error("rejected config was written")
	}
}

func TestSaveDockerFollowsConfigFile(t *testing.T) {
	root := t.TempDir()
	custom := "/opt/dk/daemon.json"
	if err := writeConfig(filepath.Join(root, custom), []byte(`{"dns":["9.9.9.9"],"data-root":"/srv/dk"}`), publicFile); err != nil {
		t.Fatal(err)
	}
	s := NewService(Deps{Store: storetest.Open(t), Host: &fakeHost{path: map[string]bool{"dockerd": true}, out: map[string]string{"dockerd --validate": "configuration OK"}}, Root: root, Layout: func(context.Context) engine.Layout {
		return engine.Layout{Source: engine.SourceDefault, Sockets: engine.DefaultSockets, ConfigFile: custom}
	}})
	c, err := s.EngineConfigs(t.Context())
	if err != nil || c[0].Settings.DNS[0] != "9.9.9.9" || c[0].Layout.ConfigFile != custom || c[0].Files[0] != custom {
		t.Fatalf("%+v %v", c, err)
	}
	set := c[0].Settings
	set.DNS = []string{"1.1.1.1"}
	if _, err := s.SaveDocker(t.Context(), EngineUpdate{Settings: set}, io.Discard); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(root, custom))
	if err != nil || !strings.Contains(string(raw), "1.1.1.1") || !strings.Contains(string(raw), "/srv/dk") {
		t.Fatalf("%s %v", raw, err)
	}
	if _, err := os.Stat(filepath.Join(root, dockerDaemonFile)); err == nil {
		t.Fatal("the default file must stay untouched")
	}
	if _, err := os.Stat(filepath.Join(root, custom+backupSuffix)); err != nil {
		t.Fatal(err)
	}
}

func TestSetSocketRejects(t *testing.T) {
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := NewService(Deps{Store: st, Host: &fakeHost{}, Root: t.TempDir()})
	file := filepath.Join(t.TempDir(), "plain")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"docker.sock", "/run/../x.sock", "/run/user/1000/docker.sock", "/nonexistent.sock", file} {
		var fe *fielderr.Error
		if err := s.SetSocket(t.Context(), p); !errors.As(err, &fe) || fe.Field != "socket" {
			t.Errorf("%s: %v", p, err)
		}
	}
	if ManualSocket(t.Context(), st) != "" {
		t.Fatal("nothing must be saved")
	}
}

func TestControlSequence(t *testing.T) {
	host := &fakeHost{out: map[string]string{"systemctl is-active": "active"}, path: map[string]bool{"dockerd": true}}
	s := newTestService(t, "", host, nil)
	var rootless []string
	s.d.RootlessUsers = func(context.Context) []string { return []string{"rl1"} }
	s.d.RootlessCtl = func(_ context.Context, user, action string) error {
		rootless = append(rootless, user+":"+action)
		return nil
	}
	refreshed := 0
	s.d.Refresh = func() { refreshed++ }
	s.d.Layout = func(context.Context) engine.Layout { return engine.Layout{Source: engine.SourceDefault} }
	ctx := t.Context()
	steps := []struct {
		in   ControlInput
		runs []string
		user []string
	}{
		{ControlInput{"docker", "stop"}, []string{"systemctl stop docker.socket docker.service"}, nil},
		{ControlInput{"docker", "start"}, []string{"systemctl start docker.socket docker.service"}, nil},
		{ControlInput{"docker", "restart"}, []string{"systemctl restart docker.service", "systemctl start docker.socket"}, nil},
		{ControlInput{"docker@rl1", "stop"}, nil, []string{"rl1:stop"}},
		{ControlInput{"all", "start"}, []string{"systemctl start docker.socket docker.service"}, []string{"rl1:start"}},
	}
	for i, st := range steps {
		host.runs, rootless = nil, nil
		if err := s.ValidateControl(ctx, st.in); err != nil {
			t.Fatal(err)
		}
		if err := s.Control(ctx, io.Discard, st.in); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(host.runs, st.runs) || !slices.Equal(rootless, st.user) {
			t.Fatalf("step %d: %v %v", i, host.runs, rootless)
		}
		if refreshed != i+1 {
			t.Fatalf("step %d: engines not refreshed", i)
		}
	}
	if err := s.ValidateControl(ctx, ControlInput{"docker@ghost", "stop"}); err == nil {
		t.Fatal("unknown runtime accepted")
	}
	s.d.Layout = func(context.Context) engine.Layout { return engine.Layout{Source: "custom"} }
	host.runs = nil
	if err := s.Control(ctx, io.Discard, ControlInput{"docker", "stop"}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(host.runs, []string{"systemctl stop docker.service"}) {
		t.Fatalf("custom socket: %v", host.runs)
	}
}

func TestDockerRestartBeforeTheGateCloses(t *testing.T) {
	host := &fakeHost{path: map[string]bool{"dockerd": true}, out: map[string]string{"dockerd --validate": "configuration OK", "systemctl is-active docker": "active\n"}}
	s := newTestService(t, "ID=debian\n", host, nil)
	old := dockerGate
	t.Cleanup(func() { dockerGate = old })
	dockerGate.Poll = 5 * time.Millisecond
	ctx := t.Context()
	runner := jobs.NewRunner(s.d.Store, events.NewBroker(), 3)
	in := EngineUpdate{Settings: EngineSettings{DNS: []string{"10.0.0.53"}, LogMaxSize: "10m", LogMaxFile: 3}, Restart: true}
	proceed := make(chan struct{})
	saved := make(chan error, 1)
	runner.Register(jobs.Kind{Name: "test.egress", Handler: func(ctx context.Context, _ *jobs.Run) (any, error) {
		<-proceed
		_, err := s.SaveDocker(ctx, in, io.Discard)
		saved <- err
		return nil, err
	}})
	inside := make(chan error, 1)
	runner.Register(jobs.Kind{Name: "test.docker", Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		release, err := s.exclusive(ctx, run)
		if err != nil {
			return nil, err
		}
		_, err = s.SaveDocker(ctx, in, io.Discard)
		release()
		inside <- err
		return nil, nil
	}})
	if err := runner.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Submit(ctx, jobs.Spec{Kind: "test.egress", LockKey: "egress"}); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Submit(ctx, jobs.Spec{Kind: "test.docker", LockKey: "runtimes"}); err != nil {
		t.Fatal(err)
	}
	for !runner.Held("runtimes") {
		time.Sleep(5 * time.Millisecond)
	}
	close(proceed)
	select {
	case err := <-saved:
		if err != nil {
			t.Fatalf("a job the Docker job waits for could not restart Docker: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the restart did not finish")
	}
	select {
	case err := <-inside:
		if !errors.Is(err, ErrBusy) {
			t.Fatalf("a restart while Docker changes: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the Docker job did not run")
	}
	s.mu.Lock()
	left := s.changing
	s.mu.Unlock()
	if left != 0 {
		t.Fatal("the change mark outlived the job")
	}
}

func TestDockerJobWaitsForASettingsRestart(t *testing.T) {
	host := &fakeHost{path: map[string]bool{"dockerd": true}, out: map[string]string{"dockerd --validate": "configuration OK", "systemctl is-active docker": "active\n"}}
	s := newTestService(t, "ID=debian\n", host, nil)
	ctx := t.Context()
	restarting, finish := make(chan struct{}), make(chan struct{})
	var restarted atomic.Bool
	host.onRun = func(cmd string) {
		if cmd == "systemctl restart docker" {
			close(restarting)
			<-finish
			restarted.Store(true)
		}
	}
	saved := make(chan error, 1)
	go func() {
		_, err := s.SaveDocker(ctx, EngineUpdate{Settings: EngineSettings{DNS: []string{"10.0.0.53"}, LogMaxSize: "10m", LogMaxFile: 3}, Restart: true}, io.Discard)
		saved <- err
	}()
	<-restarting
	runner := jobs.NewRunner(s.d.Store, events.NewBroker(), 2)
	changed := make(chan bool, 1)
	runner.Register(jobs.Kind{Name: "test.docker", Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		release, err := s.exclusive(ctx, run)
		if err != nil {
			return nil, err
		}
		defer release()
		changed <- restarted.Load()
		return nil, nil
	}})
	if err := runner.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Submit(ctx, jobs.Spec{Kind: "test.docker", LockKey: "runtimes"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	close(finish)
	select {
	case after := <-changed:
		if !after {
			t.Fatal("a Docker job changed Docker during a settings restart")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the Docker job did not run")
	}
	if err := <-saved; err != nil {
		t.Fatal(err)
	}
}

type settingsRig struct {
	*Service
	t      *testing.T
	host   *fakeHost
	runner *jobs.Runner
}

func newSettingsRig(t *testing.T, onRun func(cmd string)) *settingsRig {
	t.Helper()
	host := &fakeHost{path: map[string]bool{"dockerd": true}, out: map[string]string{"dockerd --validate": "configuration OK", "systemctl is-active docker": "active\n"}, honorCancel: true, onRun: onRun}
	s := newTestService(t, "ID=debian\n", host, nil)
	old := dockerGate
	t.Cleanup(func() { dockerGate = old })
	dockerGate.Poll = 5 * time.Millisecond
	s.runner = jobs.NewRunner(s.d.Store, events.NewBroker(), 3)
	registerSettings(s, s.runner)
	return &settingsRig{Service: s, t: t, host: host, runner: s.runner}
}

func (r *settingsRig) start() {
	r.t.Helper()
	if err := r.runner.Start(r.t.Context()); err != nil {
		r.t.Fatal(err)
	}
}

func (r *settingsRig) save(set EngineSettings, restart bool) (*EngineResult, error) {
	return r.UpdateDocker(r.t.Context(), EngineUpdate{Settings: set, Restart: restart}, "admin", io.Discard)
}

func (r *settingsRig) conf() EngineConfig {
	r.t.Helper()
	c, err := r.EngineConfigs(r.t.Context())
	if err != nil {
		r.t.Fatal(err)
	}
	return c[0]
}

func (r *settingsRig) done(id string) *jobs.Job {
	r.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		j, err := r.runner.Get(r.t.Context(), id)
		if err != nil {
			r.t.Fatal(err)
		}
		if j.Done() {
			return j
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("job %s is %s", id, j.Status)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestSettingsRestartIsOneJob(t *testing.T) {
	restarting, finish := make(chan struct{}, 2), make(chan struct{})
	r := newSettingsRig(t, func(cmd string) {
		if cmd == "systemctl restart docker" {
			restarting <- struct{}{}
			<-finish
		}
	})
	r.start()
	set := EngineSettings{LogMaxSize: "10m", LogMaxFile: 3}
	res, err := r.save(set, true)
	if err != nil || res.JobID == "" || res.Restarted || !res.Config.Restarting || res.Config.JobID != res.JobID {
		t.Fatalf("save with restart: %+v %v", res, err)
	}
	<-restarting
	if c := r.conf(); !c.Restarting || c.JobID != res.JobID {
		t.Fatalf("a running restart is not shown: %+v", c)
	}
	for _, restart := range []bool{true, false} {
		if _, err := r.save(set, restart); !errors.Is(err, ErrBusy) {
			t.Fatalf("restart=%v during a restart: %v", restart, err)
		}
	}
	if _, _, err := r.DockerDNS(t.Context()); err != nil {
		t.Fatal(err)
	}
	close(finish)
	if j := r.done(res.JobID); j.Status != jobs.StatusSucceeded {
		t.Fatalf("job %+v", j)
	}
	if !slices.Equal(r.host.runs, []string{"systemctl restart docker"}) {
		t.Fatalf("runs %v", r.host.runs)
	}
	if c := r.conf(); c.Restarting || c.JobID != "" || c.RestartRequired || c.RestartError != "" || c.Settings.LogMaxSize != "10m" {
		t.Fatalf("after the restart: %+v", c)
	}
	res, err = r.save(set, true)
	if err != nil || res.JobID == "" {
		t.Fatalf("a later restart: %+v %v", res, err)
	}
	if j := r.done(res.JobID); j.Status != jobs.StatusSucceeded || len(r.host.runs) != 2 {
		t.Fatalf("a later restart: %+v %v", j, r.host.runs)
	}
}

func TestSettingsWithoutARestartStayInTheRequest(t *testing.T) {
	r := newSettingsRig(t, nil)
	res, err := r.save(EngineSettings{RegistryMirrors: []string{"https://mirror.gcr.io"}}, true)
	if err != nil || res.JobID != "" || !res.Reloaded || res.Config.Restarting {
		t.Fatalf("a reloadable change: %+v %v", res, err)
	}
	if _, err := r.save(EngineSettings{DNS: []string{"nope"}}, true); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an invalid address: %v", err)
	}
	delete(r.host.out, "dockerd --validate")
	if _, err := r.save(EngineSettings{DNS: []string{"9.9.9.9"}}, true); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a configuration dockerd rejects: %v", err)
	}
	if c := r.conf(); c.Restarting || len(c.Settings.DNS) != 0 {
		t.Fatalf("a rejected change left traces: %+v", c)
	}
}

func TestFailedSettingsRestartIsReported(t *testing.T) {
	r := newSettingsRig(t, nil)
	r.host.fail = "systemctl restart docker"
	r.start()
	set := EngineSettings{LogMaxSize: "50m", LogMaxFile: 5}
	res, err := r.save(set, true)
	if err != nil {
		t.Fatal(err)
	}
	if j := r.done(res.JobID); j.Status != jobs.StatusFailed {
		t.Fatalf("job %+v", j)
	}
	if c := r.conf(); c.Restarting || !strings.Contains(c.RestartError, "nor with the previous daemon.json") || c.Settings.LogMaxSize != "" {
		t.Fatalf("after the failure: %+v", c)
	}
	r.host.fail = ""
	if res, err = r.save(set, true); err != nil {
		t.Fatal(err)
	}
	r.done(res.JobID)
	if c := r.conf(); c.RestartError != "" || c.RestartRequired || c.Settings.LogMaxSize != "50m" {
		t.Fatalf("after the success: %+v", c)
	}
	r.host.fail = "systemctl restart docker"
	fail := func() {
		t.Helper()
		if res, err = r.save(set, true); err != nil {
			t.Fatal(err)
		}
		r.done(res.JobID)
		if c := r.conf(); c.RestartError == "" {
			t.Fatal("a failed restart is not reported")
		}
	}
	fail()
	set.RegistryMirrors = []string{"https://mirror.gcr.io"}
	if _, err := r.save(set, false); err != nil {
		t.Fatal(err)
	}
	if c := r.conf(); c.RestartError != "" {
		t.Fatalf("the failure outlives a saved change: %q", c.RestartError)
	}
	fail()
	now := r.now
	r.now = func() time.Time { return now().Add(failureTTL + time.Minute) }
	if c := r.conf(); c.RestartError != "" {
		t.Fatalf("an old failure stays: %q", c.RestartError)
	}
}

func TestSettingsJobLostWithThePanelIsReported(t *testing.T) {
	r := newSettingsRig(t, nil)
	waiting := make(chan struct{})
	r.runner.Register(jobs.Kind{Name: "test.backup", Handler: func(ctx context.Context, _ *jobs.Run) (any, error) {
		close(waiting)
		<-ctx.Done()
		return nil, ctx.Err()
	}})
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	if err := r.runner.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := r.runner.Submit(ctx, jobs.Spec{Kind: "test.backup", LockKey: "backup"}); err != nil {
		t.Fatal(err)
	}
	<-waiting
	res, err := r.save(EngineSettings{DNS: []string{"9.9.9.9"}}, true)
	if err != nil {
		t.Fatal(err)
	}
	for !r.runner.Held("runtimes") {
		time.Sleep(5 * time.Millisecond)
	}
	stop()
	r.runner.Wait()
	next := NewService(r.d)
	next.runner = jobs.NewRunner(r.d.Store, events.NewBroker(), 3)
	registerSettings(next, next.runner)
	if err := next.runner.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.runner = next.runner
	r.done(res.JobID)
	c, err := next.EngineConfigs(t.Context())
	if err != nil || c[0].Restarting || c[0].RestartError == "" || len(c[0].Settings.DNS) != 0 || len(r.host.runs) != 0 {
		t.Fatalf("after the panel restart: %+v %v %v", c, r.host.runs, err)
	}
}

func (r *settingsRig) reopened() EngineConfig {
	r.t.Helper()
	next := NewService(r.d)
	next.runner = r.runner
	c, err := next.EngineConfigs(r.t.Context())
	if err != nil {
		r.t.Fatal(err)
	}
	return c[0]
}

func TestSettingsOutcomeSurvivesThePanel(t *testing.T) {
	r := newSettingsRig(t, nil)
	r.start()
	var id atomic.Value
	cancelOn := func(n int) {
		runs := 0
		r.host.onRun = func(string) {
			if runs++; runs == n {
				if err := r.runner.Cancel(t.Context(), id.Load().(string)); err != nil {
					t.Error(err)
				}
			}
		}
	}
	save := func(size string, want jobs.Status) {
		t.Helper()
		hold, ok := r.runner.TryHold("runtimes")
		if !ok {
			t.Fatal("the previous job still runs")
		}
		res, err := r.save(EngineSettings{LogMaxSize: size, LogMaxFile: 5}, true)
		if err != nil {
			t.Fatal(err)
		}
		id.Store(res.JobID)
		hold()
		if j := r.done(res.JobID); j.Status != want {
			t.Fatalf("job %+v", j)
		}
		for r.runner.Held("runtimes") || r.runner.Running("") > 0 {
			time.Sleep(5 * time.Millisecond)
		}
	}

	cancelOn(1)
	save("50m", jobs.StatusSucceeded)
	if c := r.reopened(); c.RestartError != "" || c.Settings.LogMaxSize != "50m" {
		t.Fatalf("canceled after the file was written: %+v", c)
	}

	r.host.fail = "systemctl restart docker"
	r.host.honorCancel = false
	cancelOn(2)
	save("10m", jobs.StatusCanceled)
	if c := r.reopened(); !strings.Contains(c.RestartError, "nor with the previous daemon.json") || c.Settings.LogMaxSize != "50m" {
		t.Fatalf("canceled during the rollback: %+v", c)
	}

	r.host.fail, r.host.onRun = "", nil
	if err := r.SetDockerDNS(t.Context(), []string{"10.0.0.53"}, true, io.Discard); err != nil {
		t.Fatal(err)
	}
	if c := r.reopened(); c.RestartError != "" {
		t.Fatalf("the failure outlives a DNS change that restarted Docker: %q", c.RestartError)
	}
}

func TestDockerDNSRestartWaitsOutADockerJob(t *testing.T) {
	r := newSettingsRig(t, nil)
	r.mark(1)
	if err := r.SetDockerDNS(t.Context(), []string{"10.0.0.53"}, true, io.Discard); !errors.Is(err, ErrBusy) || len(r.host.runs) != 0 {
		t.Fatalf("a DNS restart beside a Docker job: %v %v", err, r.host.runs)
	}
	r.mark(-1)
	if err := r.SetDockerDNS(t.Context(), []string{"10.0.0.53"}, true, io.Discard); err != nil {
		t.Fatal(err)
	}
}

func TestCanceledSettingsRestart(t *testing.T) {
	restarting := make(chan struct{}, 1)
	finish := make(chan struct{})
	r := newSettingsRig(t, func(string) {
		restarting <- struct{}{}
		<-finish
	})
	set := EngineSettings{LogMaxSize: "50m", LogMaxFile: 5}
	queued, err := r.save(set, true)
	if err != nil {
		t.Fatal(err)
	}
	if protected, err := r.runner.Protected(t.Context(), queued.JobID); err != nil || !protected {
		t.Fatalf("a change confirmed with sudo is canceled without it: %v %v", protected, err)
	}
	if err := r.runner.Cancel(t.Context(), queued.JobID); err != nil {
		t.Fatal(err)
	}
	if c := r.conf(); c.Restarting || c.Settings.LogMaxSize != "" || !strings.Contains(c.RestartError, "canceled") {
		t.Fatalf("canceled in the queue: %+v", c)
	}
	r.start()
	res, err := r.save(set, true)
	if err != nil {
		t.Fatal(err)
	}
	<-restarting
	if err := r.runner.Cancel(t.Context(), res.JobID); err != nil {
		t.Fatal(err)
	}
	close(finish)
	if j := r.done(res.JobID); j.Status != jobs.StatusSucceeded {
		t.Fatalf("job %+v", j)
	}
	if !slices.Equal(r.host.runs, []string{"systemctl restart docker"}) {
		t.Fatalf("a canceled job restarted Docker again: %v", r.host.runs)
	}
	if c := r.conf(); c.Settings.LogMaxSize != "50m" || c.RestartRequired || c.RestartError != "" {
		t.Fatalf("canceled while Docker restarts: %+v", c)
	}
	r.host.set("systemctl show docker.service", "ActiveState=deactivating\nActiveEnterTimestamp=@1\n")
	if _, err := r.save(set, true); !errors.Is(err, ErrBusy) || !r.conf().Restarting {
		t.Fatalf("a change while Docker still stops: %v", err)
	}
	r.host.set("systemctl show docker.service", "ActiveState=activating\nActiveEnterTimestamp=@1\n")
	r.host.onRun = nil
	if res, err = r.save(set, true); err != nil {
		t.Fatalf("a Docker that does not start cannot be reconfigured: %v", err)
	}
	r.done(res.JobID)
}

func TestSettingsJobKeepsChangesMadeWhileItWaits(t *testing.T) {
	r := newSettingsRig(t, nil)
	waiting, proceed := make(chan struct{}), make(chan struct{})
	r.runner.Register(jobs.Kind{Name: "test.egress", Handler: func(ctx context.Context, _ *jobs.Run) (any, error) {
		close(waiting)
		<-proceed
		return nil, r.SetDockerDNS(ctx, []string{"10.0.0.53"}, false, io.Discard)
	}})
	r.start()
	if _, err := r.runner.Submit(t.Context(), jobs.Spec{Kind: "test.egress", LockKey: "egress"}); err != nil {
		t.Fatal(err)
	}
	<-waiting
	res, err := r.save(EngineSettings{LogMaxSize: "50m", LogMaxFile: 5}, true)
	if err != nil {
		t.Fatal(err)
	}
	for !r.runner.Held("runtimes") {
		time.Sleep(5 * time.Millisecond)
	}
	close(proceed)
	if j := r.done(res.JobID); j.Status != jobs.StatusSucceeded {
		t.Fatalf("job %+v", j)
	}
	if c := r.conf(); c.Settings.LogMaxSize != "50m" || !slices.Equal(c.Settings.DNS, []string{"10.0.0.53"}) {
		t.Fatalf("settings %+v", c.Settings)
	}
}

func TestDockerDNSKeepsOutRolledBackSettings(t *testing.T) {
	restarting, finish := make(chan struct{}, 2), make(chan struct{})
	r := newSettingsRig(t, func(cmd string) {
		if cmd == "systemctl restart docker" {
			restarting <- struct{}{}
			<-finish
		}
	})
	r.host.fail = "systemctl restart docker"
	r.start()
	res, err := r.save(EngineSettings{AddressPools: []AddressPool{{Base: "10.200.0.0/16", Size: 24}}}, true)
	if err != nil {
		t.Fatal(err)
	}
	<-restarting
	set := make(chan error, 1)
	go func() { set <- r.SetDockerDNS(t.Context(), []string{"10.0.0.53"}, false, io.Discard) }()
	time.Sleep(50 * time.Millisecond)
	close(finish)
	r.done(res.JobID)
	if err := <-set; err != nil {
		t.Fatal(err)
	}
	if c := r.conf(); len(c.Settings.AddressPools) != 0 || !slices.Equal(c.Settings.DNS, []string{"10.0.0.53"}) {
		t.Fatalf("settings %+v", c.Settings)
	}
}

type unitRig struct {
	*settingsRig
	file string
}

func newUnitRig(t *testing.T) *unitRig {
	t.Helper()
	r := &unitRig{settingsRig: newSettingsRig(t, nil)}
	r.file = filepath.Join(r.d.Root, dockerDaemonFile)
	r.unit("active", time.Now().Add(-time.Hour))
	r.host.onRun = func(cmd string) {
		r.host.fail = ""
		if cmd != "systemctl restart docker" {
			return
		}
		if strings.Contains(r.raw(), "10.200.0.0") {
			r.host.fail = cmd
			return
		}
		r.unit("active", time.Now())
	}
	r.start()
	return r
}

func (r *unitRig) unit(state string, since time.Time) {
	r.started(state, since, since)
}

func (r *unitRig) started(state string, process, ready time.Time) {
	r.host.set("systemctl show docker.service", fmt.Sprintf("ActiveState=%s\nExecMainStartTimestamp=@%d\nActiveEnterTimestamp=@%d\n", state, process.Unix(), ready.Unix()))
}

func (r *unitRig) raw() string {
	raw, _ := os.ReadFile(r.file)
	return string(raw)
}

func (r *unitRig) restart(set EngineSettings, want jobs.Status) EngineConfig {
	r.t.Helper()
	res, err := r.save(set, true)
	if err != nil {
		r.t.Fatal(err)
	}
	if j := r.done(res.JobID); j.Status != want {
		r.t.Fatalf("job %+v", j)
	}
	return r.conf()
}

func (r *unitRig) plain(set EngineSettings) EngineConfig {
	r.t.Helper()
	if _, err := r.save(set, false); err != nil {
		r.t.Fatal(err)
	}
	return r.conf()
}

var badPool = []AddressPool{{Base: "10.200.0.0/16", Size: 24}}

func TestRollbackRestoresTheFileBeforeTheRestart(t *testing.T) {
	r := newUnitRig(t)
	set := EngineSettings{LogMaxSize: "10m", LogMaxFile: 3}
	r.restart(set, jobs.StatusSucceeded)
	set.LogMaxSize = "50m"
	r.plain(set)
	set.LiveRestore, set.RegistryMirrors = true, []string{"https://mirror.gcr.io"}
	r.plain(set)
	edited := strings.Replace(strings.Replace(r.raw(), "{", `{"data-root":"/srv/docker",`, 1), `"max-file"`, `"compress":"true","max-file"`, 1)
	if err := os.WriteFile(r.file, []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	set.AddressPools = badPool
	c := r.restart(set, jobs.StatusFailed)
	if r.raw() != edited {
		t.Fatalf("the rollback changed the file: %s", r.raw())
	}
	if c.RestartRequired || !strings.Contains(c.RestartError, "previous daemon.json, which is restored") {
		t.Fatalf("after the rollback: %+v", c)
	}
}

func TestSettingsSavedEarlierAreFixedInTheForm(t *testing.T) {
	r := newUnitRig(t)
	set := EngineSettings{LogMaxSize: "10m", LogMaxFile: 3}
	r.restart(set, jobs.StatusSucceeded)
	set.AddressPools = badPool
	r.plain(set)
	set.LogMaxSize = "50m"
	r.plain(set)
	down := func(step string, c EngineConfig) {
		t.Helper()
		if !c.RestartRequired || !strings.Contains(c.RestartError, retryHint) {
			t.Fatalf("%s: %+v", step, c)
		}
	}

	r.unit("failed", time.Now().Add(-time.Hour))
	down("Docker failed on its own", r.conf())
	down("a restart without changes", r.restart(set, jobs.StatusFailed))
	set.LiveRestore = true
	set.LogMaxSize = "100m"
	c := r.restart(set, jobs.StatusFailed)
	down("a restart with another change", c)
	if c.Settings.LiveRestore || c.Settings.LogMaxSize != "50m" || len(c.Settings.AddressPools) != 1 {
		t.Fatalf("the rollback went past this restart: %+v", c.Settings)
	}

	set.AddressPools = nil
	if c := r.restart(set, jobs.StatusSucceeded); c.RestartRequired || c.RestartError != "" || c.Settings.LogMaxSize != "100m" {
		t.Fatalf("after the fix in the form: %+v", c)
	}
}

func TestFailureIsShownWhenTheJobResultIsNotSaved(t *testing.T) {
	r := newUnitRig(t)
	exec := func(q string) {
		t.Helper()
		if _, err := r.d.Store.DB.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE TRIGGER stuck BEFORE UPDATE OF status ON jobs WHEN OLD.status = 'running' BEGIN SELECT RAISE(ABORT, 'disk full'); END")
	ended := func() EngineConfig {
		t.Helper()
		if _, err := r.save(EngineSettings{AddressPools: badPool}, true); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(10 * time.Second)
		for {
			if c := r.conf(); !c.Restarting {
				return c
			}
			if time.Now().After(deadline) {
				t.Fatal("the settings stay locked")
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	if c := ended(); !strings.Contains(c.RestartError, "previous daemon.json, which is restored") {
		t.Fatalf("the failure is hidden: %+v", c)
	}
	exec("CREATE TRIGGER lost BEFORE INSERT ON settings WHEN NEW.key = '" + outcomeKey + "' BEGIN SELECT RAISE(ABORT, 'disk full'); END")
	if c := ended(); c.RestartError != errNoResult.Error() {
		t.Fatalf("a lost result is hidden: %+v", c)
	}
	exec("DROP TRIGGER lost")
	if c := r.plain(EngineSettings{LogMaxSize: "10m", LogMaxFile: 3}); c.RestartError != "" {
		t.Fatalf("the failure outlives a saved change: %+v", c)
	}
	exec("DROP TRIGGER stuck")
	next := NewService(r.d)
	next.runner = jobs.NewRunner(r.d.Store, events.NewBroker(), 3)
	registerSettings(next, next.runner)
	if err := next.runner.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	c, err := next.EngineConfigs(t.Context())
	if err != nil || c[0].Restarting || c[0].RestartError != "" {
		t.Fatalf("the failure is back after a panel restart: %+v %v", c, err)
	}
}

func TestEndOfAFailedRestartIsNeverSilent(t *testing.T) {
	r := newUnitRig(t)
	for i := range 40 {
		res, err := r.save(EngineSettings{AddressPools: badPool}, true)
		if err != nil {
			t.Fatal(err)
		}
		c := r.conf()
		for c.Restarting {
			c = r.conf()
		}
		if c.RestartError == "" || len(c.Settings.AddressPools) != 0 {
			t.Fatalf("round %d: the first answer after the job hides the failure: %+v", i, c)
		}
		r.done(res.JobID)
	}
}

func TestEditMadeWhileDockerRestartsIsKept(t *testing.T) {
	r := newUnitRig(t)
	const edited = `{"runtimes":{"nvidia":{"path":"nvidia-container-runtime"}}}`
	r.host.onRun = func(cmd string) {
		r.host.fail = cmd
		if err := os.WriteFile(r.file, []byte(edited), 0o644); err != nil {
			t.Error(err)
		}
	}
	c := r.restart(EngineSettings{AddressPools: badPool}, jobs.StatusFailed)
	if r.raw() != edited || !strings.Contains(c.RestartError, retryHint) || !c.RestartRequired || len(r.host.runs) != 2 {
		t.Fatalf("Docker does not start with the edited file either: %s %+v %v", r.raw(), c, r.host.runs)
	}

	runs := 0
	r.host.onRun = func(cmd string) {
		if runs++; runs == 1 {
			r.host.fail = cmd
			if err := os.WriteFile(r.file, []byte(edited), 0o644); err != nil {
				t.Error(err)
			}
			return
		}
		r.host.fail = ""
	}
	c = r.restart(EngineSettings{AddressPools: badPool}, jobs.StatusFailed)
	if r.raw() != edited || !strings.Contains(c.RestartError, "edited during the restart, which is kept") || c.RestartRequired || runs != 2 {
		t.Fatalf("Docker is not started with the edited file: %s %+v %d", r.raw(), c, runs)
	}
}

func TestJobLeftRunningInTheDatabaseDoesNotLockSettings(t *testing.T) {
	r := newUnitRig(t)
	if _, err := r.d.Store.DB.ExecContext(t.Context(), "CREATE TRIGGER stuck BEFORE UPDATE OF status ON jobs WHEN OLD.status = 'running' BEGIN SELECT RAISE(ABORT, 'disk full'); END"); err != nil {
		t.Fatal(err)
	}
	set := EngineSettings{LogMaxSize: "50m", LogMaxFile: 5}
	res, err := r.save(set, true)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for c := r.conf(); c.Restarting; c = r.conf() {
		if time.Now().After(deadline) {
			t.Fatalf("the settings stay locked: %+v", c)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if j, err := r.runner.Get(t.Context(), res.JobID); err != nil || j.Status != jobs.StatusRunning {
		t.Fatalf("job %+v %v", j, err)
	}
	set.LogMaxSize = "10m"
	if c := r.plain(set); c.Settings.LogMaxSize != "10m" {
		t.Fatalf("a change after the job: %+v", c)
	}
}

func TestSettingsDockerStartedWithAreProven(t *testing.T) {
	r := newUnitRig(t)
	set := EngineSettings{LogMaxSize: "50m", LogMaxFile: 5}
	r.plain(set)
	r.unit("failed", time.Now().Add(time.Second))
	if c := r.conf(); c.RestartRequired || c.RestartError != "" {
		t.Fatalf("Docker ran with the settings and stopped later: %+v", c)
	}
	set.AddressPools = badPool
	if c := r.restart(set, jobs.StatusFailed); c.Settings.LogMaxSize != "50m" || len(c.Settings.AddressPools) != 0 {
		t.Fatalf("after the rollback: %+v", c)
	}
}

func TestRollbackKeepsTheFile(t *testing.T) {
	r := newUnitRig(t)
	if err := os.MkdirAll(filepath.Dir(r.file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.file, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.restart(EngineSettings{AddressPools: badPool}, jobs.StatusFailed)
	if strings.TrimSpace(r.raw()) != "{}" {
		t.Fatalf("daemon.json %q", r.raw())
	}
}

func TestSaveAndRestartRestartsADockerThatNeedsIt(t *testing.T) {
	r := newUnitRig(t)
	restarts := func() int {
		n := 0
		for _, cmd := range r.host.runs {
			if cmd == "systemctl restart docker" {
				n++
			}
		}
		return n
	}
	set := EngineSettings{RegistryMirrors: []string{"https://mirror.gcr.io"}}
	if res, err := r.save(set, true); err != nil || res.JobID != "" || !res.Reloaded || restarts() != 0 {
		t.Fatalf("a running Docker takes mirrors with a reload: %+v %v", res, err)
	}

	r.unit("failed", time.Now().Add(-time.Hour))
	set.LiveRestore = true
	if c := r.restart(set, jobs.StatusSucceeded); !c.Settings.LiveRestore || c.RestartRequired || c.RestartError != "" || restarts() != 1 {
		t.Fatalf("a failed Docker is not started: %+v %v", c, r.host.runs)
	}

	r.unit("active", time.Now().Add(-time.Hour))
	set.LogMaxSize, set.LogMaxFile = "50m", 5
	if c := r.plain(set); !c.RestartRequired {
		t.Fatalf("a plain save: %+v", c)
	}
	set.RegistryMirrors = nil
	if c := r.restart(set, jobs.StatusSucceeded); len(c.Settings.RegistryMirrors) != 0 || c.RestartRequired || restarts() != 2 {
		t.Fatalf("saved settings still wait for a restart: %+v %v", c, r.host.runs)
	}
}

func TestSettingsSavedWhileDockerStartsStayPending(t *testing.T) {
	r := newUnitRig(t)
	set := EngineSettings{DNS: []string{"9.9.9.9"}}
	r.started("activating", time.Now().Add(-10*time.Second), time.Now().Add(-time.Hour))
	if c := r.plain(set); !c.RestartRequired {
		t.Fatalf("saved while Docker starts: %+v", c)
	}
	r.started("active", time.Now().Add(-10*time.Second), time.Now().Add(time.Second))
	if c := r.conf(); !c.RestartRequired {
		t.Fatalf("Docker read the file before the save: %+v", c)
	}
	r.started("activating", time.Now().Add(2*time.Second), time.Now().Add(time.Second))
	if c := r.conf(); !c.RestartRequired {
		t.Fatalf("Docker has not started with the settings yet: %+v", c)
	}
	r.started("active", time.Now().Add(2*time.Second), time.Now().Add(3*time.Second))
	if c := r.conf(); c.RestartRequired {
		t.Fatalf("Docker started with the settings: %+v", c)
	}
}

func TestCanceledDNSRestartPutsTheFileBack(t *testing.T) {
	r := newUnitRig(t)
	if err := r.SetDockerDNS(t.Context(), []string{"10.0.0.53"}, true, io.Discard); err != nil {
		t.Fatal(err)
	}
	before := r.raw()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	runs := 0
	r.host.onRun = func(string) {
		runs++
		cancel()
	}
	if err := r.SetDockerDNS(ctx, nil, true, io.Discard); err == nil {
		t.Fatal("a canceled change succeeded")
	}
	if c := r.conf(); r.raw() != before || c.RestartRequired || runs != 2 {
		t.Fatalf("outbound DNS counts as on, the file says otherwise: %s %+v runs %d", r.raw(), c, runs)
	}
}

func TestLiveRestoreNeedsNoSwarm(t *testing.T) {
	r := newUnitRig(t)
	swarm := true
	r.d.Swarm = func(context.Context) bool { return swarm }
	for _, restart := range []bool{true, false} {
		var fe *fielderr.Error
		if _, err := r.save(EngineSettings{LiveRestore: true}, restart); !errors.As(err, &fe) || fe.Field != "settings.live_restore" {
			t.Fatalf("restart=%v in a swarm: %v", restart, err)
		}
	}
	swarm = false
	if c := r.plain(EngineSettings{LiveRestore: true}); !c.Settings.LiveRestore {
		t.Fatalf("outside a swarm: %+v", c)
	}
	swarm = true
	if c := r.plain(EngineSettings{LiveRestore: true, RegistryMirrors: []string{"https://mirror.gcr.io"}}); len(c.Settings.RegistryMirrors) != 1 {
		t.Fatalf("another change beside live restore: %+v", c)
	}
}

func TestFailedReloadStaysPending(t *testing.T) {
	r := newUnitRig(t)
	r.host.onRun = nil
	r.host.fail = "systemctl reload docker"
	for _, m := range []string{"https://mirror.gcr.io", "https://mirror.example.com"} {
		if _, err := r.save(EngineSettings{RegistryMirrors: []string{m}}, false); err == nil {
			t.Fatal("a failed reload succeeded")
		}
		if c := r.conf(); !c.RestartRequired || !slices.Equal(c.Settings.RegistryMirrors, []string{m}) {
			t.Fatalf("settings Docker did not take are not pending: %+v", c)
		}
	}
}

func TestOutboundDNSIsNotRolledBack(t *testing.T) {
	r := newUnitRig(t)
	if err := r.SetDockerDNS(t.Context(), []string{"10.0.0.53"}, true, io.Discard); err != nil {
		t.Fatal(err)
	}
	r.plain(EngineSettings{LogMaxSize: "50m", LogMaxFile: 5})
	if err := r.SetDockerDNS(t.Context(), nil, false, io.Discard); err != nil {
		t.Fatal(err)
	}
	if c := r.restart(EngineSettings{LogMaxSize: "50m", LogMaxFile: 5, AddressPools: badPool}, jobs.StatusFailed); len(c.Settings.DNS) != 0 || c.Settings.LogMaxSize != "50m" || len(c.Settings.AddressPools) != 0 {
		t.Fatalf("after the rollback: %+v", c.Settings)
	}
}

func TestCancelDuringTheRestartStillRollsBack(t *testing.T) {
	r := newUnitRig(t)
	id := make(chan string, 1)
	next, runs := r.host.onRun, 0
	r.host.onRun = func(cmd string) {
		if runs++; runs == 1 {
			r.unit("deactivating", time.Now().Add(-time.Hour))
			if err := r.runner.Cancel(t.Context(), <-id); err != nil {
				t.Error(err)
			}
		}
		next(cmd)
	}
	res, err := r.save(EngineSettings{AddressPools: badPool}, true)
	if err != nil {
		t.Fatal(err)
	}
	id <- res.JobID
	r.done(res.JobID)
	if c := r.conf(); len(c.Settings.AddressPools) != 0 || c.RestartRequired || !strings.Contains(c.RestartError, "previous daemon.json, which is restored") || runs != 2 {
		t.Fatalf("Docker is left on settings it cannot start with: %+v %v", c, r.host.runs)
	}
}

func TestHungRestartEnds(t *testing.T) {
	old := restartLimit
	t.Cleanup(func() { restartLimit = old })
	restartLimit = 30 * time.Millisecond
	r := newSettingsRig(t, func(string) { time.Sleep(60 * time.Millisecond) })
	r.runner.Register(jobs.Kind{Name: "test.backup", Handler: func(context.Context, *jobs.Run) (any, error) { return nil, nil }})
	r.start()
	res, err := r.save(EngineSettings{LogMaxSize: "50m", LogMaxFile: 5}, true)
	if err != nil {
		t.Fatal(err)
	}
	other, err := r.runner.Submit(t.Context(), jobs.Spec{Kind: "test.backup", LockKey: "backup"})
	if err != nil {
		t.Fatal(err)
	}
	if j := r.done(res.JobID); j.Status != jobs.StatusFailed {
		t.Fatalf("job %+v", j)
	}
	if j := r.done(other.ID); j.Status != jobs.StatusSucceeded {
		t.Fatalf("other jobs stay behind a hung Docker: %+v", j)
	}
	if c := r.conf(); c.Restarting || c.Settings.LogMaxSize != "" || !c.RestartRequired || strings.Count(c.RestartError, "no answer in") != 2 {
		t.Fatalf("after a hung restart: %+v", c)
	}
}

func TestSaveThatCannotBeMarkedChangesNothing(t *testing.T) {
	r := newUnitRig(t)
	if _, err := r.d.Store.DB.ExecContext(t.Context(), "CREATE TRIGGER full BEFORE INSERT ON settings WHEN NEW.key = '"+pendingKey+"' BEGIN SELECT RAISE(ABORT, 'disk full'); END"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.save(EngineSettings{DNS: []string{"9.9.9.9"}}, false); err == nil {
		t.Fatal("a save that nobody will offer a restart for succeeded")
	}
	if c := r.conf(); r.raw() != "" || len(c.Settings.DNS) != 0 || len(r.host.runs) != 0 {
		t.Fatalf("the failed save left traces: %q %v", r.raw(), r.host.runs)
	}
}

func TestDaemonFileKeepsItsMode(t *testing.T) {
	r := newUnitRig(t)
	if err := os.MkdirAll(filepath.Dir(r.file), 0o755); err != nil {
		t.Fatal(err)
	}
	private := `{"proxies":{"https-proxy":"http://user:secret@proxy.example"}}`
	if err := os.WriteFile(r.file, []byte(private), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.file+backupSuffix, []byte(private), 0o644); err != nil {
		t.Fatal(err)
	}
	modes := func(step string) {
		t.Helper()
		entries, err := os.ReadDir(filepath.Dir(r.file))
		if err != nil || len(entries) != 2 {
			t.Fatalf("%s: %v %v", step, entries, err)
		}
		for _, e := range entries {
			if fi, err := e.Info(); err != nil || fi.Mode().Perm() != 0o600 {
				t.Fatalf("%s: %s is %v %v", step, e.Name(), fi.Mode(), err)
			}
		}
	}
	r.plain(EngineSettings{RegistryMirrors: []string{"https://mirror.gcr.io"}})
	modes("a save")
	r.restart(EngineSettings{RegistryMirrors: []string{"https://mirror.gcr.io"}, AddressPools: badPool}, jobs.StatusFailed)
	modes("a rollback")
	r.restart(EngineSettings{LogMaxSize: "10m", LogMaxFile: 3}, jobs.StatusSucceeded)
	modes("a restart")

	gid := -1
	groups, _ := os.Getgroups()
	for _, g := range groups {
		if g != os.Getgid() {
			gid = g
		}
	}
	if err := errors.Join(os.Chown(r.file, -1, gid), os.Chmod(r.file, 0o660)); err != nil {
		t.Fatal(err)
	}
	r.plain(EngineSettings{LogMaxSize: "50m", LogMaxFile: 3})
	fi, err := os.Stat(r.file)
	if err != nil || fi.Mode().Perm() != 0o640 {
		t.Fatalf("a file shared with a group: %v %v", fi.Mode(), err)
	}
	if st := fi.Sys().(*syscall.Stat_t); gid >= 0 && int(st.Gid) != gid {
		t.Fatalf("the group %d became %d", gid, st.Gid)
	}
	if fi, err := os.Stat(r.file + backupSuffix); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("the backup is for root only: %v %v", fi.Mode(), err)
	}
}

func TestClearedSettingsWaitForARestart(t *testing.T) {
	r := newUnitRig(t)
	on := EngineSettings{LiveRestore: true, RegistryMirrors: []string{"https://mirror.gcr.io", "https://b.example"}}
	if c := r.plain(on); c.RestartRequired {
		t.Fatalf("a reload takes new values: %+v", c)
	}
	on.RegistryMirrors = on.RegistryMirrors[:1]
	if c := r.plain(on); c.RestartRequired {
		t.Fatalf("a reload takes a shorter list: %+v", c)
	}
	for _, off := range []EngineSettings{{LiveRestore: true}, {RegistryMirrors: on.RegistryMirrors}, {}} {
		r.plain(on)
		c := r.plain(off)
		if raw := r.raw(); !off.LiveRestore && strings.Contains(raw, "live-restore") || len(off.RegistryMirrors) == 0 && strings.Contains(raw, "registry-mirrors") {
			t.Fatalf("an empty key next to a flag stops Docker: %s", raw)
		}
		if !c.RestartRequired {
			t.Fatalf("a reload keeps the old value, nobody says so: %+v", c)
		}
		if c := r.restart(off, jobs.StatusSucceeded); c.RestartRequired {
			t.Fatalf("after the restart: %+v", c)
		}
		if res, err := r.save(on, false); err != nil || !res.Reloaded {
			t.Fatalf("back on: %+v %v", res, err)
		}
		if res, err := r.save(off, true); err != nil || res.JobID == "" {
			t.Fatalf("save and restart only reloads: %+v %v", res, err)
		} else {
			r.done(res.JobID)
		}
	}
}

func TestDaemonFlagsAreValidatedWithTheFile(t *testing.T) {
	r := newUnitRig(t)
	delete(r.host.out, "dockerd --validate")
	base := []string{"-H", "fd://", "--containerd=/run/containerd/containerd.sock"}
	a, b := "--registry-mirror=https://a.example", "--registry-mirror=https://b.example"
	for i, c := range []struct {
		running, unit []string
		restart       bool
		want          string
	}{
		{running: base, unit: base},
		{running: append(base, "--registry-mirror", "https://a.example", b, "--live-restore"), unit: append(base, "--registry-mirror", "https://old.example", "--log-opt=max-file=2"), want: "--registry-mirror https://a.example " + b + " --live-restore --log-opt=max-file=2 "},
		{running: base, unit: append(base, a), want: a + " "},
		{running: append(base, a), unit: base, restart: true},
		{running: append(base, a), unit: append(base, "$DOCKER_OPTS"), restart: true},
		{unit: append(base, "--dns", "${DNS}", "--registry-mirror=$MIRROR", "--live-restore"), want: "--live-restore "},
		{unit: []string{"-c", "\"exec", "dockerd", "--live-restore", "--dns", "9.9.9.9\""}, want: "--live-restore "},
		{unit: base, restart: true},
	} {
		r.d.DaemonArgs = func(context.Context) ([]string, []string) { return slices.Clone(c.running), slices.Clone(c.unit) }
		with := "dockerd --validate " + c.want + "--config-file "
		r.host.set(with, "configuration OK")
		set := EngineSettings{DNS: []string{fmt.Sprintf("10.0.0.%d", i+1)}}
		if c.restart {
			r.restart(set, jobs.StatusSucceeded)
		} else {
			r.plain(set)
		}
		r.host.mu.Lock()
		delete(r.host.out, with)
		r.host.mu.Unlock()
	}
}
