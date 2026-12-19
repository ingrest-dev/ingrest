package backups

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/postgres"
)

var restoreKeys = func(r *archiveRig) []string {
	return []string{"pg:i1/app", "volume:docker/data", "path:" + r.src}
}

func (r *archiveRig) plan(step string, in BackupRestoreInput) *BackupRestorePlan {
	r.Helper()
	in.Storage, in.Items = r.st, slices.Clone(in.Items)
	p, err := r.s.PlanRestore(r.Context(), r.set, in)
	if err != nil {
		r.Fatalf("%s: plan: %v", step, err)
	}
	if len(p.Items) != len(in.Items) {
		r.Fatalf("%s: plan has %d items for %d asked", step, len(p.Items), len(in.Items))
	}
	for _, pi := range p.Items {
		if pi.Blocker != "" && !slices.ContainsFunc(p.Blockers, func(b string) bool { return strings.HasSuffix(b, pi.Blocker) }) {
			r.Fatalf("%s: item blocker %q missing from %v", step, pi.Blocker, p.Blockers)
		}
	}
	return p
}

func (r *archiveRig) startRestore(step string, in BackupRestoreInput) (*BackupRun, *testLog) {
	r.Helper()
	in.Storage, in.Items = r.st, slices.Clone(in.Items)
	if err := r.s.PrepareRestore(r.Context(), r.set, &in); err != nil {
		r.Fatalf("%s: prepare: %v", step, err)
	}
	id := r.newRun("restore")
	r.s.setDetails(r.Context(), id, &BackupRestoreDetails{Mode: in.Mode, Items: in.Items, Results: []BackupRestoreResult{}})
	l := &testLog{t: r.T}
	_ = r.s.Handle(r.Context(), l, RunParams{Run: id, Set: r.set, Restore: &in})
	row, err := r.s.deps.Store.Q.GetBackupRun(r.Context(), id)
	if err != nil {
		r.Fatal(err)
	}
	run := runView(row)
	if run.Restore == nil || run.Restore.Mode != in.Mode || !slices.Equal(run.Restore.Items, in.Items) {
		r.Fatalf("%s: run details %+v", step, run.Restore)
	}
	if run.Status != "running" && len(run.Restore.Results) != len(in.Items) {
		r.Fatalf("%s: %d results for %d items: %+v", step, len(run.Restore.Results), len(in.Items), run.Restore.Results)
	}
	if got := r.s.restoreDetails(r.Context(), RunParams{Run: id, Restore: &in}); got == nil || len(got.Results) != len(run.Restore.Results) {
		r.Fatalf("%s: job result %+v", step, got)
	}
	runs, err := r.s.Runs(r.Context(), r.set, 50)
	if err != nil || !slices.ContainsFunc(runs, func(x BackupRun) bool { return x.ID == id && x.Restore != nil }) {
		r.Fatalf("%s: runs list lacks the restore details: %v", step, err)
	}
	return run, l
}

func resultFor(t *testing.T, run *BackupRun, key string) BackupRestoreResult {
	t.Helper()
	i := slices.IndexFunc(run.Restore.Results, func(x BackupRestoreResult) bool { return x.Key == key })
	if i < 0 {
		t.Fatalf("no result for %s in %+v", key, run.Restore.Results)
	}
	return run.Restore.Results[i]
}

