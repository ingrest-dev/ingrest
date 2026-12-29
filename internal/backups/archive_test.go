package backups

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"golang.org/x/sys/unix"

	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type archiveRig struct {
	*resticRig
	root  string
	src   string
	vol   string
	vols  *fakeVolumes
	pg    *fakePG
	clock time.Time
}

func newArchiveRig(t *testing.T, keep BackupKeep) *archiveRig {
	t.Helper()
	s := newTestService(t)
	ctl := t.TempDir()
	if err := os.MkdirAll(s.deps.Tools.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.deps.Tools.Path(Restic), []byte(strings.ReplaceAll(fakeResticBody, "__CTL__", ctl)), 0o700); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "store")
	st, err := s.CreateStorage(t.Context(), BackupStorageInput{Name: "local", Kind: KindLocal, Path: root})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := s.deps.Store.Q.InsertPgInstance(t.Context(), db.InsertPgInstanceParams{Password: []byte{}, ID: "i1", NodeID: store.LocalNode, Name: "main", Kind: "managed", Major: 17, Host: "127.0.0.1", Port: 5432, Username: "postgres", Sslmode: "disable", Dbname: "postgres", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	r := &archiveRig{root: root, src: t.TempDir(), vol: t.TempDir(), clock: time.Date(2026, 11, 1, 3, 0, 0, 0, time.UTC)}
	r.vols = &fakeVolumes{root: t.TempDir(), vols: []containers.VolumeItem{{Name: "data", Runtime: "docker", Mountpoint: r.vol}}}
	r.pg = &fakePG{fail: map[string]error{}}
	s.deps.Containers = r.vols
	s.deps.PG = r.pg
	s.now = func() time.Time { return r.clock }
	sources := []BackupSource{
		{Kind: SourcePath, Path: r.src},
		{Kind: SourceVolume, Runtime: "docker", Volume: "data"},
		{Kind: SourcePG, Instance: "i1", Database: "app"},
		{Kind: SourcePanel},
	}
	set, err := s.CreateSet(t.Context(), BackupSetInput{Name: "set", Spec: BackupSetSpec{Format: FormatArchive, Sources: sources, Storages: []string{st.ID}, Keep: keep, Excludes: []string{"*.log", "skip/inner"}, Notify: true}})
	if err != nil {
		t.Fatal(err)
	}
	r.resticRig = &resticRig{T: t, s: s, ctl: ctl, repo: filepath.Join(root, set.ID), set: set.ID, st: st.ID}
	return r
}

func put(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o640); err != nil {
			t.Fatal(err)
		}
	}
}

func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			l, _ := os.Readlink(p)
			out[rel] = "-> " + l
		case d.Type().IsRegular():
			b, _ := os.ReadFile(p)
			out[rel] = string(b)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func same(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func (r *archiveRig) backup(step string) string {
	r.Helper()
	run, err := r.run("backup", nil)
	if err != nil || run.Status != "succeeded" {
		r.Fatalf("%s: backup %+v %v", step, run, err)
	}
	if !archiveSnapRe.MatchString(run.Snapshot) {
		r.Fatalf("%s: snapshot id %q", step, run.Snapshot)
	}
	r.invariants(step)
	return run.Snapshot
}

func (r *archiveRig) snaps() []BackupSnapshot {
	r.Helper()
	snaps, err := r.s.Snapshots(r.Context(), r.set, r.st, time.Time{})
	if err != nil {
		r.Fatal(err)
	}
	return snaps
}

func (r *archiveRig) invariants(step string) {
	r.Helper()
	snaps := r.snaps()
	for i := 1; i < len(snaps); i++ {
		if !snaps[i-1].Time.After(snaps[i].Time) {
			r.Fatalf("%s: snapshots not newest first: %v", step, snaps)
		}
	}
	for _, sn := range snaps {
		items, _, err := r.s.Contents(r.Context(), r.set, r.st, sn.ID, time.Time{})
		if err != nil {
			r.Fatalf("%s: contents of %s: %v", step, sn.ID, err)
		}
		var size int64
		for _, it := range items {
			fi, err := os.Stat(filepath.Join(r.repo, sn.ID, filepath.FromSlash(it.File)))
			if err != nil || fi.Size() != it.Size || len(it.SHA256) != 64 {
				r.Fatalf("%s: %s/%s: %v, size %d vs %d", step, sn.ID, it.File, err, fi.Size(), it.Size)
			}
			size += it.Size
		}
		if sn.Total < size {
			r.Fatalf("%s: snapshot %s reports %d bytes, files hold %d", step, sn.ID, sn.Total, size)
		}
	}
	err := filepath.WalkDir(r.root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(p, ".part") {
			r.Fatalf("%s: upload leftover %s", step, p)
		}
		return err
	})
	if err != nil {
		r.Fatal(err)
	}
	if ents, _ := os.ReadDir(r.s.backupsDir("stage")); len(ents) > 0 {
		r.Fatalf("%s: stage dir left behind: %v", step, ents)
	}
	rp, err := r.s.deps.Store.Q.GetBackupRepo(r.Context(), db.GetBackupRepoParams{SetID: r.set, StorageID: r.st})
	if err != nil || rp.Snapshots != int64(len(snaps)) {
		r.Fatalf("%s: stats say %d snapshots (%v), the storage holds %d", step, rp.Snapshots, err, len(snaps))
	}
}

func (r *archiveRig) restore(step string, in BackupRestoreInput) *BackupRun {
	r.Helper()
	in.Storage = r.st
	if err := r.s.PrepareRestore(r.Context(), r.set, &in); err != nil {
		r.Fatalf("%s: %v", step, err)
	}
	run, err := r.run("restore", &in)
	if err != nil || run.Status != "succeeded" {
		r.Fatalf("%s: restore %+v %v", step, run, err)
	}
	r.invariants(step)
	return run
}

