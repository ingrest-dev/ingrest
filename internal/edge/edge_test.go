package edge

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
	"github.com/moby/moby/client"
)

type fakeHost struct {
	files  map[string][]byte
	calls  []string
	active map[string]bool
}

func (h *fakeHost) IPv6() bool { return true }

func (h *fakeHost) ReadFile(path string) ([]byte, error) {
	if b, ok := h.files[path]; ok {
		return b, nil
	}
	return nil, os.ErrNotExist
}

func (h *fakeHost) WriteFile(path string, data []byte, _ os.FileMode) error {
	h.files[path] = data
	return nil
}

func (h *fakeHost) RemoveFile(path string) error {
	delete(h.files, path)
	return nil
}

func (h *fakeHost) Systemctl(_ context.Context, args ...string) error {
	h.calls = append(h.calls, strings.Join(args, " "))
	if h.active == nil {
		h.active = map[string]bool{}
	}
	switch {
	case len(args) == 2 && args[0] == "restart":
		h.active[args[1]] = true
	case len(args) == 3 && args[0] == "disable" && args[1] == "--now":
		h.active[args[2]] = false
	}
	return nil
}

func (h *fakeHost) UnitActive(_ context.Context, unit string) bool { return h.active[unit] }

type fakeContainer struct {
	engine.ContainerState
	spec engine.ContainerSpec
}

type fakeRuntime struct {
	signals    atomic.Int32
	mu         sync.Mutex
	kind       engine.Kind
	api        *client.Client
	images     map[string]bool
	containers map[string]*fakeContainer
	seq        int
	onStart    func(spec engine.ContainerSpec)
	onSignal   func()
	createErr  error
	testExit   int
	testOut    string
	tested     []string
	probeOut   string
	pulled     []string
	pullErr    error
	pullGate   chan struct{}
	tables     map[string]string
	failImages map[string]bool
	startHang  chan struct{}
	onRemove   func()
	startErr   func(spec engine.ContainerSpec) error
}

func newFakeRuntime(kind engine.Kind) *fakeRuntime {
	return &fakeRuntime{kind: kind, images: map[string]bool{}, containers: map[string]*fakeContainer{}}
}

func (f *fakeRuntime) Runtime(_ context.Context, kind engine.Kind) (engine.Runtime, error) {
	if kind != "" && kind != f.kind {
		return nil, engine.ErrNoRuntime
	}
	if f.api != nil {
		return apiRuntime{fakeRuntime: f, cli: f.api}, nil
	}
	return f, nil
}

func (f *fakeRuntime) Kind() engine.Kind { return f.kind }
func (f *fakeRuntime) Name() string      { return string(f.kind) }
func (f *fakeRuntime) User() string      { return "" }
func (f *fakeRuntime) Socket() string    { return "/fake.sock" }
func (f *fakeRuntime) Close() error      { return nil }
func (f *fakeRuntime) Info(context.Context) (engine.Info, error) {
	return engine.Info{Kind: f.kind}, nil
}

func (f *fakeRuntime) ImageExists(_ context.Context, ref string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.images[ref], nil
}

func (f *fakeRuntime) BuildImage(_ context.Context, tag string, dockerfile []byte, _ map[string]string, out io.Writer) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	fmt.Fprintf(out, "build %s\n", dockerfile)
	f.images[tag] = true
	return nil
}

