package backups

import (
	"archive/tar"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/containers"
)

func TestNormalizeSubpaths(t *testing.T) {
	items := []string{"path:/srv/a", "volume:docker/v", "pg:i1/app"}
	got, err := normalizeSubpaths(items, map[string][]string{"path:/srv/a": {"b/c", "b", "a-b", "x.txt", "b", "b/d/e"}, "volume:docker/v": {}})
	if err != nil || len(got) != 1 || !slices.Equal(got["path:/srv/a"], []string{"a-b", "b", "x.txt"}) {
		t.Fatalf("normalized %v %v", got, err)
	}
	for name, subs := range map[string]map[string][]string{
		"not an item":   {"path:/srv/other": {"x"}},
		"database":      {"pg:i1/app": {"x"}},
		"absolute":      {"path:/srv/a": {"/etc"}},
		"dot dot":       {"path:/srv/a": {"../etc"}},
		"inner dot dot": {"path:/srv/a": {"b/../../etc"}},
		"trailing":      {"path:/srv/a": {"b/"}},
		"empty part":    {"path:/srv/a": {"b//c"}},
		"empty":         {"path:/srv/a": {""}},
		"nul":           {"path:/srv/a": {"b\x00"}},
		"too many":      {"path:/srv/a": slices.Repeat([]string{"x"}, maxSubpaths+1)},
	} {
		if _, err := normalizeSubpaths(items, subs); err == nil {
			t.Errorf("%s: accepted %v", name, subs)
		}
	}
	if got, err := normalizeSubpaths(items, nil); got != nil || err != nil {
		t.Fatalf("no subpaths %v %v", got, err)
	}
}

type subRig struct {
	*archiveRig
	snap string
}

func subpathRig(t *testing.T) *subRig {
	r := newArchiveRig(t, BackupKeep{Daily: 5})
	put(t, r.src, map[string]string{"a.txt": "one", "other.txt": "keep me", "sub/b.txt": "two", "sub/deep/c.txt": "three", "side/d.txt": "four"})
	put(t, r.vol, map[string]string{"db/file": "v1", "db/extra": "e1", "top": "t1"})
	r.vols.vols[0].Containers = []containers.ContainerRef{{ID: "c1", Name: "web", State: "running"}}
	return &subRig{archiveRig: r, snap: r.backup("backup")}
}

func (r *subRig) edit() {
	put(r.T, r.src, map[string]string{"a.txt": "edited", "other.txt": "edited too", "sub/b.txt": "edited", "sub/new.txt": "added", "side/d.txt": "edited"})
	put(r.T, r.vol, map[string]string{"db/file": "v2", "db/extra": "e2", "top": "t2"})
}

func TestSubpathRestoreInPlace(t *testing.T) {
	r := subpathRig(t)
	r.edit()
	keys := []string{"path:" + r.src, "volume:docker/data"}
	subs := map[string][]string{"path:" + r.src: {"a.txt", "sub"}, "volume:docker/data": {"db/file"}}
	in := BackupRestoreInput{Snapshot: r.snap, Mode: "original", Items: keys, Subpaths: subs}
	p := r.plan("subpaths in place", in)
	if len(p.Blockers) != 0 || !slices.Equal(planFor(p, keys[0]).Paths, []string{"a.txt", "sub"}) || planFor(p, keys[1]).Keeps != "safety_snapshot" {
		t.Fatalf("plan %+v", p)
	}
	run, _ := r.startRestore("subpaths in place", in)
	if run.Status != "succeeded" || len(run.Restore.Subpaths) != 2 {
		t.Fatalf("restore %+v %+v", run, run.Restore)
	}
	want := map[string]string{"a.txt": "one", "other.txt": "edited too", "sub/b.txt": "two", "sub/deep/c.txt": "three", "side/d.txt": "edited"}
	if got := tree(t, r.src); !same(got, want) {
		t.Fatalf("folder after a partial restore %v", got)
	}
	if got := tree(t, r.vol); !same(got, map[string]string{"db/file": "v1", "db/extra": "e2", "top": "t2"}) {
		t.Fatalf("volume after a partial restore %v", got)
	}
	if !slices.Contains(r.vols.calls, "stop:c1") || !slices.Contains(r.vols.calls, "start:c1") {
		t.Fatalf("containers not stopped for a partial volume restore: %v", r.vols.calls)
	}
	raw, _ := os.ReadFile(filepath.Join(r.ctl, "calls"))
	var pathSafety, volSafety bool
	for line := range strings.Lines(string(raw)) {
		if !strings.HasPrefix(line, "backup ") || !strings.Contains(line, "--tag ingrest-safety") {
			continue
		}
		f := strings.Fields(line)
		switch {
		case slices.Contains(f, r.src+"/a.txt") && slices.Contains(f, r.src+"/sub") && !slices.Contains(f, r.src):
			pathSafety = true
		case slices.Contains(f, r.vol):
			volSafety = true
		}
	}
	if !pathSafety || !volSafety {
		t.Fatalf("safety snapshots: folder parts %v, whole volume %v\n%s", pathSafety, volSafety, raw)
	}
}

