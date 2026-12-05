package vulns

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/sites"
	"github.com/ingrest-dev/ingrest/internal/store"
)

type fakeSites struct {
	maint map[string]bool
	calls []string
}

func newRespondService(t *testing.T, now *time.Time, list []sites.Site) (*Service, *fakeSites) {
	t.Helper()
	s := newTestService(t)
	useEngine(t, s)
	fs := &fakeSites{maint: map[string]bool{}}
	s.d.Now = func() time.Time { return *now }
	s.d.Sites = func(context.Context) ([]sites.Site, error) { return list, nil }
	s.d.SetMaintenance = func(_ context.Context, id string, on bool, _ string) (bool, error) {
		prev := fs.maint[id]
		fs.maint[id] = on
		state := "off"
		if on {
			state = "on"
		}
		fs.calls = append(fs.calls, id+":"+state)
		return prev, nil
	}
	return s, fs
}

func useEngine(t *testing.T, s *Service) {
	t.Helper()
	src := DefaultSources()
	src.Engine, src.Host = EngineTrivy, true
	if err := store.SaveJSON(t.Context(), s.d.Store.Q, sourcesKey, src); err != nil {
		t.Fatal(err)
	}
}

func quarantinePolicy() VulnResponseSettings {
	return VulnResponseSettings{MaxSites: 3, Policies: []VulnPolicy{{
		Name: "Critical", Enabled: true, MinSeverity: "critical", Signals: VulnSignals{NewHours: 48}, Roles: []string{RoleRuntime},
		Exposure: "public", Action: ActionQuarantine, GraceMinutes: 15, AutoRestore: true,
	}}}
}

func critical(id string, published time.Time) vulnRec {
	return vulnRec{VulnerabilityID: id, PkgName: "lodash", InstalledVersion: "4.17.15", Severity: "CRITICAL", PkgIdentifier: identifier{UID: "u1"}, PublishedDate: &published}
}

