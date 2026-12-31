package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

type fakeVolume struct {
	dir    string
	labels map[string]string
}

type fakeBox struct {
	name, image  string
	running      bool
	restarting   bool
	restarts     int
	logs         string
	created      bool
	stop         *int
	ip           string
	labels       map[string]string
	mounts       []mount.Mount
	stopSignal   string
	stoppedWith  string
	stoppedAfter string
	cmd          []string
	bindings     map[string][]struct{ HostIP, HostPort string }
}

type dockerFake struct {
	mu         sync.Mutex
	t          *testing.T
	root       string
	volumes    map[string]*fakeVolume
	boxes      map[string]*fakeBox
	fail       map[string]bool
	once       map[string]bool
	removedVol []string
	removedBox []string
	helperGone []string
	inspects   map[string]int
	cli        *client.Client
	onStart    func(name string)
	onInspect  func(b *fakeBox)
	onCall     func(method, path string)
	inflight   atomic.Int64
}

func newDockerFake(t *testing.T) *dockerFake {
	t.Helper()
	d := &dockerFake{t: t, root: t.TempDir(), volumes: map[string]*fakeVolume{}, boxes: map[string]*fakeBox{}, fail: map[string]bool{}}
	srv := httptest.NewServer(http.HandlerFunc(d.serve))
	t.Cleanup(srv.Close)
	cli, err := client.New(client.WithHost("tcp://"+strings.TrimPrefix(srv.URL, "http://")), client.WithAPIVersion("1.52"))
	if err != nil {
		t.Fatal(err)
	}
	d.cli = cli
	return d
}

func (d *dockerFake) volume(name, owner string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.addVolume(name, map[string]string{labelPG: owner})
}

func (d *dockerFake) addVolume(name string, labels map[string]string) string {
	dir := filepath.Join(d.root, name)
	if v, ok := d.volumes[name]; ok {
		return v.dir
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		d.t.Fatal(err)
	}
	d.volumes[name] = &fakeVolume{dir: dir, labels: labels}
	return dir
}

func (d *dockerFake) settle() {
	d.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for d.inflight.Load() != 0 {
		if time.Now().After(deadline) {
			d.t.Fatal("docker requests still running")
		}
		time.Sleep(time.Millisecond)
	}
}

