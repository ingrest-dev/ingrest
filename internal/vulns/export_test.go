package vulns

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func setLimits(t *testing.T, size int64, wait time.Duration) {
	t.Helper()
	oldSize, oldWait := maxExport, exportWait
	maxExport, exportWait = size, wait
	t.Cleanup(func() { maxExport, exportWait = oldSize, oldWait })
}

func rootlessTarget() target {
	return target{key: "ctr:docker@app:web", kind: KindContainer, name: "web", runtime: "docker@app", containerID: "c1", iid: "sha256:a", started: time.Now().Add(-time.Hour)}
}

func TestLargeExportStopsAtTheLimit(t *testing.T) {
	setLimits(t, 1<<20, time.Minute)
	s := newTestService(t)
	written := 0
	s.d.ExportFS = func(_ context.Context, _ string, w io.Writer) error {
		for {
			n, err := w.Write(make([]byte, 64<<10))
			written += n
			if err != nil {
				return err
			}
		}
	}
	tr, err := s.trivy(false)
	if err != nil {
		t.Fatal(err)
	}
	tg := rootlessTarget()
	if _, err := s.scanTarget(t.Context(), tr, tg); !errors.Is(err, errTooLarge) || written > 1<<20 {
		t.Fatalf("%v after %d bytes", err, written)
	}
	if left, _ := os.ReadDir(tr.work); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
	row, err := s.d.Store.Q.GetVulnTargetByKey(t.Context(), db.GetVulnTargetByKeyParams{NodeID: store.LocalNode, Key: tg.key})
	if err != nil || !stillOverLimit(row, tg) {
		t.Fatalf("%v %+v", err, row)
	}
	tg.started = time.Now().Add(time.Minute)
	if stillOverLimit(row, tg) {
		t.Fatal("a restarted container must be tried again")
	}
}

func TestSlowExportEnds(t *testing.T) {
	setLimits(t, 1<<20, 20*time.Millisecond)
	s := newTestService(t)
	s.d.ExportFS = func(ctx context.Context, _ string, _ io.Writer) error {
		<-ctx.Done()
		return ctx.Err()
	}
	tr, err := s.trivy(false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.scanExport(t.Context(), tr, "c1", ""); !errors.Is(err, errTooSlow) {
		t.Fatal(err)
	}
}

func TestReserveFollowsTheDisk(t *testing.T) {
	for total, want := range map[uint64]uint64{5 << 30: minFree, 15 << 30: 768 << 20, 4 << 40: maxReserve} {
		if got := reserveOf(total); got != want {
			t.Errorf("%d: %d, want %d", total, got, want)
		}
	}
}

func TestStartRemovesOldScanFiles(t *testing.T) {
	s := newTestService(t)
	work := s.dir("work")
	old := s.started.Add(-time.Hour)
	for _, name := range []string{"export-old", "image-old", "docker"} {
		if err := os.MkdirAll(filepath.Join(work, name, "blobs"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"report-old.json", "report-new.json"} {
		if err := os.WriteFile(filepath.Join(work, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"export-old", "image-old", "docker", "report-old.json"} {
		if err := os.Chtimes(filepath.Join(work, name), old, old); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(filepath.Join(work, "report-new.json"), time.Now(), s.started.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	s.Loop(ctx)
	var left []string
	entries, _ := os.ReadDir(work)
	for _, e := range entries {
		left = append(left, e.Name())
	}
	if len(left) != 2 || left[0] != "docker" || left[1] != "report-new.json" {
		t.Fatalf("left %v", left)
	}
}

func TestTooLargeTargetWaitsForTheFullScan(t *testing.T) {
	setLimits(t, 1<<10, time.Minute)
	s, _ := gateService(t)
	started := time.Now().Add(-time.Hour)
	s.d.Containers = func(context.Context) ([]containers.ContainerSummary, error) {
		return []containers.ContainerSummary{{ID: "c1", Name: "web", Runtime: "docker@app", ImageID: "sha256:a", State: "running", StartedAt: &started}}, nil
	}
	exports := 0
	s.d.ExportFS = func(_ context.Context, _ string, w io.Writer) error {
		exports++
		_, err := w.Write(make([]byte, 4<<10))
		return err
	}
	now := time.Now()
	st := scanState{DBUpdatedAt: time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC), LastFull: &now}
	src := DefaultSources()
	src.KEV, src.EPSS, src.OSV, src.Host = false, false, false, false
	s.SetKeepDB(true)
	for i, full := range []bool{true, false, false, true} {
		run, err := s.scan(t.Context(), st, src, full, func(string, ...any) {})
		if err != nil || !run.evaluated {
			t.Fatalf("scan %d: a known limit holds the others back: %+v %v", i, run, err)
		}
		if row := targetRow(t, s, "ctr:docker@app:web"); !strings.Contains(row.Error, errTooLarge.Error()) {
			t.Fatalf("scan %d: the target shows %q", i, row.Error)
		}
	}
	if exports != 2 {
		t.Fatalf("exported %d times", exports)
	}
}
