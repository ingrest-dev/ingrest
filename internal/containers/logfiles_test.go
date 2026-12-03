package containers

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/moby/moby/api/types/container"
)

func TestTruncateLogTouchesOnlyAPlainFile(t *testing.T) {
	r := newRig(t)
	dir := t.TempDir()
	plain := filepath.Join(dir, "plain-json.log")
	if err := os.WriteFile(plain, []byte("line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "fifo-json.log")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	add := func(name, path string) string {
		return r.docker.add(container.InspectResponse{Name: name, LogPath: path, Config: &container.Config{}, HostConfig: &container.HostConfig{LogConfig: container.LogConfig{Type: "json-file"}}}).ID
	}
	n, err := r.s.TruncateLog(t.Context(), "docker", add("web", plain))
	if st, _ := os.Stat(plain); err != nil || n != 5 || st.Size() != 0 {
		t.Fatalf("plain log: %d %v", n, err)
	}
	if _, err := r.s.TruncateLog(t.Context(), "docker", add("odd", fifo)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a log path that is not a file was opened for writing: %v", err)
	}
}
