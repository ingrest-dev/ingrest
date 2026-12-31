package engine

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"
)

type stubRuntime struct {
	Runtime
	name string
}

func (r stubRuntime) Name() string { return r.name }
func (r stubRuntime) User() string { return "" }
func (r stubRuntime) Close() error { return nil }

func hungSocket(t *testing.T) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "h.sock")
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var held []net.Conn
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := ln.Accept()
			if err != nil {
				for _, c := range held {
					_ = c.Close()
				}
				return
			}
			held = append(held, c)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		<-done
	})
	return sock
}

func TestProbeHungSocketKeepsHealthyOne(t *testing.T) {
	hung := hungSocket(t)
	good := fakeEngine(t, "Docker Engine - Community")
	d := NewDiscovery([]string{hung, good})
	defer d.Close()
	d.probeLimit = 50 * time.Millisecond
	d.conns[hung] = stubRuntime{name: "docker@hung"}
	for i := range hungLimit {
		start := time.Now()
		list, _ := d.Runtimes(t.Context())
		if time.Since(start) > 2*time.Second {
			t.Fatalf("pass %d took %s", i, time.Since(start))
		}
		names := []string{}
		for _, rt := range list {
			names = append(names, rt.Name())
		}
		if !slices.Contains(names, "docker") {
			t.Fatalf("pass %d lost the healthy runtime: %v", i, names)
		}
		if got := slices.Contains(names, "docker@hung"); got != (i < hungLimit-1) {
			t.Fatalf("pass %d: hung runtime listed %v", i, got)
		}
	}
	list, failed := d.Runtimes(t.Context())
	if len(list) != 1 || len(failed) != 1 || failed[0].Socket != hung {
		t.Fatalf("after the limit: %d %v", len(list), failed)
	}
}

func TestSlowStartIsSeenAsSoonAsItAnswers(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "d.sock")
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	d := NewDiscovery([]string{sock})
	defer d.Close()
	d.probeLimit = 50 * time.Millisecond
	if list, failed := d.Runtimes(t.Context()); len(list) != 0 || len(failed) != 1 {
		t.Fatalf("a socket nobody serves: %d %v", len(list), failed)
	}
	serveEngine(t, ln, "Docker Engine - Community")
	d.probeLimit = 5 * time.Second
	deadline := time.Now().Add(aliveTTL / 2)
	for {
		if list, _ := d.Runtimes(t.Context()); len(list) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the answering socket is still treated as hung")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRestartAfterHangIsSeenAtOnce(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "d.sock")
	hung, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	d := NewDiscovery([]string{sock})
	defer d.Close()
	d.probeLimit = 50 * time.Millisecond
	if list, failed := d.Runtimes(t.Context()); len(list) != 0 || len(failed) != 1 {
		t.Fatalf("a socket nobody serves: %d %v", len(list), failed)
	}
	time.Sleep(50 * time.Millisecond)
	if err := hung.Close(); err != nil {
		t.Fatal(err)
	}
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	serveEngine(t, ln, "Docker Engine - Community")
	d.probeLimit = 5 * time.Second
	deadline := time.Now().Add(aliveTTL / 2)
	for {
		if list, _ := d.Runtimes(t.Context()); len(list) == 1 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the restarted engine is still treated as hung")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestProbeDoesNotHoldTheLock(t *testing.T) {
	hung := hungSocket(t)
	d := NewDiscovery([]string{hung})
	defer d.Close()
	d.probeLimit = 300 * time.Millisecond
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.Runtimes(t.Context())
	}()
	time.Sleep(50 * time.Millisecond)
	start := time.Now()
	func() {
		d.mu.Lock()
		defer d.mu.Unlock()
	}()
	if wait := time.Since(start); wait > 100*time.Millisecond {
		t.Fatalf("the lock was held for %s", wait)
	}
	<-done
}

func TestCanceledCallerDoesNotCountAsHung(t *testing.T) {
	hung := hungSocket(t)
	d := NewDiscovery([]string{hung})
	defer d.Close()
	d.conns[hung] = stubRuntime{name: "docker@a"}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	d.Runtimes(ctx)
	if d.fails[hung] != 0 {
		t.Fatalf("fails %d", d.fails[hung])
	}
}

func TestAllDropsRemovedUserSockets(t *testing.T) {
	d := NewDiscovery(nil)
	defer d.Close()
	user := UserSocket(4242)
	d.conns[user] = stubRuntime{name: "docker@gone"}
	d.alive[user] = time.Now()
	d.conns["/run/docker.sock"] = stubRuntime{name: "docker"}
	d.forgetUsers([]string{user})
	if len(d.conns) != 2 {
		t.Fatal("a listed user socket must stay")
	}
	d.All(t.Context())
	if _, ok := d.conns[user]; ok || len(d.alive) != 0 {
		t.Fatalf("conns %v", d.conns)
	}
}

