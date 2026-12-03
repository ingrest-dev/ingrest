package runtimes

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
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
	if err := writeConfig(filepath.Join(root, custom), []byte(`{"dns":["9.9.9.9"],"data-root":"/srv/dk"}`)); err != nil {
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
		defer release()
		_, err = s.SaveDocker(ctx, in, io.Discard)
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
