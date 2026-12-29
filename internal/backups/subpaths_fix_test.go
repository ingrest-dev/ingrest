package backups

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

type countingStore struct {
	objStore
	opens map[string]int
}

func (c *countingStore) Open(ctx context.Context, name string) (io.ReadCloser, error) {
	c.opens[name]++
	return c.objStore.Open(ctx, name)
}

func (r *archiveRig) itemTarget(snap, key string) (target, BackupItem, *manifest) {
	r.Helper()
	row, err := r.s.setRow(r.Context(), r.set)
	if err != nil {
		r.Fatal(err)
	}
	sp, err := setSpec(row)
	if err != nil {
		r.Fatal(err)
	}
	tg, err := r.s.targetOf(r.Context(), row, sp, r.st, time.Time{})
	if err != nil {
		r.Fatal(err)
	}
	r.Cleanup(tg.close)
	m, err := r.s.manifest(r.Context(), tg, r.set, snap)
	if err != nil {
		r.Fatal(err)
	}
	i := slices.IndexFunc(m.Items, func(it BackupItem) bool { return it.Key == key })
	if i < 0 {
		r.Fatalf("no item %s", key)
	}
	return tg, m.Items[i], m
}

func (r *archiveRig) itemObject(snap, key string) string {
	r.Helper()
	_, it, _ := r.itemTarget(snap, key)
	var found string
	_ = filepath.WalkDir(r.root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, "/"+snap+"/"+it.File) {
			found = p
		}
		return nil
	})
	if found == "" {
		r.Fatalf("no stored object for %s", key)
	}
	return found
}

func (r *archiveRig) rewriteItem(snap, key string, add func(tw *tar.Writer)) {
	r.Helper()
	obj := r.itemObject(snap, key)
	raw, err := os.ReadFile(obj)
	if err != nil {
		r.Fatal(err)
	}
	zr, err := zstd.NewReader(bytes.NewReader(raw))
	if err != nil {
		r.Fatal(err)
	}
	defer zr.Close()
	var out bytes.Buffer
	zw, err := zstd.NewWriter(&out)
	if err != nil {
		r.Fatal(err)
	}
	tw := tar.NewWriter(zw)
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			r.Fatal(err)
		}
		if err := tw.WriteHeader(h); err != nil {
			r.Fatal(err)
		}
		if _, err := io.Copy(tw, tr); err != nil {
			r.Fatal(err)
		}
	}
	add(tw)
	if err := errors.Join(tw.Close(), zw.Close()); err != nil {
		r.Fatal(err)
	}
	if err := os.WriteFile(obj, out.Bytes(), 0o600); err != nil {
		r.Fatal(err)
	}
	m, err := r.s.archiveManifest(r.Context(), localStore{root: r.root}, r.set, snap)
	if err != nil {
		r.Fatal(err)
	}
	var sums chunkSums
	_, _ = sums.Write(out.Bytes())
	for i := range m.Items {
		if it := &m.Items[i]; it.Key == key {
			it.Size = int64(out.Len())
			m.Digests.Files[it.File] = sums.encoded()
		}
	}
	if raw, err = newManifestKey(r.s.deps.Box).seal(*m); err != nil {
		r.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.repo, snap, archiveManifest), raw, 0o600); err != nil {
		r.Fatal(err)
	}
}

