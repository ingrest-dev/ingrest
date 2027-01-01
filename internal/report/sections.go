package report

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/alerts"
	"github.com/ingrest-dev/ingrest/internal/backups"
	"github.com/ingrest-dev/ingrest/internal/egress"
	"github.com/ingrest-dev/ingrest/internal/firewall"
	"github.com/ingrest-dev/ingrest/internal/logs"
	"github.com/ingrest-dev/ingrest/internal/maint"
	"github.com/ingrest-dev/ingrest/internal/postgres"
	"github.com/ingrest-dev/ingrest/internal/shield"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/updlog"
	"github.com/ingrest-dev/ingrest/internal/vulns"
)

const (
	day               = 24 * time.Hour
	shieldKept        = 60 * day
	countersKept      = 8 * day
	dropsKept         = 14 * day
	sshFailuresKept   = 30 * day
	diskDaysWarn      = 7
	diskDaysCritical  = 2
	diskUsedWarn      = 90
	diskUsedCritical  = 95
	ackedStale        = 3 * day
	noisyPerDay       = 20
	certDaysWarn      = 14
	certDaysCritical  = 3
	backupStale       = 48 * time.Hour
	errorShare        = 0.05
	errorShareMinReqs = 100
	sshBruteForce     = 100
	signInsWarn       = 20
	maxMounts         = 8
	maxParts          = 6
	updateEntries     = 200
	updateLogKept     = 1000
	pgConnsWarn       = 90
	pgLagWarn         = 5 * time.Minute
	logErrorsPerDay   = 100
	engineWait        = 3 * time.Second
)

var pgWait = 3 * time.Second

type ReportSections struct {
	Host         *ReportHost         `json:"host,omitempty"`
	Disk         *ReportDisk         `json:"disk,omitempty"`
	Sites        *ReportSites        `json:"sites,omitempty"`
	Certificates *ReportCertificates `json:"certificates,omitempty"`
	Shield       *ReportShield       `json:"shield,omitempty"`
	Firewall     *ReportFirewall     `json:"firewall,omitempty"`
	SSH          *ReportSSH          `json:"ssh,omitempty"`
	Alerts       *ReportAlerts       `json:"alerts,omitempty"`
	Drift        *ReportDrift        `json:"drift,omitempty"`
	Runtime      *ReportRuntime      `json:"runtime,omitempty"`
	Vulns        *ReportVulns        `json:"vulns,omitempty"`
	Outbound     *ReportOutbound     `json:"outbound,omitempty"`
	Databases    *ReportDatabases    `json:"databases,omitempty"`
	Backups      *ReportBackups      `json:"backups,omitempty"`
	Cron         *ReportCron         `json:"cron,omitempty"`
	Jobs         *ReportJobs         `json:"jobs,omitempty"`
	Updates      *ReportUpdates      `json:"updates,omitempty"`
	Logs         *ReportLogs         `json:"logs,omitempty"`
	Crashes      *ReportCrashes      `json:"crashes,omitempty"`
	Containers   *ReportContainers   `json:"containers,omitempty"`
	Nodes        *ReportNodes        `json:"nodes,omitempty"`
	SignIns      *ReportSignIns      `json:"sign_ins,omitempty"`
}

func (s *Sources) jobs(w Window, out *ReportSections) []job {
	q := s.Q != nil
	return []job{
		section("host", "metrics:read", s.MetricStats != nil, &out.Host, func(ctx context.Context, r *ReportHost) error { return s.host(ctx, w, r) }),
		section("disk", "disk:read", s.Mounts != nil && s.DiskScan != nil, &out.Disk, func(ctx context.Context, r *ReportDisk) error { return s.disk(ctx, w, r) }),
		section("sites", "sites:read", s.Sites != nil && s.SiteTotals != nil && s.ShieldConfig != nil, &out.Sites, func(ctx context.Context, r *ReportSites) error { return s.sites(ctx, w, r) }),
		section("certificates", "certificates:read", s.Certs != nil, &out.Certificates, func(ctx context.Context, r *ReportCertificates) error { return s.certificates(ctx, w, r) }),
		section("shield", "shield:read", s.ShieldOverview != nil && s.ShieldTop != nil, &out.Shield, func(ctx context.Context, r *ReportShield) error { return s.shield(ctx, w, r) }),
		section("firewall", "firewall:read", q && s.FirewallCounters != nil && s.FirewallLists != nil && s.Fail2ban != nil, &out.Firewall, func(ctx context.Context, r *ReportFirewall) error { return s.firewall(ctx, w, r) }),
		section("ssh", "ssh:read", s.SSH != nil, &out.SSH, func(ctx context.Context, r *ReportSSH) error { return s.ssh(ctx, w, r) }),
		section("alerts", "alerts:read", q && s.Incidents != nil, &out.Alerts, func(ctx context.Context, r *ReportAlerts) error { return s.alerts(ctx, w, r) }),
		section("drift", "alerts:read", s.Drift != nil, &out.Drift, func(ctx context.Context, r *ReportDrift) error { return s.drift(w, r) }),
		section("runtime", "runtime:read", q && s.GuardState != nil, &out.Runtime, func(ctx context.Context, r *ReportRuntime) error { return s.runtime(ctx, w, r) }),
		section("vulns", "vulns:read", s.VulnStatus != nil && s.VulnAdvisories != nil && s.VulnResponses != nil, &out.Vulns, func(ctx context.Context, r *ReportVulns) error { return s.vulns(ctx, w, r) }),
		section("outbound", "egress:read", q && s.Outbound != nil, &out.Outbound, func(ctx context.Context, r *ReportOutbound) error { return s.outbound(ctx, w, r) }),
		section("databases", "postgres:read", q, &out.Databases, func(ctx context.Context, r *ReportDatabases) error { return s.databases(ctx, w, r) }),
		section("backups", "backups:read", s.Backups != nil, &out.Backups, func(ctx context.Context, r *ReportBackups) error { return s.backups(ctx, w, r) }),
		section("cron", "cron:read", s.CronFailing != nil && s.SysTasks != nil, &out.Cron, func(ctx context.Context, r *ReportCron) error { return s.cron(ctx, w, r) }),
		section("jobs", "jobs:read", q, &out.Jobs, func(ctx context.Context, r *ReportJobs) error { return s.jobsFailed(ctx, w, r) }),
		section("updates", "updates:read", s.OSUpdates != nil && s.UpdateLog != nil, &out.Updates, func(ctx context.Context, r *ReportUpdates) error { return s.updates(ctx, w, r) }),
		section("logs", "logs:read", s.LogCounts != nil, &out.Logs, func(ctx context.Context, r *ReportLogs) error { return s.logs(ctx, w, r) }),
		section("crashes", "panel:read", s.Crashes != nil, &out.Crashes, func(ctx context.Context, r *ReportCrashes) error { return s.crashes(ctx, w, r) }),
		section("containers", "containers:read", s.Containers != nil, &out.Containers, func(ctx context.Context, r *ReportContainers) error { return s.containers(ctx, w, r) }),
		section("nodes", "nodes:read", s.Nodes != nil, &out.Nodes, func(ctx context.Context, r *ReportNodes) error { return s.nodes(ctx, w, r) }),
		section("sign_ins", "audit:read", q, &out.SignIns, func(ctx context.Context, r *ReportSignIns) error { return s.signIns(ctx, w, r) }),
	}
}

