package backups

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/backups/devlink/devlinktest"
	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/postgres"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type deviceRig struct {
	*testing.T
	s      *Service
	pc     *devlinktest.Device
	made   *BackupDeviceCreated
	url    string
	src    string
	runner *jobs.Runner

	mu    sync.Mutex
	ahead time.Duration
}

func newDeviceRig(t *testing.T) *deviceRig {
	t.Helper()
	s := newTestService(t)
	sockets, err := os.MkdirTemp("", "bd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockets) })
	s.deps.Sockets = sockets
	r := &deviceRig{T: t, s: s, src: t.TempDir(), pc: &devlinktest.Device{Dir: t.TempDir()}}
	s.now = func() time.Time {
		r.mu.Lock()
		defer r.mu.Unlock()
		return time.Now().Add(r.ahead)
	}
	writeTree(t, r.src, map[string]string{"a.txt": "one"})
	runner := jobs.NewRunner(s.deps.Store, events.NewBroker(), 4)
	s.deps.Runner, r.runner = runner, runner
	runner.Register(jobs.Kind{Name: JobBackup, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		var p RunParams
		if err := run.Params(&p); err != nil {
			return nil, err
		}
		return nil, s.Handle(ctx, run, p)
	}})
	jctx, stop := context.WithCancel(t.Context())
	t.Cleanup(func() { stop(); runner.Wait() })
	if err := runner.Start(jctx); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc(DeviceChannelPath, s.DeviceChannel)
	mux.HandleFunc(OfferChannelPath, s.OfferChannel)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if scope := req.Header.Get("Test-Scope"); scope != "" {
			who := &auth.Principal{Source: auth.SourceToken, TokenID: "t", Scopes: []string{scope}}
			if scope == "session" {
				who = &auth.Principal{Source: auth.SourceUI, SessionID: "s", SudoUntil: time.Now().Add(time.Hour)}
			}
			req = req.WithContext(auth.WithPrincipal(req.Context(), who))
		}
		mux.ServeHTTP(w, req)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(r.pc.Disconnect)
	r.url = srv.URL
	return r
}

func (r *deviceRig) create(schedule string) {
	r.Helper()
	made, _, err := r.s.CreateDevice(r.Context(), BackupDeviceInput{Name: "MacBook", Platform: "darwin", Schedule: schedule, Sources: []BackupSource{{Kind: SourcePath, Path: r.src}}})
	if err != nil {
		r.Fatal(err)
	}
	r.made = made
}

func (r *deviceRig) skip(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ahead += d
}

func (r *deviceRig) channel(id string) string {
	return r.url + strings.Replace(DeviceChannelPath, "{id}", id, 1)
}

func (r *deviceRig) connect() {
	r.Helper()
	h := http.Header{"Test-Scope": {auth.ScopeBackupsDevice}, StorageKeyHeader: {r.made.StorageKey}}
	go func() { _ = r.pc.Connect(context.WithoutCancel(r.Context()), r.channel(r.made.ID), nil, h) }()
	r.until("the channel is open", func() bool { return r.s.deviceOnline(r.made.ID) })
}

func (r *deviceRig) until(what string, ok func() bool) {
	r.Helper()
	for end := time.Now().Add(30 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			r.Fatalf("timed out: %s", what)
		}
	}
}

func (r *deviceRig) view() *BackupDevice {
	r.Helper()
	d, err := r.s.Device(r.Context(), r.made.ID, r.made.StorageKey)
	if err != nil {
		r.Fatal(err)
	}
	return d
}

func (r *deviceRig) settled() *BackupDevice {
	r.Helper()
	var d *BackupDevice
	r.until("the run is over", func() bool { d = r.view(); return d.Running == nil && d.LastRun != nil })
	return d
}

func (r *deviceRig) ran(status, msg string, ago time.Duration) {
	r.Helper()
	r.ranFor(status, msg, "", ago)
}

