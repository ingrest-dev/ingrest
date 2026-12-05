package vulns

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/sites"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type countingTransport struct{ n atomic.Int64 }

func (c *countingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	c.n.Add(1)
	return nil, errors.New("no network in this test")
}

type life struct {
	s           *Service
	fs          *fakeSites
	now         *time.Time
	net         *countingTransport
	ctr         []string
	dropped     []string
	offWhileOff []string
	trivy       atomic.Int64
}

type tb interface {
	Helper()
	Fatal(args ...any)
	Fatalf(format string, args ...any)
}

func lifeService(t *testing.T) *life {
	t.Helper()
	now := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	l := &life{now: &now, net: &countingTransport{}}
	l.s, l.fs = newRespondService(t, l.now, []sites.Site{{ID: "s1", Name: "shop"}})
	l.wire()
	return l
}

func (l *life) wire() {
	s := l.s
	s.d.HTTP = &http.Client{Transport: l.net}
	s.d.ContainerAction = func(_ context.Context, _, name, action string) error {
		l.ctr = append(l.ctr, name+":"+action)
		return nil
	}
	setMaint := s.d.SetMaintenance
	s.d.SetMaintenance = func(ctx context.Context, id string, on bool, actor string) (bool, error) {
		if src, err := s.Sources(ctx); !on && (err != nil || !src.active()) {
			l.offWhileOff = append(l.offWhileOff, id)
		}
		return setMaint(ctx, id, on, actor)
	}
	s.d.DropImage = func(_ context.Context, ref string) (bool, error) {
		l.dropped = append(l.dropped, ref)
		return true, nil
	}
	s.runner = func(context.Context, trivyCall) (int, []byte, error) {
		l.trivy.Add(1)
		return 1, nil, errors.New("trivy must not run")
	}
}

func lifePolicies() VulnResponseSettings {
	set := quarantinePolicy()
	set.Policies = append(set.Policies,
		VulnPolicy{Name: "KEV", Enabled: true, MinSeverity: "high", Signals: VulnSignals{KEV: true}, Roles: []string{RoleRuntime}, Exposure: "any", Action: ActionNotify},
		VulnPolicy{Name: "EPSS", Enabled: true, MinSeverity: "high", Signals: VulnSignals{EPSS: 0.5}, Roles: []string{RoleRuntime}, Exposure: "any", Action: ActionNotify},
	)
	return set
}

func high(id string) vulnRec {
	return vulnRec{VulnerabilityID: id, PkgName: "lodash", InstalledVersion: "4.17.15", Severity: "HIGH", PkgIdentifier: identifier{UID: "u1"}}
}