func TestRestorePlanCopySequence(t *testing.T) {
	r := newArchiveRig(t, BackupKeep{Daily: 5})
	put(t, r.src, map[string]string{"a.txt": "one", "sub/b.txt": "two"})
	put(t, r.vol, map[string]string{"db/file": "v1"})
	first := r.backup("first backup")
	tag := strings.ToLower(first)
	keys := restoreKeys(r)

	before := len(r.vols.calls)
	p := r.plan("copy plan", BackupRestoreInput{Snapshot: first, Mode: "copy", Items: keys})
	if len(p.Blockers) != 0 || p.Dir != r.s.backupsDir("restores") {
		t.Fatalf("copy plan %+v", p)
	}
	want := map[string][3]string{
		"pg:i1/app":          {"new", "app_restored_" + tag, "app"},
		"volume:docker/data": {"new", "data-restored-" + tag, ""},
		"path:" + r.src:      {"files", r.src, ""},
	}
	for _, pi := range p.Items {
		w := want[pi.Key]
		if pi.Action != w[0] || pi.Target != w[1] || pi.Owner != w[2] || pi.Keeps != "none" {
			t.Fatalf("copy plan item %+v, want %v", pi, w)
		}
	}
	if len(r.pg.restores) != 0 || len(r.vols.calls) != before || len(r.vols.vols) != 1 {
		t.Fatal("the plan changed something")
	}
	if _, err := os.Stat(r.s.backupsDir("restores")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the plan created the restores folder: %v", err)
	}

	run, l := r.startRestore("copy restore", BackupRestoreInput{Snapshot: first, Mode: "copy", Items: keys})
	if run.Status != "succeeded" {
		t.Fatalf("copy restore %+v", run)
	}
	dir := r.s.backupsDir("restores", run.ID)
	if run.Restore.Target != dir {
		t.Fatalf("details target %q", run.Restore.Target)
	}
	if res := resultFor(t, run, "pg:i1/app"); res.Target != "app_restored_"+tag || res.Owner != "app" || res.Instance != "i1" || res.Error != "" {
		t.Fatalf("database result %+v", res)
	}
	if last := r.pg.restores[len(r.pg.restores)-1]; last.Database != "app_restored_"+tag || last.Owner != "app" || last.Mode != "new" {
		t.Fatalf("database copy %+v", last)
	}
	res := resultFor(t, run, "path:"+r.src)
	if res.Action != "files" || res.Target != filepath.Join(dir, stripRoot(r.src)) {
		t.Fatalf("folder result %+v", res)
	}
	if b, err := os.ReadFile(filepath.Join(res.Target, "sub", "b.txt")); err != nil || string(b) != "two" {
		t.Fatalf("copied file %q %v", b, err)
	}
	if !slices.ContainsFunc(r.vols.vols, func(v containers.VolumeItem) bool { return v.Name == "data-restored-"+tag }) {
		t.Fatalf("volume copy missing: %+v", r.vols.vols)
	}
	if slices.ContainsFunc(l.lines, func(s string) bool { return strings.Contains(s, "created restic repository") }) {
		t.Fatal("restic init output in the job log")
	}

	again := r.plan("second copy of the same snapshot", BackupRestoreInput{Snapshot: first, Mode: "copy", Items: keys})
	if len(again.Blockers) != 2 || planFor(again, "pg:i1/app").Blocker == "" || planFor(again, "volume:docker/data").Blocker == "" {
		t.Fatalf("taken copy names are no blockers: %+v", again)
	}
	restores := len(r.pg.restores)
	run, _ = r.startRestore("start despite the blockers", BackupRestoreInput{Snapshot: first, Mode: "copy", Items: keys})
	if run.Status != "failed" || !strings.HasPrefix(run.Error, "nothing was restored") || len(r.pg.restores) != restores {
		t.Fatalf("blocked restore ran: %+v", run)
	}
	for _, res := range run.Restore.Results {
		if res.Error == "" {
			t.Fatalf("blocked restore result without an error: %+v", res)
		}
	}

	r.clock = r.clock.Add(time.Hour)
	put(t, r.src, map[string]string{"a.txt": "changed"})
	second := r.backup("second backup")
	p = r.plan("copy of another snapshot", BackupRestoreInput{Snapshot: second, Mode: "copy", Items: keys})
	if len(p.Blockers) != 0 || planFor(p, "pg:i1/app").Target != "app_restored_"+strings.ToLower(second) {
		t.Fatalf("copy of another snapshot %+v", p)
	}
	run, _ = r.startRestore("second copy", BackupRestoreInput{Snapshot: second, Mode: "copy", Items: keys})
	if run.Status != "succeeded" {
		t.Fatalf("second copy %+v", run)
	}
}