type ReportStat struct {
	Avg float64 `json:"avg,omitempty"`
	P95 float64 `json:"p95,omitempty"`
	Max float64 `json:"max,omitempty"`
}

type ReportHost struct {
	ReportFrame
	Series map[string]ReportStat `json:"series,omitempty" doc:"cpu, iowait and steal in percent; load1 and load15; mem and swap in percent of total; net_rx, net_tx, disk_read and disk_write in bytes per second; http_req and http_5xx per second"`
}

var hostSeries = map[string]string{
	"host.cpu": "cpu", "host.cpu.iowait": "iowait", "host.cpu.steal": "steal",
	"host.load1": "load1", "host.load15": "load15",
	"host.net.rx": "net_rx", "host.net.tx": "net_tx", "host.disk.read": "disk_read", "host.disk.write": "disk_write",
	"host.http.req": "http_req", "host.http.5xx": "http_5xx",
}

func (s *Sources) host(ctx context.Context, w Window, r *ReportHost) error {
	stats, from, err := s.MetricStats(ctx, "host.", w.From, w.To)
	if err != nil {
		return err
	}
	from = from.UTC()
	r.From, r.Partial = &from, from.After(w.From)
	r.Series = map[string]ReportStat{}
	for series, name := range hostSeries {
		if st, ok := stats[series]; ok && st.Max != 0 {
			r.Series[name] = ReportStat{Avg: st.Avg, P95: st.P95, Max: st.Max}
		}
	}
	for _, name := range []string{"mem", "swap"} {
		used, ok1 := stats["host."+name+".used"]
		total, ok2 := stats["host."+name+".total"]
		if ok1 && ok2 && total.Max > 0 {
			pct := func(v float64) float64 { return float64(int(v/total.Max*1000+0.5)) / 10 }
			r.Series[name] = ReportStat{Avg: pct(used.Avg), P95: pct(used.P95), Max: pct(used.Max)}
		}
	}
	return nil
}

type ReportMount struct {
	Path    string  `json:"path,omitempty"`
	FSType  string  `json:"fstype,omitempty"`
	Total   int64   `json:"total,omitempty"`
	Free    int64   `json:"free,omitempty"`
	UsedPct float64 `json:"used_pct,omitempty"`
	Days    float64 `json:"days,omitempty" doc:"Days until full at the growth rate of the last week"`
}

type ReportDiskScan struct {
	At    time.Time            `json:"at,omitzero"`
	Parts []maint.DiskScanPart `json:"parts,omitempty" doc:"Largest categories of the last daily scan"`
}

type ReportDisk struct {
	ReportFrame
	Mounts      []ReportMount   `json:"mounts,omitempty" doc:"Fullest filesystems first"`
	MountsTotal int             `json:"mounts_total,omitempty"`
	Scan        *ReportDiskScan `json:"scan,omitempty" doc:"Missing until the first scan ran"`
}

func (s *Sources) disk(ctx context.Context, w Window, r *ReportDisk) error {
	r.asOf(w.To)
	r.Mounts = []ReportMount{}
	for _, m := range s.Mounts(ctx) {
		if m.Total <= 0 {
			continue
		}
		pct := float64(int(float64(m.Total-m.Free)/float64(m.Total)*1000+0.5)) / 10
		r.Mounts = append(r.Mounts, ReportMount{Path: clipName(m.Path), FSType: m.FSType, Total: m.Total, Free: m.Free, UsedPct: pct, Days: m.Days})
		switch {
		case m.Days > 0 && m.Days < diskDaysCritical:
			r.flag("critical", "disk", "disk_get", "%s fills up in %.1f days", m.Path, m.Days)
		case pct >= diskUsedCritical:
			r.flag("critical", "disk", "disk_get", "%s is %.1f%% full", m.Path, pct)
		case m.Days > 0 && m.Days < diskDaysWarn:
			r.flag("warning", "disk", "disk_get", "%s fills up in %.1f days", m.Path, m.Days)
		case pct >= diskUsedWarn:
			r.flag("warning", "disk", "disk_get", "%s is %.1f%% full", m.Path, pct)
		}
	}
	r.MountsTotal = len(r.Mounts)
	slices.SortStableFunc(r.Mounts, func(a, b ReportMount) int { return cmp.Compare(b.UsedPct, a.UsedPct) })
	r.Mounts = top(r.Mounts, maxMounts)
	scan, ok, err := s.DiskScan(ctx)
	if err != nil {
		return err
	}
	if ok {
		parts := slices.Clone(scan.Parts)
		slices.SortStableFunc(parts, func(a, b maint.DiskScanPart) int { return cmp.Compare(b.Size, a.Size) })
		r.Scan = &ReportDiskScan{At: scan.At.UTC(), Parts: top(parts, maxParts)}
	}
	return nil
}

type ReportSiteTraffic struct {
	Site     string   `json:"site,omitempty"`
	Requests int64    `json:"requests,omitempty"`
	S5xx     int64    `json:"s5xx,omitempty"`
	ErrorPct float64  `json:"error_pct,omitempty" doc:"5xx share of requests in percent"`
	P95      *float64 `json:"p95,omitempty" doc:"Upstream response time in milliseconds"`
}

type ReportSites struct {
	ReportFrame
	Total    int                 `json:"total,omitempty"`
	Enabled  int                 `json:"enabled,omitempty"`
	Shield   map[string]int      `json:"shield,omitempty" doc:"Enabled sites per Shield mode"`
	Requests int64               `json:"requests,omitempty"`
	S4xx     int64               `json:"s4xx,omitempty"`
	S5xx     int64               `json:"s5xx,omitempty"`
	Blocked  int64               `json:"blocked,omitempty"`
	Top      []ReportSiteTraffic `json:"top,omitempty" doc:"Busiest sites"`
}

func round1(v *float64) *float64 {
	if v == nil {
		return nil
	}
	r := math.Round(*v*10) / 10
	return &r
}

func pct(part, whole int64) float64 {
	if whole == 0 {
		return 0
	}
	return float64(int(float64(part)/float64(whole)*1000+0.5)) / 10
}

func (s *Sources) sites(ctx context.Context, w Window, r *ReportSites) error {
	r.window(w, 400*day, time.Hour)
	list, err := s.Sites(ctx)
	if err != nil {
		return err
	}
	cfg, err := s.ShieldConfig(ctx)
	if err != nil {
		return err
	}
	r.Total, r.Shield = len(list), map[string]int{}
	for _, site := range list {
		if site.Enabled {
			r.Enabled++
			r.Shield[cmp.Or(cfg.Mode(site.ID), shield.ModeOff)]++
		}
	}
	totals, err := s.SiteTotals(ctx, w.From, w.To)
	if err != nil {
		return err
	}
	r.Top = []ReportSiteTraffic{}
	for _, t := range totals {
		r.Requests += t.Requests
		r.S4xx += t.S4xx
		r.S5xx += t.S5xx
		r.Blocked += t.Blocked
		share := pct(t.S5xx, t.Requests)
		if len(r.Top) < topN {
			r.Top = append(r.Top, ReportSiteTraffic{Site: clipName(t.Site), Requests: t.Requests, S5xx: t.S5xx, ErrorPct: share, P95: round1(t.P95)})
		}
		if t.Requests >= errorShareMinReqs && share > errorShare*100 {
			r.flag("warning", "sites", "sites_get_analytics", "%s answers 5xx to %.1f%% of %d requests", t.Site, share, t.Requests)
		}
	}
	return nil
}