func writeIntel(t tb, s *Service) {
	t.Helper()
	if err := os.MkdirAll(s.intel.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	kev := `{"vulnerabilities":[{"cveID":"CVE-2026-0004","dateAdded":"2026-11-01"}]}`
	epss, _ := json.Marshal(epssCache{FetchedAt: time.Now(), Scores: map[string]epssEntry{"CVE-2026-0005": {Score: 0.9, Pct: 0.99}}, Checked: []string{"CVE-2026-0005"}})
	for name, body := range map[string][]byte{kevFile: []byte(kev), kevMetaFile: []byte(`{}`), epssFile: epss} {
		if err := os.WriteFile(filepath.Join(s.intel.dir, name), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.intel.load(); err != nil {
		t.Fatal(err)
	}
}

func installDB(t tb, s *Service) {
	t.Helper()
	if err := os.MkdirAll(s.dir("cache", "db"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.dir("cache", "db", "metadata.json"), []byte(`{"UpdatedAt":"2026-10-31T00:00:00Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

func seedFindings(t tb, s *Service, now time.Time) {
	t.Helper()
	ctx := context.Background()
	src, err := s.Sources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	web := target{key: "ctr:docker:web", kind: KindContainer, name: "web", runtime: "docker", sites: []VulnSiteRef{{ID: "s1", Name: "shop"}}, exposed: true}
	api := target{key: "ctr:docker:api", kind: KindContainer, name: "api", runtime: "docker", sites: []VulnSiteRef{}}
	if src.Engine == EngineTrivy {
		if _, err := s.merge(ctx, web, lockReport(critical("CVE-2026-0001", now))); err != nil {
			t.Fatal(err)
		}
		if _, err := s.merge(ctx, api, lockReport(high("CVE-2026-0004"), high("CVE-2026-0005"))); err != nil {
			t.Fatal(err)
		}
		if src.Host {
			if _, err := s.merge(ctx, hostTarget(testHost()), lockReport(critical("CVE-2026-0002", now))); err != nil {
				t.Fatal(err)
			}
		}
	} else if err := s.saveTarget(ctx, web, lockReport(), nil); err != nil {
		t.Fatal(err)
	}
	if src.OSV {
		row, err := s.d.Store.Q.GetVulnTargetByKey(ctx, db.GetVulnTargetByKeyParams{NodeID: store.LocalNode, Key: web.key})
		if err != nil {
			t.Fatal(err)
		}
		f := db.VulnFinding{
			VulnID: "CVE-2026-0003", Source: SourceOSV, Pkg: "minimist", Version: "1.2.0", PkgPath: "package-lock.json", Ecosystem: "npm", Class: "lang-pkgs",
			Role: RoleRuntime, Severity: "critical", Published: sql.NullTime{Time: now, Valid: true},
		}
		err = s.d.Store.Tx(ctx, func(q *db.Queries) error {
			return applyFindings(ctx, q, row.ID, map[string]db.VulnFinding{findingKey(f.VulnID, f.Pkg, f.Version, f.PkgPath): f}, SourceOSV, false)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if src.KEV && src.EPSS {
		writeIntel(t, s)
	}
}

type lifeSnap struct {
	Engine   string
	Disabled bool
	Trivy    int
	OSV      int
	Targets  int
	Host     bool
	KEV      bool
	EPSS     bool
	DB       bool
	Live     string
	Maint    bool
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func snapLife(t tb, l *life) lifeSnap {
	t.Helper()
	ctx := context.Background()
	s := l.s
	src, err := s.Sources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	out := lifeSnap{Engine: src.Engine, Disabled: src.Disabled, Maint: l.fs.maint["s1"]}
	rows, err := s.d.Store.Q.ListVulnFindings(ctx, db.ListVulnFindingsParams{NodeID: store.LocalNode, Statuses: []string{StatusOpen}})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		switch r.Source {
		case SourceTrivy:
			out.Trivy++
		case SourceOSV:
			out.OSV++
		}
	}
	targets, err := s.d.Store.Q.ListVulnTargets(ctx, store.LocalNode)
	if err != nil {
		t.Fatal(err)
	}
	out.Targets = len(targets)
	out.Host = slices.ContainsFunc(targets, func(r db.VulnTarget) bool { return r.Key == hostKey })
	out.KEV = exists(filepath.Join(s.intel.dir, kevFile))
	out.EPSS = exists(filepath.Join(s.intel.dir, epssFile))
	out.DB = exists(s.dir("cache", "db", "metadata.json"))
	live, err := s.Responses(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, v := range live {
		names = append(names, v.Kind+":"+v.State+":"+v.SubjectName)
	}
	slices.Sort(names)
	out.Live = strings.Join(names, " ")
	return out
}

func checkLife(t tb, l *life) {
	t.Helper()
	ctx := context.Background()
	s := l.s
	src, err := s.Sources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Respond(ctx); err != nil {
		t.Fatal(err)
	}
	got := snapLife(t, l)
	if src.Engine != EngineTrivy && (got.Trivy > 0 || got.DB) {
		t.Fatalf("engine %q keeps Trivy data: %+v", src.Engine, got)
	}
	if !src.OSV && got.OSV > 0 {
		t.Fatalf("OSV off keeps OSV findings: %+v", got)
	}
	if !src.Host && got.Host {
		t.Fatalf("host scan off keeps the host target: %+v", got)
	}
	if !src.KEV && got.KEV || !src.EPSS && got.EPSS {
		t.Fatalf("intel switched off keeps its file: %+v", got)
	}
	advs, err := s.Advisories(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	open := map[string]bool{}
	for _, a := range advs {
		open[a.ID] = true
		if !src.KEV && a.Intel.KEV || !src.EPSS && a.Intel.EPSS > 0 {
			t.Fatalf("advisory %s keeps intel of a source that is off: %+v", a.ID, a.Intel)
		}
	}
	live, err := s.Responses(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range live {
		if v.State == StateActive {
			continue
		}
		if !src.active() {
			t.Fatalf("the scanner is off but a %s %s response stays live: %s", v.State, v.Kind, got.Live)
		}
		if !slices.ContainsFunc(v.Vulns, func(id string) bool { return open[id] }) {
			t.Fatalf("live response %s %s has no open finding behind it: %v", v.Kind, v.SubjectName, v.Vulns)
		}
	}
	if len(l.offWhileOff) > 0 {
		t.Fatalf("a site left maintenance while the scanner was off: %v", l.offWhileOff)
	}
	if n := l.trivy.Load(); n > 0 {
		t.Fatalf("Trivy ran %d times", n)
	}
}

func graceEnds(t tb, l *life) {
	t.Helper()
	for range 2 {
		if err := l.s.Respond(context.Background()); err != nil {
			t.Fatal(err)
		}
		*l.now = l.now.Add(16 * time.Minute)
	}
	if err := l.s.Respond(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func saveEdit(t tb, s *Service, edit func(*VulnSources)) {
	t.Helper()
	v, err := s.SourcesView(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	form := v.VulnSources
	form.OSVExclude, form.DBRepositories = slices.Clone(form.OSVExclude), slices.Clone(form.DBRepositories)
	edit(&form)
	if _, err := s.SaveSources(context.Background(), form); err != nil {
		t.Fatal(err)
	}
}

func TestScannerEditSequence(t *testing.T) {
	l := lifeService(t)
	s := l.s
	ctx := t.Context()
	if _, err := s.SaveResponse(ctx, lifePolicies()); err != nil {
		t.Fatal(err)
	}
	installDB(t, s)
	saveEdit(t, s, func(v *VulnSources) { v.Engine, v.Host, v.OSV, v.KEV, v.EPSS = EngineTrivy, true, true, true, true })
	seedFindings(t, s, *l.now)

	var purge *VulnPurge
	steps := []struct {
		name string
		edit func(*VulnSources)
		act  func(t *testing.T)
		want lifeSnap
	}{
		{name: "trivy with every source", want: lifeSnap{
			Engine: "trivy", Trivy: 4, OSV: 1, Targets: 3, Host: true, KEV: true, EPSS: true, DB: true,
			Live: "notify:open:api notify:open:node1 quarantine:pending:shop",
		}},
		{name: "grace ends", act: func(*testing.T) { *l.now = l.now.Add(16 * time.Minute) }, want: lifeSnap{
			Engine: "trivy", Trivy: 4, OSV: 1, Targets: 3, Host: true, KEV: true, EPSS: true, DB: true,
			Live: "notify:open:api notify:open:node1 quarantine:active:shop", Maint: true,
		}},
		{name: "cron paused, host scan off", edit: func(v *VulnSources) { v.Host = false }, want: lifeSnap{
			Engine: "trivy", Trivy: 3, OSV: 1, Targets: 2, KEV: true, EPSS: true, DB: true,
			Live: "notify:open:api quarantine:active:shop", Maint: true,
		}},
		{name: "osv off", edit: func(v *VulnSources) { v.OSV = false }, want: lifeSnap{
			Engine: "trivy", Trivy: 3, Targets: 2, KEV: true, EPSS: true, DB: true,
			Live: "notify:open:api quarantine:active:shop", Maint: true,
		}},
		{name: "kev off", edit: func(v *VulnSources) { v.KEV = false }, want: lifeSnap{
			Engine: "trivy", Trivy: 3, Targets: 2, EPSS: true, DB: true,
			Live: "notify:open:api quarantine:active:shop", Maint: true,
		}},
		{name: "epss off", edit: func(v *VulnSources) { v.EPSS = false }, want: lifeSnap{
			Engine: "trivy", Trivy: 3, Targets: 2, DB: true,
			Live: "quarantine:active:shop", Maint: true,
		}},
		{name: "scanner off", edit: func(v *VulnSources) { v.Disabled = true }, act: func(t *testing.T) {
			if err := s.Scan(ctx, true, func(string, ...any) {}); !errors.Is(err, ErrDisabled) {
				t.Fatalf("scan while off: %v", err)
			}
			if err := s.Task().Run(ctx, false); err != nil {
				t.Fatalf("background task while off: %v", err)
			}
			var fe *fielderr.Error
			if _, err := s.StartScan(ctx, "admin"); !errors.As(err, &fe) || fe.Field != "disabled" {
				t.Fatalf("manual scan while off: %v", err)
			}
		}, want: lifeSnap{Engine: "trivy", Disabled: true, Trivy: 3, Targets: 2, DB: true, Live: "quarantine:active:shop", Maint: true}},
		{name: "scanner on again", edit: func(v *VulnSources) { v.Disabled = false }, want: lifeSnap{
			Engine: "trivy", Trivy: 3, Targets: 2, DB: true,
			Live: "quarantine:active:shop", Maint: true,
		}},
		{name: "scanner off again", edit: func(v *VulnSources) { v.Disabled = true }, want: lifeSnap{
			Engine: "trivy", Disabled: true, Trivy: 3, Targets: 2, DB: true, Live: "quarantine:active:shop", Maint: true,
		}},
		{name: "engine osv while off", edit: func(v *VulnSources) { v.Engine = EngineOSV }, want: lifeSnap{
			Engine: "osv", Disabled: true, Targets: 2, Live: "quarantine:active:shop", Maint: true,
		}},
		{name: "purge dry run", act: func(t *testing.T) {
			p, err := s.PurgeData(ctx, true)
			if err != nil || p.Targets != 2 || p.Findings != 0 || p.Responses != 3 || len(p.Kept) != 1 || len(p.Images) == 0 || len(l.dropped) > 0 {
				t.Fatalf("dry run %+v %v dropped %v", p, err, l.dropped)
			}
		}, want: lifeSnap{Engine: "osv", Disabled: true, Targets: 2, Live: "quarantine:active:shop", Maint: true}},
		{name: "purge", act: func(t *testing.T) {
			var err error
			if purge, err = s.PurgeData(ctx, false); err != nil {
				t.Fatal(err)
			}
		}, want: lifeSnap{Maint: true}},
		{name: "trivy chosen again", edit: func(v *VulnSources) { v.Engine = EngineTrivy }, want: lifeSnap{Engine: "trivy", Maint: true}},
	}
	for _, st := range steps {
		if st.edit != nil {
			saveEdit(t, s, st.edit)
		}
		if st.act != nil {
			st.act(t)
		}
		checkLife(t, l)
		if got := snapLife(t, l); got != st.want {
			t.Fatalf("%s:\n got %+v\nwant %+v", st.name, got, st.want)
		}
	}
	if !slices.Equal(l.dropped, trivyRefs()) || !slices.Equal(purge.Images, trivyRefs()) {
		t.Fatalf("images dropped %v, reported %v", l.dropped, purge.Images)
	}
	if exists(s.dir("reports")) || exists(s.intel.dir) {
		t.Fatal("purge left files behind")
	}
	set, err := s.Response(ctx)
	if err != nil || len(set.Policies) != 3 {
		t.Fatalf("purge must keep policies: %+v %v", set, err)
	}
	if l.net.n.Load() != 0 {
		t.Fatalf("%d network calls", l.net.n.Load())
	}
}

func activeOf(t *testing.T, s *Service, kind string) VulnResponse {
	t.Helper()
	live := slices.DeleteFunc(liveResponses(t, s), func(v VulnResponse) bool { return v.Kind != kind })
	if len(live) != 1 || live[0].State != StateActive {
		t.Fatalf("one active %s expected: %+v", kind, live)
	}
	return live[0]
}

func responseByID(t *testing.T, s *Service, id string) VulnResponse {
	t.Helper()
	all, err := s.Responses(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(all, func(v VulnResponse) bool { return v.ID == id })
	if i < 0 {
		t.Fatalf("response %s is gone", id)
	}
	return all[i]
}

func TestDisableKeepsQuarantineAndStop(t *testing.T) {
	for _, action := range []string{ActionQuarantine, ActionStop} {
		t.Run(action, func(t *testing.T) {
			l := lifeService(t)
			s := l.s
			ctx := t.Context()
			set := quarantinePolicy()
			set.Policies[0].Action = action
			if _, err := s.SaveResponse(ctx, set); err != nil {
				t.Fatal(err)
			}
			seedFindings(t, s, *l.now)
			graceEnds(t, l)
			id := activeOf(t, s, action).ID
			saveEdit(t, s, func(v *VulnSources) { v.Disabled = true })
			graceEnds(t, l)
			if got := activeOf(t, s, action); got.ID != id {
				t.Fatalf("the action in force must stay the same response: %+v", got)
			}
			if slices.Contains(l.fs.calls, "s1:off") || slices.Contains(l.ctr, "web:start") {
				t.Fatalf("turning off undid the action: sites %v containers %v", l.fs.calls, l.ctr)
			}
			p, err := s.PurgeData(ctx, true)
			if err != nil || len(p.Kept) != 1 {
				t.Fatalf("the purge lists the action in force: %+v %v", p, err)
			}
			v, err := s.Control(ctx, id, "restore", 0, "admin")
			if err != nil || v.State != StateRestored {
				t.Fatalf("restore while off: %+v %v", v, err)
			}
			if action == ActionQuarantine && l.fs.maint["s1"] || action == ActionStop && !slices.Contains(l.ctr, "web:start") {
				t.Fatalf("restore did nothing: sites %v containers %v", l.fs.calls, l.ctr)
			}
		})
	}
}

func TestQuarantineSurvivesOffAndOn(t *testing.T) {
	l := lifeService(t)
	s := l.s
	ctx := t.Context()
	if _, err := s.SaveResponse(ctx, quarantinePolicy()); err != nil {
		t.Fatal(err)
	}
	seedFindings(t, s, *l.now)
	graceEnds(t, l)
	id := activeOf(t, s, ActionQuarantine).ID
	saveEdit(t, s, func(v *VulnSources) { v.Disabled = true })
	saveEdit(t, s, func(v *VulnSources) { v.Disabled = false })
	graceEnds(t, l)
	if got := activeOf(t, s, ActionQuarantine); got.ID != id {
		t.Fatalf("a second quarantine replaced the first: %+v", got)
	}

	saveEdit(t, s, func(v *VulnSources) { v.Disabled = true })
	saveEdit(t, s, func(v *VulnSources) { v.Engine, v.OSVExclude = EngineOSV, []string{"minimist"} })
	if err := s.Respond(ctx); err != nil {
		t.Fatal(err)
	}
	if got := activeOf(t, s, ActionQuarantine); got.ID != id || !l.fs.maint["s1"] || len(l.offWhileOff) > 0 {
		t.Fatalf("auto restore ran while the scanner was off: %+v %v", got, l.fs.calls)
	}
	saveEdit(t, s, func(v *VulnSources) { v.Disabled = false })
	if err := s.Respond(ctx); err != nil {
		t.Fatal(err)
	}
	if got := activeOf(t, s, ActionQuarantine); got.ID != id || !l.fs.maint["s1"] {
		t.Fatalf("auto restore ran before the new engine scanned: %+v %v", got, l.fs.calls)
	}

	early := l.now.Add(-time.Minute)
	scanDone(t, s, early, false)
	scanDone(t, s, early, true)
	if err := s.Respond(ctx); err != nil || responseByID(t, s, id).State != StateActive {
		t.Fatalf("a scan started before the engine change lifted the quarantine: %v", err)
	}
	scanDone(t, s, *l.now, false)
	if err := s.Respond(ctx); err != nil || responseByID(t, s, id).State != StateActive {
		t.Fatalf("a partial scan lifted the quarantine: %v", err)
	}
	scanDone(t, s, *l.now, true)
	if err := s.Respond(ctx); err != nil {
		t.Fatal(err)
	}
	if got := responseByID(t, s, id); got.State != StateRestored || l.fs.maint["s1"] {
		t.Fatalf("auto restore must resume after a full scan: %+v %v", got, l.fs.calls)
	}
}

func scanDone(t *testing.T, s *Service, start time.Time, full bool) {
	t.Helper()
	if err := s.editState(t.Context(), func(st *scanState) { s.scanDone(st, start, scanRun{full: full}, nil) }); err != nil {
		t.Fatal(err)
	}
}

func TestSourceEditsForceAFullScan(t *testing.T) {
	l := lifeService(t)
	s := l.s
	ctx := t.Context()
	scanDone(t, s, *l.now, true)
	for _, c := range []struct {
		name  string
		edit  func(*VulnSources)
		stale bool
	}{
		{"schedule", func(v *VulnSources) { v.CheckMinutes = 15 }, false},
		{"off", func(v *VulnSources) { v.Disabled = true }, false},
		{"on", func(v *VulnSources) { v.Disabled = false }, false},
		{"osv exclude", func(v *VulnSources) { v.OSVExclude = []string{"left-*"} }, true},
		{"host", func(v *VulnSources) { v.Host = false }, true},
		{"kev", func(v *VulnSources) { v.KEV = false }, true},
		{"engine", func(v *VulnSources) { v.Engine = EngineOSV }, true},
	} {
		saveEdit(t, s, c.edit)
		st, err := s.state(ctx)
		if err != nil || (st.StaleSince != nil) != c.stale {
			t.Fatalf("%s: stale since %v, want stale %v (%v)", c.name, st.StaleSince, c.stale, err)
		}
		if c.stale {
			scanDone(t, s, *l.now, true)
		}
	}
}

func TestPurgeListsKeptActions(t *testing.T) {
	l := lifeService(t)
	s := l.s
	ctx := t.Context()
	if _, err := s.SaveResponse(ctx, quarantinePolicy()); err != nil {
		t.Fatal(err)
	}
	seedFindings(t, s, *l.now)
	graceEnds(t, l)
	p, err := s.PurgeData(ctx, true)
	if err != nil || len(p.Kept) != 1 || p.Kept[0] != (VulnPurgeKept{Kind: ActionQuarantine, Name: "shop"}) {
		t.Fatalf("dry run kept %+v %v", p, err)
	}
	s.mu.Lock()
	s.jobID = "j1"
	s.mu.Unlock()
	if _, err := s.PurgeData(ctx, false); !errors.Is(err, ErrBusy) {
		t.Fatalf("purge during a scan: %v", err)
	}
	s.mu.Lock()
	s.jobID = ""
	s.mu.Unlock()
	if _, err := s.PurgeData(ctx, false); err != nil {
		t.Fatal(err)
	}
	if !l.fs.maint["s1"] || slices.Contains(l.fs.calls, "s1:off") {
		t.Fatalf("purge touched the site: %v", l.fs.calls)
	}
	src, err := s.Sources(ctx)
	if err != nil || src.Engine != "" {
		t.Fatalf("engine after purge %q %v", src.Engine, err)
	}
	if err := s.Task().Run(ctx, false); err != nil || l.net.n.Load() != 0 || l.trivy.Load() != 0 {
		t.Fatalf("background task after purge: %v, %d requests, %d trivy runs", err, l.net.n.Load(), l.trivy.Load())
	}
}

func TestScannerOffSkipsImageChecks(t *testing.T) {
	for _, edit := range []func(*VulnSources){
		func(v *VulnSources) { v.Disabled = true },
		func(v *VulnSources) { v.Engine = "" },
	} {
		l := lifeService(t)
		s := l.s
		ctx := t.Context()
		if _, err := s.SaveImageSettings(ctx, VulnImageSettings{Gate: VulnGate{Mode: GateBlock, MinSeverity: "high"}}); err != nil {
			t.Fatal(err)
		}
		src, err := s.storedSources(ctx)
		if err != nil {
			t.Fatal(err)
		}
		edit(&src)
		if err := store.SaveJSON(ctx, s.d.Store.Q, sourcesKey, src); err != nil {
			t.Fatal(err)
		}
		if err := s.CheckImage(ctx, func(string, ...any) {}, "docker", "nginx:1", "site shop"); err != nil {
			t.Fatalf("a blocking gate with the scanner off must let the image start: %v", err)
		}
		if _, err := s.Fixable(ctx, func(string, ...any) {}, "docker", "nginx:1"); !errors.Is(err, ErrDisabled) {
			t.Fatalf("fixable with the scanner off: %v", err)
		}
		if l.trivy.Load() != 0 || exists(s.dir("cache", "db")) || l.net.n.Load() != 0 {
			t.Fatal("the image check ran or downloaded")
		}
	}
}

func TestSaveDuringScanAppliesAfter(t *testing.T) {
	l := lifeService(t)
	s := l.s
	ctx := t.Context()
	installDB(t, s)
	saveEdit(t, s, func(v *VulnSources) { v.OSV, v.Host = true, true })
	seedFindings(t, s, *l.now)
	s.scanMu.Lock()
	saveEdit(t, s, func(v *VulnSources) { v.OSV, v.Host = false, false })
	if got := snapLife(t, l); got.OSV != 1 || !got.Host {
		t.Fatalf("a running scan owns the data until it ends: %+v", got)
	}
	s.unlockScan(ctx)
	if got := snapLife(t, l); got.OSV != 0 || got.Host {
		t.Fatalf("the saved sources apply when the scan ends: %+v", got)
	}
}

func TestSourcesRandomEdits(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		l := lifeService(t)
		s := l.s
		ctx := context.Background()
		if _, err := s.SaveResponse(ctx, lifePolicies()); err != nil {
			rt.Fatal(err)
		}
		rt.Repeat(map[string]func(*rapid.T){
			"toggle": func(rt *rapid.T) {
				field := rapid.SampledFrom([]string{"host", "osv", "kev", "epss", "disabled"}).Draw(rt, "field")
				saveEdit(rt, s, func(v *VulnSources) {
					switch field {
					case "host":
						v.Host = !v.Host
					case "osv":
						v.OSV = !v.OSV
					case "kev":
						v.KEV = !v.KEV
					case "epss":
						v.EPSS = !v.EPSS
					case "disabled":
						v.Disabled = !v.Disabled
					}
				})
			},
			"engine": func(rt *rapid.T) {
				engine := rapid.SampledFrom([]string{EngineTrivy, EngineOSV}).Draw(rt, "engine")
				if engine == EngineTrivy {
					installDB(rt, s)
				}
				saveEdit(rt, s, func(v *VulnSources) { v.Engine = engine })
			},
			"scan": func(rt *rapid.T) {
				src, err := s.Sources(ctx)
				if err != nil {
					rt.Fatal(err)
				}
				if !src.active() {
					return
				}
				if err := s.reconcile(ctx); err != nil {
					rt.Fatal(err)
				}
				seedFindings(rt, s, *l.now)
			},
			"time": func(rt *rapid.T) {
				*l.now = l.now.Add(time.Duration(rapid.IntRange(1, 30).Draw(rt, "minutes")) * time.Minute)
				if err := s.Respond(ctx); err != nil {
					rt.Fatal(err)
				}
			},
			"purge": func(rt *rapid.T) {
				dry := rapid.Bool().Draw(rt, "dry")
				before := snapLife(rt, l)
				if _, err := s.PurgeData(ctx, dry); err != nil {
					rt.Fatal(err)
				}
				after := snapLife(rt, l)
				if dry && after != before {
					rt.Fatalf("dry run changed state: %+v -> %+v", before, after)
				}
				if !dry && (after != lifeSnap{Maint: after.Maint}) {
					rt.Fatalf("purge left data: %+v", after)
				}
			},
			"": func(rt *rapid.T) { checkLife(rt, l) },
		})
	})
}

func TestGateDoesNotBringTheDatabaseBack(t *testing.T) {
	l := lifeService(t)
	s := l.s
	ctx := t.Context()
	if _, err := s.PurgeData(ctx, false); err != nil {
		t.Fatal(err)
	}
	tr, err := s.trivy(false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ensureDB(ctx, tr, DefaultDBRepositories, func(string, ...any) {}); !errors.Is(err, ErrDisabled) {
		t.Fatalf("a gate check after a purge: %v", err)
	}
	if src, err := s.Sources(ctx); err != nil || src.Engine != "" || l.trivy.Load() != 0 || l.net.n.Load() != 0 {
		t.Fatalf("engine %q, %d trivy runs, %d requests, %v", src.Engine, l.trivy.Load(), l.net.n.Load(), err)
	}
}
