package vulns

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func newTestService(t *testing.T) *Service {
	t.Helper()
	dir := t.TempDir()
	st := storetest.OpenAt(t, filepath.Join(dir, "db"))
	return NewService(Deps{Store: st, Data: dir})
}

func lockReport(vulns ...vulnRec) *report {
	r := &report{}
	r.Results = []result{{
		Target: "package-lock.json", Class: "lang-pkgs", Type: "npm",
		Packages: []pkgInfo{
			{Name: "lodash", Version: "4.17.15", Relationship: "direct", Identifier: identifier{UID: "u1", PURL: "pkg:npm/lodash@4.17.15"}},
			{Name: "minimist", Version: "1.2.0", Dev: true, Relationship: "direct", Identifier: identifier{UID: "u2", PURL: "pkg:npm/minimist@1.2.0"}},
		},
		Vulnerabilities: vulns,
	}}
	return r
}

var (
	vLodash   = vulnRec{VulnerabilityID: "CVE-2021-23337", PkgName: "lodash", InstalledVersion: "4.17.15", FixedVersion: "4.17.21", Severity: "HIGH", PkgIdentifier: identifier{UID: "u1"}, CVSS: map[string]cvssEntry{"nvd": {V3Score: 7.2, V3Vector: "CVSS:3.1/AV:N"}}}
	vMinimist = vulnRec{VulnerabilityID: "CVE-2021-44906", PkgName: "minimist", InstalledVersion: "1.2.0", FixedVersion: "1.2.6", Severity: "CRITICAL", PkgIdentifier: identifier{UID: "u2"}}
)

func TestCollectMarksDevAndRole(t *testing.T) {
	s := newTestService(t)
	ctr := target{key: "ctr:docker:web", kind: KindContainer, name: "web"}
	got := s.collect(ctr, lockReport(vLodash, vMinimist))
	if len(got) != 2 {
		t.Fatalf("findings = %d", len(got))
	}
	for _, f := range got {
		if f.Role != RoleRuntime {
			t.Fatalf("container role = %s", f.Role)
		}
		if f.Pkg == "minimist" && f.Dev != 1 || f.Pkg == "lodash" && (f.Dev != 0 || f.Direct != 1 || f.Cvss != 7.2) {
			t.Fatalf("finding %+v", f)
		}
	}
	site := target{key: "site:s1", kind: KindSite, name: "shop"}
	for _, f := range s.collect(site, lockReport(vLodash)) {
		if f.Role != RoleBuild {
			t.Fatalf("npm in a site directory must be build, got %s", f.Role)
		}
	}
	php := target{key: "site:s2", kind: KindSite, name: "app", php: true}
	if roleOf(php, "composer") != RoleRuntime || roleOf(site, "composer") != RoleBuild || roleOf(php, "npm") != RoleBuild {
		t.Fatal("roleOf")
	}
}

func statuses(t *testing.T, s *Service) map[string]string {
	t.Helper()
	rows, err := s.d.Store.Q.ListVulnFindings(t.Context(), db.ListVulnFindingsParams{NodeID: store.LocalNode, Statuses: []string{StatusOpen, StatusFixed, StatusIgnored}})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, r := range rows {
		out[r.VulnID] = r.Status
	}
	return out
}

