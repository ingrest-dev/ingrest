package server

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestEdgeSocketDirIsPrivate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "panel")
	if err := os.MkdirAll(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	s := &Server{}
	stop, err := s.serveEdge(t.Context(), filepath.Join(dir, "p.sock"), http.NotFoundHandler())
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	fi, err := os.Stat(dir)
	if err != nil || fi.Mode().Perm() != 0o750 {
		t.Fatalf("panel socket dir %v %v: other local users or containers could swap the socket", fi.Mode().Perm(), err)
	}
	if fi, err := os.Stat(filepath.Join(dir, "p.sock")); err != nil || fi.Mode().Perm() != 0o660 {
		t.Fatalf("socket %v %v", fi, err)
	}
}
