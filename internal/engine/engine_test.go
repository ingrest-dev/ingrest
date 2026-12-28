package engine

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

var versionPrefix = regexp.MustCompile(`^/v[0-9.]+`)

func fakeEngine(t *testing.T, platform string) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "eng")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "e.sock")
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	serveEngine(t, ln, platform)
	return sock
}

func serveEngine(t *testing.T, ln net.Listener, platform string) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Api-Version", "1.41")
		w.Header().Set("Content-Type", "application/json")
		switch versionPrefix.ReplaceAllString(r.URL.Path, "") {
		case "/_ping":
			_, _ = io.WriteString(w, "OK")
		case "/version":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Platform": map[string]string{"Name": platform}, "Components": components(platform), "Version": "5.4.0", "ApiVersion": "1.41", "MinAPIVersion": "1.24", "Os": "linux", "Arch": "amd64",
			})
		case "/info":
			_ = json.NewEncoder(w).Encode(map[string]any{"Containers": 3, "ContainersRunning": 2, "Images": 5})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"path": r.URL.Path, "query": r.URL.RawQuery, "Config": map[string]any{"Env": []string{"SECRET=1"}, "Image": "x"}})
		}
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { srv.Close() })
}

func components(platform string) []map[string]string {
	if !strings.HasPrefix(platform, "Docker") {
		return nil
	}
	return []map[string]string{{"Name": "Engine", "Version": "29.9.2"}}
}

func TestConnectDetectsKind(t *testing.T) {
	if _, err := Connect(t.Context(), fakeEngine(t, "Other Engine")); err == nil {
		t.Fatal("non-Docker socket accepted")
	}
	for platform, want := range map[string]Kind{"Docker Engine - Community": Docker} {
		rt, err := Connect(t.Context(), fakeEngine(t, platform))
		if err != nil {
			t.Fatal(err)
		}
		if rt.Kind() != want {
			t.Fatalf("%s: kind %s", platform, rt.Kind())
		}
		info, err := rt.Info(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if info.Version != "5.4.0" || info.Containers != 3 || info.ContainersRunning != 2 || info.Images != 5 || info.APIVersion != "1.41" {
			t.Fatalf("info %+v", info)
		}
		rt.Close()
	}
}

func TestDiscovery(t *testing.T) {
	sock := fakeEngine(t, "Docker Engine - Community")
	link := filepath.Join(filepath.Dir(sock), "docker.sock")
	if err := os.Symlink(sock, link); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(t.TempDir(), "stale.sock")
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", stale)
	if err != nil {
		t.Fatal(err)
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = l.Close()
	d := NewDiscovery([]string{filepath.Join(t.TempDir(), "missing.sock"), stale, link, sock})
	defer d.Close()
	list, failed := d.Runtimes(t.Context())
	if len(list) != 1 || len(failed) != 0 {
		t.Fatalf("runtimes %d failed %v", len(list), failed)
	}
	if rt, err := d.Runtime(t.Context(), Docker); err != nil || rt.Socket() != link {
		t.Fatalf("docker: %v", err)
	}
}

type namedRuntime struct {
	Runtime
	user string
}

func (r namedRuntime) User() string { return r.user }

func TestDiscoveryDropsRuntimeOfReusedUID(t *testing.T) {
	d := NewDiscovery(nil)
	if d.keep(t.Context(), namedRuntime{user: "old"}, target{"/nonexistent.sock", "/nonexistent.sock"}) {
		t.Fatal("entry of another user must go")
	}
}

func TestIsSocket(t *testing.T) {
	for path, want := range map[string]bool{
		"/var/run/docker.sock":       true,
		"/run/docker.sock":           true,
		"/run/user/1000/docker.sock": true,
		"/run/user/1000/pulse":       false,
		"/run/user/0/docker.sock":    false,
		"/srv/docker.sock":           false,
	} {
		if IsSocket(path) != want {
			t.Errorf("%s: want %v", path, want)
		}
	}
}

func TestRuntimeNames(t *testing.T) {
	if RuntimeName(Docker, "") != "docker" || RuntimeName(Docker, "alice") != "docker@alice" {
		t.Error("names")
	}
	if UserOf("docker@alice") != "alice" || UserOf("docker") != "" {
		t.Error("parse")
	}
	if socketUser("/run/docker.sock") != "" || socketUser("/run/user/0/docker.sock") != "root" || UserSocket(1002) != "/run/user/1002/docker.sock" {
		t.Error("socket user")
	}
}

func TestDiscoveryNoEmptyConnections(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "p.sock")
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	var mu sync.Mutex
	idle := map[net.Conn]bool{}
	empty := 0
	srv := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Api-Version", "1.41")
		if strings.HasSuffix(r.URL.Path, "/version") {
			_ = json.NewEncoder(w).Encode(map[string]any{"Platform": map[string]string{"Name": "Docker Engine - Community"}, "Components": components("Docker Engine - Community"), "ApiVersion": "1.41"})
			return
		}
		_, _ = io.WriteString(w, "OK")
	}), ConnState: func(c net.Conn, s http.ConnState) {
		mu.Lock()
		defer mu.Unlock()
		switch s {
		case http.StateIdle:
			idle[c] = true
		case http.StateClosed:
			if !idle[c] {
				empty++
			}
		}
	}}
	go func() { _ = srv.Serve(ln) }()
	d := NewDiscovery([]string{sock})
	defer d.Close()
	for range 3 {
		if list, _ := d.Runtimes(t.Context()); len(list) != 1 {
			t.Fatalf("runtimes %d", len(list))
		}
	}
	d.alive[sock] = time.Time{}
	if list, _ := d.Runtimes(t.Context()); len(list) != 1 {
		t.Fatalf("runtimes after ping %d", len(list))
	}
	_ = srv.Close()
	mu.Lock()
	got := empty
	mu.Unlock()
	if got != 0 {
		t.Fatalf("%d connections closed before they went idle", got)
	}
	d.alive[sock] = time.Time{}
	if list, _ := d.Runtimes(t.Context()); len(list) != 0 {
		t.Fatalf("stopped runtime still listed")
	}
}

func TestDialPeerUID(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "api.sock")
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	if c, err := dialAs(sock, os.Getuid())(t.Context(), "", ""); err != nil {
		t.Fatalf("own socket: %v", err)
	} else {
		_ = c.Close()
	}
	if _, err := dialAs(sock, os.Getuid()+1001)(t.Context(), "", ""); err == nil {
		t.Fatal("socket of another uid accepted")
	}
}

func TestSocketOwner(t *testing.T) {
	for sock, want := range map[string]int{"/run/docker.sock": 0, "/run/user/1002/docker.sock": 1002, "/run/user/0/docker.sock": -1} {
		if got := SocketOwner(sock); got != want {
			t.Errorf("%s: %d, want %d", sock, got, want)
		}
	}
}

func TestCappedOutput(t *testing.T) {
	c := &capped{}
	chunk := make([]byte, 1<<20)
	for range 10 {
		if n, err := c.Write(chunk); err != nil || n != len(chunk) {
			t.Fatal(n, err)
		}
	}
	if c.Len() != maxOutput {
		t.Fatalf("kept %d bytes", c.Len())
	}
}