func TestSubpathRestoreSequence(t *testing.T) {
	r := subpathRig(t)
	key := "path:" + r.src
	check := func(step string, want map[string]string) {
		t.Helper()
		if got := tree(t, r.src); !same(got, want) {
			t.Fatalf("%s: folder %v, want %v", step, got, want)
		}
	}
	restore := func(step string, subs ...string) *BackupRun {
		t.Helper()
		run, _ := r.startRestore(step, BackupRestoreInput{Snapshot: r.snap, Mode: "original", Items: []string{key}, Subpaths: map[string][]string{key: subs}})
		return run
	}
	r.edit()
	edited := tree(t, r.src)

	if err := os.RemoveAll(filepath.Join(r.src, "sub")); err != nil {
		t.Fatal(err)
	}
	if run := restore("deleted folder back", "sub/deep"); run.Status != "succeeded" {
		t.Fatalf("deleted folder %+v", run)
	}
	want := map[string]string{}
	for k, v := range edited {
		if !strings.HasPrefix(k, "sub/") {
			want[k] = v
		}
	}
	want["sub/deep/c.txt"] = "three"
	check("deleted folder back", want)

	if run := restore("one file", "side/d.txt"); run.Status != "succeeded" {
		t.Fatalf("one file %+v", run)
	}
	want["side/d.txt"] = "four"
	check("one file", want)

	if run := restore("missing in the snapshot", "nope.txt"); run.Status != "failed" {
		t.Fatalf("a path the snapshot lacks %+v", run)
	}
	check("missing in the snapshot", want)

	if err := os.Symlink(t.TempDir(), filepath.Join(r.src, "linked")); err != nil {
		t.Fatal(err)
	}
	if run := restore("through a link", "linked/x"); run.Status != "failed" {
		t.Fatalf("restored through a link %+v", run)
	}
}

func TestSubpathRestoreCopy(t *testing.T) {
	r := subpathRig(t)
	keys := []string{"path:" + r.src, "volume:docker/data"}
	run, _ := r.startRestore("copy of parts", BackupRestoreInput{Snapshot: r.snap, Mode: "copy", Items: keys, Subpaths: map[string][]string{keys[0]: {"sub/deep"}, keys[1]: {"db"}}})
	if run.Status != "succeeded" {
		t.Fatalf("copy %+v", run)
	}
	dir := run.Restore.Target
	if got := tree(t, dir); !same(got, map[string]string{stripRoot(r.src) + "/sub/deep/c.txt": "three", "volumes/data/db/file": "v1", "volumes/data/db/extra": "e1"}) {
		t.Fatalf("copy holds %v", got)
	}
	if len(r.vols.vols) != 1 {
		t.Fatal("a copy of volume parts created a volume")
	}
}

