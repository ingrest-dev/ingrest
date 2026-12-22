package backups

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func untar(t *testing.T, data []byte) map[string]string {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	out := map[string]string{}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		switch h.Typeflag {
		case tar.TypeReg:
			b, _ := io.ReadAll(tr)
			out[h.Name] = string(b)
		case tar.TypeSymlink:
			out[h.Name] = "-> " + h.Linkname
		case tar.TypeDir:
			out[h.Name] = "dir"
		}
	}
}

func TestDownloadItems(t *testing.T) {
	bin := os.Getenv("INGREST_TEST_RESTIC")
	if bin == "" {
		t.Skip("set INGREST_TEST_RESTIC to a restic 0.19 binary")
	}
	s := newTestService(t)
	ctx := t.Context()
	if err := os.MkdirAll(s.deps.Tools.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(bin, s.deps.Tools.Path(Restic)); err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	dir := filepath.Join(base, "site data")
	sibling := filepath.Join(base, "site data2")
	for _, d := range []string{filepath.Join(dir, "sub"), sibling} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(p, body string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(dir, "a.txt"), "v1")
	write(filepath.Join(dir, "sub", "b.txt"), "nested")
	write(filepath.Join(sibling, "c.txt"), "other")
	if err := os.Symlink("a.txt", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	single := filepath.Join(base, "dump.sql")
	write(single, "select 1;")
	panelFile := filepath.Join(t.TempDir(), "config.yaml")
	write(panelFile, "listen: x")
	s.deps.Panel = []string{panelFile}
	repoDir := filepath.Join(t.TempDir(), "repo")
	st, err := s.CreateStorage(ctx, BackupStorageInput{Name: "local", Kind: KindLocal, Path: repoDir})
	if err != nil {
		t.Fatal(err)
	}
	set, err := s.CreateSet(ctx, BackupSetInput{Name: "files", Spec: BackupSetSpec{Sources: []BackupSource{{Kind: SourcePath, Path: dir}, {Kind: SourcePath, Path: sibling}, {Kind: SourcePath, Path: single}, {Kind: SourcePanel}}, Storages: []string{st.ID}, Keep: BackupKeep{Daily: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	backup := func() string {
		t.Helper()
		id := uuid.Must(uuid.NewV7()).String()
		if err := s.deps.Store.Q.InsertBackupRun(ctx, db.InsertBackupRunParams{ID: id, SetID: set.ID, Kind: "backup", Trigger: "manual", Status: "running", StartedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
		l := &testLog{t: t}
		if err := s.Handle(ctx, l, RunParams{Run: id, Set: set.ID}); err != nil {
			t.Fatalf("backup: %v\n%s", err, strings.Join(l.lines, "\n"))
		}
		r, _ := s.deps.Store.Q.GetBackupRun(ctx, id)
		return runView(r).Snapshot
	}
	download := func(snap, key string) (*Download, []byte) {
		t.Helper()
		d, err := s.PrepareDownload(ctx, set.ID, st.ID, snap, key, "", time.Time{})
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		var b bytes.Buffer
		if err := d.Write(ctx, &b); err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		return d, b.Bytes()
	}
	gone := func(snap string) bool {
		t.Helper()
		_, o, err := s.openSetStorage(ctx, set.ID, st.ID, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		defer o.close()
		return s.snapshotGone(ctx, o.t.repo, set.ID, snap)
	}
	_, o, err := s.openSetStorage(ctx, set.ID, st.ID, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ensureRepo(ctx, o.t.repo, discard{}, false); err != nil {
		t.Fatal(err)
	}
	o.close()
	if !gone("latest") {
		t.Fatal("latest in an empty repository")
	}
	var second string
	for _, c := range []struct {
		a, sql string
	}{{"v1", "select 1;"}, {"v2 longer", "select 2;"}} {
		write(filepath.Join(dir, "a.txt"), c.a)
		write(single, c.sql)
		snap := backup()
		second = snap
		d, data := download(snap, "path:"+dir)
		if d.File || d.Name != "site-data-"+snap[:8]+".tar.gz" {
			t.Fatalf("folder download %+v", d)
		}
		root := strings.TrimSuffix(d.Name, "-"+snap[:8]+".tar.gz")
		got := untar(t, data)
		want := map[string]string{root + "/a.txt": c.a, root + "/sub/": "dir", root + "/sub/b.txt": "nested", root + "/link": "-> a.txt"}
		for k, v := range want {
			if got[k] != v {
				t.Fatalf("snapshot %s: %s = %q, want %q; all %v", snap, k, got[k], v, got)
			}
		}
		if len(got) != len(want) {
			t.Fatalf("snapshot %s: the sibling folder with the same prefix leaked in: %v", snap, got)
		}
		d, data = download(snap, "path:"+single)
		if !d.File || d.Size != int64(len(c.sql)) || string(data) != c.sql || d.Name != "dump-"+snap[:8]+".sql" {
			t.Fatalf("single file %+v %q", d, data)
		}
	}
	if gone("latest") || gone(second) || !gone(strings.Repeat("ab", 32)) {
		t.Fatal("snapshotGone with snapshots in the set")
	}
	d, data := download(second, SourcePanel)
	got := untar(t, data)
	if d.File || got["Ingrest/ingrest.db"] == "" || got["Ingrest/config.yaml"] == "" || hasSuffixKey(got, "/ingrest.db/ingrest.db") {
		t.Fatalf("panel download %+v %v", d, keys(got))
	}
	sub := func(key, p string) (*Download, []byte) {
		t.Helper()
		d, err := s.PrepareDownload(ctx, set.ID, st.ID, second, key, p, time.Time{})
		if err != nil {
			t.Fatalf("%s %s: %v", key, p, err)
		}
		var b bytes.Buffer
		if err := d.Write(ctx, &b); err != nil {
			t.Fatalf("%s %s: %v", key, p, err)
		}
		return d, b.Bytes()
	}
	if d, data := sub("path:"+dir, "a.txt"); !d.File || string(data) != "v2 longer" || d.Name != "a-"+second[:8]+".txt" {
		t.Fatalf("one file of a folder %+v %q", d, data)
	}
	if d, data := sub("path:"+dir, "sub"); d.File || d.Name != "sub-"+second[:8]+".tar.gz" || !maps.Equal(untar(t, data), map[string]string{"sub/b.txt": "nested"}) {
		t.Fatalf("subfolder %+v %v", d, untar(t, data))
	}
	for p, field := range map[string]string{"nope": "", "../x": "path", "/etc": "path"} {
		if _, err := s.PrepareDownload(ctx, set.ID, st.ID, second, "path:"+dir, p, time.Time{}); err == nil || field != "" && fieldOf(err) != field {
			t.Fatalf("path %q: %v", p, err)
		}
	}
	if _, err := s.PrepareDownload(ctx, set.ID, st.ID, second, SourcePanel, "x", time.Time{}); fieldOf(err) != "item" {
		t.Fatalf("a path inside the panel item: %v", err)
	}
	if _, err := s.PrepareDownload(ctx, set.ID, st.ID, second, "path:/nope", "", time.Time{}); fieldOf(err) != "item" {
		t.Fatalf("unknown item: %v", err)
	}
	if _, err := s.PrepareDownload(ctx, set.ID, st.ID, "../x", "path:"+dir, "", time.Time{}); fieldOf(err) != "snapshot" {
		t.Fatalf("bad snapshot id: %v", err)
	}
	if _, err := s.PrepareDownload(ctx, set.ID, st.ID, "deadbeef", "path:"+dir, "", time.Time{}); fieldOf(err) != "snapshot" {
		t.Fatalf("unknown snapshot: %v", err)
	}
	if _, err := s.PrepareDownload(ctx, set.ID, st.ID, strings.Repeat("ab", 32), "path:"+dir, "", time.Time{}); fieldOf(err) != "snapshot" {
		t.Fatalf("unknown full snapshot id: %v", err)
	}
	if os.Geteuid() == 0 {
		return
	}
	if err := os.Chmod(repoDir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(repoDir, 0o700) })
	_, err = s.PrepareDownload(ctx, set.ID, st.ID, second, "path:"+dir, "", time.Time{})
	if se := (*StorageError)(nil); !errors.As(err, &se) {
		t.Fatalf("unreadable repository: %v", err)
	}
}

func hasSuffixKey(m map[string]string, suffix string) bool {
	for k, v := range m {
		if strings.HasSuffix(k, suffix) && v != "" && v != "dir" {
			return true
		}
	}
	return false
}

func keys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