type ReportCert struct {
	Name     string     `json:"name,omitempty"`
	Status   string     `json:"status,omitempty"`
	NotAfter *time.Time `json:"not_after,omitempty"`
	Days     *int       `json:"days,omitempty" doc:"Whole days left"`
	Error    string     `json:"error,omitempty"`
}

type ReportCertificates struct {
	ReportFrame
	Total    int          `json:"total,omitempty"`
	Valid    int          `json:"valid,omitempty"`
	Expiring []ReportCert `json:"expiring,omitempty" doc:"Valid certificates ending within 14 days, soonest first"`
	Failing  []ReportCert `json:"failing,omitempty" doc:"Failed or expired certificates, or ones with a renewal error"`
}

func (s *Sources) certificates(ctx context.Context, w Window, r *ReportCertificates) error {
	r.asOf(w.To)
	list, err := s.Certs(ctx)
	if err != nil {
		return err
	}
	r.Total, r.Expiring, r.Failing = len(list), []ReportCert{}, []ReportCert{}
	for _, c := range list {
		rc := ReportCert{Name: clipName(c.Name), Status: c.Status, NotAfter: c.NotAfter, Error: clipErr(c.LastError)}
		if c.NotAfter != nil {
			d := int(c.NotAfter.Sub(w.To) / day)
			rc.Days = &d
		}
		switch c.Status {
		case "failed", "expired":
			r.Failing = append(r.Failing, rc)
			r.flag("critical", "certificates", "certs_list", "certificate %s is %s", c.Name, c.Status)
			continue
		case "valid":
			r.Valid++
		}
		if c.Status == "valid" && rc.Days != nil && *rc.Days < certDaysWarn {
			r.Expiring = append(r.Expiring, rc)
			sev := "warning"
			if *rc.Days < certDaysCritical {
				sev = "critical"
			}
			r.flag(sev, "certificates", "certs_list", "certificate %s ends in %d days", c.Name, *rc.Days)
		} else if c.LastError != "" {
			r.Failing = append(r.Failing, rc)
		}
	}
	slices.SortStableFunc(r.Expiring, func(a, b ReportCert) int { return cmp.Compare(*a.Days, *b.Days) })
	r.Expiring, r.Failing = top(r.Expiring, topN), top(r.Failing, topN)
	return nil
}

type ReportShieldTotals struct {
	Requests   int64 `json:"requests,omitempty"`
	Blocked    int64 `json:"blocked,omitempty"`
	Limited    int64 `json:"limited,omitempty"`
	Logged     int64 `json:"logged,omitempty"`
	Challenged int64 `json:"challenged,omitempty"`
	Passed     int64 `json:"passed,omitempty" doc:"Solved browser checks"`
}

type ReportShieldRule struct {
	RuleID string `json:"rule_id,omitempty"`
	Name   string `json:"name,omitempty"`
	Hits   int64  `json:"hits,omitempty"`
}

type ReportShield struct {
	ReportFrame
	Totals  ReportShieldTotals   `json:"totals,omitzero"`
	Banned  int                  `json:"banned,omitempty" doc:"Addresses in the firewall blocklist added by Shield now"`
	Rules   []ReportShieldRule   `json:"rules,omitempty" doc:"Rules with the most hits"`
	Sources []ReportShieldSource `json:"sources,omitempty" doc:"Networks and countries with the most events"`
}

type ReportShieldSource struct {
	Key     string `json:"key,omitempty" doc:"AS number with the AS prefix, or a country code"`
	Kind    string `json:"kind,omitempty" enum:"asn,country"`
	Name    string `json:"name,omitempty" doc:"Organization of the autonomous system"`
	Country string `json:"country,omitempty"`
	Events  int64  `json:"events,omitempty"`
	IPs     int64  `json:"ips,omitempty"`
}

func (s *Sources) shield(ctx context.Context, w Window, r *ReportShield) error {
	r.window(w, shieldKept, 30*time.Minute)
	hours := min(w.Hours(), int(shieldKept/time.Hour))
	ov, err := s.ShieldOverview(ctx, hours)
	if err != nil {
		return err
	}
	r.Totals, r.Banned = ReportShieldTotals(ov.Totals), ov.Banned
	rules := slices.Clone(ov.RuleHits)
	slices.SortStableFunc(rules, func(a, b shield.ShieldRuleHits) int { return cmp.Compare(b.Hits, a.Hits) })
	names := map[string]string{}
	if s.ShieldConfig != nil {
		cfg, err := s.ShieldConfig(ctx)
		if err != nil {
			return err
		}
		for _, rule := range cfg.Rules {
			names[rule.ID] = rule.Name
		}
	}
	r.Rules = []ReportShieldRule{}
	for _, h := range top(rules, topN) {
		r.Rules = append(r.Rules, ReportShieldRule{RuleID: h.RuleID, Name: clipName(names[h.RuleID]), Hits: h.Hits})
	}
	src, err := s.ShieldTop(ctx, hours, topN)
	if err != nil {
		return err
	}
	r.Sources = []ReportShieldSource{}
	for _, x := range top(src, topN) {
		x.Name = clipName(x.Name)
		r.Sources = append(r.Sources, ReportShieldSource(x))
	}
	return nil
}

type ReportCounter struct {
	Key     string `json:"key,omitempty"`
	Name    string `json:"name,omitempty" doc:"Name of the IP list for list:<id> keys"`
	Packets int64  `json:"packets,omitempty"`
}

type ReportDropSource struct {
	IP      string `json:"ip,omitempty"`
	Packets int64  `json:"packets,omitempty"`
}

type ReportDropPort struct {
	Protocol string `json:"protocol,omitempty"`
	Port     int64  `json:"port,omitempty"`
	Packets  int64  `json:"packets,omitempty"`
}

type ReportListError struct {
	Name  string `json:"name,omitempty"`
	Error string `json:"error,omitempty"`
}

type ReportFail2ban struct {
	Running     bool `json:"running,omitempty"`
	Jails       int  `json:"jails,omitempty"`
	Banned      int  `json:"banned,omitempty"`
	TotalBanned int  `json:"total_banned,omitempty" doc:"Since fail2ban started, not for the window"`
}

type ReportFirewall struct {
	ReportFrame
	Counters    []ReportCounter    `json:"counters,omitempty" doc:"Rules with the most matched packets"`
	DropSources []ReportDropSource `json:"drop_sources,omitempty"`
	DropPorts   []ReportDropPort   `json:"drop_ports,omitempty"`
	ListEntries int                `json:"list_entries,omitempty" doc:"Prefixes in the loaded IP lists now"`
	ListErrors  []ReportListError  `json:"list_errors,omitempty"`
	Fail2ban    *ReportFail2ban    `json:"fail2ban,omitempty" doc:"Missing when fail2ban is not installed"`
}