func TestMergeLifecycle(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	tg := target{key: "ctr:docker:web", kind: KindContainer, name: "web", sites: []VulnSiteRef{{ID: "s1", Name: "shop"}}}
	if _, err := s.merge(ctx, tg, lockReport(vLodash, vMinimist)); err != nil {
		t.Fatal(err)
	}
	if st := statuses(t, s); st["CVE-2021-23337"] != StatusOpen || st["CVE-2021-44906"] != StatusOpen {
		t.Fatalf("after first scan %v", st)
	}
	if _, err := s.merge(ctx, tg, lockReport(vLodash)); err != nil {
		t.Fatal(err)
	}
	if st := statuses(t, s); st["CVE-2021-44906"] != StatusFixed {
		t.Fatalf("minimist should be fixed: %v", st)
	}
	if _, err := s.merge(ctx, tg, lockReport(vLodash, vMinimist)); err != nil {
		t.Fatal(err)
	}
	if st := statuses(t, s); st["CVE-2021-44906"] != StatusOpen {
		t.Fatalf("minimist should reopen: %v", st)
	}
	advs, err := s.Advisories(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(advs) != 2 || advs[1].ID != "CVE-2021-44906" || advs[1].Runtime {
		t.Fatalf("critical dev-only advisory must come after the fixable runtime one and not count as runtime: %+v", advs)
	}
	if !advs[0].Runtime || !advs[0].Fixable || len(advs[0].Affected[0].Sites) != 1 {
		t.Fatalf("lodash advisory %+v", advs[0])
	}
	if err := s.markGone(ctx, map[string]bool{}); err != nil {
		t.Fatal(err)
	}
	if st := statuses(t, s); st["CVE-2021-23337"] != StatusFixed {
		t.Fatalf("findings of a gone target must close: %v", st)
	}
}

func TestOSVAndTrivyDoNotCloseEachOther(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	tg := target{key: "ctr:docker:web", kind: KindContainer, name: "web"}
	if _, err := s.merge(ctx, tg, lockReport(vLodash)); err != nil {
		t.Fatal(err)
	}
	row, err := s.d.Store.Q.GetVulnTargetByKey(ctx, db.GetVulnTargetByKeyParams{NodeID: store.LocalNode, Key: tg.key})
	if err != nil {
		t.Fatal(err)
	}
	fresh := db.VulnFinding{VulnID: "GHSA-new", Source: SourceOSV, Pkg: "lodash", Version: "4.17.15", PkgPath: "package-lock.json", Severity: "critical", Role: RoleRuntime}
	dup := db.VulnFinding{VulnID: "CVE-2021-23337", Source: SourceOSV, Pkg: "lodash", Version: "4.17.15", PkgPath: "package-lock.json", Severity: "low", Role: RoleRuntime}
	cur := map[string]db.VulnFinding{findingKey(fresh.VulnID, fresh.Pkg, fresh.Version, fresh.PkgPath): fresh, findingKey(dup.VulnID, dup.Pkg, dup.Version, dup.PkgPath): dup}
	if err := s.d.Store.Tx(ctx, func(q *db.Queries) error { return applyFindings(ctx, q, row.ID, cur, SourceOSV, true) }); err != nil {
		t.Fatal(err)
	}
	advs, _ := s.Advisories(ctx, false)
	sev := map[string]string{}
	for _, a := range advs {
		sev[a.ID] = a.Severity + "/" + a.Source
	}
	if sev["CVE-2021-23337"] != "high/trivy" || sev["GHSA-new"] != "critical/osv" {
		t.Fatalf("osv must not overwrite trivy: %v", sev)
	}
	if _, err := s.merge(ctx, tg, lockReport(vLodash)); err != nil {
		t.Fatal(err)
	}
	if st := statuses(t, s); st["GHSA-new"] != StatusOpen {
		t.Fatalf("a trivy scan must not close osv findings: %v", st)
	}
	if err := s.d.Store.Tx(ctx, func(q *db.Queries) error {
		return applyFindings(ctx, q, row.ID, map[string]db.VulnFinding{}, SourceOSV, true)
	}); err != nil {
		t.Fatal(err)
	}
	if st := statuses(t, s); st["GHSA-new"] != StatusFixed || st["CVE-2021-23337"] != StatusOpen {
		t.Fatalf("osv closes only its own findings: %v", st)
	}
}

func TestRefreshEPSS(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		ids := strings.Split(r.URL.Query().Get("cve"), ",")
		data := []map[string]string{}
		for _, id := range ids {
			if id == "CVE-2021-23337" {
				data = append(data, map[string]string{"cve": id, "epss": "0.5", "percentile": "0.9"})
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer srv.Close()
	s := newTestService(t)
	s.d.EPSSURL, s.d.HTTP = srv.URL, srv.Client()
	ctx := t.Context()
	if _, err := s.merge(ctx, target{key: "ctr:docker:web", kind: KindContainer, name: "web"}, lockReport(vLodash, vMinimist)); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(s.intel.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.refreshEPSS(ctx, func(string, ...any) {}); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatalf("checked CVEs must not be fetched again, calls = %d", calls)
	}
	if err := s.intel.load(); err != nil {
		t.Fatal(err)
	}
	if got := s.intel.lookup("CVE-2021-23337"); got.EPSS != 0.5 || got.EPSSPercentile != 0.9 {
		t.Fatalf("epss %+v", got)
	}
}

func TestCheckOSV(t *testing.T) {
	var detailDown atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/querybatch":
			var body struct {
				Queries []struct {
					Package struct {
						PURL string `json:"purl"`
					} `json:"package"`
				} `json:"queries"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			res := []map[string]any{}
			for _, q := range body.Queries {
				if strings.HasPrefix(q.Package.PURL, "pkg:npm/lodash@") {
					res = append(res, map[string]any{"vulns": []map[string]string{{"id": "GHSA-aaaa"}}})
				} else {
					res = append(res, map[string]any{})
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"results": res})
		case "/v1/vulns/GHSA-aaaa":
			if detailDown.Load() {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			_, _ = w.Write([]byte(`{"id":"GHSA-aaaa","aliases":["CVE-2099-1"],"summary":"Prototype pollution","published":"2099-01-01T00:00:00Z",
				"database_specific":{"severity":"CRITICAL"},"affected":[{"package":{"name":"lodash","ecosystem":"npm","purl":"pkg:npm/lodash"},
				"ranges":[{"type":"SEMVER","events":[{"introduced":"0"},{"fixed":"4.18.0"}]}]}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	s := newTestService(t)
	s.d.OSVURL, s.d.HTTP = srv.URL, srv.Client()
	ctx := t.Context()
	tg := target{key: "ctr:docker:web", kind: KindContainer, name: "web"}
	rep := lockReport()
	if _, err := s.merge(ctx, tg, rep); err != nil {
		t.Fatal(err)
	}
	q := osvPackages(tg, rep)
	if len(q.pkgs) != 1 || q.pkgs[0].name != "lodash" {
		t.Fatalf("dev packages must not be queried: %+v", q.pkgs)
	}
	if err := s.checkOSV(ctx, []osvTarget{q}, func(string, ...any) {}); err != nil {
		t.Fatal(err)
	}
	a, err := s.Advisory(ctx, "CVE-2099-1")
	if err != nil {
		t.Fatal(err)
	}
	if a.Source != SourceOSV || a.Severity != "critical" || a.Affected[0].FixedVersion != "4.18.0" || a.Affected[0].Role != RoleRuntime {
		t.Fatalf("osv advisory %+v", a)
	}
	detailDown.Store(true)
	clear(s.osvCache)
	if err := s.checkOSV(ctx, []osvTarget{q}, func(string, ...any) {}); err == nil {
		t.Fatal("detail failure not reported")
	}
	if a, err := s.Advisory(ctx, "CVE-2099-1"); err != nil || a.Affected[0].Status != StatusOpen {
		t.Fatalf("a missing detail must not close the finding: %+v %v", a, err)
	}
	if err := s.dropOSV(ctx, VulnSources{OSV: true, OSVExclude: []string{"lodash"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Advisory(ctx, "CVE-2099-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an excluded package keeps its OSV finding: %v", err)
	}
}

func TestGroupSkipsFindingsWithoutTarget(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	web := target{key: "ctr:docker:web", kind: KindContainer, name: "web"}
	api := target{key: "ctr:docker:api", kind: KindContainer, name: "api"}
	if _, err := s.merge(ctx, web, lockReport(vLodash)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.merge(ctx, api, lockReport(vLodash, vMinimist)); err != nil {
		t.Fatal(err)
	}
	rows, err := s.d.Store.Q.ListVulnFindings(ctx, db.ListVulnFindingsParams{NodeID: store.LocalNode, Statuses: []string{StatusOpen}})
	if err != nil {
		t.Fatal(err)
	}
	row, err := s.d.Store.Q.GetVulnTargetByKey(ctx, db.GetVulnTargetByKeyParams{NodeID: store.LocalNode, Key: web.key})
	if err != nil {
		t.Fatal(err)
	}
	got := s.group(rows, map[string]VulnTarget{row.ID: targetFromRow(row)})
	if len(got) != 1 || got[0].ID != vLodash.VulnerabilityID || len(got[0].Affected) != 1 || got[0].Affected[0].TargetName != "web" {
		t.Fatalf("advisories = %+v", got)
	}
}

func TestContainerWithoutRootFSIsExported(t *testing.T) {
	s := newTestService(t)
	dir := t.TempDir()
	rep, err := json.Marshal(lockReport(vLodash))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "report.json"), rep, 0o600); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "trivy")
	body := "#!/bin/sh\necho \"$1\" > " + filepath.Join(dir, "mode") + "\nwhile [ $# -gt 0 ]; do\n  if [ \"$1\" = --output ]; then cp " + filepath.Join(dir, "report.json") + " \"$2\"; fi\n  shift\ndone\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	s.d.RootFS = func(context.Context, string) (string, error) { return "", containers.ErrNoRootFS }
	var exported string
	s.d.ExportFS = func(_ context.Context, id string, w io.Writer) error {
		exported = id
		_, err := w.Write([]byte("layer"))
		return err
	}
	tg := target{key: "ctr:docker:web", kind: KindContainer, name: "web", runtime: "docker", containerID: "c1"}
	if _, err := s.scanTarget(t.Context(), &trivy{exec: scriptRunner(script), cache: dir, work: dir}, tg); err != nil {
		t.Fatal(err)
	}
	mode, err := os.ReadFile(filepath.Join(dir, "mode"))
	if err != nil {
		t.Fatal(err)
	}
	if exported != "c1" || strings.TrimSpace(string(mode)) != "image" {
		t.Fatalf("exported %q, mode %q", exported, mode)
	}
	if st := statuses(t, s); st[vLodash.VulnerabilityID] != StatusOpen {
		t.Fatalf("statuses %v", st)
	}
}

func TestScanStateSurvivesStoreErrors(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	full := time.Date(2026, 11, 20, 6, 0, 0, 0, time.UTC)
	keep := func(st *scanState) { st.DBDigest, st.LastFull = "repo@sha256:aaa", &full }
	if err := s.editState(ctx, keep); err != nil {
		t.Fatal(err)
	}
	check := func(step string) {
		t.Helper()
		st, err := s.state(ctx)
		if err != nil || st.DBDigest != "repo@sha256:aaa" || st.LastFull == nil || !st.LastFull.Equal(full) {
			t.Fatalf("%s: state %+v %v", step, st, err)
		}
	}
	check("saved")

	if _, err := s.d.Store.DB.ExecContext(ctx, "ALTER TABLE settings RENAME TO settings_off"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.state(ctx); err == nil {
		t.Fatal("a failed read must be an error, not an empty state")
	}
	if err := s.editState(ctx, func(st *scanState) { *st = scanState{} }); err == nil {
		t.Fatal("an edit over a failed read must fail")
	}
	if err := s.Scan(ctx, false, func(string, ...any) {}); err == nil {
		t.Fatal("a scan without its state must fail")
	}
	if _, err := s.d.Store.DB.ExecContext(ctx, "ALTER TABLE settings_off RENAME TO settings"); err != nil {
		t.Fatal(err)
	}
	check("after the store came back")

	if err := s.d.Store.Q.SetSetting(ctx, db.SetSettingParams{Key: stateKey, Value: "{", UpdatedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	if st, err := s.state(ctx); err != nil || st.DBDigest != "" {
		t.Fatalf("damaged state: %+v %v", st, err)
	}
	if err := s.editState(ctx, keep); err != nil {
		t.Fatal(err)
	}
	check("rewritten after damage")
}

func TestOSVCheckReportsStoreErrors(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	src := VulnSources{OSV: true}
	if _, err := s.d.Store.DB.ExecContext(ctx, "ALTER TABLE vuln_targets RENAME TO vuln_targets_off"); err != nil {
		t.Fatal(err)
	}
	if c := s.runOSV(ctx, src, nil, map[string]bool{}, func(string, ...any) {}); c.Error == "" || c.Info != "" {
		t.Fatalf("a failed target list must show as a failed check: %+v", c)
	}
	if _, err := s.d.Store.DB.ExecContext(ctx, "ALTER TABLE vuln_targets_off RENAME TO vuln_targets"); err != nil {
		t.Fatal(err)
	}
	if c := s.runOSV(ctx, src, nil, map[string]bool{}, func(string, ...any) {}); c.Error != "" || c.Info != "0" {
		t.Fatalf("after the store came back: %+v", c)
	}
}
