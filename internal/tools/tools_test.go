package tools

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestEnsureTarGz(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	payload := []byte("#!/bin/sh\necho ok\n")
	_ = tw.WriteHeader(&tar.Header{Name: "bin/buildctl", Mode: 0o755, Size: int64(len(payload)), Typeflag: tar.TypeReg})
	_, _ = tw.Write(payload)
	_ = tw.Close()
	_ = gz.Close()
	archive := buf.Bytes()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(archive) }))
	defer srv.Close()
	sum := sha256.Sum256(archive)
	spec := Spec{Name: "buildctl", Version: "1", Member: "bin/buildctl", URL: func(string) string { return srv.URL }, Sums: map[string]string{"amd64": hex.EncodeToString(sum[:])}}
	tl := &Tools{Dir: t.TempDir(), Arch: "amd64", Client: srv.Client()}
	path, err := tl.Ensure(t.Context(), spec, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); !bytes.Equal(b, payload) {
		t.Fatal("payload mismatch")
	}
	spec.Version, spec.Sums["amd64"] = "2", strings.Repeat("0", 64)
	if _, err := tl.Ensure(t.Context(), spec, t.Logf); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("checksum: %v", err)
	}
}

func TestEnsureZip(t *testing.T) {
	payload := []byte("#!/bin/sh\necho rclone\n")
	build := func(names ...string) []byte {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		for _, n := range names {
			w, _ := zw.Create(n)
			_, _ = w.Write(payload)
		}
		_ = zw.Close()
		return buf.Bytes()
	}
	archive := build("rclone-v1-linux-arm64/README.txt", "rclone-v1-linux-arm64/rclone")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(archive) }))
	defer srv.Close()
	sumOf := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
	spec := Spec{
		Name: "rclone", Version: "1", Format: Zip,
		Members: map[string]string{"arm64": "rclone-v1-linux-arm64/rclone"},
		URL:     func(string) string { return srv.URL },
		Sums:    map[string]string{"arm64": sumOf(archive)},
	}
	tl := &Tools{Dir: t.TempDir(), Arch: "arm64", Client: srv.Client()}
	path, err := tl.Ensure(t.Context(), spec, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); !bytes.Equal(b, payload) {
		t.Fatal("payload mismatch")
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm()&0o100 == 0 {
		t.Fatalf("not executable: %v", fi.Mode())
	}
	archive = build("rclone-v2-linux-arm64/README.txt")
	spec.Version, spec.Sums["arm64"] = "2", sumOf(archive)
	if _, err := tl.Ensure(t.Context(), spec, t.Logf); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing member: %v", err)
	}
}

func TestEnsureRefusesWithoutSpace(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer srv.Close()
	spec := Spec{
		Name: "big", Version: "1", Format: Binary, Size: 1 << 50,
		Sums: map[string]string{"amd64": "x"},
		URL:  func(string) string { return srv.URL },
	}
	tl := &Tools{Dir: filepath.Join(t.TempDir(), "tools"), Arch: "amd64", Client: srv.Client()}
	_, err := tl.Ensure(t.Context(), spec, t.Logf)
	if err == nil || !strings.Contains(err.Error(), "MB free") || hits != 0 {
		t.Fatal(err, hits)
	}
	if _, err := os.Stat(tl.Dir); err == nil {
		t.Fatal("directory created before the check")
	}
}