func (s *Sources) firewall(ctx context.Context, w Window, r *ReportFirewall) error {
	r.window(w, countersKept, time.Hour)
	hours := min(w.Hours(), int(countersKept/time.Hour))
	counters, err := s.FirewallCounters(ctx, hours)
	if err != nil {
		return err
	}
	lists, err := s.FirewallLists(ctx)
	if err != nil {
		return err
	}
	names := map[string]string{}
	for _, l := range lists {
		names["list:"+l.ID] = l.Name
	}
	slices.SortStableFunc(counters, func(a, b firewall.Counter) int { return cmp.Compare(b.Packets, a.Packets) })
	r.Counters = []ReportCounter{}
	for _, c := range top(counters, topN) {
		r.Counters = append(r.Counters, ReportCounter{Key: clipName(c.Key), Name: clipName(names[c.Key]), Packets: c.Packets})
	}
	from := w.To.Add(-dropsKept)
	if from.Before(w.From) {
		from = w.From
	}
	srcs, err := s.Q.ReportFirewallDropSources(ctx, db.ReportFirewallDropSourcesParams{NodeID: store.LocalNode, At: from, Limit: topN})
	if err != nil {
		return err
	}
	r.DropSources = []ReportDropSource{}
	for _, d := range srcs {
		r.DropSources = append(r.DropSources, ReportDropSource{IP: d.IP, Packets: d.Packets})
	}
	ports, err := s.Q.ReportFirewallDropPorts(ctx, db.ReportFirewallDropPortsParams{NodeID: store.LocalNode, At: from, Limit: topN})
	if err != nil {
		return err
	}
	r.DropPorts = []ReportDropPort{}
	for _, d := range ports {
		r.DropPorts = append(r.DropPorts, ReportDropPort(d))
	}
	r.ListErrors = []ReportListError{}
	for _, l := range lists {
		r.ListEntries += l.Entries
		if l.Error != "" {
			r.ListErrors = append(r.ListErrors, ReportListError{Name: clipName(l.Name), Error: clipErr(l.Error)})
		}
	}
	r.ListErrors = top(r.ListErrors, topN)
	f2b, err := s.Fail2ban(ctx)
	if err != nil {
		return err
	}
	if f2b != nil && f2b.Installed {
		fb := &ReportFail2ban{Running: f2b.Running, Jails: len(f2b.Jails)}
		for _, j := range f2b.Jails {
			fb.Banned += j.Banned
			fb.TotalBanned += j.TotalBanned
		}
		r.Fail2ban = fb
	}
	return nil
}

type ReportSSH struct {
	ReportFrame
	Logins       int64            `json:"logins,omitempty"`
	Users        []logs.SSHCount  `json:"users,omitempty" doc:"Users with the most logins"`
	IPs          int64            `json:"ips,omitempty" doc:"Addresses the logins came from"`
	Methods      map[string]int64 `json:"methods,omitempty"`
	Failed       int64            `json:"failed,omitempty" doc:"Failed attempts"`
	FailedIPs    int64            `json:"failed_ips,omitempty"`
	TopFailures  []logs.SSHCount  `json:"top_failures,omitempty" doc:"Addresses with the most failed attempts"`
	FailuresFrom time.Time        `json:"failures_from,omitzero" doc:"Failed attempts are kept for 30 days"`
}

func sshTop(list []logs.SSHCount) []logs.SSHCount {
	out := []logs.SSHCount{}
	for _, c := range top(list, topN) {
		out = append(out, logs.SSHCount{Name: clipName(c.Name), Count: c.Count})
	}
	return out
}

func (s *Sources) ssh(ctx context.Context, w Window, r *ReportSSH) error {
	r.window(w, 400*day, time.Hour)
	sum, err := s.SSH(ctx, w.From)
	if err != nil {
		return err
	}
	r.Logins, r.IPs, r.Methods = sum.Logins, sum.IPs, sum.Methods
	r.Failed, r.FailedIPs = sum.Failed, sum.FailedIPs
	r.Users, r.TopFailures = sshTop(sum.Users), sshTop(sum.TopFailures)
	r.FailuresFrom = w.From.Truncate(time.Hour)
	if kept := w.To.Add(-sshFailuresKept); kept.After(w.From) {
		r.FailuresFrom, r.Partial = kept.Truncate(time.Hour), true
	}
	if sum.Failed >= sshBruteForce {
		r.flag("warning", "ssh", "ssh_get", "%d failed SSH logins from %d addresses", sum.Failed, sum.FailedIPs)
	}
	return nil
}

type ReportRuleCount struct {
	RuleID   string `json:"rule_id,omitempty"`
	Kind     string `json:"kind,omitempty" doc:"Kind of the alert rule"`
	Severity string `json:"severity,omitempty"`
	Total    int64  `json:"total,omitempty"`
}

type ReportIncident struct {
	Title    string    `json:"title,omitempty"`
	Severity string    `json:"severity,omitempty"`
	Since    time.Time `json:"since,omitzero"`
	Acked    bool      `json:"acked,omitempty"`
}

type ReportAlerts struct {
	ReportFrame
	Opened   map[string]int64  `json:"opened,omitempty" doc:"Incidents opened in the window per severity"`
	Rules    []ReportRuleCount `json:"rules,omitempty" doc:"Rules that opened the most incidents in the window"`
	Resolved map[string]int64  `json:"resolved,omitempty" doc:"Incidents resolved in the window per severity"`
	Firing   int               `json:"firing,omitempty" doc:"Open now"`
	Unacked  int               `json:"unacked,omitempty" doc:"Open now and not acknowledged"`
	Open     []ReportIncident  `json:"open,omitempty" doc:"Open now, critical and oldest first"`
}

func (s *Sources) alerts(ctx context.Context, w Window, r *ReportAlerts) error {
	r.window(w, alerts.ResolvedKeep, 0)
	opened, err := s.Q.ReportIncidentsOpened(ctx, *r.From)
	if err != nil {
		return err
	}
	r.Opened, r.Rules = map[string]int64{}, []ReportRuleCount{}
	for _, o := range opened {
		r.Opened[o.Severity] += o.Total
		r.Rules = append(r.Rules, ReportRuleCount{RuleID: o.RuleID, Kind: o.Kind, Severity: o.Severity, Total: o.Total})
	}
	slices.SortStableFunc(r.Rules, func(a, b ReportRuleCount) int { return cmp.Compare(b.Total, a.Total) })
	r.Rules = top(r.Rules, topN)
	days := max(1, int64(w.To.Sub(*r.From)/day))
	if len(r.Rules) > 0 && r.Rules[0].Total >= noisyPerDay*days {
		n := r.Rules[0]
		r.flag("info", "alerts", "alerts_get", "rule %s opened %d incidents; tune it if they are noise", cmp.Or(n.Kind, n.RuleID), n.Total)
	}
	resolved, err := s.Q.ReportIncidentsResolved(ctx, sql.NullTime{Time: *r.From, Valid: true})
	if err != nil {
		return err
	}
	r.Resolved = map[string]int64{}
	for _, o := range resolved {
		r.Resolved[o.Severity] += o.Total
	}
	firing, _, err := s.Incidents(ctx, 0)
	if err != nil {
		return err
	}
	r.Firing, r.Open = len(firing), []ReportIncident{}
	critical, warning := 0, 0
	var firstWarning, stale *alerts.AlertIncident
	for _, i := range firing {
		if i.AckedAt == nil {
			r.Unacked++
		}
		switch {
		case i.Severity == "critical":
			critical++
		case i.Severity == "warning" && i.AckedAt == nil:
			warning++
			if firstWarning == nil || i.StartedAt.Before(firstWarning.StartedAt) {
				firstWarning = &i
			}
		}
		if i.AckedAt != nil && w.To.Sub(i.StartedAt) >= ackedStale && (stale == nil || i.StartedAt.Before(stale.StartedAt)) {
			stale = &i
		}
		r.Open = append(r.Open, ReportIncident{Title: clipName(i.Title), Severity: i.Severity, Since: i.StartedAt.UTC(), Acked: i.AckedAt != nil})
	}
	if warning > 0 {
		r.flag("warning", "alerts", "alerts_get", "%d warning incidents open and not acknowledged, oldest: %s", warning, firstWarning.Title)
	}
	if stale != nil {
		r.flag("warning", "alerts", "alerts_get", "acknowledged incident still firing for %d days: %s", int(w.To.Sub(stale.StartedAt)/day), stale.Title)
	}
	slices.SortStableFunc(r.Open, func(a, b ReportIncident) int {
		return cmp.Or(cmp.Compare(severityRank[a.Severity], severityRank[b.Severity]), a.Since.Compare(b.Since))
	})
	r.Open = top(r.Open, topN)
	if critical > 0 {
		r.flag("critical", "alerts", "alerts_get", "%d critical incidents open, first: %s", critical, r.Open[0].Title)
	}
	return nil
}

