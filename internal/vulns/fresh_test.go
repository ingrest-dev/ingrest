package vulns

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestOverlay(t *testing.T) {
	prev := &report{Results: []result{
		{Target: "/var/lib/x/merged", Class: "os-pkgs", Type: "alpine", Packages: []pkgInfo{{Name: "musl", Version: "1.2"}}},
		{Target: "package-lock.json", Class: "lang-pkgs", Type: "npm", Packages: []pkgInfo{
			{Name: "handlebars", Version: "4.0.11", Dev: true},
			{Name: "lodash", Version: "4.17.4", Relationship: "direct"},
		}},
	}}
	r := &report{Results: []result{
		{Target: "x.cdx.json (alpine 3.24)", Class: "os-pkgs", Type: "alpine", Packages: []pkgInfo{{Name: "musl", Version: "1.2"}}},
		{Target: "package-lock.json", Class: "lang-pkgs", Type: "npm", Packages: []pkgInfo{
			{Name: "handlebars", Version: "4.0.11"},
			{Name: "lodash", Version: "4.17.4"},
			{Name: "other", Version: "1"},
		}},
	}}
	overlay(r, prev)
	if r.Results[0].Target != "/var/lib/x/merged" {
		t.Fatalf("os target %q", r.Results[0].Target)
	}
	p := r.Results[1].Packages
	if !p[0].Dev || p[1].Dev || p[1].Relationship != "direct" || p[2].Dev || p[2].Relationship != "" {
		t.Fatalf("packages %+v", p)
	}
}

func TestStoredReports(t *testing.T) {
	s := newTestService(t)
	src := filepath.Join(t.TempDir(), "r.json")
	raw, _ := json.Marshal(report{Results: []result{{Target: "composer.lock", Class: "lang-pkgs", Type: "composer", Packages: []pkgInfo{{Name: "a", Version: "1"}}}}})
	if err := os.WriteFile(src, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"keep", "drop"} {
		if err := storeReport(src, s.reportPath(id)); err != nil {
			t.Fatal(err)
		}
	}
	rep, err := s.storedReport("keep")
	if err != nil || len(rep.Results) != 1 || rep.Results[0].Packages[0].Name != "a" {
		t.Fatalf("stored %+v %v", rep, err)
	}
	out := filepath.Join(t.TempDir(), "out.json")
	if err := loadReport(s.reportPath("keep"), out); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(out); string(got) != string(raw) {
		t.Fatalf("loaded %s", got)
	}
	if err := s.pruneReports(map[string]bool{"keep": true}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.reportPath("drop")); !os.IsNotExist(err) {
		t.Fatal("report of a pruned target kept")
	}
	if _, err := os.Stat(s.reportPath("keep")); err != nil {
		t.Fatal(err)
	}
}

func registry(t *testing.T, digest *atomic.Value) (*httptest.Server, string, string) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/token":
			scope := r.URL.Query().Get("scope")
			user, pass, _ := r.BasicAuth()
			if scope == "repository:acme/trivy-db:pull" && (user != "bot" || pass != "secret") {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"token":"tok-` + scope + `"}`))
		case strings.HasSuffix(r.URL.Path, "/manifests/2"):
			name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v2/"), "/manifests/2")
			if name == "down/trivy-db" {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			if r.Header.Get("Authorization") != "Bearer tok-repository:"+name+":pull" {
				w.Header().Set("WWW-Authenticate", `Bearer realm="`+srv.URL+`/token",service="test"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Docker-Content-Digest", digest.Load().(string))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")
	return srv, host + "/aquasecurity/trivy-db:2", host + "/acme/trivy-db:2"
}

func useRegistry(s *Service, srv *httptest.Server) {
	s.d.HTTP = srv.Client()
	s.d.RegistryURL = func(host string) string { return "http://" + host }
}

