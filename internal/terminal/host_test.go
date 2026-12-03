package terminal

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHostShell(t *testing.T) {
	sh := Shells()
	if len(sh.Shells) == 0 || sh.Default == "" {
		t.Skip("no login shells on this host")
	}
	if _, err := Host("test", "/usr/bin/nonexistent-shell", ""); !errors.Is(err, ErrShell) {
		t.Fatalf("unknown shell accepted: %v", err)
	}
	spec, err := Host("test", "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if spec.Kind != "host" || spec.Shell != sh.Default {
		t.Fatalf("spec %+v", spec)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	proc, err := spec.Open(ctx, 100, 30)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = proc.Close() }()
	if _, err := proc.Write([]byte("echo marker-$((40+2)); exit 3\n")); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	buf := make([]byte, 4096)
	for !strings.Contains(out.String(), "marker-42") {
		n, err := proc.Read(buf)
		out.Write(buf[:n])
		if err != nil {
			break
		}
	}
	if !strings.Contains(out.String(), "marker-42") {
		t.Fatalf("output %q", out.String())
	}
	code, err := proc.Wait(ctx)
	if err != nil || code != 3 {
		t.Fatalf("exit %d %v", code, err)
	}
}

func TestRecordings(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(dir, nil, nil)
	start := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	ids := []string{"01a10000-0000-7000-8000-000000000001", "01a10000-0000-7000-8000-000000000002"}
	for i, id := range ids {
		c, err := newCast(dir, id, 120, 40, start.Add(time.Duration(i)*time.Hour), Spec{Kind: "host", Target: "srv", Shell: "/bin/bash"}, "admin")
		if err != nil {
			t.Fatal(err)
		}
		c.event(start.Add(time.Duration(i)*time.Hour+1500*time.Millisecond), "o", "hello\r\n")
		c.close()
	}
	if err := os.WriteFile(filepath.Join(dir, "junk.cast"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	items, err := m.Recordings(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].ID != ids[1] {
		t.Fatalf("items %+v", items)
	}
	r := items[0]
	if r.Kind != "host" || r.Actor != "admin" || r.Target != "srv" || r.Cols != 120 || r.Duration != 1.5 {
		t.Fatalf("recording %+v", r)
	}
	if _, b, err := m.Recording(ids[0]); err != nil || !bytes.Contains(b, []byte("hello")) {
		t.Fatalf("read %v", err)
	}
	if _, _, err := m.Recording("../etc/passwd"); !errors.Is(err, ErrNoRecording) {
		t.Fatalf("path traversal: %v", err)
	}
	if err := m.DeleteRecording(ids[0]); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-100 * 24 * time.Hour)
	if err := os.Chtimes(CastPath(dir, ids[1]), old, old); err != nil {
		t.Fatal(err)
	}
	if n := m.PruneRecordings(90 * 24 * time.Hour); n != 1 {
		t.Fatalf("pruned %d", n)
	}
}