func (r *deviceRig) ranFor(status, msg, reason string, ago time.Duration) {
	r.Helper()
	id, at := uuid.Must(uuid.NewV7()).String(), r.s.now().Add(-ago).UTC()
	if err := r.s.deps.Store.Q.InsertBackupRun(r.Context(), db.InsertBackupRunParams{ID: id, SetID: r.made.Repository, Kind: "backup", Trigger: "schedule", Status: "running", StartedAt: at}); err != nil {
		r.Fatal(err)
	}
	r.s.finish(r.Context(), id, at, result{status: status, err: msg, reason: reason})
	if _, err := r.s.deps.Store.DB.ExecContext(r.Context(), "UPDATE backup_runs SET finished_at = ? WHERE id = ?", at, id); err != nil {
		r.Fatal(err)
	}
}

func TestDeviceIsASetWithItsOwnStorage(t *testing.T) {
	r := newDeviceRig(t)
	ctx := t.Context()
	r.create("@daily")
	if !strings.HasPrefix(r.made.StorageKey, DeviceKeyPrefix) || r.made.Password == "" || r.made.ID == r.made.Repository {
		t.Fatalf("created %+v", r.made)
	}
	st, err := r.s.storageRow(ctx, r.made.ID)
	if err != nil || strings.Contains(st.Config, r.made.StorageKey) || strings.Contains(st.Config, r.made.Password) {
		t.Fatalf("stored %s: %v", st.Config, err)
	}
	d := r.view()
	if d.Name != "MacBook" || d.Platform != "darwin" || !d.Enabled || d.Connected || !d.Due || d.Wanted || d.Repository != r.made.Repository || d.LastRun != nil || d.Excludes == nil {
		t.Fatalf("view %+v", d)
	}
	for _, key := range []string{"", "igs_other", r.made.Password} {
		if _, err := r.s.Device(ctx, r.made.ID, key); !errors.Is(err, ErrDeviceKey) {
			t.Fatalf("key %q: %v", key, err)
		}
	}
	local, err := r.s.CreateStorage(ctx, BackupStorageInput{Name: "disk", Kind: KindLocal, Path: filepath.Join(t.TempDir(), "repo")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.Device(ctx, local.ID, r.made.StorageKey); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another storage: %v", err)
	}
	spec := BackupSetSpec{Sources: []BackupSource{{Kind: SourcePanel}}, Storages: []string{local.ID, r.made.ID}, Keep: BackupKeep{Daily: 1}}
	if _, err := r.s.CreateSet(ctx, BackupSetInput{Name: "both", Spec: spec}); fieldOf(err) != "spec.storages" {
		t.Fatalf("an ordinary set took the computer: %v", err)
	}
	if _, err := r.s.CreateStorage(ctx, BackupStorageInput{Name: "fake", Kind: KindDevice}); err == nil {
		t.Fatal("a computer was added as an ordinary storage")
	}
	if _, _, err := r.s.Start(ctx, r.made.Repository, "backup", "manual", "", nil, false); !errors.Is(err, ErrDeviceOffline) {
		t.Fatalf("a run without the channel: %v", err)
	}
	if !r.view().Wanted {
		t.Fatal("the computer is not called for")
	}
	r.skip(deviceCall + time.Second)
	if r.view().Wanted {
		t.Fatal("the call never ends")
	}
}

func TestDeviceNames(t *testing.T) {
	for in, want := range map[string]string{
		"MacBook": "MacBook", "  Анна's\tMacBook  Pro ": "Аннаs MacBook Pro", "\x00/": deviceName, "🙂": deviceName, "..x": "x", strings.Repeat("я", 90): strings.Repeat("я", 58),
	} {
		got := cleanDeviceName(in)
		set := BackupSetInput{Name: got + " 20", Spec: BackupSetSpec{Sources: []BackupSource{{Kind: SourcePanel}}, Storages: []string{"x"}, Keep: BackupKeep{Daily: 1}}}
		if err := normalizeSet(&set); got != want || err != nil {
			t.Errorf("%q: %q, want %q (%v)", in, got, want, err)
		}
	}
	r := newDeviceRig(t)
	in := BackupDeviceInput{Name: "PC", Platform: "linux", Sources: []BackupSource{{Kind: SourcePanel}}}
	for n := range maxDevices {
		_, name, err := r.s.CreateDevice(t.Context(), in)
		if err != nil || n == 0 && name != "PC" || n > 0 && name != "PC "+itoa(n+1) {
			t.Fatalf("%d: %q %v", n, name, err)
		}
	}
	if _, _, err := r.s.CreateDevice(t.Context(), in); !errors.Is(err, ErrDeviceLimit) {
		t.Fatalf("over the limit: %v", err)
	}
}

func TestDeviceEdits(t *testing.T) {
	r := newDeviceRig(t)
	ctx := t.Context()
	r.create("@daily")
	other, err := r.s.CreateStorage(ctx, BackupStorageInput{Name: "disk", Kind: KindLocal, Path: filepath.Join(t.TempDir(), "repo")})
	if err != nil {
		t.Fatal(err)
	}
	panel := []BackupSource{{Kind: SourcePanel}}
	app := func(edit func(*BackupDeviceUpdate)) error {
		d := r.view()
		in := BackupDeviceUpdate{Name: d.Name, Enabled: d.Enabled, Sources: d.Sources, Excludes: d.Excludes, Schedule: d.Schedule}
		edit(&in)
		_, err := r.s.UpdateDevice(ctx, r.made.ID, r.made.StorageKey, in)
		return err
	}
	page := func(edit func(*BackupSetInput)) error {
		set, err := r.s.Set(ctx, r.made.Repository)
		if err != nil {
			t.Fatal(err)
		}
		in := BackupSetInput{Name: set.Name, Enabled: &set.Enabled, Spec: set.Spec}
		edit(&in)
		_, err = r.s.UpdateSet(ctx, r.made.Repository, in)
		return err
	}
	steps := []struct {
		name  string
		do    func() error
		field string
		want  func(*BackupDevice) bool
	}{
		{"page renames", func() error { return page(func(in *BackupSetInput) { in.Name = "Home" }) }, "", func(d *BackupDevice) bool { return d.Name == "Home" }},
		{"app changes sources", func() error {
			return app(func(in *BackupDeviceUpdate) {
				in.Sources = append(panel, in.Sources...)
				in.Excludes = []string{"*.log"}
			})
		}, "", func(d *BackupDevice) bool { return len(d.Sources) == 2 && slices.Equal(d.Excludes, []string{"*.log"}) }},
		{"page sends commands and a storage", func() error {
			return page(func(in *BackupSetInput) {
				in.Spec.PreCommand, in.Spec.PostCommand = "id", "id"
				in.Spec.Storages = []string{other.ID}
				in.Spec.Format = FormatArchive
				in.Spec.Keep = BackupKeep{Daily: 30}
			})
		}, "", func(d *BackupDevice) bool { return len(d.Sources) == 2 }},
		{"app sends a bad folder", func() error {
			return app(func(in *BackupDeviceUpdate) { in.Sources = []BackupSource{{Kind: SourcePath, Path: "/"}} })
		}, "spec.sources[0]", func(d *BackupDevice) bool { return len(d.Sources) == 2 }},
		{"app sends a bad schedule", func() error { return app(func(in *BackupDeviceUpdate) { in.Schedule = "often" }) }, "spec.schedule", func(d *BackupDevice) bool { return d.Schedule == "@daily" }},
		{"app pauses", func() error { return app(func(in *BackupDeviceUpdate) { in.Enabled = false }) }, "", func(d *BackupDevice) bool { return !d.Enabled && !d.Due && d.NextAt == nil }},
		{"page saves while paused", func() error { return page(func(in *BackupSetInput) { in.Spec.Notify = false }) }, "", func(d *BackupDevice) bool { return !d.Enabled }},
		{"app resumes by hand only", func() error { return app(func(in *BackupDeviceUpdate) { in.Enabled, in.Schedule = true, "" }) }, "", func(d *BackupDevice) bool { return d.Enabled && !d.Due }},
		{"app takes a used name", func() error { return app(func(in *BackupDeviceUpdate) { in.Name = "disk" }) }, "name", func(d *BackupDevice) bool { return d.Name == "Home" }},
		{"app sets the schedule back", func() error { return app(func(in *BackupDeviceUpdate) { in.Schedule = "@hourly" }) }, "", func(d *BackupDevice) bool { return d.Due }},
	}
	for _, step := range steps {
		if err := step.do(); (err != nil) != (step.field != "") || err != nil && fieldOf(err) != step.field {
			t.Fatalf("%s: %v", step.name, err)
		}
		d := r.view()
		if !step.want(d) {
			t.Fatalf("%s: %+v", step.name, d)
		}
		set, err := r.s.Set(ctx, r.made.Repository)
		if err != nil {
			t.Fatal(err)
		}
		st, err := r.s.storageRow(ctx, r.made.ID)
		if err != nil || st.Name != set.Name || st.Kind != KindDevice {
			t.Fatalf("%s: storage %q, set %q: %v", step.name, st.Name, set.Name, err)
		}
		sp := set.Spec
		if !slices.Equal(sp.Storages, []string{r.made.ID}) || sp.PreCommand != "" || sp.PostCommand != "" || sp.Format == FormatArchive {
			t.Fatalf("%s: spec %+v", step.name, sp)
		}
	}
	name, err := r.s.DeleteDevice(ctx, r.made.ID, r.made.StorageKey)
	if err != nil || name != "Home" {
		t.Fatalf("delete %q: %v", name, err)
	}
	if _, err := r.s.storageRow(ctx, r.made.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the storage stayed: %v", err)
	}
	if _, err := r.s.setRow(ctx, r.made.Repository); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the set stayed: %v", err)
	}
}

