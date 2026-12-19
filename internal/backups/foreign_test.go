package backups

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/postgres"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"golang.org/x/sys/unix"
)

type foreignRig struct {
	s      *Service
	runner *jobs.Runner
	pg     *fakePG
	vols   *fakeVolumes
	keys   string
	pass   string
	sites  string
	site   string
	source string
	snap   string
	repo   string
}

func withRestic(t *testing.T, s *Service) {
	t.Helper()
	bin := os.Getenv("INGREST_TEST_RESTIC")
	if bin == "" {
		t.Skip("set INGREST_TEST_RESTIC to a restic 0.19 binary")
	}
	if err := os.MkdirAll(s.deps.Tools.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(bin, s.deps.Tools.Path(Restic)); err != nil {
		t.Fatal(err)
	}
}

func newForeignRig(t *testing.T) *foreignRig {
	t.Helper()
	ctx := t.Context()
	other := newTestService(t)
	withRestic(t, other)
	root := t.TempDir()
	r := &foreignRig{sites: filepath.Join(root, "sites")}
	r.site = filepath.Join(r.sites, "demo")
	writeTree(t, r.site, map[string]string{"index.html": "hello", "assets/app.css": "body{}", "bin/tool": "#!/bin/sh\n", "bin/group": "#!/bin/sh\n"})
	if err := os.Chmod(filepath.Join(r.site, "bin", "tool"), 0o755|os.ModeSetuid); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(r.site, "bin", "group"), 0o755|os.ModeSetgid); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		writeTree(t, r.site, map[string]string{"bin/cap": "x"})
		blob := binary.LittleEndian.AppendUint32(nil, 0x02000001)
		blob = binary.LittleEndian.AppendUint32(blob, 1<<7)
		blob = append(blob, make([]byte, 12)...)
		if err := unix.Setxattr(filepath.Join(r.site, "bin", "cap"), "security.capability", blob, 0); err != nil {
			t.Fatal(err)
		}
		if err := unix.Mknod(filepath.Join(r.site, "blk"), unix.S_IFBLK|0o666, int(unix.Mkdev(8, 0))); err != nil {
			t.Fatal(err)
		}
	}
	volDir := filepath.Join(root, "vol")
	writeTree(t, volDir, map[string]string{"db/file": "v1"})
	other.deps.Containers = &fakeVolumes{root: t.TempDir(), vols: []containers.VolumeItem{{Name: "data", Runtime: "docker", Mountpoint: volDir}}}
	other.deps.PG = &fakePG{fail: map[string]error{}}
	now := time.Now().UTC()
	if err := other.deps.Store.Q.InsertPgInstance(ctx, db.InsertPgInstanceParams{Password: []byte{}, ID: "i1", NodeID: store.LocalNode, Name: "main", Kind: "managed", Major: 17, Host: "127.0.0.1", Port: 5432, Username: "postgres", Sslmode: "disable", Dbname: "postgres", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	st, err := other.CreateStorage(ctx, BackupStorageInput{Name: "far", Kind: KindLocal, Path: filepath.Join(root, "repo")})
	if err != nil {
		t.Fatal(err)
	}
	set, err := other.CreateSet(ctx, BackupSetInput{Name: "data", Spec: BackupSetSpec{Sources: []BackupSource{
		{Kind: SourcePath, Path: r.site},
		{Kind: SourceVolume, Runtime: "docker", Volume: "data"},
		{Kind: SourcePG, Instance: "i1", Database: "app"},
	}, Storages: []string{st.ID}, Keep: BackupKeep{Daily: 3}}})
	if err != nil {
		t.Fatal(err)
	}
	run := uuid.Must(uuid.NewV7()).String()
	if err := other.deps.Store.Q.InsertBackupRun(ctx, db.InsertBackupRunParams{ID: run, SetID: set.ID, Kind: "backup", Trigger: "manual", Status: "running", StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	l := &testLog{t: t}
	if err := other.Handle(ctx, l, RunParams{Run: run, Set: set.ID}); err != nil {
		t.Fatalf("backup: %v\n%s", err, strings.Join(l.lines, "\n"))
	}
	keys, _, err := other.KeysFile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r.keys = string(keys)
	r.repo = filepath.Join(root, "repo", set.ID)
	row, _ := other.setRow(ctx, set.ID)
	r.pass, _ = other.setPassword(row)

	r.s = newTestService(t)
	withRestic(t, r.s)
	r.pg = &fakePG{fail: map[string]error{}}
	r.vols = &fakeVolumes{root: t.TempDir()}
	r.s.deps.PG, r.s.deps.Containers = r.pg, r.vols
	r.s.deps.ForeignRoots = []string{r.sites, filepath.Join(root, "apps")}
	r.runner = jobs.NewRunner(r.s.deps.Store, events.NewBroker(), 2)
	r.s.deps.Runner = r.runner
	registerForeignJobs(r.runner, r.s)
	jctx, cancel := context.WithCancel(context.Background())
	if err := r.runner.Start(jctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		r.runner.Wait()
	})
	srcs, err := r.s.InspectPanelRestore(ctx, r.keys, "")
	if err != nil || len(srcs) != 1 || srcs[0].Problem != "" || len(srcs[0].Snapshots) != 1 || srcs[0].Snapshots[0].Panel {
		t.Fatalf("sources %+v %v", srcs, err)
	}
	r.source, r.snap = srcs[0].ID, srcs[0].Snapshots[0].ID
	return r
}

func (r *foreignRig) from() BackupForeignSource {
	return BackupForeignSource{Keys: r.keys, Source: r.source, Snapshot: r.snap}
}

func (r *foreignRig) input(mode string, items ...string) BackupForeignRestoreInput {
	return BackupForeignRestoreInput{BackupForeignSource: r.from(), Mode: mode, Items: items}
}

func (r *foreignRig) left(t *testing.T) []string {
	t.Helper()
	left, _ := filepath.Glob(filepath.Join(r.s.backupsDir("tmp"), "panel-restore-*"))
	r.s.panelRestore.mu.Lock()
	defer r.s.panelRestore.mu.Unlock()
	for id := range r.s.panelRestore.reqs {
		left = append(left, "request "+id)
	}
	return left
}

func (r *foreignRig) restore(t *testing.T, step string, in BackupForeignRestoreInput) (*jobs.Job, *BackupRestoreDetails) {
	t.Helper()
	id, err := r.s.StartForeignRestore(t.Context(), in, "admin")
	if err != nil {
		t.Fatalf("%s: %v", step, err)
	}
	j := waitJob(t, r.runner, id)
	if strings.Contains(string(j.Params), r.pass) || strings.Contains(string(j.Params), "RESTIC_") {
		t.Fatalf("%s: job params hold the keys: %s", step, j.Params)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(r.left(t)) > 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if left := r.left(t); len(left) > 0 {
		t.Fatalf("%s: credentials left: %v", step, left)
	}
	var d BackupRestoreDetails
	if err := json.Unmarshal(j.Result, &d); err != nil {
		t.Fatalf("%s: result %s: %v", step, j.Result, err)
	}
	return j, &d
}

func TestForeignRestore(t *testing.T) {
	r := newForeignRig(t)
	ctx := t.Context()
	keys := []string{"path:" + r.site, "pg:i1/app", "volume:docker/data"}
	tag := short8(r.snap)

	items, err := r.s.ForeignContents(ctx, r.from())
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, it := range items {
		got = append(got, it.Key)
	}
	slices.Sort(got)
	if !slices.Equal(got, keys) {
		t.Fatalf("contents %v", got)
	}
	files, err := r.s.ForeignFiles(ctx, BackupForeignFilesInput{BackupForeignSource: r.from(), Item: "path:" + r.site})
	var names []string
	for _, e := range files.Entries {
		if e.Name != "blk" {
			names = append(names, e.Name)
		}
	}
	if err != nil || !slices.Equal(names, []string{"assets", "bin", "index.html"}) {
		t.Fatalf("files %+v %v", files, err)
	}
	for name, c := range map[string]struct {
		in    BackupForeignSource
		field string
	}{
		"unknown source": {BackupForeignSource{Keys: r.keys, Source: "0011223344556677", Snapshot: r.snap}, "source"},
		"latest":         {BackupForeignSource{Keys: r.keys, Source: r.source, Snapshot: "latest"}, "snapshot"},
		"missing":        {BackupForeignSource{Keys: r.keys, Source: r.source, Snapshot: strings.Repeat("ab", 32)}, "snapshot"},
		"bad keys":       {BackupForeignSource{Keys: "nothing here", Source: r.source, Snapshot: r.snap}, "keys"},
	} {
		if _, err := r.s.ForeignContents(ctx, c.in); fieldOf(err) != c.field {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if left := r.left(t); len(left) > 0 {
		t.Fatalf("reads left credentials: %v", left)
	}

	p, err := r.s.PlanForeignRestore(ctx, r.input("copy", keys...))
	if err != nil {
		t.Fatal(err)
	}
	if pi := planFor(p, "pg:i1/app"); pi.Blocker != "choose a PostgreSQL instance on this server" || len(p.Blockers) != 1 {
		t.Fatalf("plan without an instance %+v", p)
	}
	in := r.input("copy", keys...)
	in.Instances = map[string]string{"pg:i1/app": "local"}
	p, err = r.s.PlanForeignRestore(ctx, in)
	if err != nil || len(p.Blockers) != 0 {
		t.Fatalf("copy plan %+v %v", p, err)
	}
	if pi := planFor(p, "pg:i1/app"); pi.Instance != "local" || pi.Target != "app_restored_"+tag || pi.Owner != "app" || pi.Action != "new" {
		t.Fatalf("database plan %+v", pi)
	}
	if pi := planFor(p, "volume:docker/data"); pi.Target != "data-restored-"+tag || pi.Action != "new" {
		t.Fatalf("volume plan %+v", pi)
	}
	if pi := planFor(p, "path:"+r.site); !slices.ContainsFunc(pi.Notes, func(n string) bool { return strings.Contains(n, "setuid") }) {
		t.Fatalf("folder plan says nothing of setuid bits: %+v", pi)
	}
	if len(r.pg.restores) != 0 || len(r.vols.vols) != 0 {
		t.Fatal("the plan changed something")
	}
	for name, mut := range map[string]func(*BackupForeignRestoreInput){
		"instance of an item not chosen": func(in *BackupForeignRestoreInput) {
			in.Items = []string{"path:" + r.site}
			in.Instances = map[string]string{"pg:i1/app": "local"}
		},
		"instance of a folder": func(in *BackupForeignRestoreInput) { in.Instances = map[string]string{"path:" + r.site: "local"} },
		"empty instance":       func(in *BackupForeignRestoreInput) { in.Instances = map[string]string{"pg:i1/app": ""} },
	} {
		bad := r.input("copy", keys...)
		mut(&bad)
		if _, err := r.s.PlanForeignRestore(ctx, bad); fieldOf(err) != "instances" {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := r.s.StartForeignRestore(ctx, bad, "admin"); fieldOf(err) != "instances" {
			t.Fatalf("%s: start: %v", name, err)
		}
	}

	j, d := r.restore(t, "copy restore", in)
	if j.Status != jobs.StatusSucceeded || len(d.Results) != 3 {
		t.Fatalf("copy restore %+v %+v", j, d)
	}
	dir := r.s.copiesDir(j.ID)
	if b, err := os.ReadFile(filepath.Join(dir, stripRoot(r.site), "assets", "app.css")); err != nil || string(b) != "body{}" {
		t.Fatalf("folder copy %q %v", b, err)
	}
	noSetIDs(t, "copy", filepath.Join(dir, stripRoot(r.site), "bin"))
	r.untrusted(t, "copy", j, filepath.Join(dir, stripRoot(r.site)))
	if last := r.pg.restores[len(r.pg.restores)-1]; last.Instance != "local" || last.Database != "app_restored_"+tag || last.Mode != "new" || last.Owner != "app" {
		t.Fatalf("database copy %+v", last)
	}
	vi := slices.IndexFunc(r.vols.vols, func(v containers.VolumeItem) bool { return v.Name == "data-restored-"+tag })
	if vi < 0 {
		t.Fatalf("volume copy missing: %+v", r.vols.vols)
	}
	if b, err := os.ReadFile(filepath.Join(r.vols.vols[vi].Mountpoint, "db", "file")); err != nil || string(b) != "v1" {
		t.Fatalf("volume copy data %q %v", b, err)
	}
	copies, err := r.s.RestoreCopies(ctx)
	if err != nil || len(copies.Copies) != 1 || !copies.Copies[0].Foreign || copies.Copies[0].SetName != "data" || copies.Copies[0].Snapshot != tag || len(copies.Copies[0].Items) != 1 {
		t.Fatalf("copies %+v %v", copies, err)
	}

	if err := os.RemoveAll(r.site); err != nil {
		t.Fatal(err)
	}
	writeTree(t, r.site, map[string]string{"local/run": "local"})
	localRun := filepath.Join(r.site, "local", "run")
	if err := os.Chmod(localRun, 0o750|os.ModeSetuid); err != nil {
		t.Fatal(err)
	}
	in = r.input("original", keys...)
	in.Instances = map[string]string{"pg:i1/app": "local"}
	r.s.deps.ForeignRoots = []string{filepath.Join(filepath.Dir(r.sites), "apps")}
	p, err = r.s.PlanForeignRestore(ctx, in)
	if err != nil || !strings.Contains(planFor(p, "path:"+r.site).Blocker, "only inside") || len(p.Blockers) != 1 {
		t.Fatalf("folder outside the roots %+v %v", p, err)
	}
	restores := len(r.pg.restores)
	j, d = r.restore(t, "in place outside the roots", in)
	if j.Status != jobs.StatusFailed || len(r.pg.restores) != restores || !strings.Contains(j.Error, "nothing was restored") {
		t.Fatalf("blocked restore ran: %+v %+v", j, d)
	}
	if _, err := os.Stat(filepath.Join(r.site, "index.html")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("blocked restore wrote the folder: %v", err)
	}
	if fi, err := os.Lstat(localRun); err != nil || fi.Mode() != 0o750|os.ModeSetuid {
		t.Fatalf("blocked restore changed a local file: %v %v", fi.Mode(), err)
	}

	r.s.deps.ForeignRoots = []string{r.sites}
	p, err = r.s.PlanForeignRestore(ctx, in)
	if err != nil || len(p.Blockers) != 0 {
		t.Fatalf("in place plan %+v %v", p, err)
	}
	if pi := planFor(p, "pg:i1/app"); pi.Action != "replace" || pi.Keeps != "safety_dump" || pi.Instance != "local" {
		t.Fatalf("database in place %+v", pi)
	}
	if pi := planFor(p, "volume:docker/data"); pi.Action != "new" || pi.Target != "data" {
		t.Fatalf("volume in place %+v", pi)
	}
	if pi := planFor(p, "path:"+r.site); pi.Action != "replace" || pi.Target != r.site {
		t.Fatalf("folder in place %+v", pi)
	}
	j, d = r.restore(t, "in place", in)
	if j.Status != jobs.StatusSucceeded {
		t.Fatalf("in place %+v %+v", j, d)
	}
	if b, err := os.ReadFile(filepath.Join(r.site, "index.html")); err != nil || string(b) != "hello" {
		t.Fatalf("folder in place %q %v", b, err)
	}
	noSetIDs(t, "in place", filepath.Join(r.site, "bin"))
	r.untrusted(t, "in place", j, r.site)
	if _, err := os.Lstat(localRun); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("in place kept a local file: %v", err)
	}
	if last := r.pg.restores[len(r.pg.restores)-1]; last.Instance != "local" || last.Database != "app" || last.Mode != "clean" {
		t.Fatalf("database in place %+v", last)
	}
	vi = slices.IndexFunc(r.vols.vols, func(v containers.VolumeItem) bool { return v.Name == "data" })
	if vi < 0 {
		t.Fatalf("volume not created: %+v", r.vols.vols)
	}
	if b, err := os.ReadFile(filepath.Join(r.vols.vols[vi].Mountpoint, "db", "file")); err != nil || string(b) != "v1" {
		t.Fatalf("volume data %q %v", b, err)
	}
	if res := d.Results; len(res) != 3 || slices.ContainsFunc(res, func(x BackupRestoreResult) bool { return x.Error != "" }) {
		t.Fatalf("results %+v", res)
	}

	tool := filepath.Join(r.site, "bin", "tool")
	if err := os.WriteFile(tool, []byte("local"), 0o700); err != nil {
		t.Fatal(err)
	}
	in = r.input("original", "path:"+r.site)
	in.Subpaths = map[string][]string{"path:" + r.site: {"bin/tool"}}
	j, d = r.restore(t, "one file in place", in)
	if j.Status != jobs.StatusSucceeded {
		t.Fatalf("one file %+v %+v", j, d)
	}
	if b, err := os.ReadFile(tool); err != nil || string(b) != "#!/bin/sh\n" {
		t.Fatalf("one file %q %v", b, err)
	}
	noSetIDs(t, "one file", filepath.Join(r.site, "bin"))
}

func TestForeignStorageErrorsNameTheStorage(t *testing.T) {
	r := newForeignRig(t)
	if err := os.Rename(filepath.Join(r.repo, "keys"), filepath.Join(r.repo, "keys.off")); err != nil {
		t.Fatal(err)
	}
	_, err := r.s.ForeignContents(t.Context(), r.from())
	var se *StorageError
	if !errors.As(err, &se) || se.Storage != "far" {
		t.Fatalf("contents: %T %v", err, err)
	}
	in := r.input("copy", "path:"+r.site)
	if _, err := r.s.PlanForeignRestore(t.Context(), in); !errors.As(err, &se) || se.Storage != "far" {
		t.Fatalf("plan: %T %v", err, err)
	}
	j, _ := r.restore(t, "restore of an unreadable repository", in)
	if j.Status != jobs.StatusFailed || !strings.Contains(j.Error, "far") {
		t.Fatalf("job %+v", j)
	}
}

func TestForeignRestoreRequestGone(t *testing.T) {
	r := newForeignRig(t)
	j, err := r.runner.Submit(t.Context(), jobs.Spec{Kind: JobForeignRestore, Target: "data", Params: ForeignRestoreParams{Request: uuid.Must(uuid.NewV7()).String(), Set: "data", Snapshot: r.snap, Mode: "copy", Items: []string{"pg:i1/app"}}})
	if err != nil {
		t.Fatal(err)
	}
	if got := waitJob(t, r.runner, j.ID); got.Status != jobs.StatusFailed || got.Error != ErrRequestGone.Error() {
		t.Fatalf("job %+v", got)
	}
}

func TestForeignBlockers(t *testing.T) {
	f := &foreignTarget{roots: []string{"/srv/sites", "/srv/apps"}}
	for name, c := range map[string]struct {
		it     BackupItem
		src    BackupSource
		pi     BackupRestorePlanItem
		blocks bool
	}{
		"panel":               {BackupItem{Key: SourcePanel, Kind: SourcePanel}, BackupSource{}, BackupRestorePlanItem{Action: "files"}, true},
		"folder as files":     {BackupItem{Key: "path:/etc", Kind: SourcePath, Paths: []string{"/etc"}}, BackupSource{}, BackupRestorePlanItem{Action: "files"}, false},
		"folder in a root":    {BackupItem{Key: "path:/srv/sites/demo", Kind: SourcePath, Paths: []string{"/srv/sites/demo"}}, BackupSource{}, BackupRestorePlanItem{Action: "replace"}, false},
		"the root itself":     {BackupItem{Key: "path:/srv/apps", Kind: SourcePath, Paths: []string{"/srv/apps"}}, BackupSource{}, BackupRestorePlanItem{Action: "replace"}, true},
		"the root with picks": {BackupItem{Key: "path:/srv/apps", Kind: SourcePath, Paths: []string{"/srv/apps"}}, BackupSource{}, BackupRestorePlanItem{Action: "replace", Paths: []string{"shop"}}, false},
		"folder outside":      {BackupItem{Key: "path:/etc", Kind: SourcePath, Paths: []string{"/etc"}}, BackupSource{}, BackupRestorePlanItem{Action: "new"}, true},
		"sibling prefix":      {BackupItem{Key: "path:/srv/sites2/x", Kind: SourcePath, Paths: []string{"/srv/sites2/x"}}, BackupSource{}, BackupRestorePlanItem{Action: "new"}, true},
		"docker volume":       {BackupItem{Key: "volume:docker/data", Kind: SourceVolume}, BackupSource{Kind: SourceVolume, Runtime: "docker", Volume: "data"}, BackupRestorePlanItem{Action: "new", Target: "data"}, false},
		"old manifest volume": {BackupItem{Key: "volume:docker/data", Kind: SourceVolume}, BackupSource{Kind: SourceVolume, Volume: "data"}, BackupRestorePlanItem{Action: "new", Target: "data"}, false},
		"rootless volume":     {BackupItem{Key: "volume:rl1/data", Kind: SourceVolume}, BackupSource{Kind: SourceVolume, Runtime: "rl1", Volume: "data"}, BackupRestorePlanItem{Action: "replace", Target: "data"}, true},
		"rootless as files":   {BackupItem{Key: "volume:rl1/data", Kind: SourceVolume}, BackupSource{Kind: SourceVolume, Runtime: "rl1", Volume: "data"}, BackupRestorePlanItem{Action: "files"}, false},
		"bad volume name":     {BackupItem{Key: "volume:docker/x", Kind: SourceVolume}, BackupSource{Kind: SourceVolume, Runtime: "docker", Volume: "-x"}, BackupRestorePlanItem{Action: "new", Target: "-x"}, true},
	} {
		if got := f.blocker(c.it, c.src, c.pi); (got != "") != c.blocks {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func (r *foreignRig) untrusted(t *testing.T, step string, j *jobs.Job, dir string) {
	t.Helper()
	if os.Geteuid() != 0 {
		return
	}
	if fi, err := os.Lstat(filepath.Join(dir, "blk")); err == nil && fi.Mode()&(fs.ModeDevice|fs.ModeCharDevice) != 0 || err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s: device file restored: %v", step, err)
	}
	if n, err := unix.Getxattr(filepath.Join(dir, "bin", "cap"), "security.capability", nil); n > 0 || !errors.Is(err, unix.ENODATA) {
		t.Fatalf("%s: capability restored: %d %v", step, n, err)
	}
	if dir != r.site {
		return
	}
	pin, err := pinDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pin.Close() }()
	parent, ok := pin.stageParent()
	if !ok {
		return
	}
	_ = parent.Close()
	lines, err := r.runner.Logs(t.Context(), j.ID, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(lines, func(l jobs.LogLine) bool { return strings.Contains(l.Line, "Skipped the device file blk") }) {
		t.Fatalf("%s: not restored through a staging folder: %+v", step, lines)
	}
	t.Logf("%s: restored through a staging folder", step)
}

func noSetIDs(t *testing.T, step, dir string) {
	t.Helper()
	for _, name := range []string{"tool", "group"} {
		fi, err := os.Lstat(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if fi.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 || fi.Mode().Perm() != 0o755 {
			t.Fatalf("%s: %s has mode %v", step, name, fi.Mode())
		}
	}
}

func TestUntrustTree(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(root, "outside")
	writeTree(t, root, map[string]string{"outside": "x", "tree/a/run": "x", "tree/plain": "x", "tree/locked/x": "x", "tree/z/late": "x"})
	for name, mode := range map[string]os.FileMode{"outside": 0o755 | os.ModeSetuid, "tree/a/run": 0o750 | os.ModeSetuid | os.ModeSetgid | os.ModeSticky, "tree/plain": 0o640, "tree/z/late": 0o711 | os.ModeSetgid} {
		if err := os.Chmod(filepath.Join(root, name), mode); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(root, "tree", "a", "link")); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(root, "tree", "fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(root, "tree", "a"), 0o775|os.ModeSetgid); err != nil {
		t.Fatal(err)
	}
	locked := filepath.Join(root, "tree", "locked")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	log := &testLog{t: t}
	err := untrustTree(filepath.Join(root, "tree"), log)
	if os.Geteuid() != 0 && err == nil {
		t.Fatal("an unreadable folder passed")
	}
	for name, want := range map[string]os.FileMode{"outside": 0o755 | os.ModeSetuid, "tree/a/run": 0o750 | os.ModeSticky, "tree/plain": 0o640, "tree/z/late": 0o711, "tree/a": 0o775 | os.ModeDir | os.ModeSetgid, "tree/fifo": 0o600 | os.ModeNamedPipe} {
		fi, err := os.Lstat(filepath.Join(root, name))
		if err != nil || fi.Mode() != want {
			t.Errorf("%s: %v %v, want %v", name, fi.Mode(), err, want)
		}
	}
	if os.Geteuid() != 0 {
		return
	}
	dev := filepath.Join(root, "tree", "blk")
	if err := unix.Mknod(dev, unix.S_IFBLK|0o600, int(unix.Mkdev(8, 0))); err != nil {
		t.Fatal(err)
	}
	if err := untrustTree(filepath.Join(root, "tree"), log); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(dev); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("device file kept: %v", err)
	}
}

func TestUntrustedTarEntries(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	uid, gid := os.Getuid(), os.Getgid()
	for _, h := range []*tar.Header{
		{Name: "d/", Typeflag: tar.TypeDir, Mode: 0o2775, Uid: uid, Gid: gid, Format: tar.FormatPAX},
		{Name: "d/tool", Typeflag: tar.TypeReg, Mode: 0o4755, Uid: uid, Gid: gid, Size: 1, Format: tar.FormatPAX, PAXRecords: map[string]string{xattrPAX + "security.capability": "x"}},
		{Name: "d/dev", Typeflag: tar.TypeBlock, Mode: 0o666, Devmajor: 8, Format: tar.FormatPAX},
	} {
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			if _, err := tw.Write([]byte("x")); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	for _, untrusted := range []bool{false, true} {
		dir := t.TempDir()
		log := &testLog{t: t}
		if err := extractWith(t.Context(), bytes.NewReader(buf.Bytes()), dir, extractOpts{log: log, untrusted: untrusted}); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Lstat(filepath.Join(dir, "d", "tool"))
		if err != nil {
			t.Fatal(err)
		}
		want := os.FileMode(0o755)
		if !untrusted {
			want |= os.ModeSetuid
		}
		if fi.Mode() != want {
			t.Errorf("untrusted %v: tool mode %v, want %v", untrusted, fi.Mode(), want)
		}
		if fi, err := os.Lstat(filepath.Join(dir, "d")); err != nil || fi.Mode()&os.ModeSetgid == 0 {
			t.Errorf("untrusted %v: folder lost setgid: %v %v", untrusted, fi.Mode(), err)
		}
		if _, err := os.Lstat(filepath.Join(dir, "d", "dev")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("untrusted %v: device file made: %v", untrusted, err)
		}
		tried := slices.ContainsFunc(log.lines, func(l string) bool { return strings.Contains(l, "security.capability") })
		if os.Geteuid() != 0 && tried == untrusted {
			t.Errorf("untrusted %v: capability tried %v: %q", untrusted, tried, log.lines)
		}
	}
}

func TestForeignKeysLatestAndDatabaseInPlace(t *testing.T) {
	r := newForeignRig(t)
	ctx := t.Context()
	k, err := r.s.OpenForeignKeys(r.keys, "")
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	latest := k.Latest(ctx)
	if len(latest) != 1 || latest[0].Snapshot != r.snap || !slices.Contains(latest[0].Paths, r.site) {
		t.Fatalf("latest %+v", latest)
	}
	var keys []string
	for _, it := range latest[0].Items {
		keys = append(keys, it.Key)
	}
	slices.Sort(keys)
	if want := []string{"path:" + r.site, "pg:i1/app", "volume:docker/data"}; !slices.Equal(keys, want) {
		t.Fatalf("items %v, want %v", keys, want)
	}
	in := ForeignInPlace{Source: r.source, Snapshot: r.snap, Items: []string{"pg:i1/app"}}
	if _, err := k.RestoreInPlace(ctx, &testLog{t: t}, in, "", "admin"); err == nil || len(r.pg.restores) != 0 {
		t.Fatalf("a database without an instance here: %v %+v", err, r.pg.restores)
	}
	r.pg.facts = map[string]postgres.RestoreFacts{"local/app": {Role: true}}
	in.Instances = map[string]string{"pg:i1/app": "local"}
	d, err := k.RestoreInPlace(ctx, &testLog{t: t}, in, "", "admin")
	if err != nil || len(r.pg.restores) != 1 {
		t.Fatalf("database in place: %v %+v %+v", err, d, r.pg.restores)
	}
	if p := r.pg.restores[0]; p.Instance != "local" || p.Database != "app" || p.Owner != "app" {
		t.Fatalf("restore %+v", p)
	}
	if len(d.Results) != 1 || d.Results[0].Action != "new" || d.Results[0].Instance != "local" {
		t.Fatalf("results %+v", d.Results)
	}
}