func TestSubpathVolumeHalfDone(t *testing.T) {
	r := subpathRig(t)
	r.edit()
	key := "volume:docker/data"
	r.rewriteItem(r.snap, key, func(tw *tar.Writer) {
		for _, h := range []*tar.Header{{Name: "top", Typeflag: tar.TypeSymlink, Linkname: "/tmp", Mode: 0o777}, {Name: "top/evil", Typeflag: tar.TypeReg, Mode: 0o644}} {
			if err := tw.WriteHeader(h); err != nil {
				t.Fatal(err)
			}
		}
	})
	run, _ := r.startRestore("fails half way", BackupRestoreInput{Snapshot: r.snap, Mode: "original", Items: []string{key}, Subpaths: map[string][]string{key: {"db/file", "top"}}})
	res := resultFor(t, run, key)
	if run.Status != "failed" || !strings.Contains(res.Error, "through a link") || !strings.Contains(res.Error, "stay stopped") || res.Safety == "" {
		t.Fatalf("half restored volume %+v %+v", run, res)
	}
	if slices.Contains(r.vols.calls, "start:c1") {
		t.Fatal("containers started on a half restored volume")
	}
	if got := tree(t, r.vol); got["db/file"] != "v1" || got["db/extra"] != "e2" {
		t.Fatalf("volume %v", got)
	}
	r.vols.calls = nil
	run, _ = r.startRestore("only missing", BackupRestoreInput{Snapshot: r.snap, Mode: "original", Items: []string{key}, Subpaths: map[string][]string{key: {"nope"}}})
	if run.Status != "failed" || len(r.vols.calls) != 0 {
		t.Fatalf("containers stopped for a path the snapshot lacks: %+v %v", run, r.vols.calls)
	}
}

func TestSubpathRestoreRestic(t *testing.T) {
	bin := os.Getenv("INGREST_TEST_RESTIC")
	if bin == "" {
		t.Skip("set INGREST_TEST_RESTIC to a restic 0.19 binary")
	}
	src, vol := t.TempDir(), t.TempDir()
	put(t, src, map[string]string{"a.txt": "one", "other.txt": "keep me", "sub/b.txt": "two", "sub/deep/c.txt": "three", "side/d.txt": "four"})
	put(t, vol, map[string]string{"db/file": "v1", "db/extra": "e1", "top": "t1"})
	r := newResticRig(t, []BackupSource{{Kind: SourcePath, Path: src}, {Kind: SourceVolume, Runtime: "docker", Volume: "data"}}, BackupKeep{Daily: 1})
	if err := os.Remove(r.s.deps.Tools.Path(Restic)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(bin, r.s.deps.Tools.Path(Restic)); err != nil {
		t.Fatal(err)
	}
	fv := &fakeVolumes{root: t.TempDir(), vols: []containers.VolumeItem{{Name: "data", Runtime: "docker", Mountpoint: vol, Containers: []containers.ContainerRef{{ID: "c1", Name: "web", State: "running"}}}}}
	r.s.deps.Containers = fv
	r.s.deps.PG = &fakePG{}
	backup, err := r.run("backup", nil)
	if err != nil || backup.Status != "succeeded" {
		t.Fatalf("backup %+v %v", backup, err)
	}
	ar := &archiveRig{resticRig: r, src: src, vol: vol, vols: fv}
	snap := backup.Snapshot
	keys := []string{"path:" + src, "volume:docker/data"}

	p := ar.plan("missing path", BackupRestoreInput{Snapshot: snap, Mode: "original", Items: keys[:1], Subpaths: map[string][]string{keys[0]: {"a.txt", "nope"}}})
	if b := planFor(p, keys[0]).Blocker; !strings.Contains(b, "nope") || strings.Contains(b, "a.txt") {
		t.Fatalf("missing path blocker %q", b)
	}

	put(t, src, map[string]string{"a.txt": "edited", "other.txt": "edited too", "sub/b.txt": "edited", "sub/new.txt": "added", "side/d.txt": "edited"})
	put(t, vol, map[string]string{"db/file": "v2", "db/extra": "e2", "top": "t2"})
	if err := os.RemoveAll(filepath.Join(src, "side")); err != nil {
		t.Fatal(err)
	}
	run, _ := ar.startRestore("in place", BackupRestoreInput{Snapshot: snap, Mode: "original", Items: keys, Subpaths: map[string][]string{keys[0]: {"a.txt", "side/d.txt", "sub"}, keys[1]: {"db/file"}}})
	if run.Status != "succeeded" {
		t.Fatalf("in place %+v %+v", run, run.Restore.Results)
	}
	if got := tree(t, src); !same(got, map[string]string{"a.txt": "one", "other.txt": "edited too", "sub/b.txt": "two", "sub/deep/c.txt": "three", "side/d.txt": "four"}) {
		t.Fatalf("folder %v", got)
	}
	if fi, err := os.Stat(filepath.Join(src, "side")); err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatalf("recreated parent %v %v", fi, err)
	}
	if got := tree(t, vol); !same(got, map[string]string{"db/file": "v1", "db/extra": "e2", "top": "t2"}) {
		t.Fatalf("volume %v", got)
	}

	run, _ = ar.startRestore("copy", BackupRestoreInput{Snapshot: snap, Mode: "copy", Items: keys, Subpaths: map[string][]string{keys[0]: {"sub/deep"}, keys[1]: {"db"}}})
	if run.Status != "succeeded" {
		t.Fatalf("copy %+v", run)
	}
	want := map[string]string{stripRoot(src) + "/sub/deep/c.txt": "three", stripRoot(vol) + "/db/file": "v1", stripRoot(vol) + "/db/extra": "e1"}
	if got := tree(t, run.Restore.Target); !same(got, want) {
		t.Fatalf("copy holds %v", got)
	}
}