func TestEnsureBzip2(t *testing.T) {
	archive := []byte{
		0x42, 0x5a, 0x68, 0x39, 0x31, 0x41, 0x59, 0x26, 0x53, 0x59, 0x4e, 0xec, 0xe8, 0x36, 0x00, 0x00,
		0x02, 0x51, 0x80, 0x00, 0x10, 0x40, 0x00, 0x06, 0x44, 0x90, 0x80, 0x20, 0x00, 0x31, 0x06, 0x4c,
		0x41, 0x01, 0xa7, 0xa9, 0xa5, 0x80, 0xbb, 0x94, 0x31, 0xf8, 0xbb, 0x92, 0x29, 0xc2, 0x84, 0x82,
		0x77, 0x67, 0x41, 0xb0,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(archive) }))
	defer srv.Close()
	sum := sha256.Sum256(archive)
	spec := Spec{Name: "restic", Version: "1", Format: Bzip2, URL: func(string) string { return srv.URL }, Sums: map[string]string{"amd64": hex.EncodeToString(sum[:])}}
	tl := &Tools{Dir: t.TempDir(), Arch: "amd64", Client: srv.Client()}
	path, err := tl.Ensure(t.Context(), spec, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); string(b) != "hello world\n" {
		t.Fatalf("payload %q", b)
	}
}

func TestEnsureReplacesDamagedTool(t *testing.T) {
	body := []byte("#!/bin/sh\necho tool\n")
	sum := sha256.Sum256(body)
	var downloads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		downloads.Add(1)
		_, _ = w.Write(body)
	}))
	defer srv.Close()
	spec := Spec{Name: "x", Version: "1", Format: Binary, Size: 1, URL: func(string) string { return srv.URL }, Sums: map[string]string{"amd64": hex.EncodeToString(sum[:])}}
	dir := t.TempDir()
	open := func() *Tools { return &Tools{Dir: dir, Arch: "amd64", Client: srv.Client()} }
	first := open()
	path, err := first.Ensure(t.Context(), spec, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.Ensure(t.Context(), spec, t.Logf); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("garbage"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := first.Ensure(t.Context(), spec, t.Logf); err != nil {
		t.Fatal(err)
	}
	if downloads.Load() != 1 {
		t.Fatalf("a running panel hashes the file on every use: %d downloads", downloads.Load())
	}
	if _, err := open().Ensure(t.Context(), spec, t.Logf); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, body) || downloads.Load() != 2 {
		t.Fatalf("after a restart: %q, %d downloads", got, downloads.Load())
	}
}

func hungServer(t *testing.T) *httptest.Server {
	t.Helper()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	t.Cleanup(func() {
		close(release)
		srv.Close()
	})
	return srv
}

func TestStuckDownloadBlocksNoOtherTool(t *testing.T) {
	srv := hungServer(t)
	dir := t.TempDir()
	tl := New(dir)
	tl.Client = srv.Client()
	stuck := Spec{Name: "stuck", Version: "1", Sums: map[string]string{tl.Arch: "x"}, URL: func(string) string { return srv.URL }}
	ready := Spec{Name: "ready", Version: "1"}
	if err := os.WriteFile(tl.Path(ready), []byte("bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := tl.Ensure(ctx, stuck, func(string, ...any) {})
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		tl.mu.Lock()
		s := tl.slots[tl.Path(stuck)]
		tl.mu.Unlock()
		if len(s) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the download did not start")
		}
		time.Sleep(time.Millisecond)
	}

	short, stop := context.WithTimeout(t.Context(), 2*time.Second)
	defer stop()
	if _, err := tl.Ensure(short, ready, func(string, ...any) {}); err != nil {
		t.Fatalf("installed tool waited for another download: %v", err)
	}

	waiting, give := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer give()
	if _, err := tl.Ensure(waiting, stuck, func(string, ...any) {}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a waiter must follow its own context: %v", err)
	}

	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancel did not stop the download")
	}
	if _, err := tl.Ensure(short, ready, func(string, ...any) {}); err != nil {
		t.Fatal(err)
	}
}

func TestDropRemovesEveryVersion(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"cosign-3.1.4", "cosign-3.1.4.sum", "cosign-2.0.0", "trivy-0.60.0", "trivy-0.60.0.sum"} {
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	New(dir).Drop("cosign")
	entries, _ := os.ReadDir(dir)
	var left []string
	for _, e := range entries {
		left = append(left, e.Name())
	}
	if !slices.Equal(left, []string{"trivy-0.60.0", "trivy-0.60.0.sum"}) {
		t.Fatalf("left %v", left)
	}
	New(filepath.Join(dir, "missing")).Drop("cosign")
}