func TestDeviceDue(t *testing.T) {
	r := newDeviceRig(t)
	r.create("@daily")
	due := func(step string, want bool) {
		t.Helper()
		sig, err := r.s.DeviceSignals(t.Context())
		if err != nil || len(sig) != 1 || sig[0].ID != r.made.ID || sig[0].Due != want || r.view().Due != want {
			t.Fatalf("%s: %+v, view %v, want %v: %v", step, sig, r.view().Due, want, err)
		}
	}
	due("a new computer", true)
	r.ran("failed", "disk", 30*time.Second)
	due("right after a failure", false)
	r.skip(time.Minute)
	due("a minute later", true)
	r.ran("failed", "disk", 0)
	r.skip(4 * time.Minute)
	due("the second pause is longer", false)
	r.skip(2 * time.Minute)
	due("five minutes passed", true)
	for range 10 {
		r.ran("failed", "disk", 0)
	}
	r.skip(5 * time.Hour)
	due("many failures", false)
	r.skip(time.Hour)
	due("at most six hours", true)
	r.ran("partial", "one file", 0)
	due("a partial copy counts", false)
	r.skip(25 * time.Hour)
	due("the next day", true)
	r.ran("succeeded", "", 0)
	due("done", false)
	r.skip(72 * time.Hour)
	due("missed days are one run", true)
	r.ran("succeeded", "", 0)
	r.skip(25 * time.Hour)
	for range 3 {
		r.ranFor("failed", "gone", ReasonDeviceOffline, 0)
		due("the link was lost: the next connection continues", true)
	}
	r.ran("failed", "disk", 0)
	due("lost links do not make the pause shorter", false)
	r.skip(time.Minute)
	due("lost links do not make the pause longer", true)
	r.ranFor("failed", "canceled", ReasonCanceled, 0)
	due("a cancelled run is not started again", false)
	r.skip(time.Hour)
	due("an hour after the cancel", false)
	r.skip(24 * time.Hour)
	due("the next slot after the cancel", true)
}

