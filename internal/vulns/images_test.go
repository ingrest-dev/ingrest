package vulns

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/tools"
)

func TestOCILayout(t *testing.T) {
	dir := t.TempDir()
	content := strings.Repeat("rootfs", 1000)
	if err := ociLayout(dir, func(w io.Writer) error { _, err := io.WriteString(w, content); return err }); err != nil {
		t.Fatal(err)
	}
	read := func(digest string, out any) []byte {
		raw, err := os.ReadFile(filepath.Join(dir, "blobs", "sha256", strings.TrimPrefix(digest, "sha256:")))
		if err != nil {
			t.Fatal(err)
		}
		if out != nil {
			if err := json.Unmarshal(raw, out); err != nil {
				t.Fatal(err)
			}
		}
		return raw
	}
	var index struct {
		Manifests []struct{ Digest string } `json:"manifests"`
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "index.json"))
	if err := json.Unmarshal(raw, &index); err != nil || len(index.Manifests) != 1 {
		t.Fatalf("index: %s %v", raw, err)
	}
	var man struct {
		Config struct{ Digest string } `json:"config"`
		Layers []struct {
			Digest string
			Size   int
		} `json:"layers"`
	}
	read(index.Manifests[0].Digest, &man)
	sum := sha256.Sum256([]byte(content))
	want := "sha256:" + hex.EncodeToString(sum[:])
	if len(man.Layers) != 1 || man.Layers[0].Digest != want || man.Layers[0].Size != len(content) || string(read(want, nil)) != content {
		t.Fatalf("layer: %+v", man)
	}
	var cfg struct {
		RootFS struct {
			DiffIDs []string `json:"diff_ids"`
		} `json:"rootfs"`
	}
	read(man.Config.Digest, &cfg)
	if !slices.Equal(cfg.RootFS.DiffIDs, []string{want}) {
		t.Fatalf("diff ids: %+v", cfg)
	}
	if _, err := os.Stat(filepath.Join(dir, "oci-layout")); err != nil {
		t.Fatal(err)
	}
}

func gateReport() *report {
	r := &report{}
	r.Results = []result{{
		Target: "app", Class: "lang-pkgs", Type: "npm",
		Packages: []pkgInfo{
			{Name: "a", Version: "1", Identifier: identifier{UID: "a"}},
			{Name: "b", Version: "1", Identifier: identifier{UID: "b"}},
			{Name: "d", Version: "1", Dev: true, Identifier: identifier{UID: "d"}},
		},
		Vulnerabilities: []vulnRec{
			{VulnerabilityID: "CVE-CRIT", PkgName: "a", PkgIdentifier: identifier{UID: "a"}, InstalledVersion: "1", FixedVersion: "2", Severity: "CRITICAL"},
			{VulnerabilityID: "CVE-KEV", PkgName: "b", PkgIdentifier: identifier{UID: "b"}, InstalledVersion: "1", Severity: "HIGH"},
			{VulnerabilityID: "CVE-HIGH", PkgName: "b", PkgIdentifier: identifier{UID: "b"}, InstalledVersion: "1", FixedVersion: "3", Severity: "HIGH"},
			{VulnerabilityID: "CVE-DEV", PkgName: "d", PkgIdentifier: identifier{UID: "d"}, InstalledVersion: "1", Severity: "CRITICAL"},
			{VulnerabilityID: "CVE-IGN", PkgName: "a", PkgIdentifier: identifier{UID: "a"}, InstalledVersion: "1", Severity: "CRITICAL"},
		},
	}}
	return r
}

func ids(list []VulnGateFinding) []string {
	out := []string{}
	for _, f := range list {
		out = append(out, f.VulnID)
	}
	return out
}

func TestGateFindings(t *testing.T) {
	s := newTestService(t)
	ctx := context.Background()
	s.intel.kev["CVE-KEV"] = kevEntry{}
	s.intel.loaded = true
	err := s.d.Store.Q.InsertVulnIgnore(ctx, db.InsertVulnIgnoreParams{ID: "01a16e00-0000-7000-8000-0000000000aa", NodeID: store.LocalNode, VulnID: "CVE-IGN", Reason: "test", CreatedAt: store.Now()})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		gate VulnGate
		want []string
	}{
		{VulnGate{MinSeverity: "critical", KEV: true}, []string{"CVE-CRIT", "CVE-KEV"}},
		{VulnGate{MinSeverity: "critical"}, []string{"CVE-CRIT"}},
		{VulnGate{MinSeverity: "high"}, []string{"CVE-CRIT", "CVE-KEV", "CVE-HIGH"}},
		{VulnGate{MinSeverity: "high", FixAvailable: true}, []string{"CVE-CRIT", "CVE-HIGH"}},
	}
	for _, c := range cases {
		got, err := s.gateFindings(ctx, c.gate, gateReport())
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(ids(got), c.want) {
			t.Errorf("%+v: got %v, want %v", c.gate, ids(got), c.want)
		}
	}
}