func TestRestorePlanOwner(t *testing.T) {
	r := newArchiveRig(t, BackupKeep{Daily: 5})
	snap := r.backup("backup")
	cases := []struct {
		name  string
		facts postgres.RestoreFacts
		mode  string
		owner string
		act   string
		note  bool
	}{
		{"copy owned like the source", postgres.RestoreFacts{Exists: true, Owner: "shop"}, "copy", "shop", "new", false},
		{"copy of a dropped database with its role", postgres.RestoreFacts{Role: true}, "copy", "app", "new", false},
		{"copy without a role", postgres.RestoreFacts{}, "copy", "postgres", "new", true},
		{"in place keeps the owner", postgres.RestoreFacts{Exists: true, Owner: "shop"}, "original", "shop", "replace", false},
		{"in place of a dropped database with its role", postgres.RestoreFacts{Role: true}, "original", "app", "new", false},
		{"in place without a role", postgres.RestoreFacts{}, "original", "postgres", "new", true},
	}
	for _, c := range cases {
		r.pg.facts = map[string]postgres.RestoreFacts{"i1/app": c.facts}
		pi := planFor(r.plan(c.name, BackupRestoreInput{Snapshot: snap, Mode: c.mode, Items: []string{"pg:i1/app"}}), "pg:i1/app")
		if pi.Owner != c.owner || pi.Action != c.act || (len(pi.Notes) > 0) != c.note || pi.Blocker != "" {
			t.Fatalf("%s: %+v", c.name, pi)
		}
		if c.act == "replace" && pi.Keeps != "safety_dump" {
			t.Fatalf("%s: keeps %q", c.name, pi.Keeps)
		}
		run, _ := r.startRestore(c.name, BackupRestoreInput{Snapshot: snap, Mode: c.mode, Items: []string{"pg:i1/app"}})
		last := r.pg.restores[len(r.pg.restores)-1]
		if run.Status != "succeeded" || last.Database != pi.Target || (c.act == "new" && last.Owner != c.owner) {
			t.Fatalf("%s: run %+v restore %+v", c.name, run, last)
		}
		if res := resultFor(t, run, "pg:i1/app"); c.act == "replace" && res.Safety != "dump-app" {
			t.Fatalf("%s: safety dump not in the result: %+v", c.name, res)
		}
	}
	r.pg.factsErr = postgres.ErrNotFound
	if pi := planFor(r.plan("instance gone", BackupRestoreInput{Snapshot: snap, Mode: "copy", Items: []string{"pg:i1/app"}}), "pg:i1/app"); !strings.Contains(pi.Blocker, "not on this server") {
		t.Fatalf("missing instance: %+v", pi)
	}
}

