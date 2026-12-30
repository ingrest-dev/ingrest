package report

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/alerts"
	"github.com/ingrest-dev/ingrest/internal/analytics"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/backups"
	"github.com/ingrest-dev/ingrest/internal/certs"
	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/crash"
	"github.com/ingrest-dev/ingrest/internal/cron"
	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/egress"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/fail2ban"
	"github.com/ingrest-dev/ingrest/internal/firewall"
	"github.com/ingrest-dev/ingrest/internal/logs"
	"github.com/ingrest-dev/ingrest/internal/maint"
	"github.com/ingrest-dev/ingrest/internal/metrics"
	"github.com/ingrest-dev/ingrest/internal/osupdates"
	"github.com/ingrest-dev/ingrest/internal/panel"
	"github.com/ingrest-dev/ingrest/internal/postgres"
	"github.com/ingrest-dev/ingrest/internal/shield"
	"github.com/ingrest-dev/ingrest/internal/sites"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
	"github.com/ingrest-dev/ingrest/internal/systasks"
	"github.com/ingrest-dev/ingrest/internal/updlog"
	"github.com/ingrest-dev/ingrest/internal/vulns"
)

const maxReply = 20 << 10

var now = time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)

func as(scopes ...string) context.Context {
	return auth.WithPrincipal(context.Background(), &auth.Principal{Source: auth.SourceToken, Scopes: scopes})
}

type world struct {
	q         *db.Queries
	firing    []alerts.AlertIncident
	backups   []backups.Health
	mounts    []metrics.MetricsMount
	certs     []certs.Certificate
	nodes     []alerts.NodeTarget
	ctrs      []containers.ContainerSummary
	sites     []sites.Site
	totals    []analytics.SiteTotal
	cronFail  []cron.Health
	advs      []vulns.VulnAdvisory
	vstatus   *vulns.VulnStatus
	crashes   []crash.CrashEntry
	updates   []updlog.UpdateEntry
	ssh       logs.SSHSummary
	drift     []drift.Item
	workloads []egress.OutboundWorkloadStat
	hours     []egress.OutboundHourStat
	shieldCfg shield.Config
	lists     []firewall.ListStatus
	counters  []firewall.Counter
	panel     *panel.PanelUpdate
	engineErr error
	pg        []postgres.PgStat
	lags      []postgres.ReplicaLag
	logCounts []logs.LevelCount
	logSince  time.Time
	logsOff   bool
	text      string
}

func (w *world) sources() Sources {
	return Sources{
		Now: func() time.Time { return now },
		Q:   w.q,
		MetricStats: func(_ context.Context, _ string, from, _ time.Time) (map[string]metrics.MetricStat, time.Time, error) {
			return map[string]metrics.MetricStat{"host.cpu": {Avg: 20, P95: 60, Max: 90}, "host.mem.used": {Avg: 1 << 30, P95: 1 << 30, Max: 1 << 30}, "host.mem.total": {Avg: 4 << 30, Max: 4 << 30}, "host.http.5xx": {}}, from, nil
		},
		Mounts:   func(context.Context) []metrics.MetricsMount { return w.mounts },
		DiskScan: func(context.Context) (maint.DiskScan, bool, error) { return maint.DiskScan{}, false, nil },
		Sites:    func(context.Context) ([]sites.Site, error) { return w.sites, nil },
		SiteTotals: func(context.Context, time.Time, time.Time) ([]analytics.SiteTotal, error) {
			return w.totals, nil
		},
		ShieldConfig: func(context.Context) (shield.Config, error) { return w.shieldCfg, nil },
		Certs:        func(context.Context) ([]certs.Certificate, error) { return w.certs, nil },
		ShieldOverview: func(_ context.Context, hours int) (*shield.ShieldOverview, error) {
			return &shield.ShieldOverview{Hours: hours, RuleHits: []shield.ShieldRuleHits{{RuleID: w.text, Hits: 3}}}, nil
		},
		ShieldTop: func(context.Context, int, int) ([]shield.ShieldSource, error) {
			return []shield.ShieldSource{{Key: "AS64500", Kind: "asn", Name: w.text, Events: 9}}, nil
		},
		FirewallCounters: func(context.Context, int) ([]firewall.Counter, error) {
			return append([]firewall.Counter{{Key: "geo", Packets: 5}}, w.counters...), nil
		},
		FirewallLists: func(context.Context) ([]firewall.ListStatus, error) { return w.lists, nil },
		Fail2ban:      func(context.Context) (*fail2ban.Fail2banStatus, error) { return &fail2ban.Fail2banStatus{}, nil },
		SSH:           func(context.Context, time.Time) (logs.SSHSummary, error) { return w.ssh, nil },
		Incidents: func(context.Context, int) ([]alerts.AlertIncident, []alerts.AlertIncident, error) {
			return w.firing, nil, nil
		},
		Drift:      func() []drift.Item { return w.drift },
		GuardState: func(context.Context) string { return "off" },
		VulnStatus: func(context.Context) (*vulns.VulnStatus, error) {
			return cmp.Or(w.vstatus, &vulns.VulnStatus{Engine: vulns.EngineTrivy}), nil
		},
		VulnAdvisories: func(context.Context, bool) ([]vulns.VulnAdvisory, error) { return w.advs, nil },
		VulnResponses:  func(context.Context, bool) ([]vulns.VulnResponse, error) { return nil, nil },
		Outbound: func(context.Context, string) (*egress.OutboundSummary, error) {
			return &egress.OutboundSummary{Workloads: w.workloads, Hours: w.hours}, nil
		},
		Backups:     func(context.Context) ([]backups.Health, error) { return w.backups, nil },
		CronFailing: func(context.Context) ([]cron.Health, error) { return w.cronFail, nil },
		SysTasks:    func(context.Context) []systasks.SystemTask { return nil },
		OSUpdates:   func(context.Context) (*osupdates.OSUpdates, error) { return &osupdates.OSUpdates{}, nil },
		UpdateLog: func(context.Context, []string, time.Time, string, int) ([]updlog.UpdateEntry, error) {
			return w.updates, nil
		},
		Crashes:    func(context.Context) ([]crash.CrashEntry, error) { return w.crashes, nil },
		Containers: func(context.Context) ([]containers.ContainerSummary, error) { return w.ctrs, nil },
		Nodes:      func(context.Context) ([]alerts.NodeTarget, error) { return w.nodes, nil },
		PanelUpdate: func(context.Context) (*panel.PanelUpdate, error) {
			return cmp.Or(w.panel, &panel.PanelUpdate{Current: "0.2.3"}), nil
		},
		Engine: func(context.Context) (engine.Info, error) {
			return engine.Info{Version: "29.1.0", APIVersion: "1.52"}, w.engineErr
		},
		PgStats:    func(context.Context) ([]postgres.PgStat, error) { return w.pg, nil },
		PgReplicas: func(context.Context) ([]postgres.ReplicaLag, error) { return w.lags, nil },
		LogCounts: func(context.Context, time.Time, time.Time) ([]logs.LevelCount, time.Time, error) {
			if w.logsOff {
				return nil, time.Time{}, logs.ErrNoCounts
			}
			return w.logCounts, w.logSince, nil
		},
	}
}

