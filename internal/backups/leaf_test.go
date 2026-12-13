package backups

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestLeafRestoresStayInsideTheirFolder(t *testing.T) {
	bin := os.Getenv("INGREST_TEST_RESTIC")
	if bin == "" {
		t.Skip("set INGREST_TEST_RESTIC to a restic 0.19 binary")
	}
	s := newTestService(t)
	ctx := t.Context()
	if err := os.MkdirAll(s.deps.Tools.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	dumpFail := filepath.Join(t.TempDir(), "dump_fail")
	wrapper := "#!/bin/sh\nfor a; do if [ \"$a\" = --archive ] && [ -f " + dumpFail + " ]; then exit 1; fi; done\nexec " + bin + " \"$@\"\n"
	if err := os.WriteFile(s.deps.Tools.Path(Restic), []byte(wrapper), 0o700); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "site")
	put(t, src, map[string]string{"f.txt": "v1", "sub/g.txt": "g", "sub/deep/h.txt": "h"})
	if err := os.Chmod(src, 0o750); err != nil {
		t.Fatal(err)
	}
	file, link, sub := filepath.Join(src, "f.txt"), filepath.Join(src, "ln"), filepath.Join(src, "sub")
	if err := os.Chmod(file, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sub, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("f.txt", link); err != nil {
		t.Fatal(err)
	}
	st, err := s.CreateStorage(ctx, BackupStorageInput{Name: "local", Kind: KindLocal, Path: filepath.Join(t.TempDir(), "repo")})
	if err != nil {
		t.Fatal(err)
	}
	sources := []BackupSource{{Kind: SourcePath, Path: file}, {Kind: SourcePath, Path: link}, {Kind: SourcePath, Path: sub}}
	set, err := s.CreateSet(ctx, BackupSetInput{Name: "leaf", Spec: BackupSetSpec{Sources: sources, Storages: []string{st.ID}, Keep: BackupKeep{Daily: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	run := func(kind string, restore *BackupRestoreInput) error {
		t.Helper()
		id := uuid.Must(uuid.NewV7()).String()
		if err := s.deps.Store.Q.InsertBackupRun(ctx, db.InsertBackupRunParams{ID: id, SetID: set.ID, Kind: kind, Trigger: "manual", Status: "running", StartedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
		if err := s.Handle(ctx, &testLog{t: t}, RunParams{Run: id, Set: set.ID, Restore: restore}); err != nil {
			return err
		}
		r, _ := s.deps.Store.Q.GetBackupRun(ctx, id)
		if v := runView(r); v.Status != "succeeded" {
			return &runFailed{v.Error}
		}
		return nil
	}
	if err := run("backup", nil); err != nil {
		t.Fatal(err)
	}
	snaps, err := s.Snapshots(ctx, set.ID, st.ID, time.Time{})
	if err != nil || len(snaps) != 1 {
		t.Fatalf("snapshots %+v %v", snaps, err)
	}
	var planted func()
	restore := func(mode, target string, paths ...string) error {
		t.Helper()
		in := &BackupRestoreInput{Storage: st.ID, Snapshot: snaps[0].ID, Mode: mode, Target: target}
		for _, p := range paths {
			in.Items = append(in.Items, "path:"+p)
		}
		if err := s.PrepareRestore(ctx, set.ID, in); err != nil {
			t.Fatal(err)
		}
		if planted != nil {
			planted()
			planted = nil
		}
		return run("restore", in)
	}
	read := func(p string) string {
		b, _ := os.ReadFile(p)
		return string(b)
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("not yours"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	userLink(t, outside, file)
	if err := restore("original", "", file); err == nil || !strings.Contains(err.Error(), "symlink owned by another user") {
		t.Fatalf("restore onto a user's link: %v", err)
	}
	if read(outside) != "not yours" {
		t.Fatal("the restore wrote through the link at the file's place")
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("v2"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := restore("original", "", file); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(file); err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o640 || read(file) != "v1" {
		t.Fatalf("restored file: %v %v %q", fi, err, read(file))
	}
	if read(outside) != "not yours" {
		t.Fatal("the restore wrote through the link at the file's place")
	}

	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := restore("original", "", link); err != nil {
		t.Fatal(err)
	}
	if to, err := os.Readlink(link); err != nil || to != "f.txt" {
		t.Fatalf("restored link: %q %v", to, err)
	}

	if err := os.RemoveAll(src); err != nil {
		t.Fatal(err)
	}
	if err := restore("original", "", sub); err != nil {
		t.Fatal(err)
	}
	if read(filepath.Join(sub, "deep", "h.txt")) != "h" || read(filepath.Join(sub, "g.txt")) != "g" {
		t.Fatal("missing folder not restored")
	}
	if fi, err := os.Stat(sub); err != nil || fi.Mode().Perm() != 0o750 {
		t.Fatalf("restored folder mode: %v %v", fi, err)
	}
	if fi, err := os.Stat(src); err != nil || fi.Mode().Perm() != 0o750 {
		t.Fatalf("recreated parent mode: %v %v", fi, err)
	}

	if err := os.RemoveAll(sub); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sub, []byte("now a file"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dumpFail, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := restore("original", "", sub); err == nil {
		t.Fatal("restore with a failing dump succeeded")
	}
	if err := os.Remove(dumpFail); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(sub); err != nil || !fi.Mode().IsRegular() || read(sub) != "now a file" {
		t.Fatalf("a failed restore removed the live file: %v %v", fi, err)
	}
	if err := restore("original", "", sub); err != nil {
		t.Fatalf("restore a folder over a file: %v", err)
	}
	if fi, err := os.Lstat(sub); err != nil || !fi.IsDir() || read(filepath.Join(sub, "g.txt")) != "g" {
		t.Fatalf("folder restored over a file: %v %v", fi, err)
	}
	if os.Geteuid() == 0 {
		elsewhere := filepath.Join(src, "elsewhere")
		put(t, elsewhere, map[string]string{"keep": "k"})
		if err := os.RemoveAll(sub); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(elsewhere, sub); err != nil {
			t.Fatal(err)
		}
		if err := restore("original", "", sub); err != nil {
			t.Fatalf("restore a folder over a root link: %v", err)
		}
		if fi, err := os.Lstat(sub); err != nil || !fi.IsDir() {
			t.Fatalf("the link at the folder's place stayed: %v %v", fi, err)
		}
		if entries, _ := os.ReadDir(elsewhere); len(entries) != 1 {
			t.Fatalf("restored through the link: %v", entries)
		}
	}

	into := t.TempDir()
	away := t.TempDir()
	first, _, _ := strings.Cut(strings.TrimPrefix(src, "/"), "/")
	planted = func() {
		if err := os.Symlink(away, filepath.Join(into, first)); err != nil {
			t.Fatal(err)
		}
	}
	_ = restore("directory", into, sub)
	if entries, _ := os.ReadDir(away); len(entries) != 0 {
		t.Fatalf("a folder restore wrote through a link in the target: %v", entries)
	}
	clean := t.TempDir()
	if err := restore("directory", clean, file, sub); err != nil {
		t.Fatal(err)
	}
	if read(filepath.Join(clean, file)) != "v1" || read(filepath.Join(clean, sub, "deep", "h.txt")) != "h" {
		t.Fatal("restore into a folder lost files")
	}
}

type runFailed struct{ msg string }

func (e *runFailed) Error() string { return e.msg }