func gateService(t *testing.T) (*Service, string) {
	t.Helper()
	s := newTestService(t)
	tl := tools.New(t.TempDir())
	out := filepath.Join(t.TempDir(), "report.json")
	raw, _ := json.Marshal(gateReport())
	if err := os.WriteFile(out, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\necho \"$@\" >> " + filepath.Join(tl.Dir, "calls") + "\nwhile [ $# -gt 0 ]; do case \"$1\" in --output) cp " + out + " \"$2\"; shift;; --input) test -f \"$2\" || exit 3; shift;; esac; shift; done\n"
	if err := os.MkdirAll(tl.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(tl.Dir, "trivy")
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	s.runner = scriptRunner(bin)
	if err := os.MkdirAll(s.dir("cache", "db"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.dir("cache", "db", "metadata.json"), []byte(`{"Version":2,"UpdatedAt":"2026-10-26T00:00:00Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s.d.SaveImage = func(_ context.Context, runtime, image string, w io.Writer) error {
		if runtime != "docker" || image != "app:1" {
			return errors.New("unexpected image")
		}
		_, err := io.WriteString(w, "tar")
		return err
	}
	return s, tl.Dir
}

func TestCheckImage(t *testing.T) {
	s, _ := gateService(t)
	ctx := context.Background()
	var lines []string
	logf := func(f string, a ...any) { lines = append(lines, f) }
	if err := s.CheckImage(ctx, logf, "docker", "app:1", "shop"); err != nil || len(lines) != 0 {
		t.Fatalf("off: %v %v", err, lines)
	}
	set := DefaultImageSettings()
	set.Gate = VulnGate{Mode: GateWarn, MinSeverity: "critical"}
	if _, err := s.SaveImageSettings(ctx, set); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckImage(ctx, logf, "docker", "app:1", "shop"); err != nil {
		t.Fatalf("warn must not fail: %v", err)
	}
	set.Gate.Mode = GateBlock
	if _, err := s.SaveImageSettings(ctx, set); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckImage(ctx, logf, "docker", "app:1", "shop"); !errors.Is(err, ErrImageBlocked) {
		t.Fatalf("block: %v", err)
	}
	if err := s.CheckImage(ctx, logf, "docker", "other:1", "x"); err == nil || errors.Is(err, ErrImageBlocked) {
		t.Fatalf("a failed scan must fail closed in block mode: %v", err)
	}
	checks, err := s.imageChecks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(checks) != 3 || checks[0].Result != ResultError || checks[1].Result != ResultBlocked || checks[2].Result != ResultWarned {
		t.Fatalf("checks: %+v", checks)
	}
	if checks[1].Counts.Critical != 2 || !slices.Equal(ids(checks[1].Findings), []string{"CVE-IGN", "CVE-CRIT"}) || checks[1].Subject != "shop" {
		t.Fatalf("blocked check: %+v", checks[1])
	}
	entries, _ := os.ReadDir(s.dir("work"))
	if len(entries) != 0 {
		t.Fatalf("scratch dirs left: %v", entries)
	}
}

func TestImageChecksKeepHistoryOnErrors(t *testing.T) {
	s, _ := gateService(t)
	ctx := context.Background()
	count := func(step string, want int) {
		t.Helper()
		list, err := s.imageChecks(ctx)
		if err != nil || len(list) != want {
			t.Fatalf("%s: %d checks %v, want %d", step, len(list), err, want)
		}
	}
	for i := range 3 {
		s.recordCheck(ctx, VulnImageCheck{Kind: CheckGate, Image: fmt.Sprintf("app:%d", i), Result: ResultPassed})
	}
	count("three recorded", 3)

	if _, err := s.d.Store.DB.ExecContext(ctx, "ALTER TABLE settings RENAME TO settings_off"); err != nil {
		t.Fatal(err)
	}
	s.recordCheck(ctx, VulnImageCheck{Kind: CheckGate, Image: "lost:1", Result: ResultPassed})
	if _, err := s.d.Store.DB.ExecContext(ctx, "ALTER TABLE settings_off RENAME TO settings"); err != nil {
		t.Fatal(err)
	}
	count("a failed read must not overwrite the history", 3)

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	s.recordCheck(cancelled, VulnImageCheck{Kind: CheckGate, Image: "late:1", Result: ResultPassed})
	count("a cancelled request still records its check", 4)
	if list, _ := s.imageChecks(ctx); list[0].Image != "late:1" || list[3].Image != "app:0" {
		t.Fatalf("order: %+v", list)
	}

	if err := store.SaveJSON(ctx, s.d.Store.Q, checksKey, map[string]int{"x": 1}); err != nil {
		t.Fatal(err)
	}
	count("a damaged history reads as empty", 0)
	s.recordCheck(ctx, VulnImageCheck{Kind: CheckGate, Image: "fresh:1", Result: ResultPassed})
	count("a damaged history is replaced by the next check", 1)
}