func TestSubpathKeepsTheMasterKey(t *testing.T) {
	r := newArchiveRig(t, BackupKeep{Daily: 5})
	key := filepath.Join(r.src, "data", "master.key")
	r.s.deps.MasterKey = key
	put(t, r.src, map[string]string{"data/master.key": "old key", "data/x.txt": "x1", "a.txt": "one"})
	snap := r.backup("backup")
	item := "path:" + r.src
	run, _ := r.startRestore("copy holds the key", BackupRestoreInput{Snapshot: snap, Mode: "copy", Items: []string{item}, Subpaths: map[string][]string{item: {"data"}}})
	if got := tree(t, run.Restore.Target); got[stripRoot(r.src)+"/data/master.key"] != "old key" {
		t.Fatalf("the snapshot lacks the key, the test proves nothing: %v", got)
	}
	put(t, r.src, map[string]string{"data/master.key": "live key", "data/x.txt": "x2", "a.txt": "edited"})
	keyStays := func(step string) {
		t.Helper()
		if b, _ := os.ReadFile(key); string(b) != "live key" {
			t.Fatalf("%s: the live key became %q", step, b)
		}
	}
	for _, subs := range [][]string{{"data/master.key"}, {"a.txt", "data/master.key"}} {
		p := r.plan("plan the key", BackupRestoreInput{Snapshot: snap, Mode: "original", Items: []string{item}, Subpaths: map[string][]string{item: subs}})
		if b := planFor(p, item).Blocker; !strings.Contains(b, "master key") {
			t.Fatalf("%v: blocker %q", subs, b)
		}
		keyStays("plan")
		tg, it, _ := r.itemTarget(snap, item)
		err := r.s.restoreSpots(t.Context(), &testLog{t: t}, tg, snap, it, itemSpots(it, r.src, subs))
		if !errors.Is(err, errUnchanged) || !errors.Is(err, errKeptKey) {
			t.Fatalf("%v: run past the plan: %v", subs, err)
		}
		keyStays("run past the plan")
		if got := tree(t, r.src); got["a.txt"] != "edited" {
			t.Fatalf("%v: a refused restore changed a.txt", subs)
		}
	}
	for _, subs := range [][]string{{"data"}, {"a.txt", "data"}} {
		put(t, r.src, map[string]string{"data/x.txt": "x2", "a.txt": "edited"})
		run, _ := r.startRestore("the folder with the key", BackupRestoreInput{Snapshot: snap, Mode: "original", Items: []string{item}, Subpaths: map[string][]string{item: subs}})
		if run.Status != "succeeded" {
			t.Fatalf("%v: %+v", subs, run.Restore.Results)
		}
		keyStays("folder restore")
		got := tree(t, r.src)
		if got["data/x.txt"] != "x1" || got["a.txt"] != map[bool]string{true: "one", false: "edited"}[len(subs) == 2] {
			t.Fatalf("%v: folder %v", subs, got)
		}
	}
}

func TestSubpathVolumeThroughAFile(t *testing.T) {
	r := subpathRig(t)
	r.edit()
	if err := os.RemoveAll(filepath.Join(r.vol, "db")); err != nil {
		t.Fatal(err)
	}
	put(t, r.vol, map[string]string{"db": "now a file"})
	key := "volume:docker/data"
	in := BackupRestoreInput{Snapshot: r.snap, Mode: "original", Items: []string{key}, Subpaths: map[string][]string{key: {"db/file"}}}
	if b := planFor(r.plan("through a file", in), key).Blocker; !strings.Contains(b, "not a directory") {
		t.Fatalf("blocker %q", b)
	}
	tg, it, m := r.itemTarget(r.snap, key)
	r.vols.calls = nil
	_, saved, err := r.s.restoreVolume(t.Context(), &testLog{t: t}, tg, r.snap, it, m, []string{"db/file"})
	if !errors.Is(err, errUnchanged) || saved == "" {
		t.Fatalf("run past the plan: %v %q", err, saved)
	}
	if !slices.Equal(r.vols.calls, []string{"stop:c1", "start:c1"}) {
		t.Fatalf("containers %v", r.vols.calls)
	}
	if got := tree(t, r.vol); got["db"] != "now a file" || got["top"] != "t2" {
		t.Fatalf("volume %v", got)
	}
}