func TestSubpathRefusesLinksInside(t *testing.T) {
	r := subpathRig(t)
	outside := t.TempDir()
	if err := os.RemoveAll(filepath.Join(r.vol, "db")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(r.vol, "db")); err != nil {
		t.Fatal(err)
	}
	key := "volume:docker/data"
	in := BackupRestoreInput{Snapshot: r.snap, Mode: "original", Items: []string{key}, Subpaths: map[string][]string{key: {"db/file"}}}
	if pi := planFor(r.plan("link in a volume", in), key); !strings.Contains(pi.Blocker, "is a link") {
		t.Fatalf("plan through a link in the volume: %+v", pi)
	}
	run, _ := r.startRestore("link in a volume", in)
	if run.Status != "failed" || len(tree(t, outside)) != 0 {
		t.Fatalf("restored through a link in the volume: %+v %v", run, tree(t, outside))
	}
	row, _ := r.s.setRow(t.Context(), r.set)
	sp, _ := setSpec(row)
	tgt, err := r.s.targetOf(t.Context(), row, sp, r.st, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	defer tgt.close()
	m, err := r.s.manifest(t.Context(), tgt, r.set, r.snap)
	if err != nil {
		t.Fatal(err)
	}
	it, _ := pickItems(m, []string{key})
	err = r.s.restoreSpot(t.Context(), &testLog{t: t}, tgt, r.snap, it[0], itemSpots(it[0], r.vol, []string{"db/file"})[0])
	if !errors.Is(err, errUnchanged) || len(tree(t, outside)) != 0 {
		t.Fatalf("restore through a link swapped in after the plan: %v %v", err, tree(t, outside))
	}
}

func trustLinks(t *testing.T) {
	saved, me := rootOwned, uint32(os.Getuid())
	rootOwned = func(uid uint32) bool { return uid == 0 || uid == me }
	t.Cleanup(func() { rootOwned = saved })
}

func TestSubpathRefusesALinkedItemRoot(t *testing.T) {
	r := subpathRig(t)
	trustLinks(t)
	outside := t.TempDir()
	put(t, outside, map[string]string{"a.txt": "outside", "sub/b.txt": "outside"})
	want := tree(t, outside)
	if err := os.RemoveAll(r.src); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, r.src); err != nil {
		t.Fatal(err)
	}
	key := "path:" + r.src
	for _, subs := range [][]string{{"a.txt"}, {"a.txt", "sub"}} {
		in := BackupRestoreInput{Snapshot: r.snap, Mode: "original", Items: []string{key}, Subpaths: map[string][]string{key: subs}}
		if pi := planFor(r.plan("linked root", in), key); !strings.Contains(pi.Blocker, "is a link") {
			t.Fatalf("plan of %v under a linked root: %+v", subs, pi)
		}
		if run, _ := r.startRestore("linked root", in); run.Status != "failed" || !same(tree(t, outside), want) {
			t.Fatalf("restore of %v under a linked root: %+v %v", subs, run, tree(t, outside))
		}
	}
	if run, _ := r.startRestore("whole item", BackupRestoreInput{Snapshot: r.snap, Mode: "original", Items: []string{key}}); run.Status != "succeeded" || !same(tree(t, outside), want) {
		t.Fatalf("whole restore over a linked root: %+v %v", run, tree(t, outside))
	}
	if fi, err := os.Lstat(r.src); err != nil || !fi.IsDir() || tree(t, r.src)["sub/b.txt"] != "two" {
		t.Fatalf("whole restore left %v %v", fi, err)
	}
}