func (f *fakeRuntime) PullImage(_ context.Context, ref string, out io.Writer) (string, error) {
	if f.pullGate != nil {
		<-f.pullGate
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pullErr != nil {
		return "", f.pullErr
	}
	f.pulled = append(f.pulled, ref)
	digest := ref
	if !strings.Contains(ref, "@sha256:") {
		sum := sha256.Sum256([]byte(ref))
		digest = engine.RefRepo(ref) + "@sha256:" + hex.EncodeToString(sum[:])
	}
	fmt.Fprintf(out, "pulled %s\n", digest)
	f.images[digest] = true
	return digest, nil
}

func (f *fakeRuntime) byName(name string) *fakeContainer {
	for _, c := range f.containers {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func (f *fakeRuntime) Container(_ context.Context, name string) (*engine.ContainerState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c := f.byName(name); c != nil {
		st := c.ContainerState
		return &st, nil
	}
	return nil, nil
}

func (f *fakeRuntime) CreateContainer(_ context.Context, spec engine.ContainerSpec) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if spec.Name != "" && f.byName(spec.Name) != nil {
		return "", errors.New("name in use")
	}
	if f.createErr != nil {
		return "", f.createErr
	}
	if err := shellFree(spec); err != nil {
		return "", err
	}
	f.seq++
	id := fmt.Sprintf("c%d", f.seq)
	f.containers[id] = &fakeContainer{ContainerState: engine.ContainerState{ID: id, Name: spec.Name, Image: spec.Image, Labels: spec.Labels}, spec: spec}
	return id, nil
}

func (f *fakeRuntime) StartContainer(ctx context.Context, id string) error {
	f.mu.Lock()
	hang := f.startHang
	f.startHang = nil
	f.mu.Unlock()
	if hang != nil {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-hang:
		}
	}
	f.mu.Lock()
	c := f.containers[id]
	if f.startErr != nil {
		if err := f.startErr(c.spec); err != nil {
			f.mu.Unlock()
			return err
		}
	}
	c.Running = true
	spec := c.spec
	f.mu.Unlock()
	if f.onStart != nil {
		f.onStart(spec)
	}
	return nil
}

func (f *fakeRuntime) StopContainer(_ context.Context, id string, _ time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.containers[id].Running = false
	return nil
}

func (f *fakeRuntime) RemoveContainer(_ context.Context, id string) error {
	f.mu.Lock()
	delete(f.containers, id)
	hook := f.onRemove
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return nil
}

func (f *fakeRuntime) RenameContainer(_ context.Context, id, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.containers[id].Name = name
	return nil
}

func (f *fakeRuntime) SignalContainer(context.Context, string, string) error {
	f.signals.Add(1)
	if f.onSignal != nil {
		f.onSignal()
	} else if f.onStart != nil {
		f.onStart(engine.ContainerSpec{})
	}
	return nil
}

func (f *fakeRuntime) ReadImageFile(_ context.Context, spec engine.ContainerSpec, path string) ([]byte, error) {
	ref := spec.Image
	if spec.Labels[LabelSystem] != "true" {
		return nil, errors.New("an unlabelled container shows up in the user's list")
	}
	if path != tableInImage {
		return nil, fs.ErrNotExist
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if t, ok := f.tables[ref]; ok {
		return []byte(t), nil
	}
	return embeddedTable, nil
}

func shellFree(spec engine.ContainerSpec) error {
	for _, cmd := range [][]string{spec.Cmd, spec.Entrypoint, spec.HealthCmd} {
		if len(cmd) > 0 && cmd[0] != "nginx" {
			return fmt.Errorf("the edge image has no %s: %q", cmd[0], cmd)
		}
	}
	return nil
}

func testNetwork(spec engine.ContainerSpec) error {
	if slices.Contains(spec.Cmd, "-t") && !spec.HostNetwork {
		return fmt.Errorf("config test without host network: listens on host addresses fail: %q", spec.Cmd)
	}
	if slices.Contains(spec.Cmd, "daemon on;") && spec.HostNetwork {
		return fmt.Errorf("probe with host network takes the edge ports: %q", spec.Cmd)
	}
	return nil
}

func (f *fakeRuntime) RunOnce(_ context.Context, spec engine.ContainerSpec) (int, []byte, error) {
	if err := shellFree(spec); err != nil {
		return 0, nil, err
	}
	if err := testNetwork(spec); err != nil {
		return 0, nil, err
	}
	tested := spec.Cmd[len(spec.Cmd)-1]
	if i := slices.Index(spec.Cmd, "-c"); i >= 0 && i+1 < len(spec.Cmd) && slices.Contains(spec.CapAdd, "BPF") {
		if raw, err := os.ReadFile(spec.Cmd[i+1]); err == nil {
			tested = string(raw)
		}
	}
	f.mu.Lock()
	f.tested = append(f.tested, tested)
	probeOut := f.probeOut
	f.mu.Unlock()
	if slices.Contains(spec.CapAdd, "BPF") && probeOut != "" {
		return 1, []byte(probeOut), nil
	}
	if f.failImages[spec.Image] {
		return 1, []byte("nginx: [emerg] unknown directive"), nil
	}
	if f.testExit != 0 {
		out := f.testOut
		if out == "" {
			out = "nginx: [emerg] unknown directive"
		}
		return f.testExit, []byte(out), nil
	}
	return 0, nil, nil
}

type fakeEdge struct {
	healthy    atomic.Bool
	loaded     atomic.Value
	follow     func() string
	certs      atomic.Value
	certStatus atomic.Int32
}

func serveFakeEdge(t *testing.T, socket string) *fakeEdge {
	t.Helper()
	fa := &fakeEdge{}
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !fa.healthy.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if r.URL.Path == "/certs" && r.Method == http.MethodPost {
			body, _ := io.ReadAll(r.Body)
			fa.certs.Store(string(body))
			w.WriteHeader(int(cmp.Or(fa.certStatus.Load(), http.StatusNoContent)))
			return
		}
		if r.URL.Path == "/version" {
			v, _ := fa.loaded.Load().(string)
			if fa.follow != nil {
				v = fa.follow()
			}
			_, _ = io.WriteString(w, v)
			return
		}
		_, _ = io.WriteString(w, "ok\n")
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { srv.Close() })
	return fa
}

func newTestManager(t *testing.T, rt *fakeRuntime) (*Manager, *fakeHost) {
	t.Helper()
	root, err := os.MkdirTemp("", "edge")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	st := storetest.OpenAt(t, filepath.Join(root, "db"))
	run := filepath.Join(root, "r")
	paths := Paths{
		Edge: root, Conf: filepath.Join(root, "conf"), Certs: filepath.Join(root, "certs"), ACME: filepath.Join(root, "acme"),
		Sites: filepath.Join(root, "sites"), GeoIP: filepath.Join(root, "geoip"), Logs: filepath.Join(root, "logs"),
		Cache: filepath.Join(root, "cache"), Run: run, Upstreams: filepath.Join(root, "up"), Listen: filepath.Join(run, "listen"),
		APISocket: filepath.Join(run, "api.sock"),
	}
	if err := os.MkdirAll(run, 0o755); err != nil {
		t.Fatal(err)
	}
	host := &fakeHost{files: map[string][]byte{}}
	m := NewManager(paths, st, rt, host)
	m.timeout = 2 * time.Second
	return m, host
}

func TestRenderConfig(t *testing.T) {
	m, _ := newTestManager(t, newFakeRuntime(engine.Docker))
	files, _, err := m.render(t.Context(), Settings{Modules: []string{"brotli", "modsecurity"}}, Bundle{Files: map[string][]byte{"http.d/a.conf": []byte("x")}})
	if err != nil {
		t.Fatal(err)
	}
	s := string(files[ConfFile])
	dir := m.paths.Conf + "/versions/" + versionToken
	for _, want := range []string{
		"load_module modules/ngx_http_brotli_filter_module.so;",
		"load_module modules/ngx_http_modsecurity_module.so;",
		"location = /version {",
		"return 200 \"" + versionToken + "\";",
		"stub_status;",
		"include " + m.paths.MimeTypes() + ";",
		"listen unix:" + m.paths.APISocket + ";",
		"listen [::]:443 ssl default_server reuseport;",
		"include " + dir + "/http.d/*.conf;",
		"include " + dir + "/stream.d/*.conf;",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q in\n%s", want, s)
		}
	}
	if strings.Count(s, "lua_socket_log_errors off;") != 2 {
		t.Fatalf("socket errors must stay out of the error log in http and stream:\n%s", s)
	}
	if strings.Contains(s, "geoip2") || strings.Contains(s, "ssl_preread on") {
		t.Fatal("unexpected config")
	}
	if string(files["http.d/a.conf"]) != "x" {
		t.Fatal("bundle file missing")
	}

	files, _, err = m.render(t.Context(), Settings{}, Bundle{SNI: true})
	if err != nil {
		t.Fatal(err)
	}
	s = string(files[ConfFile])
	for _, want := range []string{
		"listen unix:" + m.paths.Listen + "/https.sock ssl default_server proxy_protocol;",
		"real_ip_header proxy_protocol;",
		"include " + dir + "/sni.map;",
		"ssl_preread on;",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q in\n%s", want, s)
		}
	}
	if _, ok := files["sni.map"]; !ok {
		t.Fatal("sni.map not created")
	}

	off := Settings{Tuning: DefaultTuning(), Resolver: []string{"1.1.1.1"}}
	off.Tuning.IPv6 = IPv6Off
	files, _, err = m.render(t.Context(), off, Bundle{})
	if err != nil {
		t.Fatal(err)
	}
	if s = string(files[ConfFile]); strings.Contains(s, "[::]") || !strings.Contains(s, "ipv6=off") {
		t.Fatalf("ipv6 off ignored:\n%s", s)
	}
	for _, bad := range []string{"../x.conf", "/etc/passwd", ConfFile} {
		if _, _, err := m.render(t.Context(), Settings{}, Bundle{Files: map[string][]byte{bad: nil}}); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestSettingsValidate(t *testing.T) {
	bad := []Settings{
		{Runtime: "lxc"},
		{Modules: []string{"evil"}},
		{Modules: []string{"njs"}},
	}
	for _, s := range bad {
		if err := s.Validate(); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%+v: %v", s, err)
		}
	}
	ok := Settings{Runtime: engine.Docker, Modules: DefaultModules}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	if engine.RefRepo(Floor.Ref) != ImageRepo || !strings.Contains(Floor.Ref, "@sha256:") || Floor.Version == "" {
		t.Fatal(Floor)
	}
}

