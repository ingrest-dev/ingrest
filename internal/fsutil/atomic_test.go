package fsutil

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWriteIfChanged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f")
	step := func(name, data string, want bool) {
		t.Helper()
		changed, err := WriteIfChanged(path, []byte(data), 0o640)
		if err != nil || changed != want {
			t.Fatalf("%s: changed %v, err %v", name, changed, err)
		}
		got, err := os.ReadFile(path)
		if err != nil || string(got) != data {
			t.Fatalf("%s: file %q %v", name, got, err)
		}
	}
	step("new file", "a", true)
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	step("same content", "a", false)
	if fi, _ := os.Stat(path); !fi.ModTime().Equal(old) {
		t.Fatal("an unchanged file was rewritten")
	}
	step("new content", "b", true)
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o640 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
	if _, err := WriteIfChanged(filepath.Join(path, "x"), []byte("c"), 0o600); err == nil {
		t.Fatal("a write under a file succeeded")
	}
}

func TestWriteSyncedClosesTheFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteSynced(f, []byte("data"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("file left open: %v", err)
	}
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o640 || st.Size() != 4 {
		t.Fatalf("got %v %d", st.Mode(), st.Size())
	}
	ro, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteSynced(ro, []byte("x"), 0o640); err == nil {
		t.Fatal("write to a read-only file passed")
	}
	if err := ro.Close(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("file left open after an error: %v", err)
	}
}