func TestForeignRestoreStaysInsideItsRoots(t *testing.T) {
	r := subpathRig(t)
	trustLinks(t)
	ctx := t.Context()
	roots := t.TempDir()
	r.s.deps.ForeignRoots = []string{roots}
	outside := t.TempDir()
	put(t, outside, map[string]string{"a.txt": "outside", "app/a.txt": "outside", "app/keep": "outside"})
	want := tree(t, outside)
	if err := os.Symlink(outside, filepath.Join(roots, "demo")); err != nil {
		t.Fatal(err)
	}
	row, _ := r.s.setRow(ctx, r.set)
	sp, _ := setSpec(row)
	tgt, err := r.s.targetOf(ctx, row, sp, r.st, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	defer tgt.close()
	tgt.foreign = true
	m, err := r.s.manifest(ctx, tgt, r.set, r.snap)
	if err != nil {
		t.Fatal(err)
	}
	picked, _ := pickItems(m, []string{"path:" + r.src})
	it := picked[0]
	calls := func() int {
		raw, _ := os.ReadFile(filepath.Join(r.ctl, "calls"))
		return strings.Count(string(raw), "\n")
	}
	demo := filepath.Join(roots, "demo")
	for _, c := range []struct {
		name string
		live string
		subs []string
	}{
		{"path under a linked root", demo, []string{"a.txt"}},
		{"nested item, new path", filepath.Join(demo, "new"), nil},
		{"nested item, folder", filepath.Join(demo, "app"), nil},
		{"nested item, file", filepath.Join(demo, "a.txt"), nil},
		{"nested item, parts", filepath.Join(demo, "app"), []string{"a.txt", "sub"}},
	} {
		spots := itemSpots(it, c.live, c.subs)
		if err := foreignEscape(r.s.deps.ForeignRoots, spots); err == nil {
			t.Fatalf("%s: escape check passed", c.name)
		}
		if err := r.s.restoreSpots(ctx, &testLog{t: t}, tgt, r.snap, it, spots); !errors.Is(err, errUnchanged) {
			t.Fatalf("%s: restore %v", c.name, err)
		}
		if got := tree(t, outside); !same(got, want) {
			t.Fatalf("%s: outside folder %v", c.name, got)
		}
		nested := it
		nested.Key, nested.Paths = "path:"+c.live, []string{c.live}
		in := BackupRestoreInput{Snapshot: r.snap, Mode: "original", Items: []string{nested.Key}, foreign: &foreignTarget{roots: r.s.deps.ForeignRoots}}
		if c.subs != nil {
			in.Subpaths = map[string][]string{nested.Key: c.subs}
		}
		if p := r.s.planRestore(ctx, tgt, m, []BackupItem{nested}, in, false); len(p.Blockers) != 1 {
			t.Fatalf("%s: plan %+v", c.name, p)
		}
		before := calls()
		if _, err := r.s.restorePath(ctx, &testLog{t: t}, tgt, r.snap, nested, c.subs); err == nil || calls() != before {
			t.Fatalf("%s: restorePath %v, restic calls %d -> %d", c.name, err, before, calls())
		}
		if got := tree(t, outside); !same(got, want) {
			t.Fatalf("%s: outside folder after the plan %v", c.name, got)
		}
	}
	inside := filepath.Join(roots, "site")
	if err := os.Mkdir(inside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := r.s.restoreSpots(ctx, &testLog{t: t}, tgt, r.snap, it, itemSpots(it, inside, []string{"a.txt", "sub"})); err != nil {
		t.Fatal(err)
	}
	if got := tree(t, inside); got["a.txt"] != "one" || got["sub/deep/c.txt"] != "three" || !same(tree(t, outside), want) {
		t.Fatalf("restore inside the roots %v", got)
	}
	apps := filepath.Join(r.src, "apps")
	put(t, r.src, map[string]string{"apps/demo/shared/a.txt": "app"})
	if err := os.Chmod(apps, 0o777); err != nil {
		t.Fatal(err)
	}
	snap := r.backup("apps")
	if err := os.RemoveAll(apps); err != nil {
		t.Fatal(err)
	}
	r.s.deps.ForeignRoots = append(r.s.deps.ForeignRoots, apps)
	m, err = r.s.manifest(ctx, tgt, r.set, snap)
	if err != nil {
		t.Fatal(err)
	}
	picked, _ = pickItems(m, []string{"path:" + r.src})
	shared := filepath.Join(apps, "demo", "shared")
	nested := picked[0]
	nested.Key, nested.Paths = "path:"+shared, []string{shared}
	in := BackupRestoreInput{Snapshot: snap, Mode: "original", Items: []string{nested.Key}, foreign: &foreignTarget{roots: r.s.deps.ForeignRoots}}
	if p := r.s.planRestore(ctx, tgt, m, []BackupItem{nested}, in, false); len(p.Blockers) != 0 {
		t.Fatalf("plan under a root not made yet %+v", p)
	}
	spots := itemSpots(picked[0], r.src, []string{"apps/demo/shared"})
	if err := foreignEscape(r.s.deps.ForeignRoots, spots); err != nil {
		t.Fatalf("escape check under a root not made yet: %v", err)
	}
	if err := r.s.restoreSpots(ctx, &testLog{t: t}, tgt, snap, picked[0], spots); err != nil {
		t.Fatal(err)
	}
	if got := tree(t, shared); !same(got, map[string]string{"a.txt": "app"}) || !same(tree(t, outside), want) {
		t.Fatalf("restore under a root not made yet %v", got)
	}
	if fi, err := os.Lstat(apps); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o755 {
		t.Fatalf("root made by the restore: %v %v", fi.Mode(), err)
	}
}

func TestRestoreKeepsBackupFolders(t *testing.T) {
	bin := os.Getenv("INGREST_TEST_RESTIC")
	if bin == "" {
		t.Skip("set INGREST_TEST_RESTIC to a restic binary")
	}
	src := t.TempDir()
	put(t, src, map[string]string{"etc/config.yaml": "one", "data/state": "one"})
	r := newResticRig(t, []BackupSource{{Kind: SourcePath, Path: src}}, BackupKeep{Daily: 1})
	r.s.deps.Data = filepath.Join(src, "data")
	if err := os.Remove(r.s.deps.Tools.Path(Restic)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(bin, r.s.deps.Tools.Path(Restic)); err != nil {
		t.Fatal(err)
	}
	disk := filepath.Join(src, "data", "disk")
	if err := os.MkdirAll(disk, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.CreateStorage(t.Context(), BackupStorageInput{Name: "disk", Kind: KindLocal, Path: disk}); err != nil {
		t.Fatal(err)
	}
	put(t, src, map[string]string{"data/disk/index": "old", "data/disk/gone": "old"})
	backup, err := r.run("backup", nil)
	if err != nil || backup.Status != "succeeded" {
		t.Fatalf("backup %+v %v", backup, err)
	}
	put(t, src, map[string]string{"etc/config.yaml": "two", "data/state": "two", "data/stray": "x", "data/disk/pack": "copy", "data/disk/index": "new", "data/backups/safety/pack": "copy"})
	if err := os.Remove(filepath.Join(disk, "gone")); err != nil {
		t.Fatal(err)
	}
	key := "path:" + src
	run, err := r.run("restore", &BackupRestoreInput{Snapshot: backup.Snapshot, Mode: "original", Items: []string{key}})
	if err != nil || run.Status != "succeeded" {
		t.Fatalf("restore %+v %v", run, err)
	}
	got := tree(t, src)
	for name, want := range map[string]string{"etc/config.yaml": "one", "data/state": "one", "data/disk/pack": "copy", "data/disk/index": "new", "data/disk/gone": "", "data/backups/safety/pack": "copy"} {
		if got[name] != want {
			t.Errorf("%s = %q, want %q", name, got[name], want)
		}
	}
	if _, ok := got["data/stray"]; ok {
		t.Error("a file the snapshot lacks is still there")
	}
}

func TestSnapshotSizeSkipsKeptFolders(t *testing.T) {
	src := t.TempDir()
	put(t, src, map[string]string{"a": "x", "data/state": "x", "data/disk/pack": "x", "data/disk2/pack": "x"})
	keep := keyChain(filepath.Join(src, "data", "disk"))
	kept, err := keptPaths(src, keep)
	if err != nil || !slices.Equal(kept, []string{"data/disk"}) {
		t.Fatalf("kept %v, %v", kept, err)
	}
	c := sizeCount{src: "/old/src", kept: kept}
	for name, size := range map[string]int{"a": 1, "data/state": 10, "data/disk/pack": 100, "data/disk/sub/pack": 1000, "data/disk2/pack": 10000} {
		if _, err := fmt.Fprintf(&c, `{"struct_type":"node","type":"file","path":"/old/src/%s","size":%d}`+"\n", name, size); err != nil {
			t.Fatal(err)
		}
	}
	if c.data != 10011 || c.nodes != 5 || c.bytes <= 10011+100+1000 {
		t.Fatalf("%d bytes to write, %d nodes, %d for a copy", c.data, c.nodes, c.bytes)
	}
}

func TestRoomInPlaceSkipsKeptFolders(t *testing.T) {
	s := newTestService(t)
	src := t.TempDir()
	put(t, src, map[string]string{"a": strings.Repeat("x", 64<<10), "disk/pack": strings.Repeat("x", 1<<20)})
	s.room = func(int) (int64, bool) { return 0, true }
	pin, err := pinDir(src)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pin.Close() }()
	keep := keyChain(filepath.Join(src, "disk"))
	need := sizeCount{data: 512 << 10}
	if err := s.roomInPlace(need, src, pin, nil); err != nil {
		t.Fatalf("without kept folders: %v", err)
	}
	if err := s.roomInPlace(need, src, pin, keep); !errors.Is(err, errUnchanged) {
		t.Fatalf("a kept folder counted as free space: %v", err)
	}
}