func liveResponses(t *testing.T, s *Service) []VulnResponse {
	t.Helper()
	list, err := s.Responses(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func TestRespondQuarantineLifecycle(t *testing.T) {
	now := time.Date(2026, 10, 24, 3, 0, 0, 0, time.UTC)
	s, fs := newRespondService(t, &now, []sites.Site{{ID: "s1", Name: "shop"}})
	ctx := t.Context()
	for n, ok := range map[int]bool{80: true, 81: false} {
		named := quarantinePolicy()
		named.Policies[0].Name = strings.Repeat("ш", n)
		if _, err := s.SaveResponse(ctx, named); (err == nil) != ok {
			t.Fatalf("a %d-letter policy name: %v", n, err)
		}
	}
	if _, err := s.SaveResponse(ctx, quarantinePolicy()); err != nil {
		t.Fatal(err)
	}
	tg := target{key: "ctr:docker:web", kind: KindContainer, name: "web", sites: []VulnSiteRef{{ID: "s1", Name: "shop"}}, exposed: true}
	devOnly := vMinimist
	devOnly.PublishedDate = &now
	if _, err := s.merge(ctx, tg, lockReport(devOnly)); err != nil {
		t.Fatal(err)
	}
	if err := s.Respond(ctx); err != nil {
		t.Fatal(err)
	}
	if got := liveResponses(t, s); len(got) != 0 {
		t.Fatalf("a critical development dependency must not trigger a response: %+v", got)
	}
	old := critical("CVE-2020-0001", now.Add(-30*24*time.Hour))
	if _, err := s.merge(ctx, tg, lockReport(devOnly, old)); err != nil {
		t.Fatal(err)
	}
	if err := s.Respond(ctx); err != nil {
		t.Fatal(err)
	}
	if got := liveResponses(t, s); len(got) != 0 {
		t.Fatalf("an old critical advisory without signals must not match: %+v", got)
	}
	if _, err := s.merge(ctx, tg, lockReport(devOnly, old, critical("CVE-2026-9999", now.Add(-time.Hour)))); err != nil {
		t.Fatal(err)
	}
	if err := s.Respond(ctx); err != nil {
		t.Fatal(err)
	}
	got := liveResponses(t, s)
	if len(got) != 1 || got[0].Kind != ActionQuarantine || got[0].State != StatePending || got[0].SubjectID != "s1" || got[0].DueAt == nil || !got[0].DueAt.Equal(now.Add(15*time.Minute)) {
		t.Fatalf("pending quarantine expected: %+v", got)
	}
	if len(got[0].Vulns) != 1 || got[0].Vulns[0] != "CVE-2026-9999" {
		t.Fatalf("vulns %v", got[0].Vulns)
	}
	if len(fs.calls) != 0 {
		t.Fatalf("nothing happens during the grace period: %v", fs.calls)
	}
	now = now.Add(16 * time.Minute)
	if err := s.Respond(ctx); err != nil {
		t.Fatal(err)
	}
	if got := liveResponses(t, s); len(got) != 1 || got[0].State != StateActive || !fs.maint["s1"] {
		t.Fatalf("quarantine expected after the grace period: %+v %v", got, fs.calls)
	}
	if _, err := s.merge(ctx, tg, lockReport(devOnly, old)); err != nil {
		t.Fatal(err)
	}
	if err := s.Respond(ctx); err != nil {
		t.Fatal(err)
	}
	if got := liveResponses(t, s); len(got) != 0 || fs.maint["s1"] {
		t.Fatalf("auto restore expected: %+v %v", got, fs.calls)
	}
}

func TestRespondPrivateCapAndSuppression(t *testing.T) {
	now := time.Date(2026, 10, 24, 3, 0, 0, 0, time.UTC)
	list := []sites.Site{{ID: "s1", Name: "a"}, {ID: "s2", Name: "b"}, {ID: "s3", Name: "c", Spec: sites.Spec{Private: "tailscale0"}}}
	s, fs := newRespondService(t, &now, list)
	ctx := t.Context()
	set := quarantinePolicy()
	set.MaxSites = 1
	if _, err := s.SaveResponse(ctx, set); err != nil {
		t.Fatal(err)
	}
	tg := target{key: "ctr:docker:web", kind: KindContainer, name: "web", sites: []VulnSiteRef{{ID: "s1", Name: "a"}, {ID: "s2", Name: "b"}, {ID: "s3", Name: "c"}}, exposed: true}
	if _, err := s.merge(ctx, tg, lockReport(critical("CVE-2026-9999", now))); err != nil {
		t.Fatal(err)
	}
	if err := s.Respond(ctx); err != nil {
		t.Fatal(err)
	}
	states := map[string]string{}
	var pending string
	for _, v := range liveResponses(t, s) {
		states[v.SubjectID] = v.State
		if v.State == StatePending {
			pending = v.ID
		}
	}
	if len(states) != 2 || states["s1"] != StatePending || states["s2"] != StateSkipped || states["s3"] != "" {
		t.Fatalf("one pending, one skipped, private site untouched: %v", states)
	}
	if _, err := s.Control(ctx, pending, "cancel", 0, "admin"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	if err := s.Respond(ctx); err != nil {
		t.Fatal(err)
	}
	for _, v := range liveResponses(t, s) {
		if v.SubjectID == "s1" {
			t.Fatalf("a canceled quarantine must not come back for the same advisories: %+v", v)
		}
	}
	if len(fs.calls) != 0 {
		t.Fatalf("no site may be touched: %v", fs.calls)
	}
	if _, err := s.Control(ctx, pending, "act", 0, "admin"); err == nil {
		t.Fatal("a canceled response cannot act")
	}
}

func TestIgnoreHidesFinding(t *testing.T) {
	now := time.Date(2026, 10, 24, 3, 0, 0, 0, time.UTC)
	s, _ := newRespondService(t, &now, []sites.Site{{ID: "s1", Name: "shop"}})
	ctx := t.Context()
	tg := target{key: "ctr:docker:web", kind: KindContainer, name: "web"}
	if _, err := s.merge(ctx, tg, lockReport(vLodash)); err != nil {
		t.Fatal(err)
	}
	ig, err := s.AddIgnore(ctx, VulnIgnoreInput{VulnID: "CVE-2021-23337", Reason: "not reachable"}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if st := statuses(t, s); st["CVE-2021-23337"] != StatusIgnored {
		t.Fatalf("ignored expected: %v", st)
	}
	if _, err := s.merge(ctx, tg, lockReport(vLodash)); err != nil {
		t.Fatal(err)
	}
	if st := statuses(t, s); st["CVE-2021-23337"] != StatusIgnored {
		t.Fatalf("a rescan keeps the ignore: %v", st)
	}
	if err := s.DeleteIgnore(ctx, ig.ID); err != nil {
		t.Fatal(err)
	}
	if st := statuses(t, s); st["CVE-2021-23337"] != StatusOpen {
		t.Fatalf("reopened expected: %v", st)
	}
	if _, err := s.AddIgnore(ctx, VulnIgnoreInput{VulnID: "CVE-X-LONG", Reason: strings.Repeat("ш", 500)}, "admin"); err != nil {
		t.Fatalf("a 500-letter reason: %v", err)
	}
	if _, err := s.AddIgnore(ctx, VulnIgnoreInput{VulnID: "CVE-X-LONGER", Reason: strings.Repeat("ш", 501)}, "admin"); err == nil {
		t.Fatal("a 501-letter reason accepted")
	}
	if _, err := s.AddIgnore(ctx, VulnIgnoreInput{VulnID: "x", Reason: "r", TargetID: "missing"}, "admin"); err == nil {
		t.Fatal("unknown target must be rejected")
	}
}

func TestStopPolicyOnlyNotifiesForSystemContainers(t *testing.T) {
	now := time.Date(2026, 10, 24, 3, 0, 0, 0, time.UTC)
	s, _ := newRespondService(t, &now, nil)
	ctx := t.Context()
	listErr := errors.New("docker is down")
	s.d.Containers = func(context.Context) ([]containers.ContainerSummary, error) {
		if listErr != nil {
			return nil, listErr
		}
		return []containers.ContainerSummary{{Name: "ingrest-pg-main", Runtime: "docker", System: true}, {Name: "web", Runtime: "docker"}}, nil
	}
	set := quarantinePolicy()
	set.Policies[0].Action = ActionStop
	if _, err := s.SaveResponse(ctx, set); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ingrest-pg-main", "web"} {
		tg := target{key: containerKey("docker", name), kind: KindContainer, name: name, runtime: "docker", exposed: true}
		if _, err := s.merge(ctx, tg, lockReport(critical("CVE-2026-0001", now))); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Respond(ctx); err == nil || len(liveResponses(t, s)) != 0 {
		t.Fatalf("without the container list no stop may be planned: %v %+v", err, liveResponses(t, s))
	}
	listErr = nil
	if err := s.Respond(ctx); err != nil {
		t.Fatal(err)
	}
	kinds := map[string]string{}
	for _, r := range liveResponses(t, s) {
		kinds[r.SubjectName] = r.Kind
	}
	if kinds["ingrest-pg-main"] != ActionNotify || kinds["web"] != ActionStop {
		t.Fatalf("kinds %v", kinds)
	}
}

func TestRespondLoopPasses(t *testing.T) {
	now := time.Date(2026, 10, 24, 3, 0, 0, 0, time.UTC)
	s, fs := newRespondService(t, &now, []sites.Site{{ID: "s1", Name: "shop"}, {ID: "s2", Name: "blog"}})
	ctx := t.Context()
	set := quarantinePolicy()
	set.Policies[0].GraceMinutes = 5
	if _, err := s.SaveResponse(ctx, set); err != nil {
		t.Fatal(err)
	}
	shop := target{key: "ctr:docker:shop", kind: KindContainer, name: "shop", sites: []VulnSiteRef{{ID: "s1", Name: "shop"}}, exposed: true}
	blog := target{key: "ctr:docker:blog", kind: KindContainer, name: "blog", sites: []VulnSiteRef{{ID: "s2", Name: "blog"}}, exposed: true}
	fresh := critical("CVE-2026-9999", now.Add(-time.Hour))
	if _, err := s.merge(ctx, shop, lockReport(fresh)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.wake:
	default:
	}
	tick := make(chan time.Time)
	passes := make(chan bool)
	go s.respondLoop(ctx, tick, passes)
	pass := func(step string, want bool) []VulnResponse {
		t.Helper()
		if full := <-passes; full != want {
			t.Fatalf("%s: full pass %v, want %v", step, full, want)
		}
		return liveResponses(t, s)
	}
	step := func(step string, d time.Duration, want bool) []VulnResponse {
		t.Helper()
		now = now.Add(d)
		tick <- now
		return pass(step, want)
	}
	if got := pass("start", true); len(got) != 1 || got[0].SubjectID != "s1" || got[0].State != StatePending {
		t.Fatalf("start: %+v", got)
	}
	if got := step("grace over", 6*time.Minute, false); len(got) != 1 || got[0].State != StateActive || !fs.maint["s1"] {
		t.Fatalf("a due action must run on a light pass: %+v %v", got, fs.calls)
	}
	if _, err := s.merge(ctx, blog, lockReport(fresh)); err != nil {
		t.Fatal(err)
	}
	if got := step("new finding without a kick", time.Minute, false); len(got) != 1 {
		t.Fatalf("a light pass must not evaluate policies: %+v", got)
	}
	got := step("full interval", 8*time.Minute, true)
	if len(got) != 2 || !slices.ContainsFunc(got, func(v VulnResponse) bool { return v.SubjectID == "s2" && v.State == StatePending }) {
		t.Fatalf("the periodic full pass must pick up the new finding: %+v", got)
	}
	if _, err := s.merge(ctx, shop, lockReport()); err != nil {
		t.Fatal(err)
	}
	s.kick()
	if got := pass("kick", true); len(got) != 1 || got[0].SubjectID != "s2" || fs.maint["s1"] {
		t.Fatalf("a kick must evaluate at once and restore the quarantine: %+v %v", got, fs.calls)
	}
}