type ReportDriftItem struct {
	Code string    `json:"code,omitempty"`
	Key  string    `json:"key,omitempty"`
	At   time.Time `json:"at,omitzero"`
}

type ReportDrift struct {
	ReportFrame
	Total int               `json:"total,omitempty"`
	Items []ReportDriftItem `json:"items,omitempty" doc:"Newest first"`
}

func (s *Sources) drift(w Window, r *ReportDrift) error {
	r.asOf(w.To)
	items := s.Drift()
	r.Total, r.Items = len(items), []ReportDriftItem{}
	for _, it := range items {
		r.Items = append(r.Items, ReportDriftItem{Code: it.Code, Key: clipName(it.Key), At: it.At.UTC()})
	}
	slices.SortStableFunc(r.Items, func(a, b ReportDriftItem) int { return b.At.Compare(a.At) })
	r.Items = top(r.Items, topN)
	return nil
}

type ReportWorkloadCount struct {
	Workload string `json:"workload,omitempty"`
	Total    int64  `json:"total,omitempty"`
}

type ReportRuntime struct {
	ReportFrame
	Agent     string                `json:"agent,omitempty" enum:"off,running,down"`
	Rules     []ReportRuleCount     `json:"rules,omitempty" doc:"Rules with the most findings seen in the window; total counts distinct findings, not hits"`
	Workloads []ReportWorkloadCount `json:"workloads,omitempty" doc:"Workloads with the most findings seen in the window"`
}

func (s *Sources) runtime(ctx context.Context, w Window, r *ReportRuntime) error {
	r.window(w, 0, 0)
	r.Agent = s.GuardState(ctx)
	if r.Agent == "down" {
		r.flag("warning", "runtime", "guard_get", "runtime security agent is down")
	}
	rules, err := s.Q.ReportGuardFindingsByRule(ctx, db.ReportGuardFindingsByRuleParams{NodeID: store.LocalNode, LastSeen: w.From, Limit: topN})
	if err != nil {
		return err
	}
	r.Rules = []ReportRuleCount{}
	for _, x := range rules {
		r.Rules = append(r.Rules, ReportRuleCount{RuleID: x.Rule, Severity: x.Severity, Total: x.Total})
	}
	crit, err := s.Q.ReportGuardCritical(ctx, db.ReportGuardCriticalParams{NodeID: store.LocalNode, LastSeen: w.From})
	if err != nil {
		return err
	}
	var critical int64
	var critRules []string
	for _, x := range crit {
		critical += x.Total
		critRules = append(critRules, x.Rule)
	}
	if critical > 0 {
		r.flag("critical", "runtime", "guard_list_findings", "%d critical runtime findings: %s", critical, strings.Join(critRules, ", "))
	}
	wl, err := s.Q.ReportGuardFindingsByWorkload(ctx, db.ReportGuardFindingsByWorkloadParams{NodeID: store.LocalNode, LastSeen: w.From, Limit: topN})
	if err != nil {
		return err
	}
	r.Workloads = []ReportWorkloadCount{}
	for _, x := range wl {
		r.Workloads = append(r.Workloads, ReportWorkloadCount{Workload: clipName(x.Workload), Total: x.Total})
	}
	return nil
}

type ReportVulns struct {
	ReportFrame
	Disabled        bool             `json:"disabled,omitempty" doc:"The scanner is turned off: the counts come from its last scan"`
	LastScan        *time.Time       `json:"last_scan,omitempty"`
	LastError       string           `json:"last_error,omitempty"`
	Open            vulns.VulnCounts `json:"open,omitzero"`
	KEV             int              `json:"kev,omitempty"`
	FixableCritical int              `json:"fixable_critical,omitempty" doc:"Open critical advisories with a fixed version for every finding"`
	Responses       int              `json:"responses,omitempty" doc:"Open responses (quarantine or other actions)"`
}

func (s *Sources) vulns(ctx context.Context, w Window, r *ReportVulns) error {
	st, err := s.VulnStatus(ctx)
	if err != nil {
		return err
	}
	if st.Engine == "" {
		r.Skipped = "off"
		return nil
	}
	r.asOf(w.To)
	r.Disabled, r.LastScan, r.LastError, r.Open, r.KEV = st.Disabled, st.LastScan, clipErr(st.LastError), st.Open, st.KEV
	adv, err := s.VulnAdvisories(ctx, false)
	if err != nil {
		return err
	}
	for _, a := range adv {
		if a.Severity == "critical" && a.Fixable {
			r.FixableCritical++
		}
	}
	resp, err := s.VulnResponses(ctx, true)
	if err != nil {
		return err
	}
	r.Responses = len(resp)
	if r.FixableCritical > 0 {
		r.flag("critical", "vulns", "vulns_list_advisories", "%d critical vulnerabilities have a fix", r.FixableCritical)
	}
	return nil
}

type ReportOutbound struct {
	ReportFrame
	Conns           int64                    `json:"conns,omitempty"`
	Queries         int64                    `json:"queries,omitempty"`
	NXDomain        int64                    `json:"nxdomain,omitempty"`
	ServFail        int64                    `json:"servfail,omitempty"`
	Blocked         int64                    `json:"blocked,omitempty"`
	NewDestinations int64                    `json:"new_destinations,omitempty" doc:"Destinations first seen in the window"`
	Workloads       []ReportOutboundWorkload `json:"workloads,omitempty" doc:"Workloads with the most connections"`
}

type ReportOutboundWorkload struct {
	Workload string `json:"workload,omitempty"`
	Conns    int64  `json:"conns,omitempty"`
	Queries  int64  `json:"queries,omitempty"`
	NXDomain int64  `json:"nxdomain,omitempty"`
	ServFail int64  `json:"servfail,omitempty"`
	Blocked  int64  `json:"blocked,omitempty"`
	Cached   int64  `json:"cached,omitempty"`
}

func outboundRange(span time.Duration) (string, time.Duration) {
	for _, r := range []struct {
		name string
		d    time.Duration
	}{{"1h", time.Hour}, {"24h", day}, {"7d", 7 * day}} {
		if span <= r.d {
			return r.name, r.d
		}
	}
	return "30d", 30 * day
}