func (d *dockerFake) serve(w http.ResponseWriter, r *http.Request) {
	d.inflight.Add(1)
	defer d.inflight.Add(-1)
	if d.onCall != nil {
		d.onCall(r.Method, r.URL.Path)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	path := r.URL.Path
	if _, rest, ok := strings.Cut(strings.TrimPrefix(path, "/"), "/"); ok && strings.HasPrefix(path, "/v1") {
		path = "/" + rest
	}
	missing := func() { w.WriteHeader(http.StatusNotFound); _, _ = io.WriteString(w, `{"message":"no such object"}`) }
	boom := func(op string) bool {
		if d.fail[op] || d.once[op] {
			delete(d.once, op)
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"message":"injected `+op+`"}`)
			return true
		}
		return false
	}
	reply := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	name := path[strings.LastIndex(path, "/")+1:]
	switch {
	case r.Method == http.MethodPost && path == "/volumes/create":
		if boom("volume_create") {
			return
		}
		var in struct {
			Name   string
			Labels map[string]string
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		dir := d.addVolume(in.Name, in.Labels)
		reply(http.StatusCreated, map[string]any{"Name": in.Name, "Mountpoint": dir, "Labels": d.volumes[in.Name].labels})
	case strings.HasPrefix(path, "/volumes/") && r.Method == http.MethodGet:
		v, ok := d.volumes[name]
		if !ok {
			missing()
			return
		}
		reply(http.StatusOK, map[string]any{"Name": name, "Mountpoint": v.dir, "Labels": v.labels})
	case strings.HasPrefix(path, "/volumes/") && r.Method == http.MethodDelete:
		if boom("volume_remove") {
			return
		}
		v, ok := d.volumes[name]
		if !ok {
			missing()
			return
		}
		d.removedVol = append(d.removedVol, name)
		_ = os.RemoveAll(v.dir)
		delete(d.volumes, name)
		w.WriteHeader(http.StatusNoContent)
	case path == "/containers/create":
		if boom("container_create") {
			return
		}
		var in struct {
			Image       string
			StopTimeout *int
			Labels      map[string]string
			StopSignal  string
			Cmd         []string
			HostConfig  struct {
				Mounts       []mount.Mount
				PortBindings map[string][]struct{ HostIP, HostPort string }
			}
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		box := r.URL.Query().Get("name")
		if box == "" {
			box = fmt.Sprintf("anon-%d", len(d.boxes)+len(d.helperGone))
		}
		d.boxes[box] = &fakeBox{name: box, image: in.Image, created: true, stop: in.StopTimeout, labels: in.Labels, mounts: in.HostConfig.Mounts, stopSignal: in.StopSignal, cmd: in.Cmd, bindings: in.HostConfig.PortBindings}
		reply(http.StatusCreated, map[string]any{"Id": box})
	case path == "/containers/json":
		out := []map[string]any{}
		for _, b := range d.boxes {
			if strings.HasPrefix(b.name, "anon-") {
				out = append(out, map[string]any{"Id": b.name})
			}
		}
		reply(http.StatusOK, out)
	case strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/logs"):
		b, ok := d.boxes[strings.Split(path, "/")[2]]
		if !ok {
			missing()
			return
		}
		header := []byte{2, 0, 0, 0, 0, 0, 0, byte(len(b.logs))}
		_, _ = w.Write(append(header, b.logs...))
	case strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/json"):
		if boom("container_inspect") {
			return
		}
		b, ok := d.boxes[strings.Split(path, "/")[2]]
		if !ok {
			missing()
			return
		}
		if d.onInspect != nil {
			d.onInspect(b)
		}
		nets := map[string]any{}
		if b.ip != "" {
			nets["ingrest-pg-x"] = map[string]any{"IPAddress": b.ip}
		}
		mounts := []map[string]any{}
		for _, m := range b.mounts {
			mounts = append(mounts, map[string]any{"Source": m.Source, "Destination": m.Target})
		}
		reply(http.StatusOK, map[string]any{"Id": b.name, "Config": map[string]any{"Image": b.image, "Labels": b.labels}, "Mounts": mounts, "RestartCount": b.restarts, "State": map[string]any{"Running": b.running, "Restarting": b.restarting}, "NetworkSettings": map[string]any{"Networks": nets}})
	case strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/start"):
		if boom("container_start") {
			return
		}
		b, ok := d.boxes[strings.Split(path, "/")[2]]
		if !ok {
			missing()
			return
		}
		b.running = true
		if d.onStart != nil {
			d.onStart(b.name)
		}
		w.WriteHeader(http.StatusNoContent)
	case strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/stop"):
		if boom("container_stop") {
			return
		}
		b, ok := d.boxes[strings.Split(path, "/")[2]]
		if !ok {
			missing()
			return
		}
		b.running = false
		b.stoppedWith = r.URL.Query().Get("signal")
		b.stoppedAfter = r.URL.Query().Get("t")
		w.WriteHeader(http.StatusNoContent)
	case strings.HasPrefix(path, "/containers/") && r.Method == http.MethodDelete:
		if _, ok := d.boxes[name]; !ok {
			missing()
			return
		}
		if strings.HasPrefix(name, "anon-") {
			if r.URL.Query().Get("v") != "1" {
				d.t.Errorf("helper %s removed without its anonymous volumes", name)
			}
			d.helperGone = append(d.helperGone, name)
		} else if boom("container_remove") {
			return
		}
		d.removedBox = append(d.removedBox, name)
		delete(d.boxes, name)
		w.WriteHeader(http.StatusNoContent)
	case strings.HasPrefix(path, "/images/"):
		if boom("image") {
			return
		}
		reply(http.StatusOK, map[string]any{})
	case strings.HasPrefix(path, "/networks/"):
		reply(http.StatusOK, map[string]any{})
	default:
		w.WriteHeader(http.StatusNotImplemented)
		_, _ = io.WriteString(w, `{"message":"not faked: `+path+`"}`)
	}
}

type dockerRuntime struct {
	engine.Runtime
	d *dockerFake
}

func (r dockerRuntime) API() *client.Client { return r.d.cli }
func (r dockerRuntime) Kind() engine.Kind   { return engine.Docker }
func (r dockerRuntime) Name() string        { return "docker" }
func (r dockerRuntime) User() string        { return "" }
func (r dockerRuntime) Container(_ context.Context, name string) (*engine.ContainerState, error) {
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	if r.d.inspects == nil {
		r.d.inspects = map[string]int{}
	}
	r.d.inspects[name]++
	if r.d.fail["container_inspect"] {
		return nil, errors.New("injected container_inspect")
	}
	b, ok := r.d.boxes[name]
	if !ok {
		return nil, cerrdefs.ErrNotFound
	}
	st := &engine.ContainerState{Running: b.running, Restarts: b.restarts, Started: time.Now(), Labels: b.labels, Mounts: map[string]string{}}
	for _, m := range b.mounts {
		st.Mounts[m.Target] = m.Source
	}
	if b.restarting {
		st.Status = "restarting"
	}
	return st, nil
}

type dockerEngines struct{ d *dockerFake }

func (e dockerEngines) Runtimes(context.Context) ([]engine.Runtime, []engine.Probe) {
	return []engine.Runtime{dockerRuntime{d: e.d}}, nil
}

type nopLog struct{}

func (nopLog) Logf(string, ...any)         {}
func (nopLog) Write(p []byte) (int, error) { return len(p), nil }

type killed struct{}

type swapRig struct {
	t      *testing.T
	st     *store.Store
	docker *dockerFake
	box    *secrets.Box
	dir    string
	svc    *Service
	row    db.PgInstance
	major  int
	calls  int
	killAt int
	moveAt int
	clrAt  int
	readyF func(db.PgInstance) error
	bin    string
}

func clusterFiles(major int) map[string]string {
	rel := pgdataRel(major)
	v := fmt.Sprint(major)
	return map[string]string{
		filepath.Join(rel, "PG_VERSION"):    v + "\n",
		filepath.Join(rel, "base", "1"):     "base-" + v,
		filepath.Join(rel, "global", "1"):   "global-" + v,
		filepath.Join(rel, "pg_wal", "000"): "wal-" + v,
	}
}

func writeCluster(t *testing.T, dir string, major int) {
	t.Helper()
	for p, body := range clusterFiles(major) {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, p), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func holdsCluster(dir string, major int) error {
	for p, body := range clusterFiles(major) {
		raw, err := os.ReadFile(filepath.Join(dir, p))
		if err != nil {
			return err
		}
		if string(raw) != body {
			return fmt.Errorf("%s holds %q", p, raw)
		}
	}
	return nil
}

func newSwapRig(t *testing.T, major int) *swapRig {
	t.Helper()
	dir := t.TempDir()
	st := storetest.OpenAt(t, filepath.Join(dir, "db"))
	box, err := secrets.New(make([]byte, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	r := &swapRig{t: t, st: st, box: box, dir: dir, docker: newDockerFake(t), killAt: -1, moveAt: -1, clrAt: -1, major: major}
	r.svc = r.service()
	pw, err := box.Seal([]byte("pw"), "pg-instance:pg1")
	if err != nil {
		t.Fatal(err)
	}
	now := store.Now()
	if err := st.Q.InsertPgInstance(t.Context(), db.InsertPgInstanceParams{
		ID: "pg1", NodeID: store.LocalNode, Name: "x", Kind: KindManaged, Major: int64(major), Image: fmt.Sprintf("postgres:%d.1", major),
		Runtime: "docker", Host: "127.0.0.1", Port: 55432, Username: "app", Password: pw, Sslmode: "disable", Dbname: "postgres", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	writeCluster(t, r.docker.volume(ContainerName("x"), "pg1"), major)
	r.docker.boxes[ContainerName("x")] = &fakeBox{name: ContainerName("x"), image: fmt.Sprintf("postgres:%d.1", major), running: true}
	r.reload()
	return r
}

func (r *swapRig) service() *Service {
	s := NewService(Deps{Store: r.st, Box: r.box, Engines: dockerEngines{d: r.docker}, Data: filepath.Join(r.dir, "data")})
	s.chownDir = func(string, int, int) error { return nil }
	s.chownFile = func(*os.File, int, int) error { return nil }
	s.chownData = func(string, int) error { return nil }
	s.ready = func(_ context.Context, row db.PgInstance, _ Logger) error {
		r.step("ready")
		if r.readyF != nil {
			return r.readyF(row)
		}
		return nil
	}
	s.migrate = func(ctx context.Context, cli *client.Client, row db.PgInstance, image string, major int, work string, log Logger) error {
		r.step("migrate")
		if r.docker.failed("migrate") {
			return errors.New("injected migrate")
		}
		writeCluster(r.t, r.docker.volumes[work].dir, major)
		return nil
	}
	s.unpack = func(ctx context.Context, f baseFetch) error {
		volume := r.docker.volumes[ContainerName(f.target.Name)].dir
		return f.w.run(ctx, f.log, "backup-fetch", filepath.Join(volume, pgdataRel(int(f.target.Major))), f.backup)
	}
	s.currentWAL = func(context.Context, *client.Client, db.PgInstance) (string, error) {
		return "00000002FFFFFFFF000000FF", nil
	}
	s.recovered = func(context.Context, *client.Client, db.PgInstance, Logger, []string) error {
		r.step("recovered")
		if r.docker.failed("recovered") {
			return errors.New("injected recovered")
		}
		return nil
	}
	s.move = func(src, dst string) error {
		r.step("move")
		n := r.moveAt
		if n >= 0 {
			r.moveAt--
			if n == 0 {
				return fmt.Errorf("injected move %s", filepath.Base(src))
			}
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for i, e := range entries {
			if err := os.Rename(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
				return err
			}
			if i == 0 {
				r.step("move-partial")
			}
		}
		return nil
	}
	s.clear = func(dir string) error {
		r.step("clear")
		n := r.clrAt
		if n >= 0 {
			r.clrAt--
			if n == 0 {
				return errors.New("injected clear")
			}
		}
		return clearDir(dir)
	}
	s.walgOf = func(context.Context, db.PgInstance, db.PgPitr, Logger) (*walg, *WalgStorage, error) {
		return &walg{bin: r.bin}, &WalgStorage{Name: "fake"}, nil
	}
	return s
}

func (d *dockerFake) failed(op string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.fail[op]
}

func (d *dockerFake) failOnce(op string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.once = map[string]bool{op: true}
}

func (d *dockerFake) inject(ops ...string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.once = nil
	d.fail = map[string]bool{}
	for _, op := range ops {
		d.fail[op] = true
	}
}

func (r *swapRig) step(string) {
	r.calls++
	if r.killAt >= 0 && r.calls-1 == r.killAt {
		r.killAt = -1
		panic(killed{})
	}
}

func (r *swapRig) reload() {
	r.t.Helper()
	row, err := r.st.Q.GetPgInstance(r.t.Context(), "pg1")
	if err != nil {
		r.t.Fatal(err)
	}
	r.row = row
}

func (r *swapRig) running() string {
	r.docker.mu.Lock()
	defer r.docker.mu.Unlock()
	b, ok := r.docker.boxes[ContainerName("x")]
	if !ok || !b.running {
		return ""
	}
	return b.image
}

func (r *swapRig) assertHealthy(step string) {
	r.t.Helper()
	r.reload()
	if r.row.Intent != "" {
		r.t.Fatalf("%s: intent left: %s", step, r.row.Intent)
	}
	if err := holdsCluster(r.docker.volumes[ContainerName("x")].dir, int(r.row.Major)); err != nil {
		r.t.Fatalf("%s: main volume is not PostgreSQL %d: %v", step, r.row.Major, err)
	}
	if got := r.running(); got != r.row.Image {
		r.t.Fatalf("%s: running %q, row %q", step, got, r.row.Image)
	}
	r.docker.mu.Lock()
	b := r.docker.boxes[ContainerName("x")]
	r.docker.mu.Unlock()
	if b.created && (b.stop == nil || *b.stop != stopTimeout) {
		r.t.Fatalf("%s: server container stop timeout %v, want %d", step, b.stop, stopTimeout)
	}
	for name := range r.docker.volumes {
		if name == ContainerName("x") || name == r.row.PrevVolume {
			continue
		}
		if name == r.previous() {
			continue
		}
		if strings.HasPrefix(name, ContainerName("x")+".") {
			r.t.Fatalf("%s: leftover volume %s", step, name)
		}
	}
}

func (r *swapRig) previous() string {
	p, err := r.st.Q.GetPgPitr(r.t.Context(), "pg1")
	if err != nil {
		return ""
	}
	return p.Previous
}

func catchKill(fn func() error) (dead bool, err error) {
	defer func() {
		if v := recover(); v != nil {
			if _, ok := v.(killed); !ok {
				panic(v)
			}
			dead = true
		}
	}()
	return false, fn()
}

func (r *swapRig) upgrade() error {
	return r.svc.swapMajor(r.t.Context(), r.docker.cli, r.row, "postgres:18.1", 18, nopLog{})
}

func (r *swapRig) rollback() error {
	return r.svc.RunMajorRollback(r.t.Context(), nopLog{}, "pg1")
}

func TestUpgradeFailureKeepsOldCluster(t *testing.T) {
	cases := []struct {
		name   string
		inject []string
		moveAt int
		ready  bool
	}{
		{name: "stop", inject: []string{"container_stop"}, moveAt: -1},
		{name: "remove", inject: []string{"container_remove"}, moveAt: -1},
		{name: "migrate", inject: []string{"migrate"}, moveAt: -1},
		{name: "stash", moveAt: 0},
		{name: "bring in", moveAt: 1},
		{name: "new server", moveAt: -1, ready: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newSwapRig(t, 17)
			r.moveAt = tc.moveAt
			if tc.ready {
				r.readyF = func(row db.PgInstance) error {
					if row.Major == 18 {
						return errors.New("did not start")
					}
					return nil
				}
			}
			r.docker.inject(tc.inject...)
			if err := r.upgrade(); err == nil {
				t.Fatal("upgrade reported success")
			}
			r.docker.inject()
			r.assertHealthy(tc.name)
		})
	}
}

func TestUpgradeVolumeCreateStopsBeforeTouchingServer(t *testing.T) {
	r := newSwapRig(t, 17)
	r.docker.inject("volume_create")
	if err := r.upgrade(); err == nil {
		t.Fatal("upgrade reported success")
	}
	if len(r.docker.removedBox) != 0 {
		t.Fatalf("server touched: %v", r.docker.removedBox)
	}
	r.assertHealthy("volume_create")
}

func TestUpgradeFailedSwapBackKeepsEveryCopy(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(r *swapRig)
	}{
		{"move back", func(r *swapRig) { r.moveAt = 2 }},
		{"clear", func(r *swapRig) { r.clrAt = 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSwapRig(t, 17)
			tc.setup(r)
			prev := prevVolume("x", 17)
			r.readyF = func(row db.PgInstance) error {
				if row.Major == 18 {
					return errors.New("did not start")
				}
				return nil
			}
			err := r.upgrade()
			if err == nil || !strings.Contains(err.Error(), prev) {
				t.Fatalf("err = %v, want the volume named", err)
			}
			if slices.Contains(r.docker.removedVol, prev) {
				t.Fatalf("%s removed after a failed swap back", prev)
			}
			if err := holdsCluster(r.docker.volumes[prev].dir, 17); err != nil {
				t.Fatalf("prev: %v", err)
			}
			if got := r.running(); got != "" {
				t.Fatalf("instance started on %s", got)
			}
			r.reload()
			if r.row.Intent == "" {
				t.Fatal("no intent recorded")
			}
			r.readyF = nil
			if err := r.svc.RunRecover(t.Context(), nopLog{}, "pg1"); err != nil {
				t.Fatal(err)
			}
			r.assertHealthy("recover")
		})
	}
}

func TestUpgradeKillAtEveryStep(t *testing.T) {
	for at := 0; ; at++ {
		r := newSwapRig(t, 17)
		r.killAt = at
		dead, err := catchKill(r.upgrade)
		if !dead {
			if err != nil {
				t.Fatal(err)
			}
			if at < 4 {
				t.Fatalf("only %d steps", at)
			}
			return
		}
		r.svc = r.service()
		r.reload()
		if r.row.Intent != "" {
			if err := r.svc.RunRecover(t.Context(), nopLog{}, "pg1"); err != nil {
				t.Fatalf("kill %d: %v", at, err)
			}
		}
		r.assertHealthy(fmt.Sprintf("kill %d", at))
		r.reload()
		if err := r.upgrade(); err != nil {
			t.Fatalf("kill %d: retry: %v", at, err)
		}
		r.assertHealthy(fmt.Sprintf("retry %d", at))
		if r.row.Major != 18 {
			t.Fatalf("kill %d: major %d after retry", at, r.row.Major)
		}
	}
}

func TestRollbackFailureKeepsBothClusters(t *testing.T) {
	cases := []struct {
		name  string
		setup func(r *swapRig)
	}{
		{"stash", func(r *swapRig) { r.moveAt = 0 }},
		{"bring in", func(r *swapRig) { r.moveAt = 1 }},
		{"old server", func(r *swapRig) {
			r.readyF = func(row db.PgInstance) error {
				if row.Major == 17 {
					return errors.New("crash recovery is slow")
				}
				return nil
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newSwapRig(t, 17)
			if err := r.upgrade(); err != nil {
				t.Fatal(err)
			}
			r.assertHealthy("upgrade")
			tc.setup(r)
			if err := r.rollback(); err == nil {
				t.Fatal("rollback reported success")
			}
			r.readyF = nil
			r.moveAt = -1
			r.assertHealthy("failed rollback")
			if r.row.Major != 18 || r.row.PrevVolume == "" {
				t.Fatalf("row: %+v", r.row)
			}
			if err := holdsCluster(r.docker.volumes[r.row.PrevVolume].dir, 17); err != nil {
				t.Fatalf("old cluster: %v", err)
			}
			if err := r.rollback(); err != nil {
				t.Fatal(err)
			}
			r.assertHealthy("second rollback")
			if r.row.Major != 17 {
				t.Fatalf("major %d", r.row.Major)
			}
		})
	}
}

func TestRollbackKillAtEveryStep(t *testing.T) {
	for at := 0; ; at++ {
		r := newSwapRig(t, 17)
		if err := r.upgrade(); err != nil {
			t.Fatal(err)
		}
		r.calls = 0
		r.killAt = at
		dead, err := catchKill(r.rollback)
		if !dead {
			if err != nil {
				t.Fatal(err)
			}
			if at < 3 {
				t.Fatalf("only %d steps", at)
			}
			return
		}
		r.svc = r.service()
		if err := r.svc.RunRecover(t.Context(), nopLog{}, "pg1"); err != nil {
			t.Fatalf("kill %d: %v", at, err)
		}
		r.assertHealthy(fmt.Sprintf("kill %d", at))
		if err := r.rollback(); err != nil {
			t.Fatalf("kill %d: retry: %v", at, err)
		}
		r.assertHealthy(fmt.Sprintf("retry %d", at))
	}
}

const fakeBackupWalg = `#!/bin/sh
case "$1" in
backup-list) echo '[{"backup_name":"base_1","finish_time":"2020-01-01T00:00:00Z","start_time":"2020-01-01T00:00:00Z"}]' ;;
backup-fetch)
  [ -f "$0.fail" ] && exit 1
  mkdir -p "$2"
  echo restored > "$2/PG_VERSION"
  ;;
esac
`

func (r *swapRig) pitr(t *testing.T) {
	t.Helper()
	now := store.Now()
	if err := r.st.Q.UpsertPgPitr(t.Context(), db.UpsertPgPitrParams{InstanceID: "pg1", StorageID: "st", Enabled: 0, Schedule: "", KeepFull: 1, Key: []byte("k"), CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	r.bin = filepath.Join(r.dir, "wal-g")
	if err := os.WriteFile(r.bin, []byte(fakeBackupWalg), 0o700); err != nil {
		t.Fatal(err)
	}
	r.svc.pitr.cache = map[string]pitrCache{}
}

func (r *swapRig) restoreInPlace() error {
	return r.svc.RunPitrRestore(r.t.Context(), nopLog{}, PitrRestoreParams{Source: "pg1", Target: "pg1", Mode: "inplace"})
}

func TestPitrRestoreFailureBringsDataBack(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(r *swapRig)
	}{
		{"stash", func(r *swapRig) { r.moveAt = 0 }},
		{"fetch", func(r *swapRig) {
			if err := os.WriteFile(r.bin+".fail", nil, 0o600); err != nil {
				r.t.Fatal(err)
			}
		}},
		{"recovery", func(r *swapRig) { r.docker.inject("recovered") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSwapRig(t, 17)
			r.pitr(t)
			tc.setup(r)
			if err := r.restoreInPlace(); err == nil {
				t.Fatal("restore reported success")
			}
			r.docker.inject()
			r.assertHealthy(tc.name)
		})
	}
}

func TestPitrRestorePreparationStopsBeforeServer(t *testing.T) {
	r := newSwapRig(t, 17)
	r.pitr(t)
	r.docker.inject("volume_create")
	if err := r.restoreInPlace(); err == nil {
		t.Fatal("restore reported success")
	}
	if len(r.docker.removedBox) != 0 {
		t.Fatalf("server touched: %v", r.docker.removedBox)
	}
	r.assertHealthy("prepare")
}

func TestPitrRestoreKeepsPreviousOnlyAfterSuccess(t *testing.T) {
	r := newSwapRig(t, 17)
	r.pitr(t)
	old := r.docker.volume(ContainerName("x")+".prev.1", "pg1")
	writeCluster(t, old, 17)
	if err := r.st.Q.SetPgPitrPrevious(t.Context(), db.SetPgPitrPreviousParams{Previous: ContainerName("x") + ".prev.1", InstanceID: "pg1"}); err != nil {
		t.Fatal(err)
	}
	r.docker.inject("recovered")
	if err := r.restoreInPlace(); err == nil {
		t.Fatal("restore reported success")
	}
	if err := holdsCluster(old, 17); err != nil {
		t.Fatalf("older copy lost: %v", err)
	}
	r.docker.inject()
	r.svc.now = func() time.Time { return time.Unix(100, 0) }
	if err := r.restoreInPlace(); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.docker.volumes[ContainerName("x")+".prev.1"]; ok {
		t.Fatal("older copy stays after success")
	}
	prev := r.previous()
	if prev != ContainerName("x")+".prev.100" {
		t.Fatalf("previous = %q", prev)
	}
	if err := holdsCluster(r.docker.volumes[prev].dir, 17); err != nil {
		t.Fatalf("replaced data: %v", err)
	}
}

func TestPitrRestoreKillRecovers(t *testing.T) {
	for at := 0; ; at++ {
		r := newSwapRig(t, 17)
		r.pitr(t)
		r.killAt = at
		dead, err := catchKill(r.restoreInPlace)
		if !dead {
			if err != nil {
				t.Fatal(err)
			}
			if at < 3 {
				t.Fatalf("only %d steps", at)
			}
			return
		}
		r.svc = r.service()
		r.reload()
		if r.row.Intent == "" {
			t.Fatalf("kill %d: no intent", at)
		}
		if err := r.svc.RunRecover(t.Context(), nopLog{}, "pg1"); err != nil {
			t.Fatalf("kill %d: %v", at, err)
		}
		r.assertHealthy(fmt.Sprintf("kill %d", at))
	}
}

func TestSiblingInstancesAreUntouched(t *testing.T) {
	r := newSwapRig(t, 17)
	r.pitr(t)
	base := ContainerName("x")
	for _, name := range []string{base + "-upgrade", base + "-next", base + "-pg17", base + "-prev"} {
		r.docker.volume(name, "other")
		r.docker.boxes[name] = &fakeBox{name: name, image: "postgres:17.1", running: true}
	}
	if err := r.restoreInPlace(); err != nil {
		t.Fatal(err)
	}
	r.reload()
	if err := r.upgrade(); err != nil {
		t.Fatal(err)
	}
	if err := r.rollback(); err != nil {
		t.Fatal(err)
	}
	for _, n := range append(slices.Clone(r.docker.removedVol), r.docker.removedBox...) {
		if strings.Contains(n, "-upgrade") || strings.Contains(n, "-next") || strings.Contains(n, "-pg17") || strings.Contains(n, "-prev") {
			t.Fatalf("sibling object %s removed", n)
		}
	}
	if err := removeOwned(t.Context(), r.docker.cli, base+"-prev", "pg1"); err == nil {
		t.Fatal("foreign volume removed")
	}
}

func TestRecreateRefusesVolumeWithoutCluster(t *testing.T) {
	r := newSwapRig(t, 17)
	if err := clearDir(r.docker.volumes[ContainerName("x")].dir); err != nil {
		t.Fatal(err)
	}
	r.reload()
	if err := r.st.Q.SetPgVersion(t.Context(), db.SetPgVersionParams{Major: 17, Image: "postgres:17.0", UpdatedAt: store.Now(), ID: "pg1"}); err != nil {
		t.Fatal(err)
	}
	err := r.svc.RunUpgrade(t.Context(), nopLog{}, "pg1")
	if err == nil || !strings.Contains(err.Error(), "no PostgreSQL 17 cluster") {
		t.Fatalf("err = %v", err)
	}
	if got := r.running(); got == "" {
		t.Fatal("running server was removed")
	}
}

func TestDeleteTakesInterruptedVolumes(t *testing.T) {
	r := newSwapRig(t, 17)
	r.moveAt = 2
	r.clrAt = 0
	r.readyF = func(row db.PgInstance) error {
		if row.Major == 18 {
			return errors.New("no")
		}
		return nil
	}
	if err := r.upgrade(); err == nil {
		t.Fatal("upgrade reported success")
	}
	r.reload()
	in, err := intentOf(r.row)
	if err != nil || in == nil {
		t.Fatalf("intent %v %v", in, err)
	}
	if !slices.Contains(in.volumes(), prevVolume("x", 17)) {
		t.Fatalf("volumes = %v", in.volumes())
	}
	v, err := r.svc.Get(t.Context(), "pg1")
	if err != nil {
		t.Fatal(err)
	}
	if v.Interrupted == "" || !slices.Contains(v.InterruptedVolumes, prevVolume("x", 17)) {
		t.Fatalf("view = %+v", v)
	}
	if err := r.svc.RunDelete(t.Context(), nopLog{}, DeleteParams{ID: "pg1", Volume: true}); err != nil {
		t.Fatal(err)
	}
	if len(r.docker.volumes) != 0 {
		t.Fatalf("orphans: %v", r.docker.volumes)
	}
}

func TestRecreateSurvivesCancelAfterStart(t *testing.T) {
	r := newSwapRig(t, 18)
	if err := r.st.Q.SetPgVersion(t.Context(), db.SetPgVersionParams{Major: 18, Image: "postgres:18.0", UpdatedAt: store.Now(), ID: "pg1"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r.readyF = func(db.PgInstance) error {
		cancel()
		return nil
	}
	if err := r.svc.RunUpgrade(ctx, nopLog{}, "pg1"); err != nil {
		t.Fatal(err)
	}
	r.reload()
	if r.row.Image != Images[18] {
		t.Fatalf("row stays on %s", r.row.Image)
	}
}

func TestFailStaleQueuesRecovery(t *testing.T) {
	r := newSwapRig(t, 17)
	runner := jobs.NewRunner(r.st, events.NewBroker(), 1)
	runner.Register(jobs.Kind{Name: JobRecover, Handler: func(context.Context, *jobs.Run) (any, error) { return nil, nil }})
	r.svc.runner = runner
	in := pgIntent{Op: opMajorRollback, Phase: phaseSwapped, Keep: "k"}
	if err := r.svc.saveIntent(t.Context(), "pg1", &in); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.FailStale(t.Context()); err != nil {
		t.Fatal(err)
	}
	queued, err := r.st.Q.ListJobsByStatus(t.Context(), string(jobs.StatusQueued))
	if err != nil {
		t.Fatal(err)
	}
	if len(queued) != 1 || queued[0].Kind != JobRecover || queued[0].LockKey != "pg:pg1" {
		t.Fatalf("queued = %+v", queued)
	}
}

func TestUpgradeRollbackSequence(t *testing.T) {
	r := newSwapRig(t, 17)
	steps := []struct {
		name  string
		major int64
		run   func() error
	}{
		{"upgrade", 18, r.upgrade},
		{"rollback", 17, r.rollback},
		{"upgrade again", 18, func() error { return r.upgrade() }},
		{"keep", 18, func() error { _, err := r.svc.KeepMajor(t.Context(), "pg1"); return err }},
	}
	for _, step := range steps {
		r.reload()
		if err := step.run(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		r.assertHealthy(step.name)
		if r.row.Major != step.major {
			t.Fatalf("%s: major %d", step.name, r.row.Major)
		}
	}
	if r.row.PrevVolume != "" || len(r.docker.volumes) != 1 {
		t.Fatalf("left over: %q %v", r.row.PrevVolume, r.docker.volumes)
	}
}

func TestEditsRefusedWhileJobRuns(t *testing.T) {
	r := newSwapRig(t, 17)
	runner := jobs.NewRunner(r.st, events.NewBroker(), 1)
	r.svc.runner = runner
	release, ok := runner.TryHold("pg:pg1")
	if !ok {
		t.Fatal("hold refused")
	}
	defer release()
	ctx := t.Context()
	_, keep := r.svc.KeepMajor(ctx, "pg1")
	_, setPitr := r.svc.SetPitr(ctx, "pg1", PgPitrInput{})
	_, access := r.svc.RestoreAccess(ctx, "pg1")
	_, conf := r.svc.SetConfig(ctx, "pg1", PgConfigInput{}, false)
	_, hba := r.svc.SetHba(ctx, "pg1", PgHbaInput{})
	_, apply := r.svc.ApplySettings(ctx, "pg1", nil)
	clone := r.svc.CloneDatabase(ctx, "pg1", "app", "app_copy")
	for name, err := range map[string]error{"keep": keep, "pitr": setPitr, "access": access, "conf": conf, "hba": hba, "apply": apply, "clone": clone} {
		if !errors.Is(err, ErrJobActive) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestPitrNewHoldsSource(t *testing.T) {
	r := newSwapRig(t, 17)
	runner := jobs.NewRunner(r.st, events.NewBroker(), 1)
	r.svc.runner = runner
	release, ok := runner.TryHold("pg:pg1")
	if !ok {
		t.Fatal("hold refused")
	}
	defer release()
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	err := r.svc.RunPitrRestore(ctx, nopLog{}, PitrRestoreParams{Source: "pg1", Target: "other", Mode: "new"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
}

func TestDroppedMajorKeepsRunning(t *testing.T) {
	r := newSwapRig(t, 17)
	old := r.row.Image
	check := func(step string, major int, image string) {
		t.Helper()
		r.assertHealthy(step)
		if int(r.row.Major) != major || r.row.Image != image {
			t.Fatalf("%s: row %d %s, want %d %s", step, r.row.Major, r.row.Image, major, image)
		}
	}
	if err := r.svc.RunUpgrade(t.Context(), nopLog{}, "pg1"); err != nil {
		t.Fatal(err)
	}
	check("minor update", 17, old)
	v, err := r.svc.Get(t.Context(), "pg1")
	if err != nil {
		t.Fatal(err)
	}
	if v.Upgrade != "" || !slices.Equal(v.Majors, []int{18, 19}) {
		t.Fatalf("view upgrade %q majors %v", v.Upgrade, v.Majors)
	}
	if img, err := r.svc.majorTarget(r.row, 18); err != nil || img != Images[18] {
		t.Fatalf("target 18: %s %v", img, err)
	}
	if _, err := r.svc.majorTarget(r.row, 17); err == nil {
		t.Fatal("same major accepted")
	}
	if err := r.upgrade(); err != nil {
		t.Fatal(err)
	}
	check("major upgrade", 18, "postgres:18.1")
	if err := r.rollback(); err != nil {
		t.Fatal(err)
	}
	check("rollback", 17, old)
	if err := r.svc.RunUpgrade(t.Context(), nopLog{}, "pg1"); err != nil {
		t.Fatal(err)
	}
	check("minor update after rollback", 17, old)
	if _, err := r.svc.PrepareManaged(t.Context(), PgCreateInput{Name: "y", Major: 17}); err == nil || !strings.Contains(err.Error(), "supported versions") {
		t.Fatalf("create on 17: %v", err)
	}
}

func TestToolImage(t *testing.T) {
	for _, m := range []int{0, 15, 16, 17, 18, 19} {
		if img, err := toolImage(m); err != nil || img != Images[19] {
			t.Fatalf("%d: %s %v", m, img, err)
		}
	}
	if _, err := toolImage(20); err == nil {
		t.Fatal("20 accepted")
	}
}

func TestDeleteWithUnreadableVolumesRemovesNothing(t *testing.T) {
	r := newSwapRig(t, 17)
	ctx := t.Context()
	if _, err := r.st.DB.ExecContext(ctx, `UPDATE pg_instances SET intent = '{' WHERE id = 'pg1'`); err != nil {
		t.Fatal(err)
	}
	err := r.svc.RunDelete(ctx, nopLog{}, DeleteParams{ID: "pg1", Volume: true})
	if err == nil || !strings.Contains(err.Error(), "without volumes") {
		t.Fatalf("delete with volumes: %v", err)
	}
	if _, err := r.st.Q.GetPgInstance(ctx, "pg1"); err != nil {
		t.Fatalf("instance forgotten: %v", err)
	}
	r.docker.mu.Lock()
	_, server := r.docker.boxes[ContainerName("x")]
	volumes := len(r.docker.volumes)
	r.docker.mu.Unlock()
	if !server || volumes == 0 {
		t.Fatalf("removed before the volumes were known: server %v, volumes %d", server, volumes)
	}
	if err := r.svc.RunDelete(ctx, nopLog{}, DeleteParams{ID: "pg1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.Q.GetPgInstance(ctx, "pg1"); err == nil {
		t.Fatal("delete without volumes kept the instance")
	}
	if len(r.docker.volumes) == 0 {
		t.Fatal("delete without volumes removed them")
	}
}

func TestManualStopWaitsLikeEveryServerStop(t *testing.T) {
	r := newSwapRig(t, 17)
	box := r.docker.boxes[ContainerName("x")]
	box.running = true
	if err := r.svc.RunAction(t.Context(), nopLog{}, ActionParams{ID: "pg1", Action: "stop"}); err != nil {
		t.Fatal(err)
	}
	if box.running || box.stoppedAfter != strconv.Itoa(stopTimeout) {
		t.Fatalf("running %v, stopped after %q s", box.running, box.stoppedAfter)
	}
}

func TestJobOfDecodesParamsAndKeepsTheError(t *testing.T) {
	r := newSwapRig(t, 17)
	ctx := t.Context()
	runner := jobs.NewRunner(r.st, events.NewBroker(), 1)
	var got DumpParams
	runner.Register(jobs.Kind{Name: "test.jobof", Handler: jobOf(func(_ context.Context, log Logger, p DumpParams) error {
		log.Logf("dump %s", p.DumpID)
		got = p
		return errors.New("dump failed")
	})})
	rctx, cancel := context.WithCancel(ctx)
	if err := runner.Start(rctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		runner.Wait()
	})
	j, err := runner.Submit(ctx, jobs.Spec{Kind: "test.jobof", Target: "x", Params: DumpParams{DumpID: "d1"}})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		cur, err := runner.Get(ctx, j.ID)
		if err != nil {
			t.Fatal(err)
		}
		if cur.Done() {
			if cur.Status != jobs.StatusFailed || cur.Error != "dump failed" || got.DumpID != "d1" {
				t.Fatalf("job %s %q, params %+v", cur.Status, cur.Error, got)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("job did not finish")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestOpenViewStopsTheViewOnErrors(t *testing.T) {
	r := newSwapRig(t, 17)
	ctx := t.Context()
	row, err := r.svc.row(ctx, "pg1")
	if err != nil {
		t.Fatal(err)
	}
	stops := 0
	r.svc.deps.StorageAt = func(context.Context, string, string, time.Time) (*WalgStorage, error) {
		return &WalgStorage{Prefix: "s3://b/p", Stop: func() { stops++ }}, nil
	}
	if _, _, err := r.svc.openView(ctx, row, db.PgPitr{InstanceID: "pg1", Key: []byte("not sealed")}, time.Now(), nopLog{}); err == nil {
		t.Fatal("a view with an unreadable key opened")
	}
	if stops != 1 {
		t.Fatalf("view stopped %d times", stops)
	}
}

func TestOwnedWritesNeverFollowPlantedLinks(t *testing.T) {
	r := newSwapRig(t, 17)
	ctx := t.Context()
	row, err := r.svc.row(ctx, "pg1")
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := r.svc.poolerDir(row.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"userlist.txt", "userlist.txt.new", ".userlist.txt.new", "pgbouncer.ini.new"} {
		if err := os.Symlink(outside, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.svc.writePoolerFiles(row, PgPoolerSettings{}, "pw", false); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(outside); string(got) != "keep" {
		t.Fatalf("a planted link was followed: %q", got)
	}
	for _, name := range []string{"userlist.txt", "pgbouncer.ini"} {
		fi, err := os.Lstat(filepath.Join(dir, name))
		if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v %v", name, fi, err)
		}
	}
}
