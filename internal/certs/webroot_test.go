package certs

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestWebrootReadableByEdge(t *testing.T) {
	old := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(old) })
	root := t.TempDir()
	w := webroot{root: root}
	well := filepath.Join(root, ".well-known")
	dir := filepath.Join(well, "acme-challenge")
	token := "Abc_def-123"
	for i, before := range []func(){
		func() {},
		func() { _ = os.Chmod(well, 0o700); _ = os.Chmod(dir, 0o700) },
		func() { _ = os.RemoveAll(well) },
	} {
		before()
		if err := w.Present(context.Background(), "a.test", token, "key"); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		for _, p := range []string{well, dir} {
			fi, err := os.Stat(p)
			if err != nil || fi.Mode().Perm() != 0o755 {
				t.Fatalf("step %d: %s %v %v", i, p, fi.Mode(), err)
			}
		}
		if fi, err := os.Stat(filepath.Join(dir, token)); err != nil || fi.Mode().Perm() != 0o644 {
			t.Fatalf("step %d: token file %v", i, err)
		}
		if err := w.CleanUp(context.Background(), "a.test", token, "key"); err != nil {
			t.Fatalf("step %d: cleanup %v", i, err)
		}
	}
}