func (s *Sources) outbound(ctx context.Context, w Window, r *ReportOutbound) error {
	rng, d := outboundRange(w.Span())
	from := w.To.Add(-d).Truncate(time.Hour)
	r.From = &from
	r.Partial = d < w.Span()
	sum, err := s.Outbound(ctx, rng)
	if err != nil {
		return err
	}
	for _, h := range sum.Hours {
		r.Conns += h.Conns
		r.Queries += h.Queries
		r.NXDomain += h.NXDomain
		r.ServFail += h.ServFail
		r.Blocked += h.Blocked
	}
	wl := slices.Clone(sum.Workloads)
	slices.SortStableFunc(wl, func(a, b egress.OutboundWorkloadStat) int { return cmp.Compare(b.Conns, a.Conns) })
	r.Workloads = []ReportOutboundWorkload{}
	for _, x := range top(wl, topN) {
		x.Workload = clipName(x.Workload)
		r.Workloads = append(r.Workloads, ReportOutboundWorkload(x))
	}
	r.NewDestinations, err = s.Q.ReportNewDestinations(ctx, db.ReportNewDestinationsParams{NodeID: store.LocalNode, FirstSeen: from})
	return err
}

type ReportPitr struct {
	Instance     string     `json:"instance,omitempty"`
	LastBackupAt *time.Time `json:"last_backup_at,omitempty"`
	Error        string     `json:"error,omitempty"`
}

type ReportPgInstance struct {
	Name           string `json:"name,omitempty"`
	SizeBytes      int64  `json:"size_bytes,omitempty"`
	Connections    int    `json:"connections,omitempty" doc:"Client connections now"`
	MaxConnections int    `json:"max_connections,omitempty"`
	Busy           bool   `json:"busy,omitempty" doc:"A job holds it now: not read"`
	Error          string `json:"error,omitempty"`
}

type ReportPgReplica struct {
	Instance   string  `json:"instance,omitempty"`
	Replica    string  `json:"replica,omitempty"`
	LagSeconds float64 `json:"lag_seconds,omitempty"`
	LagBytes   int64   `json:"lag_bytes,omitempty"`
	Unknown    bool    `json:"unknown,omitempty" doc:"Disconnected or busy: the lag is not known"`
}

type ReportDatabases struct {
	ReportFrame
	Instances int                `json:"instances,omitempty"`
	Kinds     map[string]int     `json:"kinds,omitempty" doc:"Instances per kind"`
	Managed   []ReportPgInstance `json:"managed,omitempty" doc:"Managed instances now: unreachable first, then the largest"`
	Replicas  []ReportPgReplica  `json:"replicas,omitempty" doc:"Streaming replicas of this server's instances, unknown and most behind first"`
	Pitr      []ReportPitr       `json:"pitr,omitempty" doc:"Instances with continuous archiving on, failing first"`
	LiveError string             `json:"live_error,omitempty" doc:"Reading sizes, connections or replica lag failed"`
}

