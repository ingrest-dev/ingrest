package vulns

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/containers"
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
	if stillOverLimit(row, tg) {
		t.Fatal("a site must be tried again: its files can change at any time")
	}
	if got := statuses(t, s); !maps.Equal(got, map[string]string{vLodash.VulnerabilityID: StatusOpen}) {
		t.Fatalf("a stopped scan changed the findings: %v", got)
	}
}

func TestHostOverTheLimitWaitsForAChange(t *testing.T) {
	s := newTestService(t)
	rt := &memoryRuntime{}
	s.runner = dockerRunner(func(context.Context) (engine.Runtime, error) { return rt, nil })
	tr, err := s.trivy(false)
	if err != nil {
		t.Fatal(err)
	}
	host := target{key: hostKey, kind: KindHost, name: "vps", path: "/", hostStamp: "one"}
	if _, err := s.scanTarget(t.Context(), tr, host); !errors.Is(err, errScanMemory) {
		t.Fatal(err)
	}
	row := targetRow(t, s, host.key)
	if !stillOverLimit(row, host) {
		t.Fatalf("an unchanged host is scanned again: %+v", row)
	}
	host.hostStamp = "two"
	if stillOverLimit(row, host) {
		t.Fatal("a changed host waits for the full scan")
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

func TestFindingsLimitSequence(t *testing.T) {
	s := newTestService(t)
	writeIntel(t, s)
	s.maxFindings = 4
	tg := target{key: "ctr:docker:web", kind: KindContainer, name: "web"}
	rec := func(id, severity, fixed string, score float64) vulnRec {
		return vulnRec{VulnerabilityID: id, PkgName: "p", InstalledVersion: "1", Severity: severity, FixedVersion: fixed, CVSS: map[string]cvssEntry{"nvd": {V3Score: score}}}
	}
	base := []vulnRec{rec("CVE-A", "LOW", "2", 3), rec("CVE-B", "HIGH", "", 8), rec("CVE-C", "HIGH", "", 7)}
	many := append(slices.Clone(base), rec("CVE-D", "HIGH", "2", 7), rec("CVE-E", "CRITICAL", "", 9), rec("CVE-2026-0004", "LOW", "", 1))
	fixed := slices.DeleteFunc(slices.Clone(many), func(v vulnRec) bool { return v.VulnerabilityID == "CVE-E" })
	for _, step := range []struct {
		name string
		recs []vulnRec
		note string
		want map[string]string
	}{
		{"under the limit", base, "", map[string]string{"CVE-A": StatusOpen, "CVE-B": StatusOpen, "CVE-C": StatusOpen}},
		{"over the limit", many, "4 of 6", map[string]string{"CVE-2026-0004": StatusOpen, "CVE-E": StatusOpen, "CVE-D": StatusOpen, "CVE-B": StatusOpen}},
		{"same report again", many, "4 of 6", map[string]string{"CVE-2026-0004": StatusOpen, "CVE-E": StatusOpen, "CVE-D": StatusOpen, "CVE-B": StatusOpen}},
		{"a kept one is fixed", fixed, "4 of 5", map[string]string{"CVE-2026-0004": StatusOpen, "CVE-E": StatusFixed, "CVE-D": StatusOpen, "CVE-B": StatusOpen, "CVE-C": StatusOpen}},
		{"back under the limit", base, "", map[string]string{"CVE-2026-0004": StatusFixed, "CVE-E": StatusFixed, "CVE-D": StatusFixed, "CVE-A": StatusOpen, "CVE-B": StatusOpen, "CVE-C": StatusOpen}},
	} {
		if _, err := s.merge(t.Context(), tg, lockReport(step.recs...)); err != nil {
			t.Fatal(err)
		}
		if got := statuses(t, s); !maps.Equal(got, step.want) {
			t.Fatalf("%s: %v, want %v", step.name, got, step.want)
		}
		row := targetRow(t, s, tg.key)
		if partial(row) != (step.note != "") || !strings.Contains(row.Error, step.note) {
			t.Fatalf("%s: note %q, want %q", step.name, row.Error, step.note)
		}
	}
}

func TestFindingsLimitPerSource(t *testing.T) {
	s := newTestService(t)
	s.maxFindings = 2
	tg := target{key: "site:s1", kind: KindSite, name: "shop"}
	if _, err := s.merge(t.Context(), tg, lockReport(vLodash, vMinimist)); err != nil {
		t.Fatal(err)
	}
	id := targetRow(t, s, tg.key).ID
	cur := map[string]db.VulnFinding{}
	for i, sev := range []string{"critical", "critical", "low"} {
		f := db.VulnFinding{VulnID: fmt.Sprintf("GHSA-%d", i), Source: SourceOSV, Pkg: "p", Version: "1", Severity: sev}
		cur[findingKey(f.VulnID, f.Pkg, f.Version, f.PkgPath)] = f
	}
	low := db.VulnFinding{VulnID: vLodash.VulnerabilityID, Source: SourceOSV, Pkg: "lodash", Version: "4.17.15", PkgPath: "package-lock.json", Severity: "low"}
	cur[findingKey(low.VulnID, low.Pkg, low.Version, low.PkgPath)] = low
	if err := s.storeFindings(t.Context(), id, cur, SourceOSV, true); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{vLodash.VulnerabilityID: StatusOpen, vMinimist.VulnerabilityID: StatusOpen, "GHSA-0": StatusOpen, "GHSA-1": StatusOpen}
	if got := statuses(t, s); !maps.Equal(got, want) {
		t.Fatalf("%v, want %v", got, want)
	}
}

func TestPartialTargetIsNotScannedEveryTime(t *testing.T) {
	s, _ := gateService(t)
	s.maxFindings = 1
	started := time.Now().Add(-time.Hour)
	s.d.Containers = func(context.Context) ([]containers.ContainerSummary, error) {
		return []containers.ContainerSummary{{ID: "c1", Name: "web", Runtime: "docker", ImageID: "sha256:a", State: "running", StartedAt: &started}}, nil
	}
	root := t.TempDir()
	s.d.RootFS = func(context.Context, string) (string, error) { return root, nil }
	scans := 0
	s.runner = func(_ context.Context, c trivyCall) (int, []byte, error) {
		scans++
		raw, err := json.Marshal(lockReport(vLodash, vMinimist))
		if err != nil {
			return 0, nil, err
		}
		return 0, nil, os.WriteFile(c.Args[slices.Index(c.Args, "--output")+1], raw, 0o600)
	}
	now := time.Now()
	st := scanState{DBUpdatedAt: time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC), LastFull: &now}
	src := DefaultSources()
	src.KEV, src.EPSS, src.OSV, src.Host = false, false, false, false
	s.SetKeepDB(true)
	for i, full := range []bool{true, false, false} {
		run, err := s.scan(t.Context(), st, src, full, func(string, ...any) {})
		if err != nil || !run.evaluated {
			t.Fatalf("scan %d: %+v %v", i, run, err)
		}
	}
	if row := targetRow(t, s, "ctr:docker:web"); scans != 1 || !partial(row) {
		t.Fatalf("%d scans, note %q", scans, row.Error)
	}
}

func TestFindingsNoteKeepsAScanError(t *testing.T) {
	s := newTestService(t)
	s.maxFindings = 1
	tg := target{key: "site:s1", kind: KindSite, name: "shop"}
	if _, err := s.merge(t.Context(), tg, lockReport(vLodash)); err != nil {
		t.Fatal(err)
	}
	id := targetRow(t, s, tg.key).ID
	osv := func(n int) {
		t.Helper()
		cur := map[string]db.VulnFinding{}
		for i := range n {
			f := db.VulnFinding{VulnID: fmt.Sprintf("GHSA-%d", i), Source: SourceOSV, Pkg: "p", Version: "1", Severity: "low"}
			cur[findingKey(f.VulnID, f.Pkg, f.Version, f.PkgPath)] = f
		}
		if err := s.storeFindings(t.Context(), id, cur, SourceOSV, true); err != nil {
			t.Fatal(err)
		}
	}
	osv(3)
	if row := targetRow(t, s, tg.key); !partial(row) {
		t.Fatalf("no note: %q", row.Error)
	}
	osv(1)
	if row := targetRow(t, s, tg.key); row.Error != "" {
		t.Fatalf("the note stayed: %q", row.Error)
	}
	if err := s.saveTarget(t.Context(), tg, nil, errScanMemory); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{3, 1} {
		osv(n)
		if row := targetRow(t, s, tg.key); row.Error != errScanMemory.Error() {
			t.Fatalf("the scan error became %q", row.Error)
		}
	}
}

func TestLimitedTargetWaitsForAFullScan(t *testing.T) {
	s, _ := gateService(t)
	started := time.Now().Add(-time.Hour)
	s.d.Containers = func(context.Context) ([]containers.ContainerSummary, error) {
		return []containers.ContainerSummary{
			{ID: "c1", Name: "big", Runtime: "docker", ImageID: "sha256:a", State: "running", StartedAt: &started},
			{ID: "c2", Name: "web", Runtime: "docker", ImageID: "sha256:b", State: "running", StartedAt: &started},
		}, nil
	}
	big, small := t.TempDir(), t.TempDir()
	s.d.RootFS = func(_ context.Context, id string) (string, error) {
		if id == "c1" {
			return big, nil
		}
		return small, nil
	}
	scans := 0
	s.runner = func(_ context.Context, c trivyCall) (int, []byte, error) {
		if slices.Contains(c.Args, big) {
			scans++
			return 137, nil, errScanMemory
		}
		raw, err := json.Marshal(lockReport(vLodash))
		if err != nil {
			return 0, nil, err
		}
		return 0, nil, os.WriteFile(c.Args[slices.Index(c.Args, "--output")+1], raw, 0o600)
	}
	now := time.Now()
	st := scanState{DBUpdatedAt: time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC), LastFull: &now}
	src := DefaultSources()
	src.KEV, src.EPSS, src.OSV, src.Host = false, false, false, false
	s.SetKeepDB(true)
	for i, step := range []struct {
		full bool
		want int
	}{{true, 1}, {false, 1}, {false, 1}, {true, 2}} {
		run, err := s.scan(t.Context(), st, src, step.full, func(string, ...any) {})
		if err != nil || !run.evaluated || scans != step.want {
			t.Fatalf("scan %d: %d scans, %+v %v", i, scans, run, err)
		}
	}
}