func TestSweepDropsOnlyOldLeftovers(t *testing.T) {
	dir := t.TempDir()
	old := time.Now().Add(-2 * time.Hour)
	for _, f := range []string{".restic-1.download", ".tool-2", ".restic-3.download", "restic-0.18.1"} {
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if f != ".restic-3.download" {
			if err := os.Chtimes(filepath.Join(dir, f), old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	New(dir).Sweep(time.Hour)
	entries, _ := os.ReadDir(dir)
	var left []string
	for _, e := range entries {
		left = append(left, e.Name())
	}
	if !slices.Equal(left, []string{".restic-3.download", "restic-0.18.1"}) {
		t.Fatalf("left %v", left)
	}
}

func TestEnsureDropsOtherVersions(t *testing.T) {
	payload := []byte("#!/bin/sh\n")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(payload) }))
	defer srv.Close()
	sum := sha256.Sum256(payload)
	tl := &Tools{Dir: t.TempDir(), Arch: "amd64", Client: srv.Client()}
	spec := Spec{Name: "x", Version: "1", Format: Binary, URL: func(string) string { return srv.URL }, Sums: map[string]string{"amd64": hex.EncodeToString(sum[:])}}
	old, err := tl.Ensure(t.Context(), spec, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	if !tl.intact(old) {
		t.Fatal("first version not intact")
	}
	other := filepath.Join(tl.Dir, "xy-1")
	if err := os.WriteFile(other, payload, 0o700); err != nil {
		t.Fatal(err)
	}
	spec.Version = "2"
	cur, err := tl.Ensure(t.Context(), spec, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	names := func() []string {
		entries, _ := os.ReadDir(tl.Dir)
		var out []string
		for _, e := range entries {
			out = append(out, e.Name())
		}
		return out
	}
	if got := names(); !slices.Equal(got, []string{"x-1", "x-1.sum", filepath.Base(cur), "xy-1"}) {
		t.Fatalf("the previous version must stay for running callers and rollback: %v", got)
	}
	if _, err := tl.Ensure(t.Context(), spec, t.Logf); err != nil || !slices.Contains(names(), "x-2.sum") {
		t.Fatalf("again: %v %v", err, names())
	}
	spec.Version = "3"
	if _, err := tl.Ensure(t.Context(), spec, t.Logf); err != nil {
		t.Fatal(err)
	}
	if got := names(); !slices.Equal(got, []string{"x-2", "x-2.sum", "x-3", "xy-1"}) {
		t.Fatalf("only the newest previous version stays: %v", got)
	}
}

func TestEnsureNamesMissingPins(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer srv.Close()
	tl := &Tools{Dir: filepath.Join(t.TempDir(), "tools"), Arch: "amd64", Client: srv.Client()}
	for _, sums := range []map[string]string{nil, Sums("nope", "1")} {
		_, err := tl.Ensure(t.Context(), Spec{Name: "x", Version: "1", Format: Binary, Sums: sums, URL: func(string) string { return srv.URL }}, t.Logf)
		if err == nil || !strings.Contains(err.Error(), "no pinned checksums") || hits != 0 {
			t.Fatal(err, hits)
		}
	}
}

func TestVerifyKeepsTheRollbackPair(t *testing.T) {
	scripts := map[string][]byte{
		"1": []byte("#!/bin/sh\necho x 1\n"),
		"2": []byte("#!/bin/sh\necho x 2\n"),
		"3": []byte("#!/bin/sh\necho broken; exit 1\n"),
		"4": []byte("#!/bin/sh\necho x 4\n"),
		"6": []byte("#!/bin/sh\nkill -9 $$\n"),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, ok := scripts[strings.TrimPrefix(r.URL.Path, "/")]
		if !ok {
			http.Error(w, "busy", http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write(b)
	}))
	defer srv.Close()
	tl := &Tools{Dir: t.TempDir(), Arch: "amd64", Client: srv.Client()}
	spec := func(v string) Spec {
		body, ok := scripts[v]
		if !ok {
			body = []byte(v)
		}
		sum := sha256.Sum256(body)
		return Spec{Name: "x", Version: v, Format: Binary, URL: func(string) string { return srv.URL + "/" + v }, Sums: map[string]string{"amd64": hex.EncodeToString(sum[:])}}
	}
	names := func() []string {
		entries, _ := os.ReadDir(tl.Dir)
		var out []string
		for _, e := range entries {
			if !strings.HasSuffix(e.Name(), ".sum") {
				out = append(out, e.Name())
			}
		}
		return out
	}
	if _, err := tl.Ensure(t.Context(), spec("1"), t.Logf); err != nil {
		t.Fatal(err)
	}
	mismatch := spec("4")
	mismatch.Sums["amd64"] = strings.Repeat("0", 64)
	steps := []struct {
		name   string
		run    func() error
		bad    bool
		failed bool
		files  []string
	}{
		{"update 1 to 2", func() error { return tl.Verify(t.Context(), spec("2"), spec("1"), nil, t.Logf) }, false, false, []string{"x-1", "x-2"}},
		{"3 fails its check", func() error { return tl.Verify(t.Context(), spec("3"), spec("2"), nil, t.Logf) }, true, true, []string{"x-1", "x-2"}},
		{"2 in use again", func() error { _, err := tl.Ensure(t.Context(), spec("2"), t.Logf); return err }, false, false, []string{"x-1", "x-2"}},
		{"download of 5 refused", func() error { return tl.Verify(t.Context(), spec("5"), spec("2"), nil, t.Logf) }, false, true, []string{"x-1", "x-2"}},
		{"4 with a wrong checksum is no hold", func() error { return tl.Verify(t.Context(), mismatch, spec("2"), nil, t.Logf) }, false, true, []string{"x-1", "x-2"}},
		{"6 killed by a signal", func() error { return tl.Verify(t.Context(), spec("6"), spec("2"), nil, t.Logf) }, false, true, []string{"x-1", "x-2"}},
		{"update 2 to 4", func() error { return tl.Verify(t.Context(), spec("4"), spec("2"), nil, t.Logf) }, false, false, []string{"x-2", "x-4"}},
	}
	for _, s := range steps {
		err := s.run()
		if (err != nil) != s.failed || errors.Is(err, ErrBadBinary) != s.bad {
			t.Fatalf("%s: %v", s.name, err)
		}
		if got := names(); !slices.Equal(got, s.files) {
			t.Fatalf("%s: files %v, want %v", s.name, got, s.files)
		}
	}
}

func TestChangedReportsEditedBinaries(t *testing.T) {
	dir := t.TempDir()
	tl := &Tools{Dir: dir}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	check := func(step string, want ...string) {
		t.Helper()
		got, err := tl.Changed()
		if err != nil || strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("%s: %v %v, want %v", step, got, err, want)
		}
	}
	check("empty dir")
	write("restic-0.19.1", "restic")
	write("rclone-1.76.0", "rclone")
	write("wal-g-3.0.10", "walg")
	for _, n := range []string{"restic-0.19.1", "rclone-1.76.0"} {
		if !tl.intact(filepath.Join(dir, n)) {
			t.Fatalf("%s not intact", n)
		}
	}
	check("stamped on first use")
	write("restic-0.19.1", "restic with a backdoor")
	check("edited after use", "restic-0.19.1")
	if tl.known(filepath.Join(dir, "restic-0.19.1")) {
		t.Fatal("the edited binary stays trusted in memory")
	}
	if tl.intact(filepath.Join(dir, "restic-0.19.1")) {
		t.Fatal("the edited binary passed the next use")
	}
	check("the next use dropped its stamp")
	write("old-1.0.0.sum", "x")
	check("a stamp without its binary")
}