func TestSubpathReadErrorsChangeNothing(t *testing.T) {
	r := subpathRig(t)
	put(t, r.vol, map[string]string{"fresh/x": "x1"})
	snap := r.backup("with fresh")
	key := "volume:docker/data"
	obj := r.itemObject(snap, key)
	good, err := os.ReadFile(obj)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name   string
		breaks func()
		subs   []string
	}{
		{"object gone, missing leaf", func() { _ = os.Remove(obj) }, []string{"fresh"}},
		{"object damaged, missing leaf", func() { _ = os.WriteFile(obj, []byte("not zstd at all"), 0o600) }, []string{"fresh"}},
		{"object gone, two paths", func() { _ = os.Remove(obj) }, []string{"fresh", "db"}},
		{"object damaged, two paths", func() { _ = os.WriteFile(obj, []byte("not zstd at all"), 0o600) }, []string{"fresh", "db"}},
	} {
		if err := os.WriteFile(obj, good, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(filepath.Join(r.vol, "fresh")); err != nil {
			t.Fatal(err)
		}
		put(t, r.vol, map[string]string{"db/file": "v2", "top": "t2"})
		before := tree(t, r.vol)
		c.breaks()
		tg, it, m := r.itemTarget(snap, key)
		r.vols.calls = nil
		_, _, err := r.s.restoreVolume(t.Context(), &testLog{t: t}, tg, snap, it, m, c.subs)
		if !errors.Is(err, errUnchanged) {
			t.Fatalf("%s: %v", c.name, err)
		}
		if !slices.Equal(r.vols.calls, []string{"stop:c1", "start:c1"}) {
			t.Fatalf("%s: containers %v", c.name, r.vols.calls)
		}
		if got := tree(t, r.vol); !same(got, before) {
			t.Fatalf("%s: volume %v, was %v", c.name, got, before)
		}
	}
}

func TestSubpathArchiveReadsEachItemOnce(t *testing.T) {
	r := subpathRig(t)
	r.edit()
	put(t, r.src, map[string]string{"sub/deep/c.txt": "edited"})
	for _, c := range []struct {
		key  string
		live string
		subs []string
		want map[string]string
	}{
		{"path:" + r.src, r.src, []string{"a.txt", "sub/deep", "side/d.txt"}, map[string]string{"a.txt": "one", "other.txt": "edited too", "sub/b.txt": "edited", "sub/new.txt": "added", "sub/deep/c.txt": "three", "side/d.txt": "four"}},
		{"volume:docker/data", r.vol, []string{"db/file", "top"}, map[string]string{"db/file": "v1", "db/extra": "e2", "top": "t1"}},
	} {
		tg, it, _ := r.itemTarget(r.snap, c.key)
		cs := &countingStore{objStore: tg.obj, opens: map[string]int{}}
		tg.obj = cs
		if err := r.s.restoreSpots(t.Context(), &testLog{t: t}, tg, r.snap, it, itemSpots(it, c.live, c.subs)); err != nil {
			t.Fatalf("%s: %v", c.key, err)
		}
		if len(cs.opens) != 1 || cs.opens[snapDir(r.set, r.snap)+it.File] != 1 {
			t.Fatalf("%s: reads %v", c.key, cs.opens)
		}
		if got := tree(t, c.live); !same(got, c.want) {
			t.Fatalf("%s: %v", c.key, got)
		}
	}
	tg, it, _ := r.itemTarget(r.snap, "path:"+r.src)
	err := r.s.restoreSpots(t.Context(), &testLog{t: t}, tg, r.snap, it, itemSpots(it, r.src, []string{"a.txt", "nope"}))
	if err == nil || errors.Is(err, errUnchanged) || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("one path missing: %v", err)
	}
	err = r.s.restoreSpots(t.Context(), &testLog{t: t}, tg, r.snap, it, itemSpots(it, r.src, []string{"nope", "gone/x"}))
	if !errors.Is(err, errUnchanged) || !errors.Is(err, errNotInSnapshot) {
		t.Fatalf("all paths missing: %v", err)
	}
}

func TestSubpathArchiveCopyReportsMissing(t *testing.T) {
	r := subpathRig(t)
	keys := []string{"path:" + r.src, "volume:docker/data"}
	for _, mode := range []string{"copy", "directory"} {
		in := BackupRestoreInput{Snapshot: r.snap, Mode: mode, Items: keys, Subpaths: map[string][]string{keys[0]: {"sub/deep", "typo"}, keys[1]: {"db"}}}
		if mode == "directory" {
			in.Target = filepath.Join(t.TempDir(), "out")
		}
		run, _ := r.startRestore(mode, in)
		res := resultFor(t, run, keys[0])
		if run.Status == "succeeded" || !strings.Contains(res.Error, "typo") || !strings.Contains(res.Error, "not in the snapshot") {
			t.Fatalf("%s: %+v %+v", mode, run, res)
		}
		got := tree(t, run.Restore.Target)
		if got[stripRoot(r.src)+"/sub/deep/c.txt"] != "three" || got["volumes/data/db/file"] != "v1" {
			t.Fatalf("%s: the found paths were not restored: %v", mode, got)
		}
	}
}