func TestLayoutKeepsDetectedSocket(t *testing.T) {
	custom := []string{"/srv/docker/custom.sock"}
	next := Layout{Source: SourceDetected, Sockets: custom, PID: 10}
	d := NewDiscovery(nil)
	changed := 0
	d.SetResolver(func(ctx context.Context) Layout {
		if ctx.Err() != nil {
			t.Error("resolve runs on the caller's canceled context")
		}
		return next
	}, func() { changed++ })
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	steps := []struct {
		name string
		l    Layout
		want []string
	}{
		{"detected", next, custom},
		{"lookup failed with a new pid", Layout{Source: SourceDefault, Sockets: DefaultSockets, PID: 11, Unknown: true}, custom},
		{"no daemon", Layout{Source: SourceDefault, Sockets: DefaultSockets}, custom},
		{"detected again", Layout{Source: SourceDetected, Sockets: custom, PID: 12}, custom},
		{"moved to the default socket", Layout{Source: SourceDefault, Sockets: DefaultSockets, PID: 13}, DefaultSockets},
	}
	for _, s := range steps {
		next = s.l
		d.Refresh()
		if got := d.Layout(ctx); !slices.Equal(got.Sockets, s.want) {
			t.Fatalf("%s: %v", s.name, got.Sockets)
		}
	}
}

func TestParseExecStart(t *testing.T) {
	for _, in := range []string{"", "argv[]= ;", "argv[]=   ;", "{ path=/x ; }"} {
		if _, ok := parseExecStart([]byte(in)); ok {
			t.Errorf("%q parsed", in)
		}
	}
	d, ok := parseExecStart([]byte("{ path=/usr/bin/dockerd ; argv[]=/usr/bin/dockerd -H fd:// --config-file=/etc/d.json ; ignore_errors=no }"))
	if !ok || !slices.Equal(d.Hosts, []string{"fd://"}) || d.ConfigFile != "/etc/d.json" {
		t.Fatalf("%+v %v", d, ok)
	}
}

func TestSweepOnceKeepsTrackedRun(t *testing.T) {
	var removed []string
	old := time.Now().Add(-time.Hour).Unix()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := versionPrefix.ReplaceAllString(r.URL.Path, "")
		w.Header().Set("Api-Version", "1.52")
		switch {
		case path == "/containers/json":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"Id": "tracked", "State": "exited", "Created": old},
				{"Id": "left", "State": "exited", "Created": old},
				{"Id": "young", "State": "exited", "Created": time.Now().Unix()},
				{"Id": "orphan", "Names": []string{"/ingrest-trivy-db"}, "State": "running", "Created": time.Now().Unix()},
				{"Id": "busy", "Names": []string{"/ingrest-other"}, "State": "running", "Created": old},
			})
		case r.Method == http.MethodDelete:
			removed = append(removed, strings.TrimPrefix(path, "/containers/"))
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()
	cli, err := client.New(client.WithHost("tcp://"+strings.TrimPrefix(srv.URL, "http://")), client.WithAPIVersion("1.52"))
	if err != nil {
		t.Fatal(err)
	}
	r := &engineRuntime{cli: cli}
	r.track("tracked", true)
	r.sweepOnce(t.Context(), "")
	if !slices.Equal(removed, []string{"left"}) {
		t.Fatalf("removed %v", removed)
	}
	removed = nil
	r.sweepOnce(t.Context(), "ingrest-trivy-db")
	if !slices.Equal(removed, []string{"left", "orphan"}) {
		t.Fatalf("a running orphan with the wanted name stays: removed %v", removed)
	}
	r.track("tracked", false)
	r.sweepOnce(t.Context(), "")
	if !slices.Contains(removed, "tracked") || slices.Contains(removed, "busy") {
		t.Fatalf("removed %v", removed)
	}
}

func TestHungInfoDoesNotBlockOtherCallers(t *testing.T) {
	cli, err := client.New(client.WithHost("unix://"+hungSocket(t)), client.WithScheme("http"), client.WithAPIVersion("1.52"))
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	r := &engineRuntime{kind: Docker, cli: cli}
	first, stop := context.WithCancel(context.Background())
	defer stop()
	go func() { _, _ = r.Info(first) }()
	time.Sleep(50 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := r.Info(ctx)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("info answered from a hung socket")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second caller waits for the first one behind the lock")
	}
}

func TestUserSocketLinkToAnotherUserClaimsNothing(t *testing.T) {
	run := t.TempDir()
	old := userSocketRe
	userSocketRe = regexp.MustCompile("^" + regexp.QuoteMeta(run) + `/(\d+)/`)
	t.Cleanup(func() { userSocketRe = old })
	a, b := filepath.Join(run, "1001", "docker.sock"), filepath.Join(run, "1002", "docker.sock")
	for _, dir := range []string{filepath.Dir(a), filepath.Dir(b)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", b)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := os.Symlink(b, a); err != nil {
		t.Fatal(err)
	}
	d := NewDiscovery(nil)
	defer d.Close()
	got := d.targets([]string{a, b})
	if len(got) != 1 || got[0].socket != b {
		t.Fatalf("targets %+v", got)
	}
}