func TestStoppedRunReason(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	if got := stopReason(ctx); got != "" {
		t.Fatalf("a running job: %q", got)
	}
	cancel()
	if got := stopReason(ctx); got != ReasonCanceled {
		t.Fatalf("a cancelled job: %q", got)
	}
	r := newDeviceRig(t)
	got := make(chan string, 1)
	runner := jobs.NewRunner(r.s.deps.Store, events.NewBroker(), 1)
	started := make(chan struct{})
	runner.Register(jobs.Kind{Name: "wait", Handler: func(ctx context.Context, _ *jobs.Run) (any, error) {
		close(started)
		<-ctx.Done()
		got <- stopReason(ctx)
		return nil, ctx.Err()
	}})
	panel, stop := context.WithCancel(t.Context())
	defer stop()
	if err := runner.Start(panel); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Submit(t.Context(), jobs.Spec{Kind: "wait"}); err != nil {
		t.Fatal(err)
	}
	<-started
	stop()
	if why := <-got; why != "" {
		t.Fatalf("a panel restart looks like a cancel: %q", why)
	}
	runner.Wait()
}

func TestDeviceHealth(t *testing.T) {
	r := newDeviceRig(t)
	r.create("@daily")
	health := func() Health {
		t.Helper()
		list, err := r.s.Health(t.Context())
		if err != nil || len(list) != 1 {
			t.Fatalf("%+v: %v", list, err)
		}
		return list[0]
	}
	r.ranFor("failed", "gone", ReasonDeviceOffline, time.Hour)
	if h := health(); !h.Device || !h.Notify || !h.Scheduled || len(h.Failures) != 0 {
		t.Fatalf("a closed laptop is a failure: %+v", h)
	}
	r.ran("failed", "no space", time.Minute)
	if h := health(); len(h.Failures) != 1 || h.Failures[0].Kind != "backup" {
		t.Fatalf("a real failure is lost: %+v", h)
	}
	r.ranFor("failed", "gone", ReasonDeviceOffline, 0)
	if h := health(); len(h.Failures) != 1 || h.Failures[0].Error != "no space" {
		t.Fatalf("a lost link hides the failure before it: %+v", h)
	}
	r.ran("succeeded", "", 0)
	r.ranFor("failed", "gone", ReasonDeviceOffline, 0)
	if h := health(); len(h.Failures) != 0 {
		t.Fatalf("a failure that is over: %+v", h)
	}
}