func TestSubpathArchiveChecksBeforeChanges(t *testing.T) {
	r := subpathRig(t)
	r.edit()
	vol, path := "volume:docker/data", "path:"+r.src
	notes := func(p *BackupRestorePlan, key string) string { return strings.Join(planFor(p, key).Notes, "; ") }
	in := BackupRestoreInput{Snapshot: r.snap, Mode: "original", Items: []string{vol, path}, Subpaths: map[string][]string{vol: {"db/file", "nope"}, path: {"a.txt", "sub/nope/x"}}}
	p := r.plan("plan", in)
	if len(p.Blockers) != 0 || !strings.Contains(notes(p, vol), "read once more") || !strings.Contains(notes(p, path), "read once more") {
		t.Fatalf("plan %+v", p)
	}
	beforeVol, beforeSrc := tree(t, r.vol), tree(t, r.src)
	r.vols.calls = nil
	run, _ := r.startRestore("missing paths", in)
	if run.Status != "failed" || !strings.Contains(resultFor(t, run, vol).Error, "nope") || !strings.Contains(resultFor(t, run, path).Error, "sub/nope/x") {
		t.Fatalf("missing paths %+v", run.Restore.Results)
	}
	if strings.Contains(resultFor(t, run, path).Error, "a.txt") || strings.Contains(resultFor(t, run, vol).Error, "db/file") {
		t.Fatalf("found paths listed as missing: %+v", run.Restore.Results)
	}
	if len(r.vols.calls) != 0 || !same(tree(t, r.vol), beforeVol) || !same(tree(t, r.src), beforeSrc) {
		t.Fatalf("something changed: %v", r.vols.calls)
	}
	raw, _ := os.ReadFile(filepath.Join(r.ctl, "calls"))
	if strings.Contains(string(raw), "ingrest-safety") {
		t.Fatal("a safety snapshot was taken for a refused restore")
	}

	in.Subpaths = map[string][]string{vol: {"db", "top"}, path: {"a.txt", "sub/deep"}}
	run, _ = r.startRestore("found paths", in)
	if run.Status != "succeeded" {
		t.Fatalf("found paths %+v", run.Restore.Results)
	}
	if got := tree(t, r.vol); !same(got, map[string]string{"db/file": "v1", "db/extra": "e1", "top": "t1"}) {
		t.Fatalf("volume %v", got)
	}

	p = r.plan("copy plan", BackupRestoreInput{Snapshot: r.snap, Mode: "copy", Items: []string{path}, Subpaths: map[string][]string{path: {"a.txt"}}})
	if !strings.Contains(notes(p, path), "when the restore ends") {
		t.Fatalf("copy plan %+v", p)
	}
}

func TestSubpathArchiveCheckSurvivesOddNames(t *testing.T) {
	r := subpathRig(t)
	key := "volume:docker/data"
	r.rewriteItem(r.snap, key, func(tw *tar.Writer) {
		for _, name := range []string{"/", "/etc/x", "../up", "./"} {
			typ := byte(tar.TypeDir)
			if name == "/etc/x" || name == "../up" {
				typ = tar.TypeReg
			}
			if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: typ, Mode: 0o644}); err != nil {
				t.Fatal(err)
			}
		}
	})
	tg, it, _ := r.itemTarget(r.snap, key)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan string, 1)
	go func() { done <- r.s.archiveMissing(ctx, tg, r.snap, it, []string{"db/file", "nope"}) }()
	select {
	case got := <-done:
		if got != "not in the snapshot: nope" {
			t.Fatalf("check %q", got)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the archive check does not end")
	}
}