func build(t *testing.T, ctx context.Context, src Sources, since string) *ServerReport {
	t.Helper()
	rep, err := New(src).Build(ctx, since)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func frames(rep *ServerReport) map[string]*ReportFrame {
	out := map[string]*ReportFrame{}
	raw, _ := json.Marshal(rep.Sections)
	var names map[string]json.RawMessage
	_ = json.Unmarshal(raw, &names)
	s := rep.Sections
	all := map[string]framed{
		"host": s.Host, "disk": s.Disk, "sites": s.Sites, "certificates": s.Certificates, "shield": s.Shield, "firewall": s.Firewall,
		"ssh": s.SSH, "alerts": s.Alerts, "drift": s.Drift, "runtime": s.Runtime, "vulns": s.Vulns, "outbound": s.Outbound,
		"databases": s.Databases, "backups": s.Backups, "cron": s.Cron, "jobs": s.Jobs, "updates": s.Updates, "logs": s.Logs, "crashes": s.Crashes,
		"containers": s.Containers, "nodes": s.Nodes, "sign_ins": s.SignIns,
	}
	for name, f := range all {
		if _, ok := names[name]; ok {
			out[name] = f.frame()
		}
	}
	return out
}

func checkInvariants(t *testing.T, rep *ServerReport) {
	t.Helper()
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > maxReply {
		var parts map[string]json.RawMessage
		_ = json.Unmarshal(raw, &parts)
		var secs map[string]json.RawMessage
		_ = json.Unmarshal(parts["sections"], &secs)
		sizes := map[string]int{"highlights": len(parts["highlights"])}
		for k, v := range secs {
			sizes[k] = len(v)
		}
		t.Fatalf("reply is %d bytes, over %d: %v", len(raw), maxReply, sizes)
	}
	fr := frames(rep)
	if len(fr) != 22 {
		t.Fatalf("sections %d: %v", len(fr), slices.Sorted(func(yield func(string) bool) {
			for k := range fr {
				if !yield(k) {
					return
				}
			}
		}))
	}
	for name, f := range fr {
		set := 0
		for _, ok := range []bool{f.From != nil, f.AsOf != nil, f.Skipped != "", f.Error != ""} {
			if ok {
				set++
			}
		}
		if set != 1 {
			t.Fatalf("section %s: frame %+v needs exactly one of from, as_of, skipped, error", name, f)
		}
		if f.From != nil && (f.From.Before(rep.From.Add(-time.Hour)) || f.From.After(rep.To)) {
			t.Fatalf("section %s starts %s outside %s..%s", name, f.From, rep.From, rep.To)
		}
	}
	if len(rep.Highlights) > maxHighlights {
		t.Fatalf("%d highlights", len(rep.Highlights))
	}
	for i, h := range rep.Highlights {
		f, ok := fr[h.Section]
		if !ok || f.Skipped != "" || f.Error != "" {
			t.Fatalf("highlight %+v points at section %s that is missing or empty", h, h.Section)
		}
		if i > 0 && severityRank[rep.Highlights[i-1].Severity] > severityRank[h.Severity] {
			t.Fatalf("highlights out of order: %+v", rep.Highlights)
		}
		if h.Text == "" || len(h.Text) > maxText+len("…") {
			t.Fatalf("highlight text %q", h.Text)
		}
	}
}

func TestWindow(t *testing.T) {
	w, err := NewWindow("", now)
	if err != nil || w.Since != "1d" || w.Span() != 24*time.Hour || w.Hours() != 24 {
		t.Fatalf("default window %+v %v", w, err)
	}
	w, err = NewWindow("60s", now)
	if err != nil || w.Hours() != 1 {
		t.Fatalf("60s window %+v %v", w, err)
	}
	if _, err := NewWindow("2d", now); !errors.Is(err, ErrWindow) {
		t.Fatalf("2d: %v", err)
	}
}

func TestSectionsFollowTheCallerScopes(t *testing.T) {
	w := &world{q: storetest.Open(t).Q}
	rep := build(t, as("report:read", "metrics:read", "backups:read"), w.sources(), "1h")
	checkInvariants(t, rep)
	for name, f := range frames(rep) {
		want := "scope"
		if name == "host" || name == "backups" {
			want = ""
		}
		if f.Skipped != want {
			t.Fatalf("section %s skipped %q, want %q", name, f.Skipped, want)
		}
	}
	if raw, _ := json.Marshal(rep.Sections.Alerts); string(raw) != `{"skipped":"scope"}` {
		t.Fatalf("a skipped section carries only the reason: %s", raw)
	}
	if rep.Sections.Host.Series["mem"].Avg != 25 || rep.Sections.Host.Series["cpu"].P95 != 60 {
		t.Fatalf("host %+v", rep.Sections.Host.Series)
	}
	rep = build(t, context.Background(), w.sources(), "1h")
	for name, f := range frames(rep) {
		if f.Skipped != "scope" {
			t.Fatalf("no principal: section %s ran", name)
		}
	}
	rep = build(t, as("*:read"), w.sources(), "1h")
	checkInvariants(t, rep)
	for name, f := range frames(rep) {
		if f.Skipped != "" || f.Error != "" {
			t.Fatalf("*:read: section %s %+v", name, f)
		}
	}
}

func TestBrokenSourceKeepsTheReport(t *testing.T) {
	old := sectionTimeout
	sectionTimeout = 50 * time.Millisecond
	t.Cleanup(func() { sectionTimeout = old })
	w := &world{q: storetest.Open(t).Q}
	src := w.sources()
	src.MetricStats = func(ctx context.Context, _ string, _, _ time.Time) (map[string]metrics.MetricStat, time.Time, error) {
		<-ctx.Done()
		time.Sleep(20 * time.Millisecond)
		return nil, time.Time{}, ctx.Err()
	}
	src.Certs = func(context.Context) ([]certs.Certificate, error) { panic("boom") }
	src.Backups = func(context.Context) ([]backups.Health, error) {
		return nil, errors.New(strings.Repeat("x", 500))
	}
	src.Nodes = nil
	rep := build(t, as("*:read"), src, "1d")
	checkInvariants(t, rep)
	if e := rep.Sections.Host.Error; !strings.Contains(e, "no answer") {
		t.Fatalf("slow section: %q", e)
	}
	if e := rep.Sections.Certificates.Error; !strings.Contains(e, "boom") {
		t.Fatalf("panicking section: %q", e)
	}
	if e := rep.Sections.Backups.Error; len(e) > maxText+len("…") {
		t.Fatalf("error not clipped: %d bytes", len(e))
	}
	if rep.Sections.Nodes.Skipped != "off" {
		t.Fatalf("missing source: %+v", rep.Sections.Nodes.ReportFrame)
	}
	if rep.Sections.Disk.AsOf == nil || rep.Sections.Disk.Error != "" {
		t.Fatalf("healthy sections still answer: %+v", rep.Sections.Disk.ReportFrame)
	}
}

func TestShortRetentionMarksSectionsPartial(t *testing.T) {
	w := &world{q: storetest.Open(t).Q}
	src := w.sources()
	var hours int
	src.ShieldOverview = func(_ context.Context, h int) (*shield.ShieldOverview, error) {
		hours = h
		return &shield.ShieldOverview{}, nil
	}
	cases := []struct {
		since     string
		partial   bool
		hours     int
		outbound  bool
		ssh       bool
		firewallP bool
	}{
		{"1h", false, 1, false, false, false},
		{"7d", false, 168, false, false, false},
		{"30d", false, 720, false, false, true},
		{"1y", true, 1440, true, true, true},
	}
	for _, c := range cases {
		rep := build(t, as("*:read"), src, c.since)
		checkInvariants(t, rep)
		sh := rep.Sections.Shield
		if sh.Partial != c.partial || hours != c.hours {
			t.Fatalf("%s: shield partial %v hours %d", c.since, sh.Partial, hours)
		}
		if c.partial && !sh.From.Equal(now.Add(-shieldKept).Truncate(30*time.Minute)) {
			t.Fatalf("%s: shield from %s", c.since, sh.From)
		}
		if rep.Sections.Outbound.Partial != c.outbound || rep.Sections.SSH.Partial != c.ssh || rep.Sections.Firewall.Partial != c.firewallP {
			t.Fatalf("%s: outbound %v ssh %v firewall %v", c.since, rep.Sections.Outbound.Partial, rep.Sections.SSH.Partial, rep.Sections.Firewall.Partial)
		}
		alertsFrom := rep.From
		if c.partial {
			alertsFrom = rep.To.Add(-alerts.ResolvedKeep)
		}
		if rep.Sections.Alerts.Partial != c.partial || !rep.Sections.Alerts.From.Equal(alertsFrom) {
			t.Fatalf("%s: alerts frame %+v", c.since, rep.Sections.Alerts.ReportFrame)
		}
	}
}

func TestHighlightThresholds(t *testing.T) {
	soon, later := now.Add(10*24*time.Hour), now.Add(40*24*time.Hour)
	w := &world{
		q:      storetest.Open(t).Q,
		mounts: []metrics.MetricsMount{{Path: "/", Total: 100, Free: 10, Days: 5}, {Path: "/srv", Total: 100, Free: 50, Days: 30}, {Path: "/var", Total: 100, Free: 1, Days: 1}},
		certs: []certs.Certificate{
			{Name: "shop", Status: "valid", NotAfter: &soon}, {Name: "blog", Status: "valid", NotAfter: &later}, {Name: "old", Status: "failed", LastError: "dns"},
		},
		totals: []analytics.SiteTotal{{Site: "api", Requests: 1000, S5xx: 80}, {Site: "tiny", Requests: 10, S5xx: 9}, {Site: "ok", Requests: 1000, S5xx: 50}},
		ssh:    logs.SSHSummary{Failed: 150, FailedIPs: 7},
		nodes:  []alerts.NodeTarget{{Name: "edge-2"}, {Name: "edge-3", Online: true}, {Name: "edge-4", Unknown: true}},
		ctrs:   []containers.ContainerSummary{{Name: "web", State: "running", Health: "unhealthy"}, {Name: "job", State: "exited", ExitCode: 0, RestartPolicy: "always"}},
		advs:   []vulns.VulnAdvisory{{Severity: "critical", Fixable: true}, {Severity: "critical"}, {Severity: "high", Fixable: true}},
		backups: []backups.Health{
			{Name: "daily", Scheduled: true, CreatedAt: now.Add(-100 * time.Hour), LastSuccess: new(now.Add(-72 * time.Hour))},
			{Name: "fresh", Scheduled: true, CreatedAt: now.Add(-100 * time.Hour), LastSuccess: new(now.Add(-time.Hour))},
			{Name: "manual", CreatedAt: now.Add(-1000 * time.Hour)},
			{Name: "laptop", Device: true, Scheduled: true, CreatedAt: now.Add(-1000 * time.Hour), LastSuccess: new(now.Add(-6 * 24 * time.Hour))},
		},
	}
	rep := build(t, as("*:read"), w.sources(), "1d")
	checkInvariants(t, rep)
	got := map[string][]string{}
	for _, h := range rep.Highlights {
		got[h.Section] = append(got[h.Section], h.Severity+": "+h.Text)
	}
	want := map[string][]string{
		"disk":         {"critical: /var fills up in 1.0 days", "warning: / fills up in 5.0 days"},
		"certificates": {"critical: certificate old is failed", "warning: certificate shop ends in 10 days"},
		"nodes":        {"critical: node edge-2 is offline"},
		"vulns":        {"critical: 1 critical vulnerabilities have a fix"},
		"sites":        {"warning: api answers 5xx to 8.0% of 1000 requests"},
		"ssh":          {"warning: 150 failed SSH logins from 7 addresses"},
		"containers":   {"warning: 1 containers need attention, first: web (unhealthy)"},
		"backups":      {"warning: backup daily has no successful run for 72 hours"},
	}
	for sec, list := range want {
		g := slices.Clone(got[sec])
		slices.Sort(g)
		slices.Sort(list)
		if !slices.Equal(g, list) {
			t.Fatalf("%s highlights %q, want %q (all %v)", sec, g, list, got)
		}
	}
	if len(rep.Highlights) != maxHighlights {
		t.Fatalf("%d highlights, want the cap %d", len(rep.Highlights), maxHighlights)
	}
	if rep.Sections.Disk.Mounts[0].Path != "/var" || rep.Sections.Certificates.Expiring[0].Name != "shop" {
		t.Fatalf("ordering: %+v %+v", rep.Sections.Disk.Mounts, rep.Sections.Certificates.Expiring)
	}
}

func TestHeavyServerStaysSmall(t *testing.T) {
	long := strings.Repeat("ж", 400)
	w := &world{q: storetest.Open(t).Q, text: long}
	for i := range 1000 {
		name := fmt.Sprintf("%s-%d", long, i)
		at := now.Add(-time.Duration(i) * time.Minute)
		w.mounts = append(w.mounts, metrics.MetricsMount{Path: name, Total: 100, Free: 1, Days: 1})
		w.certs = append(w.certs, certs.Certificate{Name: name, Status: "failed", LastError: long})
		w.firing = append(w.firing, alerts.AlertIncident{Title: name, Severity: "critical", StartedAt: at})
		w.backups = append(w.backups, backups.Health{Name: name, Failures: []backups.HealthFailure{{Kind: "run", Error: long}}})
		w.nodes = append(w.nodes, alerts.NodeTarget{Name: name, Error: long})
		w.ctrs = append(w.ctrs, containers.ContainerSummary{Name: name, RestartLoop: true})
		w.sites = append(w.sites, sites.Site{Name: name, Enabled: true})
		w.totals = append(w.totals, analytics.SiteTotal{Site: name, Requests: 1000, S5xx: 900})
		w.cronFail = append(w.cronFail, cron.Health{Name: name, Status: "failed", Error: long, At: at})
		w.crashes = append(w.crashes, crash.CrashEntry{Source: name, Message: long, Count: 3, LastSeen: at})
		w.updates = append(w.updates, updlog.UpdateEntry{Kind: "component", Object: name, Result: updlog.ResultFail, Error: long, At: at})
		w.drift = append(w.drift, drift.Item{Key: name, Code: "firewall_restored", At: at})
		w.workloads = append(w.workloads, egress.OutboundWorkloadStat{Workload: name, Conns: int64(i)})
		w.ssh.TopFailures = append(w.ssh.TopFailures, logs.SSHCount{Name: name, Count: 1})
		w.ssh.Users = append(w.ssh.Users, logs.SSHCount{Name: name, Count: 1})
		w.pg = append(w.pg, postgres.PgStat{Instance: name, Size: int64(i) << 30, Connections: 99, MaxConn: 100, Error: long})
		w.lags = append(w.lags, postgres.ReplicaLag{Instance: name, Label: name, Lag: float64(i * 1000), LagBytes: int64(i) << 30})
		w.logCounts = append(w.logCounts, logs.LevelCount{Source: name, Error: 1000 + i, Warn: i})
	}
	w.panel = &panel.PanelUpdate{Current: long, Latest: &panel.Release{Version: long}, Available: true, HeldBy: &panel.PanelUpdateHold{Controller: long}}
	w.engineErr = errors.New(long)
	w.ssh.Failed = 1000
	for _, since := range []string{"60s", "1d", "1y"} {
		rep := build(t, as("*:read"), w.sources(), since)
		checkInvariants(t, rep)
	}
}

func TestIncidentAndBackupSequence(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	if err := st.Q.InsertAlertRule(ctx, db.InsertAlertRuleParams{ID: "r1", NodeID: store.LocalNode, Name: "disk", Kind: "disk", Params: "{}", Severity: "critical", Channels: "[]", Enabled: 1, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	w := &world{q: st.Q, backups: []backups.Health{{Name: "daily", Scheduled: true, CreatedAt: now.Add(-time.Hour)}}}
	who := as("*:read")
	step := func(name string, check func(rep *ServerReport)) {
		t.Helper()
		rep := build(t, who, w.sources(), "1d")
		checkInvariants(t, rep)
		check(rep)
		if t.Failed() {
			t.Fatalf("after %s", name)
		}
	}
	highlight := func(rep *ServerReport, section string) []ReportHighlight {
		var out []ReportHighlight
		for _, h := range rep.Highlights {
			if h.Section == section {
				out = append(out, h)
			}
		}
		return out
	}

	step("seed", func(rep *ServerReport) {
		if len(rep.Highlights) != 0 || rep.Sections.Alerts.Firing != 0 || len(rep.Sections.Alerts.Opened) != 0 {
			t.Errorf("seed: %+v %+v", rep.Highlights, rep.Sections.Alerts)
		}
	})

	started := now.Add(-2 * time.Hour)
	if err := st.Q.InsertAlertIncident(ctx, db.InsertAlertIncidentParams{ID: "i1", RuleID: "r1", Key: "/", Severity: "critical", Title: "Disk / full", Status: "firing", StartedAt: started}); err != nil {
		t.Fatal(err)
	}
	w.firing = []alerts.AlertIncident{
		{ID: "i0", RuleID: "r0", Severity: "warning", Title: "Load high", Status: "firing", StartedAt: started.Add(-time.Hour), AckedAt: new(started)},
		{ID: "i1", RuleID: "r1", Severity: "critical", Title: "Disk / full", Status: "firing", StartedAt: started},
	}
	step("incident opened", func(rep *ServerReport) {
		a := rep.Sections.Alerts
		if a.Firing != 2 || a.Unacked != 1 || a.Opened["critical"] != 1 || len(a.Resolved) != 0 || len(a.Rules) != 1 {
			t.Errorf("alerts %+v", a)
		}
		if len(a.Open) != 2 || a.Open[0].Title != "Disk / full" || !a.Open[1].Acked {
			t.Errorf("open incidents, critical first: %+v", a.Open)
		}
		if h := highlight(rep, "alerts"); len(h) != 1 || h[0].Severity != "critical" || !strings.HasPrefix(h[0].Text, "1 critical") || !strings.Contains(h[0].Text, "Disk / full") || h[0].Tool != "alerts_get" {
			t.Errorf("alerts highlight %+v", h)
		}
	})

	if err := st.Q.ResolveIncident(ctx, db.ResolveIncidentParams{ResolvedAt: sql.NullTime{Time: now.Add(-time.Hour), Valid: true}, ID: "i1"}); err != nil {
		t.Fatal(err)
	}
	w.firing = w.firing[:1]
	step("incident resolved", func(rep *ServerReport) {
		a := rep.Sections.Alerts
		if a.Firing != 1 || a.Unacked != 0 || a.Opened["critical"] != 1 || a.Resolved["critical"] != 1 || len(a.Open) != 1 {
			t.Errorf("alerts %+v", a)
		}
		if h := highlight(rep, "alerts"); len(h) != 0 {
			t.Errorf("resolved incident still highlighted: %+v", h)
		}
	})

	w.backups[0].Failures = []backups.HealthFailure{{Kind: "run", Error: "repository locked", At: now.Add(-time.Minute)}}
	step("backup failing", func(rep *ServerReport) {
		b := rep.Sections.Backups
		if len(b.Failing) != 1 || b.Failing[0].Error != "repository locked" || len(b.Stale) != 0 {
			t.Errorf("backups %+v", b)
		}
		if h := highlight(rep, "backups"); len(h) != 1 || h[0].Severity != "critical" {
			t.Errorf("backup highlight %+v", h)
		}
		if rep.Highlights[0].Section != "backups" {
			t.Errorf("critical first: %+v", rep.Highlights)
		}
	})

	w.backups[0].Failures = nil
	w.backups[0].LastSuccess = new(now.Add(-time.Minute))
	step("backup recovered", func(rep *ServerReport) {
		if len(rep.Highlights) != 0 || len(rep.Sections.Backups.Failing) != 0 {
			t.Errorf("recovered: %+v", rep.Highlights)
		}
	})
}

func TestRuntimeCountsFindingsSeenInTheWindow(t *testing.T) {
	st := storetest.Open(t)
	seen := func(id, rule, workload string, count int, first, last time.Time) {
		t.Helper()
		if _, err := st.DB.ExecContext(t.Context(), `INSERT INTO guard_findings (id, node_id, fingerprint, rule, severity, workload, binary, count, first_seen, last_seen)
			VALUES (?, ?, ?, ?, 'warning', ?, '/bin/sh', ?, ?, ?)`, id, store.LocalNode, id, rule, workload, count, first, last); err != nil {
			t.Fatal(err)
		}
	}
	seen("f1", "host_shell", "host", 50000, now.Add(-180*24*time.Hour), now.Add(-time.Minute))
	seen("f2", "host_shell", "host", 3, now.Add(-2*time.Hour), now.Add(-30*time.Minute))
	seen("f3", "app_shell", "container:web", 9, now.Add(-3*time.Hour), now.Add(-10*time.Minute))
	seen("f4", "app_shell", "container:web", 7, now.Add(-90*24*time.Hour), now.Add(-80*24*time.Hour))
	w := &world{q: st.Q}
	rep := build(t, as("*:read"), w.sources(), "1h")
	checkInvariants(t, rep)
	r := rep.Sections.Runtime
	if len(r.Rules) != 2 || r.Rules[0] != (ReportRuleCount{RuleID: "host_shell", Severity: "warning", Total: 2}) || r.Rules[1].Total != 1 {
		t.Fatalf("rules %+v", r.Rules)
	}
	if len(r.Workloads) != 2 || r.Workloads[0] != (ReportWorkloadCount{Workload: "host", Total: 2}) || r.Workloads[1].Total != 1 {
		t.Fatalf("workloads %+v", r.Workloads)
	}
}

func TestUpdatesPageThroughTheLog(t *testing.T) {
	w := &world{q: storetest.Open(t).Q}
	src := w.sources()
	var log []updlog.UpdateEntry
	calls := 0
	src.UpdateLog = func(_ context.Context, _ []string, before time.Time, beforeID string, limit int) ([]updlog.UpdateEntry, error) {
		calls++
		out := []updlog.UpdateEntry{}
		for _, e := range log {
			if before.IsZero() || e.At.Before(before) || (e.At.Equal(before) && e.ID < beforeID) {
				out = append(out, e)
			}
			if len(out) == limit {
				break
			}
		}
		return out, nil
	}
	fill := func(n int, every time.Duration) {
		log = nil
		for i := range n {
			res := updlog.ResultOK
			if i%10 == 0 {
				res = updlog.ResultFail
			}
			log = append(log, updlog.UpdateEntry{ID: fmt.Sprintf("u%05d", n-i), At: now.Add(-time.Duration(i) * every), Kind: "docker", Object: fmt.Sprintf("app-%d", i%7), Result: res})
		}
	}

	fill(450, time.Hour)
	calls = 0
	rep := build(t, as("*:read"), src, "7d")
	checkInvariants(t, rep)
	u := rep.Sections.Updates
	if u.Applied+u.Failed != 169 || u.Failed != 17 || u.Partial || calls != 1 {
		t.Fatalf("7d: applied %d failed %d partial %v after %d calls", u.Applied, u.Failed, u.Partial, calls)
	}

	calls = 0
	rep = build(t, as("*:read"), src, "30d")
	checkInvariants(t, rep)
	u = rep.Sections.Updates
	if u.Applied+u.Failed != 450 || u.Failed != 45 || u.Partial || calls != 3 {
		t.Fatalf("30d: applied %d failed %d partial %v after %d calls", u.Applied, u.Failed, u.Partial, calls)
	}

	fill(1000, 10*time.Minute)
	rep = build(t, as("*:read"), src, "30d")
	checkInvariants(t, rep)
	u = rep.Sections.Updates
	oldest := now.Add(-999 * 10 * time.Minute)
	if u.Applied+u.Failed != 1000 || !u.Partial || !u.From.Equal(oldest) {
		t.Fatalf("trimmed log: %d entries, partial %v from %v, want from %v", u.Applied+u.Failed, u.Partial, u.From, oldest)
	}
}

func TestReportNamesTheServerNotLocal(t *testing.T) {
	w := &world{q: storetest.Open(t).Q}
	rep := build(t, t.Context(), w.sources(), "1d")
	host, err := os.Hostname()
	if err != nil {
		t.Skip(err)
	}
	if rep.Node != host {
		t.Fatalf("report node %q, want the host name %q", rep.Node, host)
	}
}

func TestAttentionHighlightsSequence(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	if err := st.Q.InsertAlertRule(ctx, db.InsertAlertRuleParams{ID: "egress", NodeID: store.LocalNode, Name: "new", Kind: "egress_new", Params: "{}", Severity: "warning", Channels: "[]", Enabled: 1, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	w := &world{
		q:         st.Q,
		mounts:    []metrics.MetricsMount{{Path: "/", Total: 100, Free: 30}},
		shieldCfg: shield.Config{Rules: []shield.ShieldRule{{ID: "r-scan", Name: "Block scanners"}}},
		lists:     []firewall.ListStatus{{IPList: firewall.IPList{ID: "l1", Name: "Bad networks"}, Entries: 10}},
		counters:  []firewall.Counter{{Key: "list:l1", Packets: 50}},
		totals:    []analytics.SiteTotal{{Site: "shop", Requests: 10, P95: new(190.2652173913043)}},
	}
	w.text = "r-scan"
	who := as("*:read")
	texts := func(rep *ServerReport, section string) []string {
		var out []string
		for _, h := range rep.Highlights {
			if h.Section == section {
				out = append(out, h.Severity+": "+h.Text)
			}
		}
		return out
	}
	step := func(name string, check func(rep *ServerReport)) {
		t.Helper()
		rep := build(t, who, w.sources(), "1d")
		checkInvariants(t, rep)
		raw, _ := json.Marshal(rep.Sections)
		for _, zero := range []string{`:0,`, `:0}`, `{}`} {
			if strings.Contains(string(raw), zero) {
				t.Fatalf("%s: zero or empty value left in %s", name, raw)
			}
		}
		check(rep)
		if t.Failed() {
			t.Fatalf("after %s", name)
		}
	}

	step("quiet server", func(rep *ServerReport) {
		if len(rep.Highlights) != 0 {
			t.Errorf("highlights %+v", rep.Highlights)
		}
		if _, ok := rep.Sections.Host.Series["http_5xx"]; ok {
			t.Errorf("all-zero series kept: %+v", rep.Sections.Host.Series)
		}
		if r := rep.Sections.Shield.Rules; len(r) != 1 || r[0].Name != "Block scanners" {
			t.Errorf("shield rules %+v", r)
		}
		if c := rep.Sections.Firewall.Counters; c[0].Key != "list:l1" || c[0].Name != "Bad networks" || c[1].Name != "" {
			t.Errorf("counters %+v", c)
		}
		if p := rep.Sections.Sites.Top[0].P95; p == nil || *p != 190.3 {
			t.Errorf("p95 %v", p)
		}
	})

	w.mounts[0].Free = 8
	step("disk 92% full without a growth trend", func(rep *ServerReport) {
		if got := texts(rep, "disk"); !slices.Equal(got, []string{"warning: / is 92.0% full"}) {
			t.Errorf("disk %q", got)
		}
	})
	w.mounts[0].Free, w.mounts[0].Days = 3, 5
	step("97% full outranks a slow trend", func(rep *ServerReport) {
		if got := texts(rep, "disk"); !slices.Equal(got, []string{"critical: / is 97.0% full"}) {
			t.Errorf("disk %q", got)
		}
	})
	w.mounts[0].Free, w.mounts[0].Days = 4, 1.5
	step("growth trend wins over the fill level", func(rep *ServerReport) {
		if got := texts(rep, "disk"); !slices.Equal(got, []string{"critical: / fills up in 1.5 days"}) {
			t.Errorf("disk %q", got)
		}
	})
	w.mounts[0].Free, w.mounts[0].Days = 50, 0

	w.firing = []alerts.AlertIncident{
		{ID: "c", Severity: "warning", Title: "Clock not synchronized", StartedAt: now.Add(-9 * day), AckedAt: new(now.Add(-8 * day))},
		{ID: "l", Severity: "warning", Title: "Load high", StartedAt: now.Add(-2 * time.Hour), AckedAt: new(now.Add(-time.Hour))},
	}
	step("acknowledged incident firing for days", func(rep *ServerReport) {
		if got := texts(rep, "alerts"); !slices.Equal(got, []string{"warning: acknowledged incident still firing for 9 days: Clock not synchronized"}) {
			t.Errorf("alerts %q", got)
		}
	})
	w.firing = append(w.firing,
		alerts.AlertIncident{ID: "d1", Severity: "warning", Title: "DNS spike", StartedAt: now.Add(-time.Hour)},
		alerts.AlertIncident{ID: "d2", Severity: "warning", Title: "Old spike", StartedAt: now.Add(-3 * time.Hour)})
	step("unacknowledged warnings", func(rep *ServerReport) {
		got := texts(rep, "alerts")
		if !slices.Contains(got, "warning: 2 warning incidents open and not acknowledged, oldest: Old spike") || len(got) != 2 {
			t.Errorf("alerts %q", got)
		}
	})
	w.firing = nil

	for i := range 25 {
		id := fmt.Sprintf("n%02d", i)
		if err := st.Q.InsertAlertIncident(ctx, db.InsertAlertIncidentParams{ID: id, RuleID: "egress", Key: id, Severity: "warning", Title: "new destination", Status: "resolved", StartedAt: now.Add(-time.Duration(i) * time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	step("a noisy rule", func(rep *ServerReport) {
		if got := texts(rep, "alerts"); !slices.Equal(got, []string{"info: rule egress_new opened 25 incidents; tune it if they are noise"}) {
			t.Errorf("alerts %q", got)
		}
		if r := rep.Sections.Alerts.Rules; len(r) != 1 || r[0].Kind != "egress_new" || r[0].Total != 25 {
			t.Errorf("rules %+v", r)
		}
	})

	for i := range 5 {
		for j := range 3 {
			id := fmt.Sprintf("w%d-%d", i, j)
			if _, err := st.DB.ExecContext(ctx, `INSERT INTO guard_findings (id, node_id, fingerprint, rule, severity, workload, binary, count, first_seen, last_seen)
				VALUES (?, ?, ?, ?, 'warning', 'host', '/bin/sh', 1, ?, ?)`, id, store.LocalNode, id, fmt.Sprintf("noisy_%d", i), now.Add(-time.Hour), now.Add(-time.Hour)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO guard_findings (id, node_id, fingerprint, rule, severity, workload, binary, count, first_seen, last_seen)
		VALUES ('g1', ?, 'g1', 'host_persistence', 'critical', 'host', '/usr/sbin/adduser', 1, ?, ?)`, store.LocalNode, now.Add(-time.Hour), now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	step("critical runtime finding behind five noisier rules", func(rep *ServerReport) {
		if got := texts(rep, "runtime"); !slices.Equal(got, []string{"critical: 1 critical runtime findings: host_persistence"}) {
			t.Errorf("runtime %q", got)
		}
		if r := rep.Sections.Runtime.Rules; len(r) != 5 || slices.ContainsFunc(r, func(x ReportRuleCount) bool { return x.Severity == "critical" }) {
			t.Errorf("rules %+v", r)
		}
	})

	w.workloads = []egress.OutboundWorkloadStat{{Workload: "host", Conns: 900, Queries: 700}, {Workload: "stack:shop/api", Conns: 10, Queries: 1300, NXDomain: 1200}}
	w.hours = []egress.OutboundHourStat{{Hour: now.Add(-time.Hour), Queries: 2000, NXDomain: 1200}}
	step("NXDOMAIN counted, spikes left to the alert", func(rep *ServerReport) {
		if got := texts(rep, "outbound"); len(got) != 0 {
			t.Errorf("outbound %q", got)
		}
		if o := rep.Sections.Outbound; o.NXDomain != 1200 || o.Workloads[0].Workload != "host" || o.Workloads[1].NXDomain != 1200 {
			t.Errorf("outbound %+v", o)
		}
	})
}

func TestLiveSectionsSequence(t *testing.T) {
	w := &world{q: storetest.Open(t).Q}
	src := func() Sources { return w.sources() }
	var pgErr error
	step := func(name, since string, check func(rep *ServerReport)) {
		t.Helper()
		s := src()
		if pgErr != nil {
			s.PgStats = func(context.Context) ([]postgres.PgStat, error) { return nil, pgErr }
		}
		rep := build(t, as("*:read"), s, since)
		checkInvariants(t, rep)
		check(rep)
		if t.Failed() {
			t.Fatalf("after %s", name)
		}
	}
	hl := func(rep *ServerReport, section string) []string {
		var out []string
		for _, h := range rep.Highlights {
			if h.Section == section {
				out = append(out, h.Severity+" "+h.Text)
			}
		}
		return out
	}
	step("seed", "1d", func(rep *ServerReport) {
		db, up, lg := rep.Sections.Databases, rep.Sections.Updates, rep.Sections.Logs
		if len(db.Managed) != 0 || len(db.Replicas) != 0 || db.LiveError != "" || lg.Errors != 0 || len(lg.Sources) != 0 || lg.Partial || len(rep.Highlights) != 0 {
			t.Errorf("seed: %+v %+v %+v", db, lg, rep.Highlights)
		}
		if up.Panel.Version != "0.2.3" || up.Panel.Available || up.Engine.Version != "29.1.0" || up.Engine.APIVersion != "1.52" || up.Engine.Error != "" {
			t.Errorf("seed versions: %+v %+v", up.Panel, up.Engine)
		}
	})
	w.pg = []postgres.PgStat{{Instance: "small", Size: 1 << 20, Connections: 3, MaxConn: 100}, {Instance: "big", Size: 1 << 30, Connections: 95, MaxConn: 100}}
	step("near the connection limit", "1d", func(rep *ServerReport) {
		m := rep.Sections.Databases.Managed
		if len(m) != 2 || m[0].Name != "big" || m[0].Connections != 95 || m[0].MaxConnections != 100 || m[1].SizeBytes != 1<<20 {
			t.Errorf("managed %+v", m)
		}
		if got := hl(rep, "databases"); !slices.Equal(got, []string{"warning PostgreSQL big uses 95 of 100 connections"}) {
			t.Errorf("highlights %v", got)
		}
	})
	w.pg = append(w.pg, postgres.PgStat{Instance: "down", Error: "dial tcp: connection refused"})
	w.pg[1].Connections = 20
	step("one unreachable", "1d", func(rep *ServerReport) {
		m := rep.Sections.Databases.Managed
		if len(m) != 3 || m[0].Name != "down" || m[0].Error == "" || len(hl(rep, "databases")) != 0 {
			t.Errorf("managed %+v highlights %v", m, rep.Highlights)
		}
	})
	w.pg = append(w.pg, postgres.PgStat{Instance: "restoring", Busy: true})
	step("one held by a job", "1d", func(rep *ServerReport) {
		m := rep.Sections.Databases.Managed
		if len(m) != 4 || m[0].Name != "down" || m[3].Name != "restoring" || !m[3].Busy || m[3].Error != "" || len(hl(rep, "databases")) != 0 {
			t.Errorf("managed %+v highlights %v", m, rep.Highlights)
		}
	})
	w.pg = w.pg[:3]
	w.lags = []postgres.ReplicaLag{{Instance: "big", Label: "eu", Lag: 400.04, LagBytes: 1 << 20}, {Instance: "big", Label: "us", Unknown: true}, {Instance: "big", Label: "fast", Lag: 0.2}}
	step("replicas", "1d", func(rep *ServerReport) {
		r := rep.Sections.Databases.Replicas
		if len(r) != 3 || r[0].Replica != "us" || !r[0].Unknown || r[0].LagSeconds != 0 || r[1].Replica != "eu" || r[1].LagSeconds != 400 || r[1].LagBytes != 1<<20 || r[2].LagSeconds != 0.2 {
			t.Errorf("replicas %+v", r)
		}
		if got := hl(rep, "databases"); !slices.Equal(got, []string{"warning PostgreSQL replica eu of big is 400 seconds behind"}) {
			t.Errorf("highlights %v", got)
		}
	})
	w.lags = nil
	defer func(d time.Duration) { pgWait = d }(pgWait)
	pgWait = 300 * time.Millisecond
	slowLags := true
	src = func() Sources {
		s := w.sources()
		if slowLags {
			s.PgReplicas = func(ctx context.Context) ([]postgres.ReplicaLag, error) {
				<-ctx.Done()
				return []postgres.ReplicaLag{{Instance: "big", Label: "eu", Lag: 1}}, nil
			}
		}
		return s
	}
	step("replicas hang", "1d", func(rep *ServerReport) {
		db := rep.Sections.Databases
		if db.Error != "" || db.LiveError != "PostgreSQL did not answer in time" || len(db.Managed) != 3 || db.AsOf == nil {
			t.Errorf("databases %+v", db)
		}
	})
	pgErr = errors.New("list instances: database is locked")
	step("a real error while replicas hang", "1d", func(rep *ServerReport) {
		if db := rep.Sections.Databases; db.LiveError != "list instances: database is locked" {
			t.Errorf("databases %+v", db)
		}
	})
	slowLags = false
	step("live read fails", "1d", func(rep *ServerReport) {
		db := rep.Sections.Databases
		if db.Error != "" || db.LiveError == "" || len(db.Managed) != 0 || db.AsOf == nil {
			t.Errorf("databases %+v", db)
		}
	})
	pgErr = nil
	w.logCounts = []logs.LevelCount{{Source: "web_err", Error: 90, Warn: 4}, {Source: "container", Error: 30}, {Source: "system", Warn: 7}, {Source: "panel"}}
	w.logSince = now.Add(-6 * time.Hour)
	step("log errors on a fresh store", "1d", func(rep *ServerReport) {
		lg := rep.Sections.Logs
		want := []ReportLogSource{{Source: "web_err", Errors: 90, Warnings: 4}, {Source: "container", Errors: 30}, {Source: "system", Warnings: 7}}
		if lg.Errors != 120 || lg.Warnings != 11 || !slices.Equal(lg.Sources, want) || !lg.Partial || !lg.From.Equal(w.logSince) {
			t.Errorf("logs %+v", lg)
		}
		if got := hl(rep, "logs"); !slices.Equal(got, []string{"info 120 error lines in the logs, most from web_err"}) {
			t.Errorf("highlights %v", got)
		}
	})
	w.logSince = now.Add(-47 * time.Hour)
	step("same errors over 47 hours", "7d", func(rep *ServerReport) {
		if got := hl(rep, "logs"); len(got) != 0 {
			t.Errorf("about 61 errors a day must stay quiet: %v", got)
		}
	})
	w.logSince = now.Add(-6 * time.Hour)
	step("same errors on a week-old store", "7d", func(rep *ServerReport) {
		if got := hl(rep, "logs"); len(got) != 1 {
			t.Errorf("120 errors in the 6 hours kept must flag: %v", got)
		}
	})
	w.logSince = time.Time{}
	step("same errors over a full week", "7d", func(rep *ServerReport) {
		if got := hl(rep, "logs"); len(got) != 0 || rep.Sections.Logs.Partial {
			t.Errorf("120 errors in 7 days must stay quiet: %v %+v", got, rep.Sections.Logs.ReportFrame)
		}
	})
	w.logsOff = true
	step("logs kept locally", "1d", func(rep *ServerReport) {
		if lg := rep.Sections.Logs; lg.Skipped != "off" || lg.Errors != 0 || lg.From != nil {
			t.Errorf("logs %+v", lg)
		}
	})
	w.panel = &panel.PanelUpdate{Current: "0.2.3", Latest: &panel.Release{Version: "0.2.4"}, Available: true, HeldBy: &panel.PanelUpdateHold{Controller: "main"}}
	w.engineErr = errors.New("no container runtime")
	step("update and a stopped engine", "1d", func(rep *ServerReport) {
		up := rep.Sections.Updates
		if up.Panel != (ReportPanelVersion{Version: "0.2.3", Latest: "0.2.4", Available: true, HeldBy: "main"}) || up.Engine.Version != "" || up.Engine.Error != "no container runtime" {
			t.Errorf("versions %+v %+v", up.Panel, up.Engine)
		}
		if got := hl(rep, "updates"); !slices.Equal(got, []string{"info panel 0.2.4 is available, this server runs 0.2.3"}) {
			t.Errorf("highlights %v", got)
		}
	})
}

func TestLiveError(t *testing.T) {
	live, cancel := context.WithCancel(t.Context())
	defer cancel()
	gone, stop := context.WithCancel(t.Context())
	stop()
	locked := errors.New("database is locked")
	wrapped := fmt.Errorf("query: %w", context.DeadlineExceeded)
	for _, c := range []struct {
		name string
		ctx  context.Context
		errs []error
		want string
	}{
		{"none", live, []error{nil, nil}, ""},
		{"real first", live, []error{locked, nil}, "database is locked"},
		{"real after a timeout", gone, []error{context.DeadlineExceeded, locked}, "database is locked"},
		{"inner timeout", live, []error{wrapped, nil}, "PostgreSQL did not answer in time"},
		{"cut with no error", gone, []error{nil, nil}, "PostgreSQL did not answer in time"},
	} {
		if got := liveError(c.ctx, c.errs...); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestLogHighlightOnManyErrors(t *testing.T) {
	w := &world{q: storetest.Open(t).Q, logCounts: []logs.LevelCount{{Source: "container", Error: 200_000}}}
	rep := build(t, as("*:read"), w.sources(), "30d")
	checkInvariants(t, rep)
	found := false
	for _, h := range rep.Highlights {
		found = found || h.Section == "logs"
	}
	if !found {
		t.Fatalf("200000 errors in 30 days must flag: %v", rep.Highlights)
	}
}

func TestYearAlertsCountKeptDays(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	if err := st.Q.InsertAlertRule(ctx, db.InsertAlertRuleParams{ID: "egress", NodeID: store.LocalNode, Name: "new", Kind: "egress_new", Params: "{}", Severity: "warning", Channels: "[]", Enabled: 1, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	add := func(id, status string, at time.Time) {
		if err := st.Q.InsertAlertIncident(ctx, db.InsertAlertIncidentParams{ID: id, RuleID: "egress", Key: id, Severity: "warning", Title: "new destination", Status: status, StartedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	add("old", "open", now.Add(-90*day))
	w := &world{q: st.Q}
	for _, c := range []struct {
		total int
		flag  bool
	}{{599, false}, {601, true}} {
		for i := range c.total {
			add(fmt.Sprintf("n%d-%d", c.total, i), "resolved", now.Add(-time.Duration(i)*time.Hour))
		}
		rep := build(t, as("*:read"), w.sources(), "1y")
		a := rep.Sections.Alerts
		if !a.Partial || a.Opened["warning"] != int64(c.total) || a.Rules[0].Total != int64(c.total) {
			t.Fatalf("%d: partial %v opened %v rules %+v", c.total, a.Partial, a.Opened, a.Rules)
		}
		flagged := slices.ContainsFunc(rep.Highlights, func(h ReportHighlight) bool { return h.Section == "alerts" && strings.Contains(h.Text, "egress_new") })
		if flagged != c.flag {
			t.Fatalf("%d: noisy flag %v", c.total, flagged)
		}
		if _, err := st.DB.ExecContext(ctx, `DELETE FROM alert_incidents WHERE id != 'old'`); err != nil {
			t.Fatal(err)
		}
	}
}

func TestVulnScannerStatesSequence(t *testing.T) {
	scanned := now.Add(-2 * time.Hour)
	w := &world{q: storetest.Open(t).Q}
	fixable := []vulns.VulnAdvisory{{Severity: "critical", Fixable: true}}
	open := vulns.VulnCounts{Critical: 1}
	for _, step := range []struct {
		name      string
		status    vulns.VulnStatus
		advs      []vulns.VulnAdvisory
		skipped   string
		disabled  bool
		lastScan  bool
		highlight bool
	}{
		{"never set up", vulns.VulnStatus{}, nil, "off", false, false, false},
		{"engine chosen, no scan yet", vulns.VulnStatus{Engine: vulns.EngineTrivy}, nil, "", false, false, false},
		{"first scan finds a fixable critical", vulns.VulnStatus{Engine: vulns.EngineTrivy, LastScan: &scanned, Open: open}, fixable, "", false, true, true},
		{"scanner turned off", vulns.VulnStatus{Engine: vulns.EngineTrivy, Disabled: true, LastScan: &scanned, Open: open}, fixable, "", true, true, true},
		{"scanner on again", vulns.VulnStatus{Engine: vulns.EngineOSV, LastScan: &scanned, Open: open}, fixable, "", false, true, true},
		{"advisory fixed", vulns.VulnStatus{Engine: vulns.EngineOSV, LastScan: &scanned}, nil, "", false, true, false},
	} {
		w.vstatus, w.advs = &step.status, step.advs
		rep := build(t, as("*:read"), w.sources(), "1d")
		checkInvariants(t, rep)
		v := rep.Sections.Vulns
		if v.Skipped != step.skipped || v.Disabled != step.disabled || (v.LastScan != nil) != step.lastScan {
			t.Fatalf("%s: vulns %+v", step.name, v)
		}
		if step.skipped != "" && (v.AsOf != nil || v.Open != (vulns.VulnCounts{})) {
			t.Fatalf("%s: skipped section carries data: %+v", step.name, v)
		}
		got := false
		for _, h := range rep.Highlights {
			got = got || h.Section == "vulns"
		}
		if got != step.highlight {
			t.Fatalf("%s: vulns highlight %v: %+v", step.name, got, rep.Highlights)
		}
	}
}