func TestDeviceChannelIsClosedToOthers(t *testing.T) {
	r := newDeviceRig(t)
	r.create("")
	for _, c := range []struct {
		scope, id, key string
		status         int
		code           string
	}{
		{"", r.made.ID, r.made.StorageKey, 401, "unauthorized"},
		{"*", r.made.ID, r.made.StorageKey, 403, "scope"},
		{"session", r.made.ID, r.made.StorageKey, 403, "scope"},
		{auth.ScopeBackupsDevice, r.made.ID, "igs_x", 403, "storage_key"},
		{auth.ScopeBackupsDevice, r.made.Repository, r.made.StorageKey, 404, "not_found"},
		{auth.ScopeBackupsDevice, r.made.ID, r.made.StorageKey, 426, ""},
	} {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, r.channel(c.id), nil)
		req.Header.Set("Test-Scope", c.scope)
		req.Header.Set(StorageKeyHeader, c.key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var body struct{ Code string }
		_ = json.NewDecoder(resp.Body).Decode(&body)
		_ = resp.Body.Close()
		if resp.StatusCode != c.status || body.Code != c.code {
			t.Errorf("%+v: %d %q", c, resp.StatusCode, body.Code)
		}
	}
	r.connect()
	if !r.view().Connected {
		t.Fatal("not shown as connected")
	}
	if _, err := r.s.DeleteDevice(t.Context(), r.made.ID, r.made.StorageKey); err != nil {
		t.Fatal(err)
	}
	r.until("the channel of a removed computer is closed", func() bool { return !r.s.deviceOnline(r.made.ID) })
	if left, _ := os.ReadDir(r.s.deps.Sockets); len(left) != 0 {
		t.Fatalf("sockets left: %v", left)
	}
}

