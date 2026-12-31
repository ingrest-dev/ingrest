package backups

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestRestoreCopiesRotation(t *testing.T) {
	r := newArchiveRig(t, BackupKeep{Daily: 5})
	ctx := t.Context()
	put(t, r.src, map[string]string{"a.txt": "one"})
	snap := r.backup("backup")
	key := "path:" + r.src
	dir := r.s.copiesDir()

	busy := r.newRun("restore")
	put(t, filepath.Join(dir, busy), map[string]string{"half": "written"})
	outside := t.TempDir()
	put(t, outside, map[string]string{"keep": "me"})
	foreign := map[string]string{"notes/readme": "mine", uuid.NewString() + "/x": "v4 folder"}
	put(t, dir, foreign)
	fileNamed := uuid.Must(uuid.NewV7()).String()
	put(t, dir, map[string]string{fileNamed: "a file"})
	linkNamed := uuid.Must(uuid.NewV7()).String()
	if err := os.Symlink(outside, filepath.Join(dir, linkNamed)); err != nil {
		t.Fatal(err)
	}
	user := filepath.Join(t.TempDir(), "mine")

	var made []string
	check := func(step string) {
		t.Helper()
		names, err := r.s.copyNames()
		if err != nil {
			t.Fatal(err)
		}
		var done []string
		for _, n := range names {
			if n != busy {
				done = append(done, n)
			}
		}
		want := made[max(0, len(made)-keepCopies):]
		if !slices.Equal(done, want) {
			t.Fatalf("%s: copies %v, want the newest %v", step, done, want)
		}
		for _, n := range done {
			if got := tree(t, filepath.Join(dir, n, stripRoot(r.src))); got["a.txt"] != "one" {
				t.Fatalf("%s: copy %s holds %v", step, n, got)
			}
		}
		if got := tree(t, outside); !same(got, map[string]string{"keep": "me"}) {
			t.Fatalf("%s: the linked folder changed: %v", step, got)
		}
		for name, body := range foreign {
			if b, _ := os.ReadFile(filepath.Join(dir, name)); string(b) != body {
				t.Fatalf("%s: %s is gone", step, name)
			}
		}
		if b, _ := os.ReadFile(filepath.Join(dir, fileNamed)); string(b) != "a file" {
			t.Fatalf("%s: a file named like a copy is gone", step)
		}
	}

	for i := range 5 {
		mode := "copy"
		if i == 3 {
			mode = "directory"
		}
		run, _ := r.startRestore("copy", BackupRestoreInput{Snapshot: snap, Mode: mode, Items: []string{key}})
		if run.Status != "succeeded" || run.Restore.Target != filepath.Join(dir, run.ID) {
			t.Fatalf("restore %d: %+v", i, run)
		}
		made = append(made, run.ID)
		check("restore " + run.ID)
		if b, _ := os.ReadFile(filepath.Join(dir, busy, "half")); string(b) != "written" {
			t.Fatalf("restore %d: the copy of a running restore is gone", i)
		}
	}

	run, _ := r.startRestore("into my folder", BackupRestoreInput{Snapshot: snap, Mode: "directory", Target: user, Items: []string{key}})
	if run.Status != "succeeded" {
		t.Fatalf("own folder %+v", run)
	}
	check("own folder")
	if got := tree(t, user); got[filepath.Join(stripRoot(r.src), "a.txt")] != "one" {
		t.Fatalf("own folder %v", got)
	}

	list, err := r.s.RestoreCopies(ctx)
	if err != nil || len(list.Copies) != keepCopies+1 || list.Keep != keepCopies || list.Path != dir {
		t.Fatalf("list %+v %v", list, err)
	}
	if c := list.Copies[0]; c.ID != made[len(made)-1] || c.SetName != "set" || c.Snapshot != snap || !slices.Equal(c.Items, []string{r.src}) || c.Size == 0 || c.Running {
		t.Fatalf("newest copy %+v", c)
	}
	if c := list.Copies[len(list.Copies)-1]; c.ID != busy || !c.Running || c.Size != 0 {
		t.Fatalf("running copy %+v", c)
	}
	first := list.Copies[0]
	before, err := os.Stat(filepath.Join(dir, first.ID))
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(dir, first.ID, stripRoot(r.src)), map[string]string{"skipped.txt": "x"})
	if err := os.Chtimes(filepath.Join(dir, first.ID), before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	if again, _ := r.s.RestoreCopies(ctx); again.Copies[0].Size != first.Size {
		t.Fatalf("a copy is walked again although its folder did not change: %d then %d", first.Size, again.Copies[0].Size)
	}
	put(t, filepath.Join(dir, first.ID), map[string]string{"top.txt": "12345"})
	later := before.ModTime().Add(time.Second)
	if err := os.Chtimes(filepath.Join(dir, first.ID), later, later); err != nil {
		t.Fatal(err)
	}
	if again, _ := r.s.RestoreCopies(ctx); again.Copies[0].Size <= first.Size+5 {
		t.Fatalf("a changed copy keeps its old size: %d then %d", first.Size, again.Copies[0].Size)
	}
	if len(r.s.copySizes) != keepCopies {
		t.Fatalf("sizes kept for %d copies", len(r.s.copySizes))
	}
	if created, _ := copyTime(list.Copies[0].ID); !list.Copies[0].Created.Equal(created) || time.Since(created) > time.Hour {
		t.Fatalf("created %v", list.Copies[0].Created)
	}

	if err := r.s.DeleteRestoreCopy(ctx, busy); !errors.Is(err, ErrCopyBusy) {
		t.Fatalf("delete a running copy: %v", err)
	}
	for _, id := range []string{"notes", "../restores", linkNamed, fileNamed, uuid.Must(uuid.NewV7()).String()} {
		if err := r.s.DeleteRestoreCopy(ctx, id); !errors.Is(err, ErrNotFound) {
			t.Fatalf("delete %s: %v", id, err)
		}
	}
	check("refused deletes")
	r.s.finish(ctx, busy, time.Now(), result{status: "failed", err: "stopped"})
	newest := made[len(made)-1]
	if err := r.s.DeleteRestoreCopy(ctx, newest); err != nil {
		t.Fatal(err)
	}
	if err := r.s.DeleteRestoreCopy(ctx, newest); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted twice: %v", err)
	}
	made = slices.DeleteFunc(made, func(id string) bool { return id == newest })
	names, _ := r.s.copyNames()
	if !slices.Contains(names, busy) {
		t.Fatal("the finished copy went before the next rotation")
	}
	run, _ = r.startRestore("after the run ended", BackupRestoreInput{Snapshot: snap, Mode: "copy", Items: []string{key}})
	made = append(made, run.ID)
	check("after the run ended")
	if names, _ := r.s.copyNames(); slices.Contains(names, busy) {
		t.Fatal("the copy of an ended run stays past the newest three")
	}
}

func TestRestoreCopiesEmpty(t *testing.T) {
	s := newTestService(t)
	list, err := s.RestoreCopies(t.Context())
	if err != nil || len(list.Copies) != 0 || list.Copies == nil {
		t.Fatalf("%+v %v", list, err)
	}
	s.rotateCopies(t.Context(), &testLog{t: t}, "x")
}
