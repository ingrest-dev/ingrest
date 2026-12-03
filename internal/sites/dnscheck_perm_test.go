package sites

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestProbeTokenReadableByEdge(t *testing.T) {
	old := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(old) })
	s := newService(t)
	root := s.edge.Paths().ACME
	well := filepath.Join(root, ".well-known")
	dir := filepath.Join(well, "acme-challenge")
	for i, before := range []func(){
		func() {},
		func() {},
		func() { _ = os.Chmod(well, 0o700); _ = os.Chmod(dir, 0o700) },
		func() { _ = os.RemoveAll(well) },
	} {
		before()
		token, body, cleanup, err := s.probeToken()
		if err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		for _, p := range []string{well, dir} {
			fi, err := os.Stat(p)
			if err != nil || fi.Mode().Perm() != 0o755 {
				t.Fatalf("step %d: %s mode %v err %v", i, p, fi.Mode(), err)
			}
		}
		f := filepath.Join(dir, token)
		fi, err := os.Stat(f)
		if err != nil || fi.Mode().Perm() != 0o644 {
			t.Fatalf("step %d: token file mode %v err %v", i, fi.Mode(), err)
		}
		if b, _ := os.ReadFile(f); string(b) != body {
			t.Fatalf("step %d: body %q", i, b)
		}
		cleanup()
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Fatalf("step %d: token left after cleanup", i)
		}
		if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o755 {
			t.Fatalf("step %d: dir after cleanup %v", i, err)
		}
	}
}