func TestArchiveSequence(t *testing.T) {
	r := newArchiveRig(t, BackupKeep{Daily: 2})
	put(t, r.src, map[string]string{"b\xffad.txt": "bytes", "a.txt": "one", "sub/b.txt": "two", "app.log": "noise", "skip/inner/x": "gone", "skip/keep": "kept", "cache/CACHEDIR.TAG": cacheTagSig + "\n", "cache/blob": "junk", "linked/data": "kept"})
	if err := os.Symlink("a.txt", filepath.Join(r.src, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../cache/CACHEDIR.TAG", filepath.Join(r.src, "linked", "CACHEDIR.TAG")); err != nil {
		t.Fatal(err)
	}
	put(t, r.vol, map[string]string{"db/file": "v1", "top": "t1"})
	wantSrc := map[string]string{"b\xffad.txt": "bytes", "a.txt": "one", "sub/b.txt": "two", "skip/keep": "kept", "cache/CACHEDIR.TAG": cacheTagSig + "\n", "link": "-> a.txt", "linked/data": "kept", "linked/CACHEDIR.TAG": "-> ../cache/CACHEDIR.TAG"}
	wantVol := tree(t, r.vol)

	first := r.backup("first backup")
	items, _, err := r.s.Contents(t.Context(), r.set, r.st, first, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, it := range items {
		files[it.Kind] = it.File
	}
	if files[SourcePG] != "postgres/main/app.sql.zst" || files[SourceVolume] != "volumes/data.tar.zst" || files[SourcePanel] != "panel.tar.zst" || !strings.HasPrefix(files[SourcePath], "paths/") {
		t.Fatalf("files %v", files)
	}
	if !slices.Equal(r.pg.modes, []string{"plain raw=false"}) {
		t.Fatalf("archive dumps %v", r.pg.modes)
	}

	out := t.TempDir()
	r.restore("into a directory", BackupRestoreInput{Snapshot: first, Mode: "directory", Target: filepath.Join(out, "d"), Items: []string{sourceKey(BackupSource{Kind: SourcePath, Path: r.src}), "volume:docker/data", SourcePanel, "pg:i1/app"}})
	if got := tree(t, filepath.Join(out, "d", stripRoot(r.src))); !same(got, wantSrc) {
		t.Fatalf("directory restore of the path: %v", got)
	}
	if got := tree(t, filepath.Join(out, "d", "volumes", "data")); !same(got, wantVol) {
		t.Fatalf("directory restore of the volume: %v", got)
	}
	if _, err := os.Stat(filepath.Join(out, "d", stripRoot(r.s.deps.Data), "ingrest.db")); err != nil {
		t.Fatalf("panel database: %v", err)
	}
	dump, err := os.ReadFile(filepath.Join(out, "d", "postgres", "main", "app.sql"))
	if err != nil || !bytes.Contains(dump, []byte("PostgreSQL database dump")) {
		t.Fatalf("dump %q %v", dump, err)
	}

	r.clock = r.clock.Add(24 * time.Hour)
	put(t, r.src, map[string]string{"a.txt": "one v2", "new.txt": "new"})
	put(t, r.vol, map[string]string{"top": "t2"})
	second := r.backup("second backup")
	if second == first || len(r.snaps()) != 2 {
		t.Fatalf("second %s, snapshots %v", second, r.snaps())
	}

	put(t, r.src, map[string]string{"a.txt": "broken", "extra": "x"})
	_ = os.Remove(filepath.Join(r.src, "sub", "b.txt"))
	calls := r.calls("backup")
	r.restore("path in place", BackupRestoreInput{Snapshot: first, Mode: "original", Items: []string{sourceKey(BackupSource{Kind: SourcePath, Path: r.src})}})
	if got := tree(t, r.src); !same(got, wantSrc) {
		t.Fatalf("path restored in place: %v", got)
	}
	if r.calls("backup") != calls+1 {
		t.Fatal("no safety snapshot before the restore in place")
	}

	put(t, r.vol, map[string]string{"top": "bad", "stray": "s"})
	r.vols.vols[0].Containers = []containers.ContainerRef{{ID: "c1", State: "running"}}
	r.restore("volume in place", BackupRestoreInput{Snapshot: first, Mode: "original", Items: []string{"volume:docker/data"}})
	if got := tree(t, r.vol); !same(got, wantVol) {
		t.Fatalf("volume restored in place: %v", got)
	}
	if !slices.Equal(r.vols.calls[len(r.vols.calls)-2:], []string{"stop:c1", "start:c1"}) {
		t.Fatalf("container calls %v", r.vols.calls)
	}
	r.vols.vols[0].Containers = nil

	r.restore("volume copy", BackupRestoreInput{Snapshot: second, Mode: "copy", Items: []string{"volume:docker/data"}})
	copyName := "data-restored-" + strings.ToLower(second)
	if got := tree(t, filepath.Join(r.vols.root, copyName)); got["top"] != "t2" {
		t.Fatalf("volume copy %v", got)
	}

	var restoredSQL []byte
	r.pg.onRest = func() {
		left, _ := filepath.Glob(r.s.backupsDir("tmp", "restore-*.dump"))
		if len(left) == 1 {
			restoredSQL, _ = os.ReadFile(left[0])
		}
	}
	r.restore("database in place", BackupRestoreInput{Snapshot: second, Mode: "original", Items: []string{"pg:i1/app"}})
	last := r.pg.restores[len(r.pg.restores)-1]
	if last.Database != "app" || last.Mode != "clean" || !bytes.Contains(restoredSQL, []byte("CREATE TABLE t")) {
		t.Fatalf("database restore %+v %q", last, restoredSQL)
	}

	r.restore("database copy", BackupRestoreInput{Snapshot: second, Mode: "copy", Items: []string{"pg:i1/app"}})
	if last := r.pg.restores[len(r.pg.restores)-1]; last.Database != "app_restored_"+strings.ToLower(second) || last.Mode != "new" || last.Owner != "app" {
		t.Fatalf("database copy %+v", last)
	}

	other, err := r.s.CreateStorage(t.Context(), BackupStorageInput{Name: "other", Kind: KindLocal, Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	for _, storage := range []string{other.ID, "01a16e00-0000-7000-8000-0000000000ee"} {
		if _, err := r.s.Snapshots(t.Context(), r.set, storage, time.Time{}); fieldOf(err) != "storage" {
			t.Fatalf("snapshots from a storage outside the set: %v", err)
		}
		if _, _, err := r.s.Contents(t.Context(), r.set, storage, second, time.Time{}); fieldOf(err) != "storage" {
			t.Fatalf("contents from a storage outside the set: %v", err)
		}
		if _, err := r.s.PrepareDownload(t.Context(), r.set, storage, second, "volume:docker/data", "", time.Time{}); fieldOf(err) != "storage" {
			t.Fatalf("download from a storage outside the set: %v", err)
		}
	}
	if snaps, err := r.s.Snapshots(t.Context(), r.set, r.st, time.Time{}); err != nil || !slices.ContainsFunc(snaps, func(s BackupSnapshot) bool { return s.ShortID == second || s.ID == second }) {
		t.Fatalf("snapshots after refused reads: %v %+v", err, snaps)
	}
	dl, err := r.s.PrepareDownload(t.Context(), r.set, r.st, second, "volume:docker/data", "", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := dl.Write(t.Context(), &buf); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	items, _, _ = r.s.Contents(t.Context(), r.set, r.st, second, time.Time{})
	vi := slices.IndexFunc(items, func(it BackupItem) bool { return it.Kind == SourceVolume })
	if !dl.File || dl.Name != "data-"+second+".tar.zst" || hex.EncodeToString(sum[:]) != items[vi].SHA256 || dl.Size != int64(buf.Len()) {
		t.Fatalf("download %s %v %d", dl.Name, dl.File, buf.Len())
	}

	dl, err = r.s.PrepareDownload(t.Context(), r.set, r.st, second, "volume:docker/data", "db", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	buf.Reset()
	if err := dl.Write(t.Context(), &buf); err != nil {
		t.Fatal(err)
	}
	if got := untar(t, buf.Bytes()); dl.File || dl.Name != "db-"+second+".tar.gz" || got["db/file"] == "" || len(got) != 2 {
		t.Fatalf("part of a volume %s %v", dl.Name, got)
	}
	dl, _ = r.s.PrepareDownload(t.Context(), r.set, r.st, second, "volume:docker/data", "nope", time.Time{})
	if err := dl.Write(t.Context(), io.Discard); !errors.Is(err, errNotInSnapshot) {
		t.Fatalf("a missing path streamed: %v", err)
	}

	if run, err := r.run("check", nil); err != nil || run.Status != "succeeded" {
		t.Fatalf("check %+v %v", run, err)
	}
	if run, err := r.run("test", nil); err != nil || run.Status != "succeeded" || run.Snapshot != second {
		t.Fatalf("test restore %+v %v", run, err)
	}
	if v := r.snaps(); !v[0].Verified || v[1].Verified {
		t.Fatalf("verified marks %+v", v)
	}

	r.clock = r.clock.Add(24 * time.Hour)
	third := r.backup("third backup, retention")
	got := r.snaps()
	if len(got) != 2 || got[0].ID != third || got[1].ID != second {
		t.Fatalf("retention kept %v", got)
	}
	if _, err := os.Stat(filepath.Join(r.repo, first)); !os.IsNotExist(err) {
		t.Fatalf("the first snapshot is still on disk: %v", err)
	}

	vol := filepath.Join(r.repo, third, "volumes", "data.tar.zst")
	raw, _ := os.ReadFile(vol)
	raw[len(raw)/2] ^= 0xff
	if err := os.WriteFile(vol, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if run, _ := r.run("check", nil); run.Status != "succeeded" {
		t.Fatalf("a flipped byte keeps the size: %+v", run)
	}
	if run, _ := r.run("test", nil); run.Status != "failed" {
		t.Fatalf("test restore of a damaged file %+v", run)
	}
	if err := os.WriteFile(vol, raw[:len(raw)-1], 0o600); err != nil {
		t.Fatal(err)
	}
	if run, _ := r.run("check", nil); run.Status != "failed" || !strings.Contains(run.Error, "volumes/data.tar.zst") {
		t.Fatalf("check of a truncated file %+v", run)
	}
}

func TestArchiveFailedUploadLeavesNothing(t *testing.T) {
	r := newArchiveRig(t, BackupKeep{Daily: 2})
	put(t, r.src, map[string]string{"a": "1"})
	first := r.backup("first")
	r.clock = r.clock.Add(time.Hour)
	dir := filepath.Join(r.repo, r.clock.Format(archiveLayout))
	if err := os.MkdirAll(filepath.Join(dir, "volumes", "data.tar.zst"), 0o700); err != nil {
		t.Fatal(err)
	}
	run, _ := r.run("backup", nil)
	if run.Status != "failed" {
		t.Fatalf("backup over a folder in the way %+v", run)
	}
	if s := r.snaps(); len(s) != 1 || s[0].ID != first {
		t.Fatalf("snapshots after a failed upload %v", s)
	}
	if left := tree(t, dir); len(left) != 0 {
		t.Fatalf("partial snapshot left: %v", left)
	}
	r.invariants("after the failure")

	_ = os.RemoveAll(dir)
	stale := filepath.Join(r.repo, r.clock.Add(-48*time.Hour).Format(archiveLayout))
	put(t, stale, map[string]string{"panel.tar.zst": "x"})
	old := time.Now().Add(-48 * time.Hour)
	_ = os.Chtimes(stale, old, old)
	r.clock = r.clock.Add(time.Hour)
	r.backup("second")
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("an old folder without a manifest stays: %v", err)
	}
}

func TestArchiveGuards(t *testing.T) {
	r := newArchiveRig(t, BackupKeep{Daily: 2})
	row, _ := r.s.setRow(t.Context(), r.set)
	sp, _ := setSpec(row)
	sp.Format = FormatRestic
	if _, err := r.s.UpdateSet(t.Context(), r.set, BackupSetInput{Name: row.Name, Spec: sp}); fieldOf(err) != "spec.format" {
		t.Fatalf("format change: %v", err)
	}
	rest, err := r.s.CreateStorage(t.Context(), BackupStorageInput{Name: "rest", Kind: KindREST, Endpoint: "https://rest.example.com/"})
	if err != nil {
		t.Fatal(err)
	}
	sp.Format = FormatArchive
	sp.Storages = append(sp.Storages, rest.ID)
	if _, err := r.s.UpdateSet(t.Context(), r.set, BackupSetInput{Name: row.Name, Spec: sp}); fieldOf(err) == "" {
		t.Fatalf("REST storage in an archive set: %v", err)
	}
	in := BackupRestoreInput{Storage: r.st, Snapshot: "0123abcd", Mode: "directory", Items: []string{SourcePanel}}
	if err := r.s.PrepareRestore(t.Context(), r.set, &in); fieldOf(err) != "snapshot" {
		t.Fatalf("restic id on an archive set: %v", err)
	}
	if _, _, err := r.s.Contents(t.Context(), r.set, r.st, "../../etc", time.Time{}); fieldOf(err) != "snapshot" {
		t.Fatalf("path as a snapshot id: %v", err)
	}
}

func TestKeepByPolicy(t *testing.T) {
	base := time.Date(2026, 11, 8, 12, 0, 0, 0, time.Local)
	var snaps []archiveSnap
	for i := range 40 {
		at := base.Add(-time.Duration(i) * 12 * time.Hour)
		snaps = append(snaps, archiveSnap{ID: at.UTC().Format(archiveLayout), Time: at, Complete: true})
	}
	keep := keepByPolicy(snaps, BackupKeep{Daily: 3, Weekly: 2})
	var got []string
	for _, sn := range snaps {
		if keep[sn.ID] {
			got = append(got, sn.Time.Format("01-02 15"))
		}
	}
	want := []string{"11-08 12", "11-07 12", "11-06 12", "11-01 12"}
	if !slices.Equal(got, want) {
		t.Fatalf("kept %v, want %v", got, want)
	}
	if k := keepByPolicy(snaps, BackupKeep{}); len(k) != 0 {
		t.Fatalf("empty policy keeps %v", k)
	}
}

func TestExcluder(t *testing.T) {
	e := excluder{"*.log", "node_modules", "cache/tmp", "/srv/a/b*"}
	for p, want := range map[string]bool{
		"/srv/x/app.log":           true,
		"/srv/x/node_modules":      true,
		"/srv/x/node_modules_keep": false,
		"/srv/x/cache/tmp":         true,
		"/srv/x/cache/tmpx":        false,
		"/srv/a/bc":                true,
		"/srv/z/a/bc":              false,
		"/srv/x/app.txt":           false,
	} {
		if got := e.match(p); got != want {
			t.Fatalf("%s: %v, want %v", p, got, want)
		}
	}
}

func tarZst(t *testing.T, entries []tar.Header, bodies map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw, _ := zstd.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, h := range entries {
		h.Size = int64(len(bodies[h.Name]))
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(tw, bodies[h.Name])
	}
	_ = tw.Close()
	_ = zw.Close()
	return buf.Bytes()
}

func TestExtractStaysInside(t *testing.T) {
	outside := t.TempDir()
	for name, entries := range map[string][]tar.Header{
		"dot dot":       {{Name: "../escape", Typeflag: tar.TypeReg, Mode: 0o644}},
		"inner dot dot": {{Name: "a/../../escape", Typeflag: tar.TypeReg, Mode: 0o644}},
		"symlink":       {{Name: "l", Typeflag: tar.TypeSymlink, Linkname: outside}, {Name: "l/escape", Typeflag: tar.TypeReg, Mode: 0o644}},
	} {
		dir := t.TempDir()
		raw := tarZst(t, entries, map[string]string{"../escape": "x", "a/../../escape": "x", "l/escape": "x"})
		zr, _ := zstd.NewReader(bytes.NewReader(raw))
		err := extractTar(context.Background(), zr, dir, "", nil, nil)
		zr.Close()
		if err == nil {
			t.Fatalf("%s: extracted", name)
		}
		if _, err := os.Stat(filepath.Join(outside, "escape")); err == nil {
			t.Fatalf("%s: wrote outside the target", name)
		}
	}
}

func TestRestorePanelArchive(t *testing.T) {
	r := newArchiveRig(t, BackupKeep{Daily: 2})
	put(t, r.src, map[string]string{"a": "1"})
	snap := r.backup("backup")
	target := t.TempDir()
	dbPath := filepath.Join(target, r.s.deps.Data, "ingrest.db")
	journalAt(t, filepath.Join(target, r.s.deps.Data), swapSwapped)
	if _, err := RestorePanelArchive(t.Context(), PanelRestore{Archive: filepath.Join(r.repo, snap), Target: target, Actor: "test"}); !errors.Is(err, errSwapUnfinished) {
		t.Fatalf("restored over an unfinished swap: %v", err)
	}
	if exists(dbPath) {
		t.Fatal("a refused restore wrote the database")
	}
	journalAt(t, filepath.Join(target, r.s.deps.Data), swapConfirmed)
	if _, err := RestorePanelArchive(t.Context(), PanelRestore{Archive: filepath.Join(r.repo, snap), Target: target, Actor: "test"}); !errors.Is(err, ErrSwapUndoable) {
		t.Fatalf("restored over a swap that can be undone: %v", err)
	}
	if exists(dbPath) {
		t.Fatal("a refused restore wrote the database")
	}
	if _, err := RestorePanelArchive(t.Context(), PanelRestore{Archive: r.repo, Target: target, Actor: "test", ForgetUndo: true}); err == nil {
		t.Fatal("the set folder was taken for a snapshot")
	}
	if st := journalState(t, filepath.Join(target, r.s.deps.Data)); st != swapConfirmed {
		t.Fatalf("a restore that failed before changing files dropped the undo: %s", st)
	}
	sw := newSwapper(filepath.Join(target, r.s.deps.Data))
	j, _ := sw.load()
	live := filepath.Join(t.TempDir(), "kept")
	j.Dirs = []SwapDir{{Path: live}}
	if err := sw.save(j); err != nil {
		t.Fatal(err)
	}
	writeTree(t, filepath.Dir(live), map[string]string{"kept.pre-restore/a": "host"})
	writeTree(t, filepath.Join(target, filepath.Dir(live)), map[string]string{"kept.pre-restore/a": "a"})
	for i, want := range []bool{false, true} {
		res, err := RestorePanelArchive(t.Context(), PanelRestore{Archive: filepath.Join(r.repo, snap), Target: target, Actor: "test", ForgetUndo: i == 0})
		if err != nil {
			t.Fatalf("restore %d: %v", i, err)
		}
		if res.Database != dbPath || res.Snapshot != snap || res.SetID != r.set || len(res.Other) != 3 {
			t.Fatalf("restore %d: %+v", i, res)
		}
		st, err := store.Open(t.Context(), dbPath)
		if err != nil {
			t.Fatal(err)
		}
		runs, err := st.Q.ListBackupRuns(t.Context(), db.ListBackupRunsParams{SetID: r.set, Limit: 10})
		hold, herr := st.Q.GetSetting(t.Context(), restoreHoldSetting)
		_ = st.Close()
		if herr != nil || !strings.Contains(hold, r.set) || !strings.Contains(hold, snap) {
			t.Fatalf("restore %d: hold %q %v", i, hold, herr)
		}
		if err != nil || len(runs) == 0 {
			t.Fatalf("restore %d: runs %v %v", i, runs, err)
		}
		if _, err := os.Stat(dbPath + ".pre-restore"); (err == nil) != want {
			t.Fatalf("restore %d: pre-restore copy %v", i, err)
		}
	}
	if st := journalState(t, filepath.Join(target, r.s.deps.Data)); st != swapEnded {
		t.Fatalf("the restore left the swap journal %s", st)
	}
	if exists(filepath.Join(target, live+".pre-restore")) || !exists(live+".pre-restore/a") {
		t.Fatal("dropped the wrong copies")
	}
	vol := filepath.Join(r.repo, snap, "panel.tar.zst")
	raw, _ := os.ReadFile(vol)
	raw[len(raw)/2] ^= 0xff
	_ = os.WriteFile(vol, raw, 0o600)
	before, _ := os.ReadFile(dbPath)
	if _, err := RestorePanelArchive(t.Context(), PanelRestore{Archive: filepath.Join(r.repo, snap), Target: target, Actor: "test"}); err == nil {
		t.Fatal("a damaged archive was restored")
	}
	if after, _ := os.ReadFile(dbPath); !bytes.Equal(before, after) {
		t.Fatal("a damaged archive changed the database")
	}
	if _, err := RestorePanelArchive(t.Context(), PanelRestore{Archive: r.repo, Target: target, Actor: "test"}); err == nil {
		t.Fatal("the set folder was taken for a snapshot")
	}
}

func TestRestorePanelArchiveAsksForAnUnsignedList(t *testing.T) {
	r := newArchiveRig(t, BackupKeep{Daily: 2})
	config := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(config, []byte("listen: x"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.s.deps.Panel = []string{config}
	snap := r.backup("backup")
	own := r.s.deps.Box
	other, err := secrets.New(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name     string
		box      *secrets.Box
		accepted bool
		refused  bool
	}{
		{"own list", own, false, false},
		{"another key", other, false, true},
		{"another key, accepted", other, true, false},
		{"no key", nil, false, false},
	} {
		target := t.TempDir()
		_, err := RestorePanelArchive(t.Context(), PanelRestore{Archive: filepath.Join(r.repo, snap), Target: target, Actor: "test", Box: c.box, Unsigned: c.accepted})
		if errors.Is(err, ErrUnsignedArchive) != c.refused || !c.refused && err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if left, _ := os.ReadDir(target); c.refused && len(left) != 0 {
			t.Fatalf("%s: wrote %v", c.name, left)
		}
	}
}

func TestRestorePanelArchiveRefusesAMovedSnapshot(t *testing.T) {
	r := newArchiveRig(t, BackupKeep{Daily: 2})
	config := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(config, []byte("listen: x"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.s.deps.Panel = []string{config}
	snap := r.backup("backup")
	restore := func(dir, target string) error {
		_, err := RestorePanelArchive(t.Context(), PanelRestore{Archive: dir, Target: target, Actor: "test", Box: r.s.deps.Box})
		return err
	}
	for _, dir := range []string{filepath.Join(r.repo, "20991231T000000Z"), filepath.Join(filepath.Dir(r.repo), "another-set", snap)} {
		if err := os.CopyFS(dir, os.DirFS(filepath.Join(r.repo, snap))); err != nil {
			t.Fatal(err)
		}
		target := t.TempDir()
		if err := restore(dir, target); !errors.Is(err, ErrDamaged) {
			t.Fatalf("%s: %v", dir, err)
		}
		if left, _ := os.ReadDir(target); len(left) != 0 {
			t.Fatalf("%s: wrote %v", dir, left)
		}
	}
	if err := restore(filepath.Join(r.repo, snap), t.TempDir()); err != nil {
		t.Fatal(err)
	}
	noSet := filepath.Join(t.TempDir(), "stage", snap)
	if err := os.CopyFS(noSet, os.DirFS(filepath.Join(r.repo, snap))); err != nil {
		t.Fatal(err)
	}
	if _, err := RestorePanelArchive(t.Context(), PanelRestore{Archive: noSet, Target: t.TempDir(), Actor: "test", Box: r.s.deps.Box, NoSetName: true}); err != nil {
		t.Fatalf("a remote rooted at the set folder: %v", err)
	}
	t.Chdir(r.repo)
	if err := restore(snap, t.TempDir()); err != nil {
		t.Fatalf("a relative path: %v", err)
	}
}

func TestRestorePanelArchiveRefusesAForeignDatabase(t *testing.T) {
	for _, c := range []struct {
		name, sql, want string
	}{
		{"before the squash", "PRAGMA user_version = 0", "of a chain from before the November 2026 squash"},
		{"newer panel", "INSERT INTO goose_db_version (version_id, is_applied) VALUES (999999, 1)", fmt.Sprintf("this panel knows migrations up to %d; run a newer panel", store.NewestMigration())},
		{"hold not written", noHoldTrigger, "nothing was changed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newArchiveRig(t, BackupKeep{Daily: 2})
			config := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(config, []byte("listen: x"), 0o600); err != nil {
				t.Fatal(err)
			}
			r.s.deps.Panel = []string{config}
			if _, err := r.s.deps.Store.DB.ExecContext(t.Context(), c.sql); err != nil {
				t.Fatal(err)
			}
			snap := r.backup("backup")
			target := t.TempDir()
			dbPath := filepath.Join(target, r.s.deps.Data, "ingrest.db")
			if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dbPath, []byte("current"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := RestorePanelArchive(t.Context(), PanelRestore{Archive: filepath.Join(r.repo, snap), Target: target, Actor: "test"}); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("a foreign database was restored: %v", err)
			}
			var files []string
			_ = filepath.WalkDir(target, func(p string, d fs.DirEntry, err error) error {
				if err == nil && !d.IsDir() {
					files = append(files, p)
				}
				return nil
			})
			if len(files) != 1 || files[0] != dbPath {
				t.Fatalf("the refused restore wrote %v", files)
			}
			if got, _ := os.ReadFile(dbPath); string(got) != "current" {
				t.Fatalf("the refused restore left %q in place", got)
			}
		})
	}
}

func TestArchiveSetsNeedNoKeys(t *testing.T) {
	r := newArchiveRig(t, BackupKeep{Daily: 2})
	if st := r.s.KeysState(t.Context()); st.Stale {
		t.Fatal("an archive set asks for a keys export")
	}
	data, _, err := r.s.KeysFile(t.Context())
	if err != nil || bytes.Contains(data, []byte("RESTIC_REPOSITORY")) {
		t.Fatalf("keys file %q %v", data, err)
	}
}

func TestCheckItemHashesTheWholeFile(t *testing.T) {
	var tb bytes.Buffer
	tw := tar.NewWriter(&tb)
	data := bytes.Repeat([]byte("ingrest "), 40000)
	if err := tw.WriteHeader(&tar.Header{Name: "a", Size: int64(len(data)), Mode: 0o600, Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	var file bytes.Buffer
	for _, part := range [][]byte{tb.Bytes(), make([]byte, 64<<10)} {
		zw, err := zstdWriter(&file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := zw.Write(part); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
	}
	st := localStore{root: t.TempDir()}
	const snap = "20260101T000000Z"
	if err := st.Put(t.Context(), snapDir("s", snap)+"v.tar.zst", bytes.NewReader(file.Bytes())); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(file.Bytes())
	it := BackupItem{Kind: SourceVolume, File: "v.tar.zst", SHA256: hex.EncodeToString(sum[:])}
	rc, err := checkItem(t.Context(), st, "s", snap, it)
	if err != nil || rc.files != 1 || rc.bytes != int64(len(data)) {
		t.Fatalf("intact file: %+v %v", rc, err)
	}
	it.SHA256 = strings.Repeat("0", 64)
	if _, err := checkItem(t.Context(), st, "s", snap, it); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("wrong checksum accepted: %v", err)
	}
}

func TestArchiveInPlaceRestoreKeepsDataWhenItemIsGone(t *testing.T) {
	r := newArchiveRig(t, BackupKeep{Daily: 2})
	put(t, r.src, map[string]string{"a.txt": "one"})
	snap := r.backup("backup")
	items, _, err := r.s.Contents(t.Context(), r.set, r.st, snap, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	pi := slices.IndexFunc(items, func(it BackupItem) bool { return it.Kind == SourcePath })
	obj := filepath.Join(r.repo, snap, filepath.FromSlash(items[pi].File))
	raw, err := os.ReadFile(obj)
	if err != nil {
		t.Fatal(err)
	}
	key := sourceKey(BackupSource{Kind: SourcePath, Path: r.src})
	put(t, r.src, map[string]string{"a.txt": "current", "b.txt": "new"})
	want := tree(t, r.src)
	if err := os.Remove(obj); err != nil {
		t.Fatal(err)
	}
	in := BackupRestoreInput{Storage: r.st, Snapshot: snap, Mode: "original", Items: []string{key}}
	if err := r.s.PrepareRestore(t.Context(), r.set, &in); err != nil {
		t.Fatal(err)
	}
	if run, _ := r.run("restore", &in); run.Status != "failed" {
		t.Fatalf("restore without the item %+v", run)
	}
	if got := tree(t, r.src); !same(got, want) {
		t.Fatalf("a failed restore changed the path: %v", got)
	}
	if err := os.WriteFile(obj, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	r.restore("item back", BackupRestoreInput{Snapshot: snap, Mode: "original", Items: []string{key}})
	if got := tree(t, r.src); !same(got, map[string]string{"a.txt": "one"}) {
		t.Fatalf("restore after the item is back: %v", got)
	}
}

func TestExtractGuards(t *testing.T) {
	extract := func(entries []tar.Header, bodies map[string]string, dir, strip string, allow []string) error {
		zr, _ := zstd.NewReader(bytes.NewReader(tarZst(t, entries, bodies)))
		defer zr.Close()
		return extractTar(t.Context(), zr, dir, strip, allow, nil)
	}
	dir := t.TempDir()
	err := extract([]tar.Header{{Name: "srv/a/f", Typeflag: tar.TypeReg, Mode: 0o644}, {Name: "etc/evil", Typeflag: tar.TypeReg, Mode: 0o644}}, map[string]string{"srv/a/f": "x", "etc/evil": "x"}, dir, "", []string{"srv/a"})
	if err == nil {
		t.Fatal("an entry outside the item was accepted")
	}
	if _, err := os.Stat(filepath.Join(dir, "etc", "evil")); err == nil {
		t.Fatal("an entry outside the item was written")
	}
	if b, err := os.ReadFile(filepath.Join(dir, "srv", "a", "f")); err != nil || string(b) != "x" {
		t.Fatalf("entry inside the item: %q %v", b, err)
	}
	if err := extract([]tar.Header{{Name: "srv/a", Typeflag: tar.TypeReg, Mode: 0o644}}, map[string]string{"srv/a": "x"}, t.TempDir(), "srv/a", nil); err == nil {
		t.Fatal("a file extracted as the folder root")
	}
	out := t.TempDir()
	linked := t.TempDir()
	for _, tc := range [][]tar.Header{
		{{Name: "srv/a/l", Typeflag: tar.TypeSymlink, Linkname: out}, {Name: "srv/a/l/f", Typeflag: tar.TypeReg, Mode: 0o644}},
		{{Name: "srv/a/l", Typeflag: tar.TypeSymlink, Linkname: "."}, {Name: "srv/a/l/", Typeflag: tar.TypeDir, Mode: 0o777}},
		{{Name: "srv/a/l", Typeflag: tar.TypeSymlink, Linkname: "."}, {Name: "srv/a/l/x/f", Typeflag: tar.TypeReg, Mode: 0o644}},
	} {
		if err := extract(tc, map[string]string{"srv/a/l/f": "x", "srv/a/l/x/f": "x"}, linked, "", []string{"srv/a"}); err == nil {
			t.Fatalf("an entry through a link in the archive was accepted: %v", tc)
		}
	}
	if ents, _ := os.ReadDir(out); len(ents) > 0 {
		t.Fatal("an entry was written through a link")
	}
	old := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	relinked := t.TempDir()
	if err := extract([]tar.Header{
		{Name: "t", Typeflag: tar.TypeReg, Mode: 0o644, ModTime: time.Now()},
		{Name: "d/", Typeflag: tar.TypeDir, Mode: 0o755, ModTime: old},
		{Name: "d", Typeflag: tar.TypeSymlink, Linkname: "t"},
		{Name: "l", Typeflag: tar.TypeSymlink, Linkname: "t"},
		{Name: "l", Typeflag: tar.TypeReg, Mode: 0o644},
		{Name: "l/", Typeflag: tar.TypeDir, Mode: 0o755},
	}, map[string]string{"t": "x"}, relinked, "", nil); err != nil {
		t.Fatalf("a link replaced by a file still blocks the name: %v", err)
	}
	if fi, err := os.Stat(filepath.Join(relinked, "t")); err != nil || fi.ModTime().Equal(old) {
		t.Fatalf("a folder time was set through a link that replaced it: %v", err)
	}
	nested := t.TempDir()
	if err := extract([]tar.Header{
		{Name: "d/", Typeflag: tar.TypeDir, Mode: 0o755, ModTime: old},
		{Name: "d/e/", Typeflag: tar.TypeDir, Mode: 0o755, ModTime: old},
		{Name: "d", Typeflag: tar.TypeSymlink, Linkname: "o"},
		{Name: "o/", Typeflag: tar.TypeDir, Mode: 0o755, ModTime: time.Now()},
		{Name: "o/e/", Typeflag: tar.TypeDir, Mode: 0o755, ModTime: time.Now()},
		{Name: "f/", Typeflag: tar.TypeDir, Mode: 0o755, ModTime: old},
		{Name: "f", Typeflag: tar.TypeReg, Mode: 0o644, ModTime: time.Now()},
	}, map[string]string{"f": "x"}, nested, "", nil); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"o/e", "f"} {
		if fi, err := os.Lstat(filepath.Join(nested, n)); err != nil || fi.ModTime().Equal(old) {
			t.Fatalf("%s got the time of a replaced folder: %v", n, err)
		}
	}
	if os.Geteuid() != 0 {
		dir := t.TempDir()
		if err := extract([]tar.Header{{Name: "suid", Typeflag: tar.TypeReg, Mode: 0o4755, Uid: 0, Gid: 0}}, map[string]string{"suid": "x"}, dir, "", nil); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(filepath.Join(dir, "suid"))
		if err != nil || fi.Mode()&fs.ModeSetuid != 0 || fi.Mode().Perm() != 0o755 {
			t.Fatalf("setuid kept on a file not owned by its owner: %v %v", fi.Mode(), err)
		}
	}
}

func TestInPlaceRestoreWaitsForOtherJobsOnTheItem(t *testing.T) {
	r := newArchiveRig(t, BackupKeep{Daily: 2})
	runner := jobs.NewRunner(r.s.deps.Store, events.NewBroker(), 2)
	r.s.deps.Runner = runner
	put(t, r.src, map[string]string{"a.txt": "one"})
	snap := r.backup("backup")
	key := sourceKey(BackupSource{Kind: SourcePath, Path: r.src})
	put(t, r.src, map[string]string{"a.txt": "changed"})
	release, ok := runner.TryHold(key)
	if !ok {
		t.Fatal("hold")
	}
	in := BackupRestoreInput{Storage: r.st, Snapshot: snap, Mode: "original", Items: []string{key}}
	if err := r.s.PrepareRestore(t.Context(), r.set, &in); err != nil {
		t.Fatal(err)
	}
	done := make(chan *BackupRun, 1)
	go func() {
		run, _ := r.run("restore", &in)
		done <- run
	}()
	time.Sleep(300 * time.Millisecond)
	if got := tree(t, r.src); !same(got, map[string]string{"a.txt": "changed"}) {
		t.Fatalf("restore wrote while another job held the path: %v", got)
	}
	select {
	case run := <-done:
		t.Fatalf("restore finished under the hold: %+v", run)
	default:
	}
	release()
	select {
	case run := <-done:
		if run.Status != "succeeded" {
			t.Fatalf("restore after the hold: %+v", run)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("restore never resumed after the hold was released")
	}
	if got := tree(t, r.src); !same(got, map[string]string{"a.txt": "one"}) {
		t.Fatalf("restored tree %v", got)
	}
	if again, ok := runner.TryHold(key); !ok {
		t.Fatal("restore kept the item lock")
	} else {
		again()
	}
	hold, _ := runner.TryHold("volume:docker/data")
	bdone := make(chan struct{})
	go func() { r.backup("backup during a volume restore"); close(bdone) }()
	time.Sleep(300 * time.Millisecond)
	select {
	case <-bdone:
		t.Fatal("a backup ran while a volume of its set was being restored")
	default:
	}
	hold()
	select {
	case <-bdone:
	case <-time.After(10 * time.Second):
		t.Fatal("backup never resumed")
	}
}

func TestForeignLinkInRestoreParents(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "real", "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "real"), filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := foreignLinkIn(filepath.Join(dir, "real", "app")); err != nil {
		t.Fatalf("plain folders: %v", err)
	}
	if err := foreignLinkIn(filepath.Join(dir, "missing", "deeper")); err != nil {
		t.Fatalf("missing parents: %v", err)
	}
	for _, p := range []string{filepath.Join(dir, "link", "app"), filepath.Join(dir, "link")} {
		err := foreignLinkIn(p)
		if os.Geteuid() == 0 {
			if err != nil {
				t.Fatalf("%s: a root-owned link: %v", p, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), "symlink owned by another user") {
			t.Fatalf("%s: a user-owned link: %v", p, err)
		}
	}
}

func TestDirectoryRestoreRefusesForeignLinksInside(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("links made by root are trusted")
	}
	r := newArchiveRig(t, BackupKeep{Daily: 2})
	put(t, r.vol, map[string]string{"top": "t1"})
	snap := r.backup("backup")
	outside := t.TempDir()
	put(t, outside, map[string]string{"victim": "keep"})
	steps := []struct {
		name, item string
		links      map[string]string
		want       string
	}{
		{"volume through a link", "volume:docker/data", map[string]string{"volumes": outside}, "failed"},
		{"dump through a link", "pg:i1/app", map[string]string{"postgres/main/app.sql": filepath.Join(outside, "victim")}, "failed"},
		{"dump folder through a link", "pg:i1/app", map[string]string{"postgres": outside}, "failed"},
		{"plain folders", "volume:docker/data", nil, "succeeded"},
	}
	for _, st := range steps {
		out := t.TempDir()
		in := BackupRestoreInput{Storage: r.st, Snapshot: snap, Mode: "directory", Target: out, Items: []string{st.item}}
		if err := r.s.PrepareRestore(t.Context(), r.set, &in); err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
		for name, to := range st.links {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(out, name)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(to, filepath.Join(out, name)); err != nil {
				t.Fatal(err)
			}
		}
		run, _ := r.run("restore", &in)
		r.invariants(st.name)
		if run.Status != st.want {
			t.Fatalf("%s: %s, want %s (%s)", st.name, run.Status, st.want, run.Error)
		}
		if got := tree(t, outside); !same(got, map[string]string{"victim": "keep"}) {
			t.Fatalf("%s: wrote outside the target: %v", st.name, got)
		}
		if st.want == "succeeded" {
			if got := tree(t, filepath.Join(out, "volumes", "data")); !same(got, map[string]string{"top": "t1"}) {
				t.Fatalf("%s: volume %v", st.name, got)
			}
		}
	}
}

func TestExtractedFoldersAreReadableUnderUmask(t *testing.T) {
	old := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(old) })
	entries := []tar.Header{
		{Name: "srv/a/", Typeflag: tar.TypeDir, Mode: 0o750},
		{Name: "srv/a/deep/er/f", Typeflag: tar.TypeReg, Mode: 0o644},
		{Name: "srv/a/g", Typeflag: tar.TypeReg, Mode: 0o644},
	}
	zr, _ := zstd.NewReader(bytes.NewReader(tarZst(t, entries, map[string]string{"srv/a/deep/er/f": "x", "srv/a/g": "y"})))
	defer zr.Close()
	dir := t.TempDir()
	if err := extractTar(t.Context(), zr, dir, "", nil, nil); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]fs.FileMode{"srv": 0o755, "srv/a": 0o750, "srv/a/deep": 0o755, "srv/a/deep/er": 0o755, "srv/a/deep/er/f": 0o644} {
		fi, err := os.Stat(filepath.Join(dir, p))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != want {
			t.Errorf("%s: %v, want %v", p, fi.Mode().Perm(), want)
		}
	}
}

func TestArchiveReadsOnlyTheFileItListed(t *testing.T) {
	base, outside := t.TempDir(), t.TempDir()
	secret := filepath.Join(outside, "shadow")
	if err := os.WriteFile(secret, []byte("root only"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(outside, "dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "dir", "f"), []byte("root only"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := os.OpenRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	tree := sourceTree{root: r, base: base}
	swaps := []struct {
		name string
		path string
		swap func(p string) error
	}{
		{"file becomes a link out", "f", func(p string) error {
			if err := os.Remove(p); err != nil {
				return err
			}
			return os.Symlink(secret, p)
		}},
		{"file becomes a hard link out", "g", func(p string) error {
			if err := os.Remove(p); err != nil {
				return err
			}
			return os.Link(secret, p)
		}},
		{"folder becomes a link out", "dir/f", func(p string) error {
			if err := os.RemoveAll(filepath.Dir(p)); err != nil {
				return err
			}
			return os.Symlink(filepath.Join(outside, "dir"), filepath.Dir(p))
		}},
		{"file becomes a fifo", "h", func(p string) error {
			if err := os.Remove(p); err != nil {
				return err
			}
			return syscall.Mkfifo(p, 0o600)
		}},
	}
	for _, c := range swaps {
		p := filepath.Join(base, c.path)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("user data"), 0o600); err != nil {
			t.Fatal(err)
		}
		info, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		h, err := tar.FileInfoHeader(info, "")
		if err != nil {
			t.Fatal(err)
		}
		if err := c.swap(p); err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		st := &tarStats{}
		done := make(chan error, 1)
		go func() { done <- tree.copyFileInto(tw, p, info, h, st) }()
		select {
		case err = <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: the archive hangs", c.name)
		}
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if bytes.Contains(buf.Bytes(), []byte("root only")) || len(st.skipped) != 1 || st.files != 0 {
			t.Fatalf("%s: read the swapped file: skipped %q, files %d", c.name, st.skipped, st.files)
		}
	}
}

func TestTamperedManifestIsRefused(t *testing.T) {
	good := []BackupItem{
		{Key: "path:/srv/sites/a", Kind: SourcePath, Paths: []string{"/srv/sites/a"}, File: "paths/srv_sites_a.tar.zst"},
		{Key: "volume:docker/data", Kind: SourceVolume, Paths: []string{"/var/lib/docker/volumes/data/_data"}, File: "volumes/data-2.tar.zst"},
		{Key: "pg:main/app", Kind: SourcePG, Paths: []string{"/opt/ingrest/data/backups/stage/s1/pg/main/app.sql"}, File: "postgres/main/app.sql.zst"},
		{Key: "panel", Kind: SourcePanel, Paths: []string{"/opt/ingrest/data/backups/stage/s1/panel.db", "/opt/ingrest/etc"}, File: "panel.tar.zst"},
		{Key: "path:/srv/sites/b", Kind: SourcePath, Paths: []string{"/srv/sites/b"}},
	}
	bad := map[string]func(it *BackupItem){
		"path that is not its key": func(it *BackupItem) { it.Paths = []string{"/etc"} },
		"kind that is not its key": func(it *BackupItem) { it.Kind = SourceVolume },
		"two paths":                func(it *BackupItem) { it.Paths = append(it.Paths, "/etc") },
		"no paths":                 func(it *BackupItem) { it.Paths = nil },
		"file out of the snapshot": func(it *BackupItem) { it.File = "../../other/paths/x.tar.zst" },
		"file under another kind":  func(it *BackupItem) { it.File = "volumes/x.tar.zst" },
		"absolute file":            func(it *BackupItem) { it.File = "/etc/paths/x.tar.zst" },
		"file with dot segments":   func(it *BackupItem) { it.File = "paths/../paths/x.tar.zst" },
		"file of another type":     func(it *BackupItem) { it.File = "paths/x.sql.zst" },
		"relative path in the key": func(it *BackupItem) { it.Key, it.Paths = "path:srv", []string{"srv"} },
		"path with dot segments":   func(it *BackupItem) { it.Key, it.Paths = "path:/srv/../etc", []string{"/srv/../etc"} },
	}
	for name, edit := range bad {
		if edit == nil {
			continue
		}
		it := good[0]
		it.Paths = slices.Clone(it.Paths)
		edit(&it)
		if err := (&manifest{Items: []BackupItem{it}}).check(); !errors.Is(err, ErrDamaged) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	panel, vol := good[3], good[1]
	panel.File = "x/panel.tar.zst"
	vol.Paths = []string{"/var/lib/docker/volumes/data/_data/"}
	for _, it := range []BackupItem{panel, vol} {
		if err := (&manifest{Items: []BackupItem{it}}).check(); !errors.Is(err, ErrDamaged) {
			t.Fatalf("%+v: %v", it, err)
		}
	}
	if err := (&manifest{Items: good}).check(); err != nil {
		t.Fatalf("written manifest: %v", err)
	}

	st := localStore{root: t.TempDir()}
	for _, c := range []struct {
		items []BackupItem
		ok    bool
	}{{good, true}, {[]BackupItem{{Key: "path:/srv/sites/a", Kind: SourcePath, Paths: []string{"/etc"}, File: "paths/srv_sites_a.tar.zst"}}, false}} {
		raw, err := json.Marshal(manifest{Set: "s", Items: c.items})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Put(t.Context(), snapDir("set1", "snap1")+archiveManifest, bytes.NewReader(raw)); err != nil {
			t.Fatal(err)
		}
		if _, err := readArchiveManifest(t.Context(), st, "set1", "snap1", nil); (err == nil) != c.ok {
			t.Fatalf("read manifest %+v: %v", c.items, err)
		}
	}
}

func TestPinnedDirSurvivesASwap(t *testing.T) {
	parent, outside := t.TempDir(), t.TempDir()
	dir := filepath.Join(parent, "_data")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "old"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	pin, err := pinDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pin.Close() })
	if err := os.Rename(dir, filepath.Join(parent, "moved")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, dir); err != nil {
		t.Fatal(err)
	}
	if err := clearDir(pin.path(), nil); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	_ = tw.WriteHeader(&tar.Header{Name: "new", Mode: 0o600, Size: 1, Typeflag: tar.TypeReg})
	_, _ = tw.Write([]byte("y"))
	_ = tw.Close()
	if err := extractTar(t.Context(), &buf, pin.path(), "", nil, &testLog{t: t}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(outside, "keep")); err != nil {
		t.Fatalf("cleared the folder the link points to: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "new")); err == nil {
		t.Fatal("extracted into the folder the link points to")
	}
	if b, err := os.ReadFile(filepath.Join(parent, "moved", "new")); err != nil || string(b) != "y" {
		t.Fatalf("pinned folder: %q %v", b, err)
	}

	link := filepath.Join(parent, "via")
	userLink(t, parent, link)
	if _, err := pinDir(filepath.Join(link, "moved")); !errors.Is(err, errForeignLink) {
		t.Fatalf("a folder behind a user's link: %v", err)
	}
	if fi, err := os.Lstat("/bin"); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
		p, err := pinDir("/bin")
		if err != nil {
			t.Fatalf("root's link /bin: %v", err)
		}
		want, _ := os.Stat("/bin")
		got, _ := p.f.Stat()
		if !os.SameFile(want, got) {
			t.Fatal("/bin pinned to another folder")
		}
		_ = p.Close()
	}
}

func TestPinnedErrorNamesOnlyItsOwnFd(t *testing.T) {
	e := &pinnedErr{err: errors.New("open /proc/self/fd/12/a: x; /proc/self/fd/123/b; /proc/self/fd/12"), from: "/proc/self/fd/12", to: "/srv/v"}
	if got, want := e.Error(), "open /srv/v/a: x; /proc/self/fd/123/b; /srv/v"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestMoveIntoReplacesAllButKept(t *testing.T) {
	from, to := t.TempDir(), t.TempDir()
	put(t, from, map[string]string{"file": "new", "dir-was-file/x": "new", "file-was-dir": "new", "kept/key": "new", "kept/other": "new", "fresh": "new"})
	put(t, to, map[string]string{"file": "old", "dir-was-file": "old", "file-was-dir/y": "old", "kept/key": "live"})
	fi, err := os.Stat(filepath.Join(to, "kept", "key"))
	if err != nil {
		t.Fatal(err)
	}
	id, _ := idOf(fi)
	open := func(dir string) int {
		fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = unix.Close(fd) })
		return fd
	}
	if err := moveInto(open(from), open(to), map[fileID]bool{id: true}, &testLog{t: t}); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"file": "new", "dir-was-file/x": "new", "file-was-dir": "new", "kept/key": "live", "kept/other": "new", "fresh": "new"}
	got := map[string]string{}
	for n := range tree(t, to) {
		if !strings.HasSuffix(n, "/") {
			b, _ := os.ReadFile(filepath.Join(to, n))
			got[n] = string(b)
		}
	}
	if !maps.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestArchiveRestoreKeepsTheKeyFolders(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, map[string]string{"data/master.key": "KEY", "data/old": "x"})
	if err := os.Chmod(filepath.Join(dir, "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o710); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		key  string
		root fs.FileMode
	}{
		{"key below the root", filepath.Join(dir, "data", "master.key"), 0o710},
		{"key in another folder", filepath.Join(t.TempDir(), "master.key"), 0o755},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := os.Chmod(dir, 0o710); err != nil {
				t.Fatal(err)
			}
			keep := keyChain(c.key)
			var buf bytes.Buffer
			tw := tar.NewWriter(&buf)
			_ = tw.WriteHeader(&tar.Header{Name: "./", Mode: 0o755, Typeflag: tar.TypeDir})
			_ = tw.WriteHeader(&tar.Header{Name: "data/", Mode: 0o755, Typeflag: tar.TypeDir})
			_ = tw.WriteHeader(&tar.Header{Name: "data/master.key", Mode: 0o644, Size: 3, Typeflag: tar.TypeReg})
			_, _ = tw.Write([]byte("OLD"))
			_ = tw.Close()
			if err := extractKeeping(t.Context(), &buf, dir, "", nil, keep, &testLog{t: t}); err != nil {
				t.Fatal(err)
			}
			fi, err := os.Stat(dir)
			if err != nil || fi.Mode().Perm() != c.root {
				t.Fatalf("root mode %v %v, want %v", fi.Mode().Perm(), err, c.root)
			}
			if len(keep) == 0 {
				return
			}
			if fi, err := os.Stat(filepath.Join(dir, "data")); err != nil || fi.Mode().Perm() != 0o700 {
				t.Fatalf("key folder mode %v %v", fi.Mode().Perm(), err)
			}
			if b, _ := os.ReadFile(filepath.Join(dir, "data", "master.key")); string(b) != "KEY" {
				t.Fatalf("key = %q", b)
			}
		})
	}
}

func userLink(t *testing.T, to, link string) {
	t.Helper()
	if err := os.Symlink(to, link); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		if err := os.Lchown(link, 65534, 65534); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRenameNewWithoutRenameat2(t *testing.T) {
	saved := renameat2
	t.Cleanup(func() { renameat2 = saved })
	for _, errno := range []error{unix.EINVAL, unix.ENOSYS, unix.EPERM} {
		renameat2 = func(int, string, int, string, uint) error { return errno }
		from, to := t.TempDir(), t.TempDir()
		put(t, from, map[string]string{"a": "new", "b": "new"})
		put(t, to, map[string]string{"b": "live"})
		ff, _ := os.Open(from)
		tf, _ := os.Open(to)
		if err := renameNew(int(ff.Fd()), int(tf.Fd()), "a"); err != nil {
			t.Fatalf("%v: rename: %v", errno, err)
		}
		if err := renameNew(int(ff.Fd()), int(tf.Fd()), "b"); !errors.Is(err, unix.EEXIST) {
			t.Fatalf("%v: rename over an entry: %v", errno, err)
		}
		_ = ff.Close()
		_ = tf.Close()
		if b, _ := os.ReadFile(filepath.Join(to, "a")); string(b) != "new" {
			t.Fatalf("%v: moved file = %q", errno, b)
		}
		if b, _ := os.ReadFile(filepath.Join(to, "b")); string(b) != "live" {
			t.Fatalf("%v: replaced an entry: %q", errno, b)
		}
	}
	renameat2 = func(int, string, int, string, uint) error { return unix.EXDEV }
	from, to := t.TempDir(), t.TempDir()
	put(t, from, map[string]string{"a": "new"})
	ff, _ := os.Open(from)
	tf, _ := os.Open(to)
	defer ff.Close()
	defer tf.Close()
	if err := renameNew(int(ff.Fd()), int(tf.Fd()), "a"); !errors.Is(err, unix.EXDEV) {
		t.Fatalf("other errors pass through: %v", err)
	}
}

func TestArchiveOddNamesAndTypeSwaps(t *testing.T) {
	r := newArchiveRig(t, BackupKeep{Daily: 2})
	put(t, r.src, map[string]string{"caf\xe9/in/f": "latin1", "sub/g": "g"})
	snap := r.backup("backup")
	item := []string{sourceKey(BackupSource{Kind: SourcePath, Path: r.src})}

	if err := os.RemoveAll(filepath.Join(r.src, "caf\xe9")); err != nil {
		t.Fatal(err)
	}
	r.restore("restore in place", BackupRestoreInput{Snapshot: snap, Mode: "original", Items: item})
	if b, _ := os.ReadFile(filepath.Join(r.src, "caf\xe9", "in", "f")); string(b) != "latin1" {
		t.Fatalf("a folder with a non-UTF-8 name was left out: %q", b)
	}

	if err := os.RemoveAll(r.src); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.src, []byte("now a file"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.restore("restore a folder over a file", BackupRestoreInput{Snapshot: snap, Mode: "original", Items: item})
	if fi, err := os.Lstat(r.src); err != nil || !fi.IsDir() {
		t.Fatalf("folder over a file: %v %v", fi, err)
	}
	if b, _ := os.ReadFile(filepath.Join(r.src, "sub", "g")); string(b) != "g" {
		t.Fatalf("restored = %q", b)
	}
}

func TestStageSizeCountsBlocksAndNodes(t *testing.T) {
	var c sizeCount
	lines := `{"struct_type":"snapshot","tree":"x"}
{"struct_type":"node","type":"dir","path":"/a"}
{"struct_type":"node","type":"file","path":"/a/x","size":1}
{"struct_type":"node","type":"file","path":"/a/y","size":4097}
{"struct_type":"node","type":"symlink","path":"/a/l"}`
	for _, part := range []string{lines[:50], lines[50:120], lines[120:]} {
		if _, err := c.Write([]byte(part)); err != nil {
			t.Fatal(err)
		}
	}
	c.add(c.buf)
	if c.nodes != 4 || c.bytes != 4*stageBlock+stageBlock+2*stageBlock {
		t.Fatalf("nodes %d bytes %d", c.nodes, c.bytes)
	}
}