func TestRepoDigestAuth(t *testing.T) {
	s := newTestService(t)
	var digest atomic.Value
	digest.Store("sha256:aaa")
	srv, public, private := registry(t, &digest)
	useRegistry(s, srv)
	ctx := context.Background()
	if d, authed, err := s.repoDigest(ctx, public); err != nil || d != "sha256:aaa" || authed {
		t.Fatalf("public: %q %v", d, err)
	}
	if _, _, err := s.repoDigest(ctx, private); err == nil {
		t.Fatal("private repository without credentials")
	}
	host := strings.TrimPrefix(srv.URL, "http://")
	login := "secret"
	s.d.RegistryAuth = func(_ context.Context, h string) (string, string, bool) { return "bot", login, h == host }
	if d, authed, err := s.repoDigest(ctx, private); err != nil || d != "sha256:aaa" || !authed {
		t.Fatalf("private: %q %v", d, err)
	}
	login = "wrong"
	if d, authed, err := s.repoDigest(ctx, public); err != nil || d != "sha256:aaa" || authed {
		t.Fatalf("a wrong saved login must not break a public repository: %q %v", d, err)
	}
	login = "secret"
	down := host + "/down/trivy-db:2"
	if repo, d, authed, err := s.dbDigest(ctx, []string{down, private}); err != nil || repo != private || d != "sha256:aaa" || !authed {
		t.Fatalf("fallback: %q %q %v", repo, d, err)
	}
	if logins := s.logins(ctx, []string{public, private}); len(logins) != 1 || logins[0].host != host {
		t.Fatalf("logins %+v", logins)
	}
}