func TestRestorePlanInPlace(t *testing.T) {
	r := newArchiveRig(t, BackupKeep{Daily: 5})
	put(t, r.src, map[string]string{"a.txt": "one"})
	put(t, r.vol, map[string]string{"db/file": "v1"})
	r.vols.vols[0].Containers = []containers.ContainerRef{{ID: "c1abcdef0123", Name: "web", State: "running"}, {ID: "c2", Name: "old", State: "exited"}}
	snap := r.backup("backup")
	keys := restoreKeys(r)

	p := r.plan("in place", BackupRestoreInput{Snapshot: snap, Mode: "original", Items: keys})
	if len(p.Blockers) != 0 || p.Dir != "" {
		t.Fatalf("in place plan %+v", p)
	}
	for _, pi := range p.Items {
		want := map[string]string{"pg:i1/app": "safety_dump", "volume:docker/data": "safety_snapshot", "path:" + r.src: "safety_snapshot"}[pi.Key]
		if pi.Action != "replace" || pi.Keeps != want {
			t.Fatalf("in place item %+v", pi)
		}
	}
	if v := planFor(p, "volume:docker/data"); !slices.Equal(v.Stops, []string{"web"}) || v.Target != "data" {
		t.Fatalf("volume plan %+v", v)
	}

	put(t, r.src, map[string]string{"a.txt": "edited", "extra.txt": "x"})
	edited := tree(t, r.src)
	r.pg.fail["restore"] = errors.New("pg_restore failed")
	run, l := r.startRestore("database fails first", BackupRestoreInput{Snapshot: snap, Mode: "original", Items: keys})
	if run.Status != "failed" || run.Restore.Results[0].Key != "pg:i1/app" || run.Restore.Results[0].Error == "" || run.Restore.Results[0].Target != "app" {
		t.Fatalf("failed database restore %+v %+v", run, run.Restore.Results)
	}
	for _, key := range keys[1:] {
		if res := resultFor(t, run, key); !strings.HasPrefix(res.Error, "not started") || res.Safety != "" {
			t.Fatalf("in-place item after a failed database: %+v", res)
		}
	}
	if got := tree(t, r.src); !same(got, edited) || slices.ContainsFunc(l.lines, func(s string) bool { return strings.Contains(s, "Safety snapshot") }) {
		t.Fatalf("the folder changed after the database failed: %v", got)
	}
	delete(r.pg.fail, "restore")

	run, _ = r.startRestore("in place", BackupRestoreInput{Snapshot: snap, Mode: "original", Items: keys})
	if run.Status != "succeeded" {
		t.Fatalf("in place restore %+v", run)
	}
	if res := resultFor(t, run, "pg:i1/app"); res.Safety != "dump-app" || res.Action != "replace" {
		t.Fatalf("database result %+v", res)
	}
	for _, key := range keys[1:] {
		if res := resultFor(t, run, key); res.Error != "" || res.Safety == "" || res.Action != "replace" {
			t.Fatalf("in place result %+v", res)
		}
	}
	if got := tree(t, r.src); !same(got, map[string]string{"a.txt": "one"}) {
		t.Fatalf("folder after the restore %v", got)
	}

	r.s.deps.PG = &holdFailPG{fakePG: r.pg}
	run, _ = r.startRestore("hold refused", BackupRestoreInput{Snapshot: snap, Mode: "original", Items: keys[:1]})
	if res := resultFor(t, run, "pg:i1/app"); run.Status != "failed" || res.Target != "app" || res.Instance != "i1" || res.Action != "replace" {
		t.Fatalf("an early database failure lost its plan: %+v", res)
	}
	r.s.deps.PG = r.pg

	r.vols.vols = r.vols.vols[:0]
	r.vols.root = t.TempDir()
	if pi := planFor(r.plan("volume gone", BackupRestoreInput{Snapshot: snap, Mode: "original", Items: keys[1:2]}), keys[1]); pi.Action != "new" || pi.Keeps != "none" || pi.Target != "data" {
		t.Fatalf("missing volume plan %+v", pi)
	}
	run, _ = r.startRestore("volume gone", BackupRestoreInput{Snapshot: snap, Mode: "original", Items: keys[1:2]})
	if run.Status != "succeeded" || len(r.vols.vols) != 1 || r.vols.vols[0].Name != "data" {
		t.Fatalf("missing volume restore %+v %+v", run, r.vols.vols)
	}
	if got := tree(t, r.vols.vols[0].Mountpoint); got["db/file"] != "v1" {
		t.Fatalf("recreated volume %v", got)
	}

	r.vols.vols[0].System = true
	r.vols.vols[0].Containers = []containers.ContainerRef{{ID: "sys", Name: "ingrest-edge", State: "running"}}
	if pi := planFor(r.plan("system volume", BackupRestoreInput{Snapshot: snap, Mode: "original", Items: keys[1:2]}), keys[1]); !strings.Contains(pi.Blocker, "system container") {
		t.Fatalf("system volume plan %+v", pi)
	}
	r.vols.vols[0].System = false

	if err := os.RemoveAll(r.src); err != nil {
		t.Fatal(err)
	}
	if pi := planFor(r.plan("folder gone", BackupRestoreInput{Snapshot: snap, Mode: "original", Items: keys[2:]}), keys[2]); pi.Action != "new" || pi.Keeps != "none" {
		t.Fatalf("missing folder plan %+v", pi)
	}
}