type fakeDatabases struct{}

func (fakeDatabases) List(context.Context) ([]postgres.PgInstance, error) {
	return []postgres.PgInstance{{ID: "i1", Name: "main", State: "running"}, {ID: "i2", Name: "off", State: "stopped"}, {ID: "i3", Name: "broken", State: "running"}}, nil
}

func (fakeDatabases) Databases(_ context.Context, id string) ([]postgres.PgDatabase, error) {
	if id != "i1" {
		return nil, errors.New("no connection")
	}
	return []postgres.PgDatabase{{Name: "app", Size: 5}, {Name: "postgres", System: true}}, nil
}

func TestDeviceSources(t *testing.T) {
	r := newDeviceRig(t)
	r.s.deps.Databases = fakeDatabases{}
	r.s.deps.Containers = &fakeVolumes{vols: []containers.VolumeItem{
		{Name: "data", Runtime: "docker", Size: -1}, {Name: "edge", Runtime: "docker", System: true}, {Name: "hash", Runtime: "docker", Anonymous: true}, {Name: "mine", Runtime: "docker@app", Size: 7},
	}}
	r.s.deps.ForeignRoots = []string{r.src, t.TempDir(), "/no/such/dir"}
	names := []string{}
	list := r.s.DeviceSources(t.Context())
	for _, it := range list {
		names = append(names, it.Name)
		if !it.Default || it.Name == "data" && it.Size != nil || it.Name == "main/app" && (it.Size == nil || *it.Size != 5) {
			t.Errorf("%+v", it)
		}
	}
	if !slices.Equal(names, []string{"main/app", "data", r.src, panelLabel}) {
		t.Fatalf("sources %q", names)
	}
}