func (s *Sources) databases(ctx context.Context, w Window, r *ReportDatabases) error {
	r.asOf(w.To)
	list, err := s.Q.ListPgInstances(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	names := map[string]string{}
	r.Instances, r.Kinds = len(list), map[string]int{}
	for _, i := range list {
		r.Kinds[i.Kind]++
		names[i.ID] = i.Name
	}
	pitr, err := s.Q.ListPgPitr(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	r.Pitr = []ReportPitr{}
	for _, p := range pitr {
		if p.Enabled == 0 {
			continue
		}
		name := cmp.Or(names[p.InstanceID], p.InstanceID)
		rp := ReportPitr{Instance: clipName(name), Error: clipErr(p.LastError)}
		if p.LastBackupAt.Valid {
			t := p.LastBackupAt.Time.UTC()
			rp.LastBackupAt = &t
		}
		switch {
		case p.LastError != "":
			r.flag("warning", "databases", "postgres_get_pitr", "PostgreSQL archiving of %s fails: %s", name, p.LastError)
		case rp.LastBackupAt != nil && w.To.Sub(*rp.LastBackupAt) > backupStale:
			r.flag("warning", "databases", "postgres_get_pitr", "no PostgreSQL base backup of %s for %d hours", name, int(w.To.Sub(*rp.LastBackupAt).Hours()))
		}
		r.Pitr = append(r.Pitr, rp)
	}
	slices.SortStableFunc(r.Pitr, func(a, b ReportPitr) int { return cmpBool(b.Error != "", a.Error != "") })
	r.Pitr = top(r.Pitr, topN)
	s.pgLive(ctx, r)
	return nil
}

func (s *Sources) pgLive(ctx context.Context, r *ReportDatabases) {
	ctx, cancel := context.WithTimeout(ctx, pgWait)
	defer cancel()
	var (
		wg              sync.WaitGroup
		stats           []postgres.PgStat
		lags            []postgres.ReplicaLag
		errStat, errLag error
	)
	if s.PgStats != nil {
		wg.Go(func() { stats, errStat = s.PgStats(ctx) })
	}
	if s.PgReplicas != nil {
		wg.Go(func() { lags, errLag = s.PgReplicas(ctx) })
	}
	wg.Wait()
	r.LiveError = liveError(ctx, errStat, errLag)
	for _, st := range stats {
		r.Managed = append(r.Managed, ReportPgInstance{Name: clipName(st.Instance), SizeBytes: st.Size, Connections: st.Connections, MaxConnections: st.MaxConn, Busy: st.Busy, Error: clipErr(st.Error)})
		if st.Error == "" && st.MaxConn > 0 && st.Connections*100 >= st.MaxConn*pgConnsWarn {
			r.flag("warning", "databases", "postgres_get_instance", "PostgreSQL %s uses %d of %d connections", st.Instance, st.Connections, st.MaxConn)
		}
	}
	slices.SortStableFunc(r.Managed, func(a, b ReportPgInstance) int {
		return cmp.Or(cmpBool(b.Error != "", a.Error != ""), cmp.Compare(b.SizeBytes, a.SizeBytes), cmp.Compare(a.Name, b.Name))
	})
	if stats != nil {
		r.Managed = top(r.Managed, topN)
	}
	for _, l := range lags {
		rp := ReportPgReplica{Instance: clipName(l.Instance), Replica: clipName(l.Label), Unknown: l.Unknown}
		if !l.Unknown {
			rp.LagSeconds, rp.LagBytes = math.Round(l.Lag*10)/10, l.LagBytes
			if l.Lag >= pgLagWarn.Seconds() {
				r.flag("warning", "databases", "postgres_get_replication", "PostgreSQL replica %s of %s is %d seconds behind", l.Label, l.Instance, int(l.Lag))
			}
		}
		r.Replicas = append(r.Replicas, rp)
	}
	slices.SortStableFunc(r.Replicas, func(a, b ReportPgReplica) int {
		return cmp.Or(cmpBool(b.Unknown, a.Unknown), cmp.Compare(b.LagSeconds, a.LagSeconds))
	})
	if lags != nil {
		r.Replicas = top(r.Replicas, topN)
	}
}

func liveError(ctx context.Context, errs ...error) string {
	late := ctx.Err() != nil
	for _, err := range errs {
		switch {
		case err == nil:
		case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
			late = true
		default:
			return clipErr(err.Error())
		}
	}
	if late {
		return "PostgreSQL did not answer in time"
	}
	return ""
}

func cmpBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

type ReportBackupSet struct {
	Name        string     `json:"name,omitempty"`
	LastSuccess *time.Time `json:"last_success,omitempty"`
	Failures    []string   `json:"failures,omitempty" doc:"Kinds of the current failures"`
	Error       string     `json:"error,omitempty"`
}

type ReportBackups struct {
	ReportFrame
	Sets      int               `json:"sets,omitempty"`
	Scheduled int               `json:"scheduled,omitempty"`
	Failing   []ReportBackupSet `json:"failing,omitempty"`
	Stale     []ReportBackupSet `json:"stale,omitempty" doc:"Scheduled sets without a successful run for 48 hours, or 7 days when a computer keeps the copies"`
}

func (s *Sources) backups(ctx context.Context, w Window, r *ReportBackups) error {
	r.asOf(w.To)
	list, err := s.Backups(ctx)
	if err != nil {
		return err
	}
	r.Sets, r.Failing, r.Stale = len(list), []ReportBackupSet{}, []ReportBackupSet{}
	for _, h := range list {
		set := ReportBackupSet{Name: clipName(h.Name), LastSuccess: h.LastSuccess}
		if h.Scheduled {
			r.Scheduled++
		}
		if len(h.Failures) > 0 {
			for _, f := range h.Failures {
				set.Failures = append(set.Failures, f.Kind)
			}
			set.Error = clipErr(h.Failures[0].Error)
			r.Failing = append(r.Failing, set)
			r.flag("critical", "backups", "backups_get", "backup %s fails: %s", h.Name, h.Failures[0].Error)
			continue
		}
		last := h.CreatedAt
		if h.LastSuccess != nil {
			last = *h.LastSuccess
		}
		stale := backupStale
		if h.Device {
			stale = backups.DeviceStale
		}
		if h.Scheduled && w.To.Sub(last) > stale {
			r.Stale = append(r.Stale, set)
			r.flag("warning", "backups", "backups_get", "backup %s has no successful run for %d hours", h.Name, int(w.To.Sub(last).Hours()))
		}
	}
	r.Failing, r.Stale = top(r.Failing, topN), top(r.Stale, topN)
	return nil
}

type ReportCronJob struct {
	Name   string    `json:"name,omitempty"`
	Status string    `json:"status,omitempty"`
	Error  string    `json:"error,omitempty"`
	At     time.Time `json:"at,omitzero"`
}

type ReportTask struct {
	Key   string     `json:"key,omitempty"`
	Error string     `json:"error,omitempty"`
	At    *time.Time `json:"at,omitempty"`
}

type ReportCron struct {
	ReportFrame
	Failing      []ReportCronJob `json:"failing,omitempty" doc:"Jobs whose last run failed"`
	FailingTotal int             `json:"failing_total,omitempty"`
	Paused       []string        `json:"paused,omitempty" doc:"Paused system tasks"`
	TaskErrors   []ReportTask    `json:"task_errors,omitempty" doc:"System tasks whose last run failed"`
}

func (s *Sources) cron(ctx context.Context, w Window, r *ReportCron) error {
	r.asOf(w.To)
	failing, err := s.CronFailing(ctx)
	if err != nil {
		return err
	}
	r.FailingTotal, r.Failing = len(failing), []ReportCronJob{}
	for _, f := range top(failing, topN) {
		r.Failing = append(r.Failing, ReportCronJob{Name: clipName(f.Name), Status: f.Status, Error: clipErr(f.Error), At: f.At.UTC()})
	}
	if len(failing) > 0 {
		r.flag("warning", "cron", "cron_list", "%d cron jobs failed, first: %s", len(failing), failing[0].Name)
	}
	r.Paused, r.TaskErrors = []string{}, []ReportTask{}
	for _, t := range s.SysTasks(ctx) {
		if t.Paused {
			r.Paused = append(r.Paused, t.Key)
		}
		if t.LastError != "" {
			r.TaskErrors = append(r.TaskErrors, ReportTask{Key: t.Key, Error: clipErr(t.LastError), At: t.LastRun})
		}
	}
	r.Paused, r.TaskErrors = top(r.Paused, topN*2), top(r.TaskErrors, topN)
	return nil
}

type ReportJobKind struct {
	Kind  string `json:"kind,omitempty"`
	Total int64  `json:"total,omitempty"`
}

type ReportJobs struct {
	ReportFrame
	Failed int64           `json:"failed,omitempty"`
	Kinds  []ReportJobKind `json:"kinds,omitempty" doc:"Job kinds with the most failures"`
}

func (s *Sources) jobsFailed(ctx context.Context, w Window, r *ReportJobs) error {
	r.window(w, 0, 0)
	rows, err := s.Q.ReportFailedJobs(ctx, db.ReportFailedJobsParams{NodeID: store.LocalNode, FinishedAt: sql.NullTime{Time: w.From, Valid: true}, Limit: 1000})
	if err != nil {
		return err
	}
	r.Kinds = []ReportJobKind{}
	for _, k := range rows {
		r.Failed += k.Total
		r.Kinds = append(r.Kinds, ReportJobKind(k))
	}
	r.Kinds = top(r.Kinds, topN)
	return nil
}

type ReportOSUpdates struct {
	Total          int        `json:"total,omitempty"`
	Security       int        `json:"security,omitempty"`
	RebootRequired bool       `json:"reboot_required,omitempty"`
	CheckedAt      *time.Time `json:"checked_at,omitempty"`
	Error          string     `json:"error,omitempty"`
}

type ReportUpdateFail struct {
	Kind   string    `json:"kind,omitempty"`
	Object string    `json:"object,omitempty"`
	Error  string    `json:"error,omitempty"`
	At     time.Time `json:"at,omitzero"`
}

type ReportPanelVersion struct {
	Version   string `json:"version,omitempty"`
	Latest    string `json:"latest,omitempty" doc:"Newest release from the last check"`
	Available bool   `json:"available,omitempty" doc:"The newest release can be installed"`
	HeldBy    string `json:"held_by,omitempty" doc:"Automatic update waits for this older controller"`
}

type ReportEngineVersion struct {
	Version    string `json:"version,omitempty"`
	APIVersion string `json:"api_version,omitempty"`
	Error      string `json:"error,omitempty"`
}

type ReportUpdates struct {
	ReportFrame
	Panel      ReportPanelVersion  `json:"panel,omitzero"`
	Engine     ReportEngineVersion `json:"engine,omitzero" doc:"Docker Engine of the system runtime"`
	OS         ReportOSUpdates     `json:"os,omitzero" doc:"Pending OS packages from the last check"`
	Applied    int                 `json:"applied,omitempty" doc:"Updates installed in the window"`
	Failed     int                 `json:"failed,omitempty" doc:"Failed or rolled back attempts in the window"`
	LastFailed []ReportUpdateFail  `json:"last_failed,omitempty" doc:"Objects whose latest update attempt failed"`
}

func (r *ReportUpdates) countUpdate(w Window, e updlog.UpdateEntry, seen map[string]bool) {
	if !e.At.Before(w.From) {
		switch e.Result {
		case updlog.ResultOK:
			r.Applied++
		case updlog.ResultFail, updlog.ResultRollback:
			r.Failed++
		}
	}
	k := e.Kind + "/" + e.Object
	if seen[k] {
		return
	}
	seen[k] = true
	if e.Result == updlog.ResultFail || e.Result == updlog.ResultRollback {
		r.LastFailed = append(r.LastFailed, ReportUpdateFail{Kind: e.Kind, Object: clipName(e.Object), Error: clipErr(e.Error), At: e.At.UTC()})
		r.flag("warning", "updates", "updates_get", "update of %s %s failed: %s", e.Kind, e.Object, e.Error)
	}
}

func (s *Sources) updates(ctx context.Context, w Window, r *ReportUpdates) error {
	r.window(w, 0, 0)
	os, err := s.OSUpdates(ctx)
	if err != nil {
		return err
	}
	r.OS = ReportOSUpdates{Total: os.Total, Security: os.Security, RebootRequired: os.RebootRequired, CheckedAt: os.CheckedAt, Error: clipErr(os.Error)}
	if os.Security > 0 {
		r.flag("info", "updates", "updates_get", "%d OS security updates pending", os.Security)
	}
	if os.RebootRequired {
		r.flag("info", "updates", "updates_get", "the server needs a reboot to finish OS updates")
	}
	seen := map[string]bool{}
	r.LastFailed = []ReportUpdateFail{}
	var before time.Time
	beforeID, read := "", 0
	for {
		entries, err := s.UpdateLog(ctx, nil, before, beforeID, updateEntries)
		if err != nil {
			return err
		}
		for _, e := range entries {
			r.countUpdate(w, e, seen)
		}
		read += len(entries)
		if len(entries) == 0 {
			break
		}
		last := entries[len(entries)-1]
		before, beforeID = last.At, last.ID
		if len(entries) < updateEntries || read >= updateLogKept || last.At.Before(w.From) {
			break
		}
	}
	if read >= updateLogKept && before.After(w.From) {
		from := before.UTC()
		r.From, r.Partial = &from, true
	}
	r.LastFailed = top(r.LastFailed, topN)
	s.versions(ctx, r)
	return nil
}

func (s *Sources) versions(ctx context.Context, r *ReportUpdates) {
	var wg sync.WaitGroup
	if s.PanelUpdate != nil {
		wg.Go(func() {
			pu, err := s.PanelUpdate(ctx)
			if err != nil || pu == nil {
				return
			}
			r.Panel.Version = clipName(pu.Current)
			if pu.Latest != nil {
				r.Panel.Latest = clipName(pu.Latest.Version)
			}
			r.Panel.Available = pu.Available
			if pu.HeldBy != nil {
				r.Panel.HeldBy = clipName(pu.HeldBy.Controller)
			}
		})
	}
	if s.Engine != nil {
		wg.Go(func() {
			ectx, cancel := context.WithTimeout(ctx, engineWait)
			defer cancel()
			info, err := s.Engine(ectx)
			if err != nil {
				r.Engine.Error = clipErr(err.Error())
				return
			}
			r.Engine.Version, r.Engine.APIVersion = clipName(info.Version), clipName(info.APIVersion)
		})
	}
	wg.Wait()
	if r.Panel.Available {
		r.flag("info", "updates", "updates_get", "panel %s is available, this server runs %s", r.Panel.Latest, r.Panel.Version)
	}
}

type ReportCrash struct {
	Source   string    `json:"source,omitempty"`
	Message  string    `json:"message,omitempty"`
	Count    int64     `json:"count,omitempty"`
	LastSeen time.Time `json:"last_seen,omitzero"`
}

type ReportCrashes struct {
	ReportFrame
	Entries int           `json:"entries,omitempty" doc:"Distinct crashes seen in the window"`
	Top     []ReportCrash `json:"top,omitempty" doc:"Newest first"`
}

func (s *Sources) crashes(ctx context.Context, w Window, r *ReportCrashes) error {
	r.window(w, 0, 0)
	list, err := s.Crashes(ctx)
	if err != nil {
		return err
	}
	r.Top = []ReportCrash{}
	for _, c := range list {
		if c.LastSeen.Before(w.From) {
			continue
		}
		r.Entries++
		r.Top = append(r.Top, ReportCrash{Source: clipName(c.Source), Message: clipErr(c.Message), Count: c.Count, LastSeen: c.LastSeen.UTC()})
	}
	slices.SortStableFunc(r.Top, func(a, b ReportCrash) int { return b.LastSeen.Compare(a.LastSeen) })
	r.Top = top(r.Top, topN)
	if r.Entries > 0 {
		r.flag("warning", "crashes", "panel_list_crashes", "%d distinct panel crashes, the last in %s", r.Entries, r.Top[0].Source)
	}
	return nil
}

type ReportContainer struct {
	Name     string `json:"name,omitempty"`
	State    string `json:"state,omitempty"`
	Health   string `json:"health,omitempty"`
	Problem  string `json:"problem,omitempty" enum:"unhealthy,restart_loop,oom_killed,exited"`
	ExitCode int    `json:"exit_code,omitempty"`
}

type ReportContainers struct {
	ReportFrame
	Total    int               `json:"total,omitempty"`
	Running  int               `json:"running,omitempty"`
	Problems []ReportContainer `json:"problems,omitempty"`
}

func (s *Sources) containers(ctx context.Context, w Window, r *ReportContainers) error {
	r.asOf(w.To)
	list, err := s.Containers(ctx)
	if err != nil {
		return err
	}
	r.Total, r.Problems = len(list), []ReportContainer{}
	bad := 0
	for _, c := range list {
		if c.State == "running" {
			r.Running++
		}
		problem := ""
		switch {
		case c.RestartLoop:
			problem = "restart_loop"
		case c.Health == "unhealthy":
			problem = "unhealthy"
		case c.OOMKilled:
			problem = "oom_killed"
		case c.State == "exited" && c.ExitCode != 0 && c.RestartPolicy != "no" && c.RestartPolicy != "":
			problem = "exited"
		}
		if problem == "" {
			continue
		}
		bad++
		r.Problems = append(r.Problems, ReportContainer{Name: clipName(c.Name), State: c.State, Health: c.Health, Problem: problem, ExitCode: c.ExitCode})
	}
	r.Problems = top(r.Problems, topN)
	if bad > 0 {
		r.flag("warning", "containers", "containers_list", "%d containers need attention, first: %s (%s)", bad, r.Problems[0].Name, strings.ReplaceAll(r.Problems[0].Problem, "_", " "))
	}
	return nil
}

type ReportNode struct {
	Name  string `json:"name,omitempty"`
	Error string `json:"error,omitempty"`
}

type ReportNodes struct {
	ReportFrame
	Total   int          `json:"total,omitempty" doc:"Remote nodes"`
	Offline []ReportNode `json:"offline,omitempty"`
}

func (s *Sources) nodes(ctx context.Context, w Window, r *ReportNodes) error {
	r.asOf(w.To)
	list, err := s.Nodes(ctx)
	if err != nil {
		return err
	}
	r.Total, r.Offline = len(list), []ReportNode{}
	for _, n := range list {
		if n.Online || n.Unknown {
			continue
		}
		r.Offline = append(r.Offline, ReportNode{Name: clipName(n.Name), Error: clipErr(n.Error)})
		r.flag("critical", "nodes", "nodes_list", "node %s is offline", n.Name)
	}
	r.Offline = top(r.Offline, topN)
	return nil
}

type ReportSignIns struct {
	ReportFrame
	Failed int64 `json:"failed,omitempty" doc:"Failed panel sign-ins"`
	IPs    int64 `json:"ips,omitempty" doc:"Addresses behind them"`
}

func (s *Sources) signIns(ctx context.Context, w Window, r *ReportSignIns) error {
	r.window(w, 0, 0)
	row, err := s.Q.ReportFailedSignIns(ctx, w.From)
	if err != nil {
		return err
	}
	r.Failed, r.IPs = row.Total, row.Ips
	if r.Failed >= signInsWarn {
		r.flag("warning", "sign_ins", "audit_list", "%d failed panel sign-ins from %d addresses", r.Failed, r.IPs)
	}
	return nil
}
