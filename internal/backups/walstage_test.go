package backups

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func testWalStage(t *testing.T, s *Service, st *rcloneStore, remote, sub string) *walStage {
	t.Helper()
	return &walStage{
		svc:    s,
		v:      storageView{id: "sid", name: "drive", kind: KindRclone},
		sub:    sub,
		dir:    filepath.Join(t.TempDir(), "stage"),
		ledger: filepath.Join(t.TempDir(), "ledger.json"),
		remote: st.root + sub,
		rel:    sub,
		st:     st,
	}
}

func treeOf(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			rel, _ := filepath.Rel(dir, p)
			b, _ := os.ReadFile(p)
			out[filepath.ToSlash(rel)] = string(b)
		}
		return nil
	})
	return out
}

func putFile(t *testing.T, dir, rel, body string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestWalStage(t *testing.T) {
	st, remoteRoot := testRcloneStore(t, false)
	s := newTestService(t)
	ctx := t.Context()
	log := &testLog{t: t}
	sub := "pitr/inst"
	w := testWalStage(t, s, st, remoteRoot, sub)
	remote := filepath.Join(remoteRoot, "pitr", "inst")
	remoteFiles := func() map[string]string {
		m := treeOf(t, remote)
		delete(m, walMarker)
		return m
	}
	localFiles := func() map[string]string {
		m := treeOf(t, w.dir)
		delete(m, walMarker)
		return m
	}
	push := func(wantErr string) WalStageState {
		t.Helper()
		state, err := w.Push(ctx)
		if wantErr == "" && err != nil {
			t.Fatalf("push: %v", err)
		}
		if wantErr != "" && (err == nil || !strings.Contains(err.Error(), wantErr)) {
			t.Fatalf("push error %v, want %q", err, wantErr)
		}
		return state
	}
	mirrored := func(step string) {
		t.Helper()
		if l, r := localFiles(), remoteFiles(); !maps.Equal(l, r) {
			t.Fatalf("%s: local %v remote %v", step, slices.Sorted(maps.Keys(l)), slices.Sorted(maps.Keys(r)))
		}
	}

	if err := w.Pull(ctx, log); err != nil {
		t.Fatal(err)
	}
	marker, _ := w.localMarker()
	if !strings.HasPrefix(marker, "sid ") {
		t.Fatalf("bound marker %q", marker)
	}
	if state := push(""); state.PushedAt == nil || state.Pending != 0 {
		t.Fatalf("empty push %+v", state)
	}

	putFile(t, w.dir, "wal_005/000000010000000000000001.lz4", "seg1")
	putFile(t, w.dir, "basebackups_005/base_1/tar_partitions/part_1.tar.lz4", "tar")
	putFile(t, w.dir, "basebackups_005/base_1"+walSentinel, "{}")
	if state := push(""); state.Pending != 0 || state.Size != int64(len("seg1tar{}")) {
		t.Fatalf("first push %+v", state)
	}
	mirrored("first push")
	if b, _ := os.ReadFile(filepath.Join(remote, walMarker)); strings.TrimSpace(string(b)) != marker {
		t.Fatalf("remote marker %q", b)
	}

	for _, damaged := range []string{"", "{\"wal_005/"} {
		if err := os.WriteFile(w.ledger, []byte(damaged), 0o600); err != nil {
			t.Fatal(err)
		}
		if state := push(""); state.Pending != 0 {
			t.Fatalf("push over a damaged ledger %q: %+v", damaged, state)
		}
		mirrored("after a damaged ledger")
		if l, err := w.loadLedger(); err != nil || len(l) != 3 {
			t.Fatalf("the ledger was not rewritten: %v %v", l, err)
		}
	}

	putFile(t, w.dir, "wal_005/000000010000000000000001.lz4", "seg1-longer")
	putFile(t, w.dir, "wal_005/000000010000000000000002.lz4", "seg2")
	push("")
	mirrored("changed and new files")

	_ = os.Remove(filepath.Join(w.dir, "wal_005", "000000010000000000000001.lz4"))
	push("")
	mirrored("retention removed a segment")

	before := remoteFiles()
	for rel := range localFiles() {
		_ = os.Remove(filepath.Join(w.dir, filepath.FromSlash(rel)))
	}
	push("")
	if got := remoteFiles(); !maps.Equal(got, before) {
		t.Fatalf("an emptied staging folder deleted the remote: %v", slices.Sorted(maps.Keys(got)))
	}
	_ = os.RemoveAll(w.dir)
	push("")
	if got := remoteFiles(); !maps.Equal(got, before) {
		t.Fatalf("a lost staging folder changed the remote: %v", slices.Sorted(maps.Keys(got)))
	}
	putFile(t, w.dir, "wal_005/000000020000000000000003.lz4", "seg3")
	push("not bound")
	if got := remoteFiles(); !maps.Equal(got, before) {
		t.Fatalf("an unbound folder changed the remote: %v", slices.Sorted(maps.Keys(got)))
	}

	if err := w.Pull(ctx, log); err != nil {
		t.Fatal(err)
	}
	if m, _ := w.localMarker(); m != marker {
		t.Fatalf("pulled marker %q, want %q", m, marker)
	}
	for rel, body := range before {
		if localFiles()[rel] != body {
			t.Fatalf("pull lost %s", rel)
		}
	}
	push("")
	mirrored("after pull")
	if remoteFiles()["wal_005/000000020000000000000003.lz4"] != "seg3" {
		t.Fatal("new segment written before the pull not uploaded")
	}

	other := testWalStage(t, s, st, remoteRoot, sub)
	putFile(t, other.dir, walMarker, "sid other\n")
	putFile(t, other.dir, "wal_005/x.lz4", "intruder")
	before = remoteFiles()
	if _, err := other.Push(ctx); err == nil || !strings.Contains(err.Error(), "another staging copy") {
		t.Fatalf("foreign staging pushed: %v", err)
	}
	if err := other.Pull(ctx, log); err == nil {
		t.Fatal("foreign staging pulled")
	}
	if got := remoteFiles(); !maps.Equal(got, before) {
		t.Fatalf("a foreign staging changed the remote: %v", slices.Sorted(maps.Keys(got)))
	}

	_ = os.RemoveAll(remote)
	putFile(t, w.dir, "wal_005/000000020000000000000004.lz4", "seg4")
	push("")
	mirrored("remote wiped, local re-uploaded")

	fresh := testWalStage(t, s, st, remoteRoot, sub)
	if err := fresh.Pull(ctx, log); err != nil {
		t.Fatal(err)
	}
	if l, r := treeOf(t, fresh.dir), treeOf(t, remote); !maps.Equal(l, r) {
		t.Fatalf("fresh pull: %v vs %v", slices.Sorted(maps.Keys(l)), slices.Sorted(maps.Keys(r)))
	}
	if state, err := fresh.Push(ctx); err != nil || state.Pending != 0 {
		t.Fatalf("push right after a pull uploads again: %+v %v", state, err)
	}
	if all := strings.Join(log.lines, "\n"); !strings.Contains(all, "Downloaded") {
		t.Fatalf("pull log: %s", all)
	}
}

func TestWalStageWaitsForWrites(t *testing.T) {
	st, remoteRoot := testRcloneStore(t, false)
	s := newTestService(t)
	ctx := t.Context()
	w := testWalStage(t, s, st, remoteRoot, "pitr/inst")
	w.settle = time.Hour
	remote := filepath.Join(remoteRoot, "pitr", "inst")
	if err := w.Pull(ctx, &testLog{t: t}); err != nil {
		t.Fatal(err)
	}
	old := s.now().Add(-2 * time.Hour)
	settled := func(rel string) {
		t.Helper()
		if err := os.Chtimes(filepath.Join(w.dir, filepath.FromSlash(rel)), old, old); err != nil {
			t.Fatal(err)
		}
	}
	putFile(t, w.dir, "wal_005/000000010000000000000001.lz4", "seg1")
	putFile(t, w.dir, "wal_005/000000010000000000000002.lz4", "seg2-growing")
	putFile(t, w.dir, "basebackups_005/base_1/tar_partitions/part_1.tar.lz4", "tar-growing")
	putFile(t, w.dir, "basebackups_005/base_1"+walSentinel, "{}")
	putFile(t, w.dir, "basebackups_005/base_0/tar_partitions/part_1.tar.lz4", "tar0")
	putFile(t, w.dir, "basebackups_005/base_0"+walSentinel, "{}")
	for _, rel := range []string{"wal_005/000000010000000000000001.lz4", "basebackups_005/base_1" + walSentinel, "basebackups_005/base_0/tar_partitions/part_1.tar.lz4", "basebackups_005/base_0" + walSentinel} {
		settled(rel)
	}
	state, err := w.Push(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := treeOf(t, remote)
	delete(got, walMarker)
	want := []string{"basebackups_005/base_0/tar_partitions/part_1.tar.lz4", "basebackups_005/base_0" + walSentinel, "wal_005/000000010000000000000001.lz4"}
	if keys := slices.Sorted(maps.Keys(got)); !slices.Equal(keys, want) || state.Pending != 3 || state.PushedAt == nil {
		t.Fatalf("first push uploaded %v, pending %d", keys, state.Pending)
	}
	ahead := s.now().Add(2 * time.Hour)
	if err := os.Chtimes(filepath.Join(w.dir, "wal_005", "000000010000000000000001.lz4"), ahead, ahead); err != nil {
		t.Fatal(err)
	}
	putFile(t, w.dir, "wal_005/000000010000000000000001.lz4", "seg1-from-the-future")
	if err := os.Chtimes(filepath.Join(w.dir, "wal_005", "000000010000000000000001.lz4"), ahead, ahead); err != nil {
		t.Fatal(err)
	}
	settled("wal_005/000000010000000000000002.lz4")
	settled("basebackups_005/base_1/tar_partitions/part_1.tar.lz4")
	if state, err := w.Push(ctx); err != nil || state.Pending != 0 {
		t.Fatalf("second push %+v %v", state, err)
	}
	got = treeOf(t, remote)
	delete(got, walMarker)
	local := treeOf(t, w.dir)
	delete(local, walMarker)
	if !maps.Equal(got, local) {
		t.Fatalf("after settling: %v", slices.Sorted(maps.Keys(got)))
	}
}
