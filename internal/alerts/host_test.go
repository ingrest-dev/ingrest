package alerts

import (
	"context"
	"errors"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/metrics"
)

type hostSteps struct {
	t    *testing.T
	s    *Service
	h    *hook
	now  *time.Time
	rule AlertRule
}

func newHostSteps(t *testing.T, deps Deps, in AlertRuleInput) *hostSteps {
	h := &hook{}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	now := time.Date(2026, 11, 23, 3, 0, 0, 0, time.UTC)
	s := newTestService(t, deps)
	s.now = func() time.Time { return now }
	ch, err := s.CreateChannel(t.Context(), hookInput(srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	in.Channels = []string{ch.ID}
	r, err := s.CreateRule(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	return &hostSteps{t: t, s: s, h: h, now: &now, rule: *r}
}

func (hs *hostSteps) step(name string, after time.Duration, want []string, sent int) []AlertIncident {
	hs.t.Helper()
	*hs.now = hs.now.Add(after)
	hs.s.Evaluate(hs.t.Context())
	firing, _, _ := hs.s.Incidents(hs.t.Context(), 50)
	var keys []string
	for _, f := range firing {
		keys = append(keys, f.Key)
	}
	slices.Sort(keys)
	if !slices.Equal(keys, want) {
		hs.t.Fatalf("%s: firing %v, want %v", name, keys, want)
	}
	if got := hs.h.events(); len(got) != sent {
		hs.t.Fatalf("%s: sent %d, want %d: %v", name, len(got), sent, got)
	}
	return firing
}

func TestDiskInodesSequence(t *testing.T) {
	root := metrics.MetricsMount{Path: "/", Total: 100, Used: 50, Free: 50, Inodes: 1000, IUsed: 100}
	btrfs := metrics.MetricsMount{Path: "/srv", Total: 100, Used: 10, Free: 90}
	hs := newHostSteps(t, Deps{Mounts: func(context.Context) []metrics.MetricsMount { return []metrics.MetricsMount{root, btrfs} }},
		AlertRuleInput{Kind: KindDisk, Severity: SeverityCrit, Params: AlertRuleParams{Threshold: 90}})
	hs.step("space and inodes fine", time.Minute, nil, 0)
	root.IUsed = 950
	got := hs.step("inodes run out", time.Minute, []string{"inodes:/"}, 1)
	if got[0].Title != "Disk / has used 95% of its inodes" || got[0].Detail != "50 of 1000 inodes free: small files (sessions, caches, mail queues) run them out before the space" {
		t.Fatalf("incident %+v", got[0])
	}
	root.Used, root.Free = 95, 5
	hs.step("space runs out too", time.Minute, []string{"/", "inodes:/"}, 2)
	root.IUsed = 895
	hs.step("inodes inside the hysteresis band", time.Minute, []string{"/", "inodes:/"}, 2)
	root.IUsed = 880
	hs.step("inodes freed", time.Minute, []string{"/"}, 3)
	root.Used, root.Free = 50, 50
	hs.step("space freed", time.Minute, nil, 4)
}

func TestDiskTargetMatchesEveryMountPath(t *testing.T) {
	data := metrics.MetricsMount{Path: "/data", Also: []string{"/srv", "/var/lib/docker"}, Total: 100, Used: 50, Free: 50}
	hs := newHostSteps(t, Deps{Mounts: func(context.Context) []metrics.MetricsMount { return []metrics.MetricsMount{data} }},
		AlertRuleInput{Kind: KindDisk, Severity: SeverityCrit, Params: AlertRuleParams{Threshold: 90, Target: "/srv"}})
	hs.step("below the threshold", time.Minute, nil, 0)
	data.Used, data.Free = 95, 5
	hs.step("target is a bind path of the filesystem", time.Minute, []string{"/data"}, 1)
	data.Stale = true
	hs.step("a stale mount keeps its last sizes and the incident", time.Minute, []string{"/data"}, 1)
	data.Stale, data.Used, data.Free = false, 40, 60
	hs.step("space freed", time.Minute, nil, 2)
}

func TestDiskRuleWithoutTargetSkipsRemoteMounts(t *testing.T) {
	root := metrics.MetricsMount{Path: "/", Total: 100, Used: 50, Free: 50}
	share := metrics.MetricsMount{Path: "/mnt/share", Remote: true, Total: 100, Used: 99, Free: 1}
	list := func(context.Context) []metrics.MetricsMount { return []metrics.MetricsMount{root, share} }
	all := newHostSteps(t, Deps{Mounts: list}, AlertRuleInput{Kind: KindDisk, Severity: SeverityCrit, Params: AlertRuleParams{Threshold: 85}})
	all.step("a full network share is not the server's disk", time.Minute, nil, 0)
	root.Used, root.Free = 90, 10
	all.step("the local disk still alerts", time.Minute, []string{"/"}, 1)
	named := newHostSteps(t, Deps{Mounts: list}, AlertRuleInput{Kind: KindDisk, Severity: SeverityCrit, Params: AlertRuleParams{Threshold: 85, Target: "/mnt/share"}})
	named.step("a rule naming the share alerts on it", time.Minute, []string{"/mnt/share"}, 1)
}

func TestDiskRuleTargetFollowsTheHoldingFilesystem(t *testing.T) {
	root := metrics.MetricsMount{Path: "/", Total: 100, Used: 95, Free: 5}
	data := metrics.MetricsMount{Path: "/data", Also: []string{"/srv"}, Total: 100, Used: 50, Free: 50}
	other := metrics.MetricsMount{Path: "/srv2", Total: 100, Used: 99, Free: 1}
	list := func(context.Context) []metrics.MetricsMount { return []metrics.MetricsMount{root, data, other} }
	for target, want := range map[string][]string{
		"/srv": nil, "/srv/": nil, "/srv/sites/a": nil, "/data/x": nil,
		"/srv2": {"/srv2"}, "/srv2x": {"/"}, "/var/lib/docker": {"/"}, "/": {"/"},
	} {
		hs := newHostSteps(t, Deps{Mounts: list}, AlertRuleInput{Kind: KindDisk, Severity: SeverityCrit, Params: AlertRuleParams{Threshold: 85, Target: target}})
		hs.step("target "+target, time.Minute, want, len(want))
	}
	hs := newHostSteps(t, Deps{Mounts: list}, AlertRuleInput{Kind: KindDisk, Severity: SeverityCrit, Params: AlertRuleParams{Threshold: 85, Target: "/srv/sites/"}})
	if hs.rule.Params.Target != "/srv/sites" {
		t.Fatalf("target %q, want a clean path", hs.rule.Params.Target)
	}
	data.Used, data.Free = 90, 10
	hs.step("data fills up", time.Minute, []string{"/data"}, 1)
	data.Path, data.Also = "/d", []string{"/data", "/srv"}
	hs.step("a shorter whole mount becomes the representative", time.Minute, []string{"/data"}, 1)
	data.Path, data.Also = "/srv", nil
	hs.step("the old representative is unmounted", time.Minute, []string{"/srv"}, 3)
	data.Used, data.Free = 10, 90
	hs.step("space freed", time.Minute, nil, 4)
	if _, err := hs.s.CreateRule(t.Context(), AlertRuleInput{Kind: KindDisk, Severity: SeverityCrit, Params: AlertRuleParams{Threshold: 85, Target: "data"}}); err == nil {
		t.Fatal("a relative target was accepted")
	}
}

func TestTimeSyncSequence(t *testing.T) {
	synced, service := true, true
	var failure error
	hs := newHostSteps(t, Deps{ClockSynced: func(context.Context) (bool, error) { return synced, failure }, TimeService: func() bool { return service }},
		AlertRuleInput{Kind: KindTimeSync, Severity: SeverityWarning, Params: AlertRuleParams{Window: 300, Target: "ignored"}})
	if hs.rule.Params.Target != "" || hs.rule.Expression != "clock.synchronized = no for 5m" {
		t.Fatalf("rule %+v", hs.rule)
	}
	hs.step("synced", time.Minute, nil, 0)
	synced = false
	hs.step("unsynced, inside the window", time.Minute, nil, 0)
	hs.step("still inside the window", 3*time.Minute, nil, 0)
	got := hs.step("past the window", 2*time.Minute, []string{"clock"}, 1)
	if got[0].Title != "The server clock is not synchronized" || !strings.HasPrefix(got[0].Link, "/logs?sources=system&q=") {
		t.Fatalf("incident %+v", got[0])
	}
	failure = errors.New("adjtimex")
	got = hs.step("read failed keeps the incident", time.Minute, []string{"clock"}, 1)
	if strings.Contains(got[0].Detail, "No NTP service") {
		t.Fatalf("detail %q", got[0].Detail)
	}
	failure, synced = nil, true
	hs.step("synced again", time.Minute, nil, 2)
	synced, service = false, false
	hs.step("unsynced again waits a full window", time.Minute, nil, 2)
	hs.step("still inside the window", 3*time.Minute, nil, 2)
	got = hs.step("no NTP service past the window", 2*time.Minute, []string{"clock"}, 3)
	if !strings.HasPrefix(got[0].Detail, "No NTP service is installed") {
		t.Fatalf("detail %q", got[0].Detail)
	}
	if _, err := hs.s.CreateRule(t.Context(), AlertRuleInput{Kind: KindTimeSync, Severity: SeverityWarning, Params: AlertRuleParams{Window: 30}}); err == nil {
		t.Fatal("a window under a minute was accepted")
	}
}

func TestHostUnitsSequence(t *testing.T) {
	var units []UnitTarget
	hs := newHostSteps(t, Deps{FailedUnits: func(context.Context) ([]UnitTarget, error) { return units, nil }},
		AlertRuleInput{Kind: KindHostUnits, Severity: SeverityWarning, Params: AlertRuleParams{Window: 120}})
	if hs.rule.Expression != "systemd.unit = failed for 2m" {
		t.Fatalf("expression %q", hs.rule.Expression)
	}
	hs.step("nothing failed", time.Minute, nil, 0)
	units = []UnitTarget{{Name: "docker.service", Description: "Docker Application Container Engine"}}
	hs.step("docker failed, inside the window", time.Minute, nil, 0)
	got := hs.step("docker past the window", 2*time.Minute, []string{"docker.service"}, 1)
	if got[0].Title != "Host unit docker.service failed" || got[0].Detail != "Docker Application Container Engine" || got[0].Link != "/logs?sources=system&q=unit%3Adocker.service" {
		t.Fatalf("incident %+v", got[0])
	}
	units = append(units, UnitTarget{Name: "ingrest-dns.service"})
	hs.step("dns failed too", time.Minute, []string{"docker.service"}, 1)
	hs.step("dns past the window", 2*time.Minute, []string{"docker.service", "ingrest-dns.service"}, 2)
	units = units[1:]
	hs.step("docker recovered", time.Minute, []string{"ingrest-dns.service"}, 3)
	units = append(units, UnitTarget{Name: "docker.service"})
	hs.step("docker failed again waits a full window", time.Minute, []string{"ingrest-dns.service"}, 3)
	units = units[:1]
	hs.step("docker flapped back before the window", time.Minute, []string{"ingrest-dns.service"}, 3)
	units = append(units, UnitTarget{Name: "docker.service"})
	hs.step("docker fails, the old start is forgotten", time.Minute, []string{"ingrest-dns.service"}, 3)
	hs.step("docker past a new window", 2*time.Minute, []string{"docker.service", "ingrest-dns.service"}, 4)

	only, err := hs.s.CreateRule(t.Context(), AlertRuleInput{Kind: KindHostUnits, Severity: SeverityCrit, Params: AlertRuleParams{Target: "docker"}})
	if err != nil {
		t.Fatal(err)
	}
	*hs.now = hs.now.Add(time.Minute)
	hs.s.Evaluate(t.Context())
	firing, _, _ := hs.s.Incidents(t.Context(), 50)
	for _, f := range firing {
		if f.RuleID == only.ID && f.Key != "docker.service" {
			t.Fatalf("target docker matched %s", f.Key)
		}
	}
}
