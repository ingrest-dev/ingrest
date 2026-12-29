package vulns

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestScanMemoryFollowsTheServer(t *testing.T) {
	for total, want := range map[int64]int64{0: 2048, 512: 768, 1024: 768, 2048: 1024, 3072: 1536, 4096: 2048, 65536: 2048} {
		if got := scanMemory(total<<20) >> 20; got != want {
			t.Errorf("%d MiB server: %d MiB, want %d", total, got, want)
		}
	}
}

type memoryRuntime struct {
	engine.Runtime
	specs []engine.ContainerSpec
}

func (r *memoryRuntime) ImageExists(context.Context, string) (bool, error) { return true, nil }

func (r *memoryRuntime) RunOnce(_ context.Context, spec engine.ContainerSpec) (int, []byte, error) {
	r.specs = append(r.specs, spec)
	if spec.Memory > 0 {
		return 137, nil, engine.ErrOutOfMemory
	}
	return 0, nil, nil
}

func TestScanStoppedByMemoryLimit(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	site := t.TempDir()
	tg := target{key: "site:s1", kind: KindSite, name: "shop", path: site}
	if _, err := s.merge(ctx, tg, lockReport(vLodash)); err != nil {
		t.Fatal(err)
	}
	rt := &memoryRuntime{}
	s.runner = dockerRunner(func(context.Context) (engine.Runtime, error) { return rt, nil })
	tr, err := s.trivy(false)
	if err != nil {
		t.Fatal(err)
	}
	if err := tr.updateDB(ctx, false, DefaultDBRepositories, nil); err != nil || rt.specs[0].Memory != 0 {
		t.Fatalf("the database download is limited: %v %+v", err, rt.specs)
	}
	if _, err := s.scanTarget(ctx, tr, tg); !errors.Is(err, errScanMemory) || rt.specs[1].Memory < minMemory {
		t.Fatalf("%v %+v", err, rt.specs)
	}
	row := targetRow(t, s, tg.key)
	if !strings.HasPrefix(row.Error, errScanMemory.Error()) || !strings.Contains(row.Error, "MiB") {
		t.Fatalf("target error %q", row.Error)
	}
	if got := statuses(t, s); !maps.Equal(got, map[string]string{vLodash.VulnerabilityID: StatusOpen}) {
		t.Fatalf("a stopped scan changed the findings: %v", got)
	}
}

func TestLargeReportIsRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "report.json")
	if err := os.WriteFile(path, []byte(`{"Results":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readReport(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, maxReport+1); err != nil {
		t.Fatal(err)
	}
	if _, err := readReport(path); !errors.Is(err, errReportSize) {
		t.Fatalf("%v", err)
	}
}

func targetRow(t *testing.T, s *Service, key string) db.VulnTarget {
	t.Helper()
	row, err := s.d.Store.Q.GetVulnTargetByKey(t.Context(), db.GetVulnTargetByKeyParams{NodeID: store.LocalNode, Key: key})
	if err != nil {
		t.Fatal(err)
	}
	return row
}
