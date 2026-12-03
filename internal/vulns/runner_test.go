package vulns

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/components"
	"github.com/ingrest-dev/ingrest/internal/engine"
)

func scriptRunner(bin string) trivyRunner {
	return func(ctx context.Context, c trivyCall) (int, []byte, error) {
		cmd := exec.CommandContext(ctx, bin, c.Args...)
		cmd.Dir = c.Dir
		cmd.Env = append([]string{"PATH=/usr/local/bin:/usr/bin:/bin"}, c.Env...)
		out, err := cmd.CombinedOutput()
		if ee, ok := errors.AsType[*exec.ExitError](err); ok {
			return ee.ExitCode(), out, nil
		}
		return 0, out, err
	}
}

func TestTrivyCallsStayOffline(t *testing.T) {
	work, cache, target := t.TempDir(), t.TempDir(), t.TempDir()
	var calls []trivyCall
	tr := &trivy{cache: cache, work: work, exec: func(_ context.Context, c trivyCall) (int, []byte, error) {
		calls = append(calls, c)
		return 1, []byte("stop"), nil
	}}
	ctx := t.Context()
	_, _ = tr.scan(ctx, "rootfs", target, "")
	_, _ = tr.scan(ctx, "fs", target, "")
	_, _ = tr.scan(ctx, "image", filepath.Join(work, "image.tar"), "")
	_, _ = tr.scanHost(ctx, hostTarget(testHost()), "")
	_ = tr.updateDB(ctx, false, []string{"ghcr.io/aquasecurity/trivy-db:2"}, nil)
	sbom := &trivy{cache: cache, work: work, exec: func(_ context.Context, c trivyCall) (int, []byte, error) {
		if c.Args[0] == "sbom" && slices.Contains(c.Args, skipChecks) {
			t.Errorf("sbom does not know %s: %v", skipChecks, c.Args)
		}
		return 0, nil, nil
	}}
	_, _ = sbom.scanKernel(ctx, nil, "debian", "13", hostTarget(testHost()))
	if len(calls) != 5 {
		t.Fatalf("%d calls", len(calls))
	}
	mounted := func(c trivyCall, src, dst string, ro bool) bool {
		return slices.Contains(c.Mounts, engine.Mount{Source: src, Target: dst, ReadOnly: ro})
	}
	for i, c := range calls {
		if !mounted(c, work, work, false) || !mounted(c, cache, cache, false) || c.Dir != work {
			t.Fatalf("call %d mounts %+v", i, c.Mounts)
		}
		db := i == 4
		if c.Network != db || (c.Name == trivyDBName) != db {
			t.Fatalf("call %d network %v name %q", i, c.Network, c.Name)
		}
		if !db && (!slices.Contains(c.Args, "--offline-scan") || !slices.Contains(c.Args, skipChecks) || !slices.Contains(c.Args, "--skip-db-update")) {
			t.Fatalf("call %d not offline: %v", i, c.Args)
		}
	}
	for _, i := range []int{0, 1} {
		if !mounted(calls[i], target, target, true) || len(calls[i].Mounts) != 3 {
			t.Fatalf("call %d target mount %+v", i, calls[i].Mounts)
		}
	}
	if len(calls[2].Mounts) != 2 {
		t.Fatalf("image inside work mounted again: %+v", calls[2].Mounts)
	}
	if !mounted(calls[3], "/", hostRoot, true) || calls[3].Args[len(calls[3].Args)-1] != hostRoot {
		t.Fatalf("host call %+v", calls[3])
	}
	if !slices.Contains(calls[4].Env, "TRIVY_DISABLE_TELEMETRY=true") {
		t.Fatalf("telemetry %v", calls[4].Env)
	}
}

func TestTrivyVersionComesFromTheImage(t *testing.T) {
	if v := trivyVersion(); v == "" || strings.ContainsAny(v, "@:/") {
		t.Fatalf("version %q", v)
	}
}

func TestVerifyTrivyRejectsOnlyBrokenVersions(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	var calls [][]string
	var reply func(args []string) (int, []byte, error)
	s.runner = func(_ context.Context, c trivyCall) (int, []byte, error) {
		calls = append(calls, c.Args)
		if c.Image != "trivy:new" || c.Name != "ingrest-trivy-check" {
			t.Errorf("check ran %s as %s", c.Image, c.Name)
		}
		return reply(c.Args)
	}
	logf := func(string, ...any) {}
	steps := []struct {
		name     string
		db       bool
		reply    func(args []string) (int, []byte, error)
		rejected bool
		failed   bool
		calls    int
	}{
		{"no database yet", false, func([]string) (int, []byte, error) { return 0, nil, nil }, false, false, 1},
		{"pull fails", false, func([]string) (int, []byte, error) { return 0, nil, errors.New("pull: 429") }, false, true, 1},
		{"binary broken", false, func([]string) (int, []byte, error) { return 2, []byte("exec format error"), nil }, true, true, 1},
		{"offline scan works", true, func([]string) (int, []byte, error) { return 0, nil, nil }, false, false, 2},
		{"database format too old", true, func(a []string) (int, []byte, error) {
			if a[0] == "rootfs" {
				return 1, []byte("FATAL the version of DB schema doesn't match"), nil
			}
			return 0, nil, nil
		}, false, false, 2},
		{"scan killed for memory", true, func(a []string) (int, []byte, error) {
			if a[0] == "rootfs" {
				return 137, nil, nil
			}
			return 0, nil, nil
		}, false, true, 2},
		{"scan hits a full disk", true, func(a []string) (int, []byte, error) {
			if a[0] == "rootfs" {
				return 1, []byte("FATAL write /tmp/x: no space left on device"), nil
			}
			return 0, nil, nil
		}, false, true, 2},
		{"scan crashes", true, func(a []string) (int, []byte, error) {
			if a[0] == "rootfs" {
				return 2, []byte("panic: nil map"), nil
			}
			return 0, nil, nil
		}, true, true, 2},
	}
	for _, st := range steps {
		meta := filepath.Join(s.dir("cache"), "db", "metadata.json")
		if st.db {
			if err := os.MkdirAll(filepath.Dir(meta), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(meta, []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		calls, reply = nil, st.reply
		err := s.VerifyTrivy(ctx, "trivy:new", logf)
		if (err != nil) != st.failed || components.IsRejected(err) != st.rejected || len(calls) != st.calls {
			t.Fatalf("%s: err %v rejected %v calls %v", st.name, err, components.IsRejected(err), calls)
		}
	}
	s.scanMu.Lock()
	done := make(chan error, 1)
	reply = func([]string) (int, []byte, error) { return 0, nil, nil }
	go func() { done <- s.VerifyTrivy(ctx, "trivy:new", logf) }()
	select {
	case err := <-done:
		t.Fatalf("the check ran during a scan: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	s.scanMu.Unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	s.scanMu.Lock()
	cctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	if err := s.VerifyTrivy(cctx, "trivy:new", logf); !errors.Is(err, context.DeadlineExceeded) || components.IsRejected(err) {
		t.Fatalf("a canceled check waited for the scan: %v", err)
	}
	s.scanMu.Unlock()
	s.dbMu.RLock()
	go func() { done <- s.VerifyTrivy(ctx, "trivy:new", logf) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the check blocked image gates reading the database")
	}
	s.dbMu.RUnlock()
}