type holdFailPG struct{ *fakePG }

func (holdFailPG) Hold(context.Context, postgres.Logger, string) (func(), error) {
	return nil, errors.New("canceled while waiting")
}

func TestRestorePlanTargets(t *testing.T) {
	r := newArchiveRig(t, BackupKeep{Daily: 5})
	put(t, r.src, map[string]string{"a.txt": "one"})
	snap := r.backup("backup")
	items := []string{"path:" + r.src}

	for name, target := range map[string]string{
		"copies folder":  r.s.backupsDir("restores", "x"),
		"backups folder": r.s.backupsDir("keys"),
		"root":           "/",
	} {
		in := BackupRestoreInput{Storage: r.st, Snapshot: snap, Mode: "directory", Target: target, Items: items}
		if _, err := r.s.PlanRestore(t.Context(), r.set, in); err == nil {
			t.Fatalf("%s: plan accepted %s", name, target)
		}
		if err := r.s.PrepareRestore(t.Context(), r.set, &in); err == nil {
			t.Fatalf("%s: restore accepted %s", name, target)
		}
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(r.s.backupsDir(), link); err != nil {
		t.Fatal(err)
	}
	in := BackupRestoreInput{Storage: r.st, Snapshot: snap, Mode: "directory", Target: filepath.Join(link, "out"), Items: items}
	if err := r.s.PrepareRestore(t.Context(), r.set, &in); err == nil {
		t.Fatal("a link into the backups folder passed")
	}

	out := filepath.Join(t.TempDir(), "out")
	p := r.plan("folder", BackupRestoreInput{Snapshot: snap, Mode: "directory", Target: out, Items: append(items, "pg:i1/app")})
	if len(p.Blockers) != 0 || p.Dir != out || planFor(p, "pg:i1/app").Action != "files" {
		t.Fatalf("folder plan %+v", p)
	}
	in = BackupRestoreInput{Storage: r.st, Snapshot: snap, Mode: "directory", Target: out, Items: items}
	if err := r.s.PrepareRestore(t.Context(), r.set, &in); err != nil {
		t.Fatal(err)
	}
	put(t, out, map[string]string{"late.txt": "x"})
	id := r.newRun("restore")
	if err := r.s.Handle(t.Context(), &testLog{t: t}, RunParams{Run: id, Set: r.set, Restore: &in}); err == nil {
		t.Fatal("a folder filled after the plan was written into")
	}
	if got := tree(t, out); !same(got, map[string]string{"late.txt": "x"}) {
		t.Fatalf("blocked folder restore wrote %v", got)
	}
}

func TestRestorePlanArchiveFolderTargets(t *testing.T) {
	r := newArchiveRig(t, BackupKeep{Daily: 5})
	put(t, r.src, map[string]string{"a.txt": "one"})
	put(t, r.vol, map[string]string{"db/file": "v1"})
	snap := r.backup("backup")
	out := filepath.Join(t.TempDir(), "out")
	run, _ := r.startRestore("folder", BackupRestoreInput{Snapshot: snap, Mode: "directory", Target: out, Items: append(restoreKeys(r), SourcePanel)})
	if run.Status != "succeeded" || run.Restore.Target != out {
		t.Fatalf("folder restore %+v", run)
	}
	for _, res := range run.Restore.Results {
		if res.Action != "files" || !fsutil.Within(out, res.Target) {
			t.Fatalf("folder result %+v", res)
		}
		if _, err := os.Stat(res.Target); err != nil {
			t.Fatalf("%s: the result names %s, which is not there: %v", res.Key, res.Target, err)
		}
	}
	if got := resultFor(t, run, "volume:docker/data").Target; got != filepath.Join(out, "volumes", "data") {
		t.Fatalf("volume target %s", got)
	}
	run, _ = r.startRestore("database copy only", BackupRestoreInput{Snapshot: snap, Mode: "copy", Items: []string{"pg:i1/app"}})
	if run.Status != "succeeded" || run.Restore.Target != "" {
		t.Fatalf("a copy without files names a folder: %+v", run.Restore)
	}
}

func TestRestorePlanDatabaseChecks(t *testing.T) {
	r := newArchiveRig(t, BackupKeep{Daily: 5})
	snap := r.backup("backup")
	in := BackupRestoreInput{Snapshot: snap, Mode: "copy", Items: []string{"pg:i1/app"}}

	r.pg.factsErr = errors.New("dial tcp: connection refused")
	pi := planFor(r.plan("instance busy", in), "pg:i1/app")
	if pi.Blocker != "" || len(pi.Notes) != 1 || pi.Action != "new" {
		t.Fatalf("a busy instance blocks the plan: %+v", pi)
	}
	run, _ := r.startRestore("instance still down after the hold", in)
	if res := resultFor(t, run, "pg:i1/app"); run.Status != "failed" || !strings.Contains(res.Error, "connection refused") || len(r.pg.restores) != 0 {
		t.Fatalf("restore without an answer from PostgreSQL: %+v %+v", run, res)
	}
	r.pg.onHold = func() { r.pg.factsErr = nil }
	run, _ = r.startRestore("instance back after the hold", in)
	if res := resultFor(t, run, "pg:i1/app"); run.Status != "succeeded" || res.Owner != "app" || len(r.pg.restores) != 1 || r.pg.restores[0].Owner != "app" {
		t.Fatalf("restore after the instance came back: %+v %+v", run, res)
	}
	r.pg.onHold = nil

	r.pg.factsErr = postgres.ErrStandby
	if pi := planFor(r.plan("standby", BackupRestoreInput{Snapshot: snap, Mode: "original", Items: in.Items}), "pg:i1/app"); !strings.Contains(pi.Blocker, "standby") {
		t.Fatalf("standby: %+v", pi)
	}
	r.pg.factsErr = nil

	for _, c := range []struct{ db, mode, want string }{
		{"Shop", "copy", "refuses the name"},
		{"Shop", "original", ""},
		{"pg_x", "copy", "refuses the name"},
	} {
		pi := newPlanItem(BackupItem{Key: "pg:i1/" + c.db, Kind: SourcePG})
		r.pg.facts = map[string]postgres.RestoreFacts{"i1/" + c.db: {Exists: true, Owner: "o"}}
		if err := r.s.planDatabase(t.Context(), &pi, BackupSource{Kind: SourcePG, Instance: "i1", Database: c.db}, BackupRestoreInput{Snapshot: snap, Mode: c.mode}); err != nil {
			t.Fatal(err)
		}
		if c.want == "" && pi.Blocker != "" || c.want != "" && !strings.Contains(pi.Blocker, c.want) {
			t.Fatalf("%s %s: %+v", c.db, c.mode, pi)
		}
	}
}

func TestRestoreInPlaceGoesOnAfterAFolder(t *testing.T) {
	r := newArchiveRig(t, BackupKeep{Daily: 5})
	put(t, r.src, map[string]string{"a.txt": "one"})
	put(t, r.vol, map[string]string{"db/file": "v1"})
	snap := r.backup("backup")
	put(t, r.vol, map[string]string{"db/file": "v2"})
	r.vols.fail = map[string]error{}
	r.vols.vols[0].Containers = []containers.ContainerRef{{ID: "c1", Name: "web", State: "running"}}
	r.vols.fail["stop:c1"] = errors.New("container did not stop")
	put(t, r.src, map[string]string{"a.txt": "edited"})
	run, _ := r.startRestore("volume fails", BackupRestoreInput{Snapshot: snap, Mode: "original", Items: restoreKeys(r)})
	if run.Status != "partial" || resultFor(t, run, "volume:docker/data").Error == "" || resultFor(t, run, "path:"+r.src).Error != "" {
		t.Fatalf("a failed volume stopped the other items: %+v", run.Restore.Results)
	}
	if got := tree(t, r.src); got["a.txt"] != "one" {
		t.Fatalf("folder %v", got)
	}
}