func TestDeployDockerWithRollback(t *testing.T) {
	rt := newFakeRuntime(engine.Docker)
	m, host := newTestManager(t, rt)
	fa := serveFakeEdge(t, m.paths.APISocket)
	rt.onStart = func(engine.ContainerSpec) {
		fa.loaded.Store(m.CurrentVersion())
		fa.healthy.Store(true)
	}
	ctx := t.Context()
	var log strings.Builder
	st, err := m.Deploy(ctx, &log, "test")
	if err != nil {
		t.Fatalf("deploy: %v\n%s", err, log.String())
	}
	if st.Runtime != engine.Docker || !rt.images[st.Image] {
		t.Fatalf("state %+v", st)
	}
	first, _ := rt.Container(ctx, ContainerName)
	if first == nil || !first.Running || first.Labels[LabelSystem] != "true" {
		t.Fatalf("container %+v", first)
	}
	if _, err := os.Stat(filepath.Join(m.paths.Conf, "current", ConfFile)); err != nil {
		t.Fatal(err)
	}
	firstVersion := m.CurrentVersion()

	if _, err := m.Deploy(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	if same, _ := rt.Container(ctx, ContainerName); same.ID != first.ID {
		t.Fatal("unchanged deploy recreated the container")
	}

	if err := m.SaveSettings(ctx, Settings{Modules: []string{"brotli"}}); err != nil {
		t.Fatal(err)
	}
	rt.onStart = func(engine.ContainerSpec) { fa.healthy.Store(false) }
	if _, err := m.Deploy(ctx, io.Discard, "test"); err == nil {
		t.Fatal("unhealthy deploy succeeded")
	}
	restored, _ := rt.Container(ctx, ContainerName)
	if restored == nil || restored.ID != first.ID || !restored.Running || len(rt.containers) != 1 {
		t.Fatalf("rollback: %+v, containers %d", restored, len(rt.containers))
	}
	if cur, _ := m.State(ctx); cur.Image != st.Image {
		t.Fatalf("state changed after failed deploy: %+v", cur)
	}

	if m.CurrentVersion() != firstVersion {
		t.Fatal("version changed after failed deploy")
	}
	confPath := filepath.Join(m.paths.Conf, "current", ConfFile)
	good, _ := os.ReadFile(confPath)
	if err := m.SaveSettings(ctx, Settings{Modules: []string{"zstd"}}); err != nil {
		t.Fatal(err)
	}
	rt.testExit = 1
	if _, err := m.Deploy(ctx, io.Discard, "test"); err == nil || !strings.Contains(err.Error(), "unknown directive") {
		t.Fatalf("config test failure: %v", err)
	}
	if err := m.Reload(ctx, "test"); err == nil {
		t.Fatal("reload with failing test succeeded")
	}
	if after, _ := os.ReadFile(confPath); string(after) != string(good) {
		t.Fatal("config not restored after failed deploy")
	}
	rt.testExit = 0

	unit := string(host.files[ProxyUnitPath])
	for _, want := range []string{"edge-proxy --upstream " + rt.Socket() + " --out " + m.paths.DiscoveryFile() + " --sockets " + m.paths.Upstreams + " --socket-gid ", "ReadWritePaths=" + m.paths.Run + " -" + m.paths.Upstreams + "\n"} {
		if !strings.Contains(unit, want) {
			t.Fatalf("proxy unit lacks %q:\n%s", want, unit)
		}
	}
	if tf := string(host.files[TmpfilesPath]); !strings.Contains(tf, "d "+m.paths.Run+" 0755") || !strings.Contains(tf, "d "+m.paths.Listen+" 0750 root "+WorkerUser+" -") || strings.Contains(tf, m.paths.Upstreams) {
		t.Fatalf("tmpfiles: %s", tf)
	}
	if err := m.Remove(ctx); err != nil {
		t.Fatal(err)
	}
	if len(rt.containers) != 0 {
		t.Fatal("container not removed")
	}
	if _, ok := host.files[ProxyUnitPath]; ok {
		t.Fatal("proxy unit kept after remove")
	}
	host.files[m.paths.DetachedReadme()] = []byte("x")
	host.files["/etc/systemd/system/"+RotateTimer] = []byte("x")
	if err := m.reattach(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := host.files["/etc/systemd/system/"+RotateTimer]; ok {
		t.Fatal("rotate timer kept after reattach")
	}
	if _, ok := host.files[m.paths.DetachedReadme()]; ok {
		t.Fatal("detached readme kept after reattach")
	}
	if st, _ := m.State(ctx); st != nil {
		t.Fatal("state not cleared")
	}
}

func TestApply(t *testing.T) {
	rt := newFakeRuntime(engine.Docker)
	m, _ := newTestManager(t, rt)
	fa := serveFakeEdge(t, m.paths.APISocket)
	rt.onStart = func(engine.ContainerSpec) {
		fa.loaded.Store(m.CurrentVersion())
		fa.healthy.Store(true)
	}
	ctx := t.Context()
	bundle := Bundle{Files: map[string][]byte{"http.d/a.conf": []byte("server {\n}\n")}}
	m.SetSource(func(context.Context) (Bundle, []byte, error) { return bundle, []byte(`[]`), nil })
	if _, err := m.Deploy(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	v1 := m.CurrentVersion()
	if !strings.HasSuffix(rt.tested[len(rt.tested)-1], "/versions/"+v1+"/"+ConfFile) {
		t.Fatalf("tested %v", rt.tested)
	}
	data, err := os.ReadFile(filepath.Join(m.paths.Conf, "current", ConfFile))
	if err != nil || !strings.Contains(string(data), "/versions/"+v1+"/http.d/*.conf") {
		t.Fatalf("materialized config: %v\n%s", err, data)
	}

	committed := 0
	commit := func(context.Context, *db.Queries) error { committed++; return nil }
	next := Bundle{Files: map[string][]byte{"http.d/a.conf": []byte("server {\n    # field: domains\n    bad;\n}\n")}}
	if diff, err := m.DryRun(ctx, next); err != nil || !strings.Contains(diff, "+    bad;") {
		t.Fatalf("dry run: %v\n%s", err, diff)
	}
	if m.CurrentVersion() != v1 {
		t.Fatal("dry run changed version")
	}

	rt.testExit = 1
	if _, err := m.Apply(ctx, next, Meta{Actor: "test"}, commit); err == nil || committed != 0 {
		t.Fatal("failed test applied")
	}
	rt.testExit = 0

	res, err := m.Apply(ctx, next, Meta{Actor: "test", Message: "edit"}, commit)
	if err != nil || !res.Changed || committed != 1 || m.CurrentVersion() != res.ID {
		t.Fatalf("apply: %+v %v", res, err)
	}
	if !strings.Contains(res.Diff, "+    bad;") {
		t.Fatal(res.Diff)
	}
	same, err := m.Apply(ctx, next, Meta{Actor: "test"}, commit)
	if err != nil || same.Changed || same.ID != res.ID || committed != 2 {
		t.Fatalf("unchanged apply: %+v %v", same, err)
	}

	rt.onStart = func(engine.ContainerSpec) { fa.healthy.Store(false) }
	broken := Bundle{Files: map[string][]byte{"http.d/b.conf": []byte("x")}}
	if _, err := m.Apply(ctx, broken, Meta{Actor: "test"}, commit); !errors.Is(err, ErrActivation) || committed != 2 {
		t.Fatalf("activation failure: %v", err)
	}
	if m.CurrentVersion() != res.ID {
		t.Fatal("symlink not rolled back")
	}
	rt.onStart = func(engine.ContainerSpec) {
		fa.loaded.Store(m.CurrentVersion())
		fa.healthy.Store(true)
	}
	errCommit := errors.New("commit failed")
	if _, err := m.Apply(ctx, broken, Meta{Actor: "test"}, func(context.Context, *db.Queries) error { return errCommit }); !errors.Is(err, errCommit) {
		t.Fatalf("commit failure: %v", err)
	}
	if m.CurrentVersion() != res.ID {
		t.Fatal("symlink not rolled back after commit failure")
	}
	versions, err := m.Versions(ctx, "", 10)
	if err != nil || len(versions) != 4 || versions[0].Status != StatusRollback || versions[1].Status != StatusRollback || versions[2].ID != res.ID {
		t.Fatalf("versions %+v %v", versions, err)
	}
	v, err := m.Version(ctx, res.ID)
	if err != nil || v.Actor != "test" || v.Message != "edit" || !strings.Contains(v.Files, "bad;") {
		t.Fatalf("version %+v %v", v, err)
	}

	hooked := 0
	hook := Bundle{Files: next.Files, Commit: func(context.Context, *db.Queries) error { hooked++; return nil }}
	if _, err := m.DryRun(ctx, hook); err != nil || hooked != 0 {
		t.Fatalf("dry run ran the bundle commit: %v", err)
	}
	rt.testExit = 1
	if _, err := m.Apply(ctx, Bundle{Files: broken.Files, Commit: hook.Commit}, Meta{Actor: "test"}, nil); err == nil || hooked != 0 {
		t.Fatalf("failed apply ran the bundle commit: %v", err)
	}
	rt.testExit = 0
	if err := m.Refresh(ctx, Meta{Actor: "test"}); err != nil {
		t.Fatal(err)
	}
	m.SetSource(func(context.Context) (Bundle, []byte, error) { return hook, []byte(`[]`), nil })
	if err := m.Refresh(ctx, Meta{Actor: "test"}); err != nil || hooked != 1 {
		t.Fatalf("refresh did not run the bundle commit: %v %d", err, hooked)
	}
}

func TestTestError(t *testing.T) {
	m, _ := newTestManager(t, newFakeRuntime(engine.Docker))
	if err := m.prepare(); err != nil {
		t.Fatal(err)
	}
	conf := "server {\n    # field: locations.0.path\n    location x {\n    # field: headers\n    bad;\n}\n"
	if err := m.materialize("v1", map[string][]byte{"http.d/s.conf": []byte(conf)}); err != nil {
		t.Fatal(err)
	}
	te := m.testError("v1", "2026/10/22 17:02:23 [notice] 1#1: creating implicit client block\n2026/10/22 17:02:23 [emerg] 1#1: unknown directive \"bad\" in "+m.versionPath("v1")+"/http.d/s.conf:7\nnginx: [emerg] unknown directive \"bad\" in "+m.versionPath("v1")+"/http.d/s.conf:7\nnginx: configuration file test failed")
	if te.File != "http.d/s.conf" || te.Line != 5 || te.Output != `unknown directive "bad" in http.d/s.conf:5` {
		t.Fatalf("%+v", te)
	}
	te = m.testError("v1", "nginx: [emerg] unknown directive \"bad\" in /etc/nginx/x.conf:7")
	if te.File != "" || te.Output != `unknown directive "bad" in /etc/nginx/x.conf:7` {
		t.Fatalf("%+v", te)
	}
	te = m.testError("v1", "nginx: [warn] dup in /etc/nginx/x.conf:2\nnginx: [emerg] unknown directive \"bad\" in "+m.versionPath("v1")+"/http.d/s.conf:7")
	if te.File != "http.d/s.conf" || te.Line != 5 || te.Output != `unknown directive "bad" in http.d/s.conf:5` {
		t.Fatalf("%+v", te)
	}
}

func TestUpdateSettingsAppliesModules(t *testing.T) {
	rt := newFakeRuntime(engine.Docker)
	m, _ := newTestManager(t, rt)
	fa := serveFakeEdge(t, m.paths.APISocket)
	rt.onStart = func(engine.ContainerSpec) {
		fa.loaded.Store(m.CurrentVersion())
		fa.healthy.Store(true)
	}
	ctx := t.Context()
	var seen []string
	m.SetSource(func(ctx context.Context) (Bundle, []byte, error) {
		s, err := m.Settings(ctx)
		seen = s.Modules
		return Bundle{}, []byte(`[]`), err
	})
	if _, _, err := m.UpdateSettings(ctx, func(s *Settings) { s.Modules = []string{"brotli"} }, Meta{Actor: "test"}); err != nil {
		t.Fatal(err)
	}
	if m.CurrentVersion() != "" {
		t.Fatal("applied before deploy")
	}
	if _, err := m.Deploy(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	v1 := m.CurrentVersion()
	if _, _, err := m.UpdateSettings(ctx, func(s *Settings) { s.Modules = []string{"modsecurity", "brotli"} }, Meta{Actor: "test", Message: "web server modules"}); err != nil {
		t.Fatal(err)
	}
	v2 := m.CurrentVersion()
	data, err := os.ReadFile(filepath.Join(m.paths.Conf, "current", ConfFile))
	if err != nil || v2 == v1 || !strings.Contains(string(data), "ngx_http_modsecurity_module.so") {
		t.Fatalf("modules not applied: %v %s", err, data)
	}
	if !slices.Equal(seen, []string{"brotli", "modsecurity"}) {
		t.Fatalf("bundle rendered with modules %v", seen)
	}
	if _, _, err := m.UpdateSettings(ctx, func(s *Settings) { s.Runtime, s.Modules = engine.Docker, []string{"modsecurity", "brotli"} }, Meta{Actor: "test"}); err != nil {
		t.Fatal(err)
	}
	s, err := m.Settings(ctx)
	if err != nil || m.CurrentVersion() != v2 || s.Runtime != engine.Docker {
		t.Fatalf("runtime change: %+v %v", s, err)
	}
	if err := m.save(ctx, settingsKey, Settings{Modules: []string{"njs", "brotli", "headers-more"}}); err != nil {
		t.Fatal(err)
	}
	if s, err = m.Settings(ctx); err != nil || !slices.Equal(s.Modules, []string{"brotli"}) {
		t.Fatalf("unknown modules kept: %+v %v", s, err)
	}
}

func TestWorkerAccounts(t *testing.T) {
	m, _ := newTestManager(t, newFakeRuntime(engine.Docker))
	m.workerIDs = &worker{uid: 990, gid: 991}
	if err := m.prepare(); err != nil {
		t.Fatal(err)
	}
	passwd, err := os.ReadFile(m.paths.passwdFile())
	if err != nil || !strings.Contains(string(passwd), "edge:x:990:991:") {
		t.Fatalf("passwd %s %v", passwd, err)
	}
	group, err := os.ReadFile(m.paths.groupFile())
	if err != nil || !strings.Contains(string(group), "edge:x:991:") {
		t.Fatalf("group %s %v", group, err)
	}
	for _, def := range []string{"\nnobody:x:65534:", "\nnogroup:x:65534:"} {
		if !strings.Contains(string(group), def) {
			t.Fatalf("group lacks %q, the default worker group of an edge image: %s", def, group)
		}
	}
	spec := m.containerSpec("img", EdgeTuning{}, false)
	mounted := map[string]string{}
	for _, mt := range spec.Mounts {
		mounted[mt.Target] = mt.Source
	}
	if mounted["/etc/passwd"] != m.paths.passwdFile() || mounted["/etc/group"] != m.paths.groupFile() || m.WorkerGID() != 991 {
		t.Fatalf("mounts %v", mounted)
	}
}

func TestPathsForEdge(t *testing.T) {
	p := PathsFor(config.Default())
	want := map[string]string{
		p.Conf: "/opt/ingrest/edge/conf", p.Certs: "/opt/ingrest/edge/certs", p.ACME: "/opt/ingrest/edge/acme",
		p.GeoIP: "/opt/ingrest/edge/geoip", p.Logs: "/opt/ingrest/edge/logs", p.Cache: "/opt/ingrest/edge/cache",
		p.DetachedBin(): "/opt/ingrest/edge/bin", p.DetachedReadme(): "/opt/ingrest/edge/README.txt",
		p.Run: "/run/ingrest-edge", p.Upstreams: "/run/ingrest/upstreams", p.Sites: "/srv/sites",
	}
	for got, w := range want {
		if got != w {
			t.Errorf("got %s, want %s", got, w)
		}
	}
	if len(want) != 11 {
		t.Fatalf("paths collide: %v", want)
	}
}

func TestParseStubStatus(t *testing.T) {
	c, err := parseStubStatus("Active connections: 12 \nserver accepts handled requests\n 100 98 400 \nReading: 1 Writing: 3 Waiting: 8 \n")
	if err != nil || *c != (EdgeConnections{Accepted: 100, Dropped: 2, Active: 4, Idle: 8}) {
		t.Fatalf("%+v %v", c, err)
	}
	if _, err := parseStubStatus("nope"); err == nil {
		t.Fatal("garbage parsed")
	}
}

func TestRefreshCerts(t *testing.T) {
	rt := newFakeRuntime(engine.Docker)
	m, _ := newTestManager(t, rt)
	fa := serveFakeEdge(t, m.paths.APISocket)
	rt.onStart = func(engine.ContainerSpec) {
		fa.loaded.Store(m.CurrentVersion())
		fa.healthy.Store(true)
	}
	ctx := t.Context()
	bundle := Bundle{Files: map[string][]byte{"http.d/a.conf": []byte("server {\n}\n")}}
	m.SetSource(func(context.Context) (Bundle, []byte, error) { return bundle, []byte(`[]`), nil })
	if _, err := m.Deploy(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	v := m.CurrentVersion()
	pems := map[string]CertPEM{"c1": {Chain: "CHAIN", Key: "KEY"}}
	before := rt.signals.Load()
	if err := m.RefreshCerts(ctx, Meta{Actor: "test"}, pems); err != nil {
		t.Fatal(err)
	}
	if got, _ := fa.certs.Load().(string); got != `{"c1":{"chain":"CHAIN","key":"KEY"}}` || rt.signals.Load() != before || m.CurrentVersion() != v {
		t.Fatalf("push %q, signals %d -> %d", got, before, rt.signals.Load())
	}

	fa.certStatus.Store(http.StatusInsufficientStorage)
	if err := m.RefreshCerts(ctx, Meta{Actor: "test"}, pems); err != nil || rt.signals.Load() != before+1 {
		t.Fatalf("fallback reload: %v, signals %d", err, rt.signals.Load())
	}

	fa.certs.Store("")
	bundle = Bundle{Files: map[string][]byte{"http.d/a.conf": []byte("server {\n    listen 443 ssl;\n}\n")}}
	if err := m.RefreshCerts(ctx, Meta{Actor: "test"}, pems); err != nil {
		t.Fatal(err)
	}
	if got, _ := fa.certs.Load().(string); got != "" || m.CurrentVersion() == v {
		t.Fatalf("changed config pushed %q or not applied", got)
	}
}

func TestRepairKeepsImageOfLostContainer(t *testing.T) {
	rt := newFakeRuntime(engine.Docker)
	m, _ := newTestManager(t, rt)
	fa := serveFakeEdge(t, m.paths.APISocket)
	rt.onStart = func(engine.ContainerSpec) {
		fa.loaded.Store(m.CurrentVersion())
		fa.healthy.Store(true)
	}
	if _, err := m.Deploy(t.Context(), io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	var kept strings.Builder
	if _, err := m.Repair(t.Context(), &kept, "test"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(kept.String(), "image stays") || !strings.Contains(kept.String(), "nothing to repair") {
		t.Fatalf("a healthy container was rebuilt: %s", kept.String())
	}
	rt.mu.Lock()
	delete(rt.containers, rt.byName(ContainerName).ID)
	rt.mu.Unlock()
	var lost strings.Builder
	if _, err := m.Repair(t.Context(), &lost, "test"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(lost.String(), "image stays") {
		t.Fatalf("log: %s", lost.String())
	}
	if c, err := rt.Container(t.Context(), ContainerName); err != nil || c == nil {
		t.Fatalf("no container after the repair: %v %v", c, err)
	}
}

func TestWorkersCanReopenLogs(t *testing.T) {
	groups, _ := os.Getgroups()
	gid := -1
	for _, g := range groups {
		if g != os.Getgid() {
			gid = g
		}
	}
	if gid < 0 {
		t.Skip("needs a supplementary group")
	}
	m, _ := newTestManager(t, newFakeRuntime(engine.Docker))
	m.workerIDs = &worker{uid: os.Getuid(), gid: gid}
	for range 2 {
		if err := m.prepare(); err != nil {
			t.Fatal(err)
		}
		for _, d := range []string{m.paths.Logs, filepath.Join(m.paths.Logs, "sites")} {
			info, err := os.Stat(d)
			if err != nil {
				t.Fatal(err)
			}
			st := info.Sys().(*syscall.Stat_t)
			if int(st.Gid) != gid || info.Mode().Perm()&0o050 != 0o050 {
				t.Fatalf("%s: group %d mode %v, workers cannot open log files after a rotation", d, st.Gid, info.Mode().Perm())
			}
		}
	}
}

func TestQUICKeySurvivesReloads(t *testing.T) {
	m, _ := newTestManager(t, newFakeRuntime(engine.Docker))
	key := filepath.Join(m.paths.Certs, defaultCertDir, "quic.key")
	render := func(quic bool) string {
		t.Helper()
		var sites []string
		if quic {
			sites = []string{"a"}
		}
		s := Settings{Tuning: DefaultTuning()}
		s.Tuning.QUIC = true
		conf, err := m.renderConf(s, Bundle{QUIC: sites})
		if err != nil {
			t.Fatal(err)
		}
		if err := m.ensureKeys(s, Bundle{QUIC: sites}); err != nil {
			t.Fatal(err)
		}
		return conf
	}
	if conf := render(false); strings.Contains(conf, "quic_host_key") {
		t.Fatal("quic_host_key without QUIC sites")
	}
	s := Settings{Tuning: DefaultTuning()}
	s.Tuning.QUIC = true
	if _, err := m.renderConf(s, Bundle{QUIC: []string{"a"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(key); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("rendering alone (dry runs, GET /webserver/conf) must not write the key: %v", err)
	}
	if !strings.Contains(render(true), "\n    quic_host_key "+key+";\n") {
		t.Fatal("QUIC sites without a fixed host key: every reload drops the stateless reset key, so clients of the old workers hang")
	}
	first, err := os.ReadFile(key)
	if err != nil || len(first) != 32 {
		t.Fatalf("key %d bytes, %v", len(first), err)
	}
	if st, _ := os.Stat(key); st.Mode().Perm() != 0o600 {
		t.Fatalf("key mode %v", st.Mode().Perm())
	}
	for range 3 {
		render(true)
	}
	if again, _ := os.ReadFile(key); !bytes.Equal(first, again) {
		t.Fatal("host key changed between renders")
	}
}

func TestBPFProbeWritesOnlyTmp(t *testing.T) {
	conf := bpfProbeConf("/c.pem", "/k.pem")
	for _, want := range []string{"user edge;", "pid /tmp/", "access_log off;", "client_body_temp_path /tmp/", "proxy_temp_path /tmp/", "fastcgi_temp_path /tmp/", "uwsgi_temp_path /tmp/", "scgi_temp_path /tmp/"} {
		if !strings.Contains(conf, want) {
			t.Errorf("probe config has no %q: an image with other compiled defaults fails (read-only root, accounts from the panel)", want)
		}
	}
}

func TestListenDirIsNotWorldReachable(t *testing.T) {
	run := t.TempDir()
	p := Paths{Run: run, Listen: filepath.Join(run, "listen"), Upstreams: filepath.Join(run, "up"), APISocket: filepath.Join(run, "api", "api.sock")}
	if err := ensureDirs(p.RuntimeDirs(), os.Getgid()); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p.Listen)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0o007 != 0 {
		t.Fatalf("listen dir mode %v: local users could reach the PROXY protocol sockets", fi.Mode().Perm())
	}
}

func TestRuntimeDirsIgnorePlantedLinks(t *testing.T) {
	run, outside := t.TempDir(), t.TempDir()
	if err := os.Chmod(outside, 0o711); err != nil {
		t.Fatal(err)
	}
	p := Paths{Run: run, Listen: filepath.Join(run, "listen"), Panel: filepath.Join(run, "panel"), Upstreams: filepath.Join(run, "up"), APISocket: filepath.Join(run, "api", "api.sock")}
	for _, d := range []string{p.Listen, p.BansDir()} {
		if err := os.Symlink(outside, d); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(p.Panel, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ensureDirs(p.RuntimeDirs(), os.Getgid()); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(outside); err != nil || fi.Mode().Perm() != 0o711 {
		t.Fatalf("a link planted in the run dir changed %s: %v %v", outside, fi, err)
	}
	for _, d := range p.RuntimeDirs() {
		fi, err := os.Lstat(d.Path)
		if err != nil || !fi.IsDir() || fi.Mode().Perm() != d.Mode {
			t.Fatalf("%s must be a real directory with mode %v: %v %v", d.Path, d.Mode, fi, err)
		}
	}
}

func TestConfigHistoryIsBounded(t *testing.T) {
	m, _ := newTestManager(t, &fakeRuntime{})
	ctx := t.Context()
	var ids []string
	for range keepRecords + 5 {
		id := uuid.Must(uuid.NewV7()).String()
		ids = append(ids, id)
		if err := m.record(ctx, m.st.Q, id, StatusApplied, Meta{Actor: "t", Message: "stub"}, map[string][]byte{ConfFile: []byte(id)}, ""); err != nil {
			t.Fatal(err)
		}
	}
	m.prune(ctx, ids[0])
	rows, err := m.Versions(ctx, "", keepRecords*2)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != keepRecords+1 || rows[0].ID != ids[len(ids)-1] || rows[len(rows)-1].ID != ids[0] {
		t.Fatalf("%d rows kept, want the newest %d and the current one", len(rows), keepRecords)
	}
}

func TestPruneDropsStaleStaging(t *testing.T) {
	m, _ := newTestManager(t, &fakeRuntime{})
	root := filepath.Join(m.paths.Conf, versionsDir)
	old, young := filepath.Join(root, ".staging-old"), filepath.Join(root, ".staging-young")
	for _, d := range []string{old, young} {
		if err := os.MkdirAll(filepath.Join(d, "http.d"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-stagingStale - time.Minute)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	m.prune(t.Context(), "")
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("a staging folder left by a crash stays: %v", err)
	}
	if _, err := os.Stat(young); err != nil {
		t.Fatalf("a staging folder of a running apply was removed: %v", err)
	}
}

func TestEdgeWritesOnlyLogsCacheAndItsRunDir(t *testing.T) {
	m, _ := newTestManager(t, &fakeRuntime{})
	spec := m.containerSpec("img", EdgeTuning{}, false)
	for _, mt := range spec.Mounts {
		writable := mt.Source == m.paths.Logs || mt.Source == m.paths.Cache || mt.Source == m.paths.Run
		if !mt.ReadOnly && !writable {
			t.Errorf("%s is writable in the edge: a worker could swap the sockets or files there", mt.Source)
		}
	}
}

func TestStalePreviousAndRestartingEdge(t *testing.T) {
	rt := newFakeRuntime(engine.Docker)
	m, _ := newTestManager(t, rt)
	fa := serveFakeEdge(t, m.paths.APISocket)
	rt.onStart = func(engine.ContainerSpec) {
		fa.loaded.Store(m.CurrentVersion())
		fa.healthy.Store(true)
	}
	ctx := t.Context()
	if _, err := m.Deploy(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	plant := func() {
		rt.mu.Lock()
		rt.containers["stale"] = &fakeContainer{ContainerState: engine.ContainerState{ID: "stale", Name: prevName, Running: true}}
		rt.mu.Unlock()
	}

	plant()
	if _, err := m.Deploy(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	if c, _ := rt.Container(ctx, prevName); c != nil {
		t.Fatal("an unchanged deploy kept a stale previous container")
	}

	plant()
	if down, err := m.restartIfDown(ctx); down || err != nil {
		t.Fatalf("watchdog on a running edge: %v %v", down, err)
	}
	if c, _ := rt.Container(ctx, prevName); c != nil {
		t.Fatal("the watchdog kept a stale previous container")
	}

	cur, _ := rt.Container(ctx, ContainerName)
	rt.mu.Lock()
	rt.containers[cur.ID].Status = "restarting"
	rt.mu.Unlock()
	if down, err := m.restartIfDown(ctx); !down || err == nil {
		t.Fatalf("a crash looping edge counts as up: %v %v", down, err)
	}
	if _, err := m.Deploy(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	if now, _ := rt.Container(ctx, ContainerName); now.ID == cur.ID || now.Status == "restarting" {
		t.Fatal("a deploy only reloaded a crash looping edge")
	}
	committed := m.CurrentVersion()
	for _, created := range []bool{false, true} {
		staged := fmt.Sprintf("staged-by-a-cut-switch-%v", created)
		if err := m.materialize(staged, map[string][]byte{ConfFile: []byte("unknown_directive on;")}); err != nil {
			t.Fatal(err)
		}
		if err := m.activate(staged); err != nil {
			t.Fatal(err)
		}
		live, _ := rt.Container(ctx, ContainerName)
		rt.mu.Lock()
		rt.containers[live.ID].Name, rt.containers[live.ID].Running = prevName, false
		if created {
			rt.containers["half"] = &fakeContainer{ContainerState: engine.ContainerState{ID: "half", Name: ContainerName, Image: "ghcr.io/ingrest-dev/edge@sha256:new"}}
		}
		rt.mu.Unlock()
		if down, err := m.restartIfDown(ctx); !down || err != nil {
			t.Fatalf("created %v: an image switch cut by a crash: %v %v", created, down, err)
		}
		if now, _ := rt.Container(ctx, ContainerName); now == nil || now.ID != live.ID || !now.Running {
			t.Fatalf("created %v: the previous container is not back: %+v", created, now)
		}
		if c, _ := rt.Container(ctx, prevName); c != nil {
			t.Fatalf("created %v: %s left", created, prevName)
		}
		if got := m.CurrentVersion(); got != committed {
			t.Fatalf("created %v: the previous container runs configuration %s, want the committed %s", created, got, committed)
		}
	}
}