func TestDeviceBackup(t *testing.T) {
	t.Parallel()
	r := newDeviceRig(t)
	withRestic(t, r.s)
	ctx := t.Context()
	r.create("@daily")
	r.s.tick(ctx)
	if act, _ := r.s.deps.Store.Q.ActiveBackupRuns(ctx); len(act) != 0 {
		t.Fatal("a run started without the computer")
	}
	r.connect()
	r.s.tick(ctx)
	d := r.settled()
	if d.LastRun.Status != "succeeded" || d.LastSuccessAt == nil || d.Due || d.NextAt == nil || d.LastRun.Added == 0 {
		t.Fatalf("first backup %+v %+v", d, d.LastRun)
	}
	if _, err := os.Stat(filepath.Join(r.pc.Dir, r.made.Repository, "config")); err != nil {
		t.Fatal(err)
	}
	r.s.tick(ctx)
	if act, _ := r.s.deps.Store.Q.ActiveBackupRuns(ctx); len(act) != 0 {
		t.Fatal("ran again before the time")
	}
	if n := r.pc.Refused.Load(); n != 0 {
		t.Fatalf("%d requests outside the protocol", n)
	}

	r.s.devices.grace = 300 * time.Millisecond
	for n := range 4 {
		if err := os.WriteFile(filepath.Join(r.src, "big"+itoa(n)), randomBytes(t, 4<<20), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r.pc.CutAfter(3 << 20)
	if _, _, err := r.s.RunDevice(ctx, r.made.ID, r.made.StorageKey, ""); err != nil {
		t.Fatal(err)
	}
	d = r.settled()
	if d.LastRun.Status != "failed" || d.LastRun.Reason != ReasonDeviceOffline || d.Connected {
		t.Fatalf("cut backup %+v", d.LastRun)
	}
	if h, _ := r.s.Health(ctx); len(h) != 1 || len(h[0].Failures) != 0 {
		t.Fatalf("health %+v", h)
	}
	r.s.devices.grace = deviceGrace
	r.connect()
	if _, _, err := r.s.RunDevice(ctx, r.made.ID, r.made.StorageKey, ""); err != nil {
		t.Fatal(err)
	}
	if d = r.settled(); d.LastRun.Status != "succeeded" {
		t.Fatalf("continued backup %+v", d.LastRun)
	}
	row, err := r.s.setRow(ctx, r.made.Repository)
	if err != nil {
		t.Fatal(err)
	}
	snaps, err := r.s.Snapshots(ctx, row.ID, r.made.ID, time.Time{})
	if err != nil || len(snaps) != 2 {
		t.Fatalf("snapshots %+v: %v", snaps, err)
	}
	if !r.view().Wanted {
		t.Fatal("reading copies does not keep the channel")
	}
	r.pc.Full.Store(http.StatusInsufficientStorage)
	if err := os.WriteFile(filepath.Join(r.src, "more"), randomBytes(t, 6<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.s.RunDevice(ctx, r.made.ID, r.made.StorageKey, ""); err != nil {
		t.Fatal(err)
	}
	if d = r.settled(); d.LastRun.Status != "failed" || d.LastRun.Reason != ReasonDeviceFull {
		t.Fatalf("full computer %+v", d.LastRun)
	}
}

func TestDeviceLeavesRightAfterTheSnapshot(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, exclude, status, says string
		breaks                      func(r *deviceRig)
	}{
		{name: "whole", status: "succeeded"},
		{name: "a dropped staged file", exclude: "manifest.json", status: "partial", says: "excluded from the snapshot: "},
		{name: "a missing source", status: "partial", says: "/no/such/dir: not found", breaks: func(r *deviceRig) {
			r.edit(BackupDeviceUpdate{Name: "MacBook", Enabled: true, Sources: []BackupSource{{Kind: SourcePath, Path: r.src}, {Kind: SourcePath, Path: "/no/such/dir"}}})
		}},
		{name: "an unreadable file", status: "partial", says: "some files could not be read", breaks: func(r *deviceRig) {
			if os.Getuid() == 0 {
				r.Skip("root reads every file")
			}
			if err := os.WriteFile(filepath.Join(r.src, "closed"), []byte("x"), 0o000); err != nil {
				r.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newDeviceRig(t)
			withRestic(t, r.s)
			r.s.devices.grace = 8 * time.Second
			r.create("")
			if c.exclude != "" {
				r.edit(BackupDeviceUpdate{Name: "MacBook", Enabled: true, Sources: []BackupSource{{Kind: SourcePath, Path: r.src}}, Excludes: []string{c.exclude}})
			}
			if c.breaks != nil {
				c.breaks(r)
			}
			r.pc.LeaveWhenSaved.Store(true)
			r.connect()
			if _, _, err := r.s.RunDevice(t.Context(), r.made.ID, r.made.StorageKey, ""); err != nil {
				t.Fatal(err)
			}
			d := r.settled()
			if d.LastRun.Status != c.status || !strings.Contains(d.LastRun.Error, c.says) || d.LastRun.Reason != "" || d.LastRun.Total == 0 || d.Connected {
				t.Fatalf("%+v", d.LastRun)
			}
			h, err := r.s.Health(t.Context())
			if err != nil || len(h) != 1 || (len(h[0].Failures) == 0) != (c.status == "succeeded") || h[0].LastStored == nil {
				t.Fatalf("health %+v: %v", h, err)
			}
			rec, err := r.s.deps.Store.Q.GetBackupRepo(t.Context(), db.GetBackupRepoParams{SetID: r.made.Repository, StorageID: r.made.ID})
			if err != nil || rec.Snapshots != 1 {
				t.Fatalf("the saved copy is not counted: %+v %v", rec, err)
			}
		})
	}
}

func (r *deviceRig) edit(in BackupDeviceUpdate) {
	r.Helper()
	if _, err := r.s.UpdateDevice(r.Context(), r.made.ID, r.made.StorageKey, in); err != nil {
		r.Fatal(err)
	}
}

func randomBytes(t *testing.T, n int) []byte {
	t.Helper()
	out := make([]byte, n)
	if _, err := rand.Read(out); err != nil {
		t.Fatal(err)
	}
	return out
}