func fakeTrivy(t *testing.T, cache string) (*trivy, func(string)) {
	dir := t.TempDir()
	stamp := filepath.Join(dir, "updated")
	script := filepath.Join(dir, "trivy")
	body := "#!/bin/sh\necho \"$@\" >> " + filepath.Join(dir, "calls") + "\nmkdir -p " + cache + "/db\nprintf '{\"Version\":2,\"UpdatedAt\":\"%s\",\"NextUpdate\":\"2999-01-01T00:00:00Z\",\"DownloadedAt\":\"2026-10-26T00:00:00Z\"}' \"$(cat " + stamp + ")\" > " + cache + "/db/metadata.json\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	set := func(updated string) {
		if err := os.WriteFile(stamp, []byte(updated), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return &trivy{exec: scriptRunner(script), cache: cache, work: dir}, set
}

func TestRefreshDB(t *testing.T) {
	s := newTestService(t)
	var digest atomic.Value
	digest.Store("sha256:aaa")
	srv, public, _ := registry(t, &digest)
	useRegistry(s, srv)
	down := strings.TrimPrefix(srv.URL, "http://") + "/down/trivy-db:2"
	repos := []string{down, public}
	tr, setUpdated := fakeTrivy(t, filepath.Join(t.TempDir(), "cache"))
	setUpdated("2026-10-26T06:00:00Z")
	ctx, logf := context.Background(), func(string, ...any) {}
	calls := func() int {
		raw, _ := os.ReadFile(filepath.Join(tr.work, "calls"))
		return strings.Count(string(raw), "--download-db-only")
	}

	dbSize = 1 << 50
	if _, _, check := s.refreshDB(ctx, tr, scanState{}, repos, logf); calls() != 0 || !strings.Contains(check.Error, "MB free") {
		t.Fatal(calls(), check)
	}
	dbSize = 0

	meta, d, check := s.refreshDB(ctx, tr, scanState{}, repos, logf)
	if calls() != 1 || d != public+"@sha256:aaa" || meta.UpdatedAt.IsZero() || check.Info != public || check.Error != "" {
		t.Fatalf("first download: calls %d digest %q meta %+v check %+v", calls(), d, meta, check)
	}
	raw, _ := os.ReadFile(filepath.Join(tr.work, "calls"))
	if !strings.Contains(string(raw), "--db-repository "+public+","+down) {
		t.Fatalf("the checked repository must go first: %s", raw)
	}
	st := scanState{DBDigest: d, DBUpdatedAt: meta.UpdatedAt}
	if _, d, _ := s.refreshDB(ctx, tr, st, repos, logf); calls() != 1 || d != "" {
		t.Fatalf("unchanged digest downloaded: calls %d digest %q", calls(), d)
	}

	digest.Store("sha256:bbb")
	setUpdated("2026-10-26T12:00:00Z")
	meta, d, _ = s.refreshDB(ctx, tr, st, repos, logf)
	if calls() != 2 || d != public+"@sha256:bbb" || !meta.UpdatedAt.Equal(time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("new digest: calls %d digest %q meta %+v", calls(), d, meta)
	}

	s.d.Now = func() time.Time { return time.Date(2026, 10, 26, 6, 0, 0, 0, time.UTC) }
	_, d, check = s.refreshDB(ctx, tr, scanState{DBDigest: d}, []string{down}, logf)
	if calls() != 2 || d != "" || check.Error == "" {
		t.Fatalf("a failed check must not download a fresh database: calls %d digest %q check %+v", calls(), d, check)
	}
	s.d.Now = func() time.Time { return time.Date(2026, 10, 26, 13, 0, 0, 0, time.UTC) }
	if _, d, _ := s.refreshDB(ctx, tr, scanState{}, []string{down}, logf); calls() != 3 || d != "" {
		t.Fatalf("a failed check falls back to the trivy schedule after 12 h: calls %d digest %q", calls(), d)
	}

	s.SetKeepDB(true)
	digest.Store("sha256:ccc")
	if meta, d, _ := s.refreshDB(ctx, tr, scanState{}, repos, logf); calls() != 3 || d != "" || meta.UpdatedAt.IsZero() {
		t.Fatalf("dev keep: a present database is updated: calls %d digest %q", calls(), d)
	}
	if err := os.RemoveAll(tr.cache); err != nil {
		t.Fatal(err)
	}
	if _, d, _ := s.refreshDB(ctx, tr, scanState{}, repos, logf); calls() != 4 || d != public+"@sha256:ccc" {
		t.Fatalf("dev keep: a missing database must still download: calls %d digest %q", calls(), d)
	}
}

func TestSources(t *testing.T) {
	s := newTestService(t)
	ctx := context.Background()
	var resched []string
	s.d.Reschedule = func(k string) { resched = append(resched, k) }
	def, err := s.Sources(ctx)
	if err != nil || def.CheckMinutes != 60 || !def.OSV || len(def.DBRepositories) != 2 || s.interval() != time.Hour {
		t.Fatalf("defaults %+v %v", def, err)
	}
	for _, bad := range []VulnSources{
		{CheckMinutes: 30, FullHours: 24, DBRepositories: DefaultDBRepositories},
		{CheckMinutes: 60, FullHours: 6, DBRepositories: DefaultDBRepositories},
		{CheckMinutes: 60, FullHours: 24, DBRepositories: []string{"https://ghcr.io/x:2"}},
		{CheckMinutes: 60, FullHours: 24, DBRepositories: []string{"ghcr.io/aquasecurity/trivy-db"}},
		{CheckMinutes: 60, FullHours: 24, DBRepositories: []string{" "}},
		{CheckMinutes: 60, FullHours: 24, DBRepositories: DefaultDBRepositories, OSVExclude: []string{"[a"}},
	} {
		if _, err := s.SaveSources(ctx, bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	in := VulnSources{CheckMinutes: 15, FullHours: 48, OSV: true, OSVExclude: []string{" @acme/* ", "", "@acme/*"}, DBRepositories: []string{"public.ecr.aws/aquasecurity/trivy-db:2", "registry.local:5000/mirror/trivy-db:2"}}
	if _, err := s.SaveSources(ctx, in); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Sources(ctx)
	if got.CheckMinutes != 15 || got.KEV || len(got.OSVExclude) != 1 || got.OSVExclude[0] != "@acme/*" || s.interval() != 15*time.Minute || len(resched) != 1 {
		t.Fatalf("saved %+v resched %v", got, resched)
	}
	if !osvExcluded("@acme/billing", got.OSVExclude) || osvExcluded("lodash", got.OSVExclude) {
		t.Fatal("exclusion globs")
	}
}

func TestExpireDB(t *testing.T) {
	cache := t.TempDir()
	if err := os.MkdirAll(filepath.Join(cache, "db"), 0o700); err != nil {
		t.Fatal(err)
	}
	raw := `{"Version":2,"NextUpdate":"2999-01-01T00:00:00Z","UpdatedAt":"2026-10-26T06:00:00Z","DownloadedAt":"2999-01-01T00:00:00Z"}`
	if err := os.WriteFile(filepath.Join(cache, "db", "metadata.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	tr := &trivy{cache: cache}
	if err := tr.expireDB(); err != nil {
		t.Fatal(err)
	}
	m, err := tr.dbMeta()
	if err != nil || m.Version != 2 || !m.NextUpdate.Before(time.Now()) || !m.DownloadedAt.Before(time.Now().Add(-time.Hour)) || m.UpdatedAt.Year() != 2026 {
		t.Fatalf("meta %+v %v", m, err)
	}
}

func TestRefreshKEV(t *testing.T) {
	s := newTestService(t)
	var gets, notModified atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gets.Add(1)
		if r.Header.Get("If-None-Match") == `"v1"` {
			notModified.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		_, _ = w.Write([]byte(`{"vulnerabilities":[{"cveID":"CVE-2021-3129","dateAdded":"2021-11-03"}]}`))
	}))
	defer srv.Close()
	now := time.Date(2026, 10, 26, 10, 0, 0, 0, time.UTC)
	s.d.KEVURL, s.d.HTTP, s.d.Now = srv.URL, srv.Client(), func() time.Time { return now }
	logf := func(string, ...any) {}
	if err := s.refreshKEV(context.Background(), time.Hour, logf); err != nil {
		t.Fatal(err)
	}
	if err := s.refreshKEV(context.Background(), time.Hour, logf); err != nil || gets.Load() != 1 {
		t.Fatalf("checked again within the hour: %d %v", gets.Load(), err)
	}
	now = now.Add(kevEvery + time.Minute)
	if err := s.refreshKEV(context.Background(), time.Hour, logf); err != nil || gets.Load() != 2 || notModified.Load() != 1 {
		t.Fatalf("conditional get: gets %d 304s %d %v", gets.Load(), notModified.Load(), err)
	}
	if err := s.intel.load(); err != nil || !s.intel.lookup("CVE-2021-3129").KEV {
		t.Fatalf("kev not loaded: %v", err)
	}
}

func init() { dbSize = 0 }

func TestGateDownloadIsNotRepeatedByScan(t *testing.T) {
	s := newTestService(t)
	useEngine(t, s)
	var digest atomic.Value
	digest.Store("sha256:aaa")
	srv, public, _ := registry(t, &digest)
	useRegistry(s, srv)
	repos := []string{public}
	tr, setUpdated := fakeTrivy(t, filepath.Join(t.TempDir(), "cache"))
	setUpdated("2026-10-26T06:00:00Z")
	ctx, logf := context.Background(), func(string, ...any) {}
	calls := func() int {
		raw, _ := os.ReadFile(filepath.Join(tr.work, "calls"))
		return strings.Count(string(raw), "--download-db-only")
	}
	recorded := func() string {
		st, err := s.state(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return st.DBDigest
	}

	if err := s.ensureDB(ctx, tr, repos, logf); err != nil || calls() != 1 || recorded() != public+"@sha256:aaa" {
		t.Fatalf("gate download: %v calls %d digest %q", err, calls(), recorded())
	}
	if err := s.ensureDB(ctx, tr, repos, logf); err != nil || calls() != 1 {
		t.Fatalf("a present database was downloaded again: %v calls %d", err, calls())
	}
	if _, d, _ := s.refreshDB(ctx, tr, scanState{}, repos, logf); calls() != 1 || d != "" {
		t.Fatalf("the scan downloaded the database the gate just fetched: calls %d digest %q", calls(), d)
	}
	digest.Store("sha256:bbb")
	setUpdated("2026-10-26T12:00:00Z")
	if _, d, _ := s.refreshDB(ctx, tr, scanState{}, repos, logf); calls() != 2 || d != public+"@sha256:bbb" {
		t.Fatalf("a new digest after the gate download: calls %d digest %q", calls(), d)
	}
	if err := s.editState(ctx, func(st *scanState) { st.DBDigest = public + "@sha256:bbb" }); err != nil {
		t.Fatal(err)
	}
	if _, d, _ := s.refreshDB(ctx, tr, scanState{DBDigest: "stale"}, repos, logf); calls() != 2 || d != "" {
		t.Fatalf("the stored digest must win over the scan's snapshot: calls %d digest %q", calls(), d)
	}
}
