package vulns

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func seedDB(t *testing.T, s *Service) {
	t.Helper()
	if err := os.MkdirAll(s.dir("cache", "db"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.dir("cache", "db", "metadata.json"), []byte(`{"UpdatedAt":"2026-10-31T00:00:00Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestNothingRunsBeforeEngineIsChosen(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	set, err := s.Sources(ctx)
	if err != nil || set.Engine != "" {
		t.Fatalf("fresh install: %q, %v", set.Engine, err)
	}
	if err := s.Scan(ctx, true, func(string, ...any) {}); !errors.Is(err, ErrNoEngine) {
		t.Fatalf("scan: %v", err)
	}
	if err := s.Task().Run(ctx, false); err != nil {
		t.Fatalf("background task: %v", err)
	}
	if _, err := s.StartScan(ctx, "admin"); err == nil {
		t.Fatal("job started without an engine")
	}
	if _, err := s.gateScan(ctx, "docker", "nginx", func(string, ...any) {}); err == nil {
		t.Fatal("image check ran without an engine")
	}
	if _, err := os.Stat(s.dir("cache")); !os.IsNotExist(err) {
		t.Fatalf("cache created: %v", err)
	}
}

func TestInstalledDatabaseMeansTrivy(t *testing.T) {
	s := newTestService(t)
	seedDB(t, s)
	set, err := s.Sources(t.Context())
	if err != nil || set.Engine != EngineTrivy {
		t.Fatalf("engine %q, %v", set.Engine, err)
	}
}

func TestEngineEdits(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	save := func(edit func(*VulnSources)) VulnSources {
		t.Helper()
		set, err := s.Sources(ctx)
		if err != nil {
			t.Fatal(err)
		}
		edit(&set)
		if _, err := s.SaveSources(ctx, set); err != nil {
			t.Fatal(err)
		}
		got, err := s.Sources(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := save(func(v *VulnSources) { v.Engine, v.OSV, v.Host = EngineTrivy, false, true }); got.Engine != EngineTrivy || got.OSV || !got.Host {
		t.Fatalf("trivy: %+v", got)
	}
	if got := save(func(v *VulnSources) { v.CheckMinutes = 360 }); got.Engine != EngineTrivy || got.OSV {
		t.Fatalf("interval edit changed the engine: %+v", got)
	}
	if got := save(func(v *VulnSources) { v.Engine = "" }); got.Engine != EngineTrivy {
		t.Fatalf("empty engine erased the choice: %+v", got)
	}
	if got := save(func(v *VulnSources) { v.Engine = EngineOSV }); got.Engine != EngineOSV || !got.OSV || got.Host {
		t.Fatalf("osv: %+v", got)
	}
	if got := save(func(v *VulnSources) { v.OSV = false; v.Host = true }); !got.OSV || got.Host {
		t.Fatalf("osv engine without osv: %+v", got)
	}
	seedDB(t, s)
	if got := save(func(v *VulnSources) { v.KEV = false }); got.Engine != EngineOSV {
		t.Fatalf("a leftover database overrode the choice: %+v", got)
	}
	if got := save(func(v *VulnSources) { v.Engine = EngineTrivy }); got.Engine != EngineTrivy || !got.OSV {
		t.Fatalf("back to trivy: %+v", got)
	}
	in := VulnSources{Engine: "grype", CheckMinutes: 60, FullHours: 24, DBRepositories: DefaultDBRepositories}
	if _, err := s.SaveSources(ctx, in); err == nil {
		t.Fatal("unknown engine saved")
	}
}

func TestSetupComparesEngines(t *testing.T) {
	s := newTestService(t)
	v, err := s.SourcesView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if v.Setup.FreeDisk <= 0 || v.Setup.Memory <= 0 || len(v.Setup.Engines) != 2 {
		t.Fatalf("%+v", v.Setup)
	}
	if v.Setup.Engines[0].Engine != EngineTrivy || v.Setup.Engines[0].Disk <= v.Setup.Engines[1].Disk {
		t.Fatalf("%+v", v.Setup.Engines)
	}
}

func TestDropTrivyKeepsOSVFindings(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	seedDB(t, s)
	tg := target{key: "ctr:docker:web", kind: KindContainer, name: "web"}
	if _, err := s.merge(ctx, tg, lockReport(vLodash)); err != nil {
		t.Fatal(err)
	}
	row, err := s.d.Store.Q.GetVulnTargetByKey(ctx, db.GetVulnTargetByKeyParams{NodeID: store.LocalNode, Key: tg.key})
	if err != nil {
		t.Fatal(err)
	}
	osv := map[string]db.VulnFinding{"k": {VulnID: "GHSA-x", Source: SourceOSV, Pkg: "a", Version: "1", Severity: "high"}}
	if err := s.d.Store.Tx(ctx, func(q *db.Queries) error { return applyFindings(ctx, q, row.ID, osv, SourceOSV, false) }); err != nil {
		t.Fatal(err)
	}
	if err := s.dropTrivy(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := s.d.Store.Q.ListVulnFindingsByTarget(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Source != SourceOSV {
		t.Fatalf("%+v", rows)
	}
	if _, err := os.Stat(s.dir("cache", "db")); !os.IsNotExist(err) {
		t.Fatalf("database kept: %v", err)
	}
	if err := s.dropTrivy(ctx); err != nil {
		t.Fatalf("second drop: %v", err)
	}
}

const javaTrivy = `#!/bin/sh
out=""
prev=""
for a in "$@"; do
  [ "$prev" = "--output" ] && out="$a"
  prev="$a"
done
echo "$*" >> calls
case "$1" in
  sbom) echo '{"Results":[{"Target":"t","Class":"lang-pkgs","Type":"npm","Vulnerabilities":[{"VulnerabilityID":"CVE-1"}]}]}' > "$out" ;;
  convert) echo '{}' > "$out" ;;
  *)
    case "$*" in
      *"--scanners vuln"*) echo "FATAL Unable to initialize the Java DB: update failed" >&2; exit 1 ;;
      *) echo '{"Results":[{"Target":"t","Class":"lang-pkgs","Type":"npm","Packages":[{"Name":"a","Version":"1"}]}]}' > "$out" ;;
    esac ;;
esac
`

func TestJarsFallBackToPackageList(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "trivy")
	if err := os.WriteFile(bin, []byte(javaTrivy), 0o755); err != nil {
		t.Fatal(err)
	}
	tr := &trivy{exec: scriptRunner(bin), cache: dir, work: dir}
	for _, keep := range []string{"", filepath.Join(dir, "keep.json.gz")} {
		rep, err := tr.scan(t.Context(), "rootfs", dir, keep)
		if err != nil {
			t.Fatal(err)
		}
		if len(rep.Results) != 1 || len(rep.Results[0].Vulnerabilities) != 1 {
			t.Fatalf("%+v", rep)
		}
		if tr.listOnly {
			t.Fatal("the fallback changed the scanner")
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "keep.json.gz")); err != nil {
		t.Fatalf("report not kept: %v", err)
	}
}

func TestPackageListNeedsNoDatabase(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "trivy")
	if err := os.WriteFile(bin, []byte(javaTrivy), 0o755); err != nil {
		t.Fatal(err)
	}
	tr := &trivy{exec: scriptRunner(bin), cache: dir, work: dir, listOnly: true}
	rep, err := tr.scan(t.Context(), "fs", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Results[0].Packages) != 1 || len(rep.Results[0].Vulnerabilities) != 0 {
		t.Fatalf("%+v", rep)
	}
}
