package aievents

import (
	"context"
	"encoding/json"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/alerts"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/metrics"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	maxFacts     = 12 << 10
	logLines     = 80
	logLineMax   = 300
	lookBack     = 2 * time.Hour
	metricWindow = 15 * time.Minute
	signInDays   = 30
)

type LogRef struct {
	Container string
	Stack     string
	Service   string
	Site      string
}

type EgressFact struct {
	Kind     string
	Workload string
	Target   string
}

type Metrics interface {
	Window(metric string, d time.Duration) (metrics.WindowStats, bool)
	SiteWindows(d time.Duration) map[string]metrics.SiteWindow
}

type stat struct {
	Avg  float64 `json:"avg"`
	Max  float64 `json:"max"`
	Last float64 `json:"last"`
}

type siteFacts struct {
	Name     string  `json:"name"`
	Requests int64   `json:"requests"`
	Errors   int64   `json:"errors_5xx"`
	P95      float64 `json:"p95_ms"`
}

type releaseFact struct {
	App      string    `json:"app"`
	Seq      int64     `json:"release"`
	Trigger  string    `json:"trigger"`
	Commit   string    `json:"commit,omitempty"`
	Message  string    `json:"message,omitempty"`
	Status   string    `json:"status"`
	Error    string    `json:"error,omitempty"`
	Started  time.Time `json:"started_at"`
	Finished time.Time `json:"finished_at,omitzero"`
}

type changeFact struct {
	At        time.Time `json:"at"`
	Operation string    `json:"operation"`
	Target    string    `json:"target,omitempty"`
	Actor     string    `json:"actor"`
	Status    int64     `json:"status"`
}

type signIn struct {
	IP      string `json:"ip"`
	Country string `json:"country,omitempty"`
	Network string `json:"network,omitempty"`
	UA      string `json:"user_agent,omitempty"`
}

type incidentFacts struct {
	Incident struct {
		Kind      string    `json:"kind"`
		Title     string    `json:"title"`
		Detail    string    `json:"detail,omitempty"`
		Severity  string    `json:"severity"`
		StartedAt time.Time `json:"started_at"`
	} `json:"incident"`
	Host      map[string]stat `json:"host_last_15_minutes,omitempty"`
	Site      *siteFacts      `json:"site_last_15_minutes,omitempty"`
	Container string          `json:"container,omitempty"`
	Logs      []string        `json:"container_log_tail,omitempty"`
	Releases  []releaseFact   `json:"recent_releases,omitempty"`
	Changes   []changeFact    `json:"recent_panel_changes,omitempty"`
	Drift     []string        `json:"out_of_band_changes,omitempty"`
	Egress    []string        `json:"other_new_destinations,omitempty"`
	SignIn    *signIn         `json:"sign_in,omitempty"`
	Usual     []signIn        `json:"previous_sign_ins,omitempty"`
}

var signInOps = []string{"loginTOTP", "loginRecovery", "finishPasskeyLogin"}

var hostMetrics = []string{"cpu", "iowait", "load1", "mem", "swap", "http_req", "http_5xx"}

func head(key, sep string) string {
	h, _, _ := strings.Cut(key, sep)
	return h
}

func refOf(kind, key string) LogRef {
	switch kind {
	case alerts.KindRestarts, alerts.KindUnhealthy, alerts.KindOOM:
		return LogRef{Container: key}
	case alerts.KindSiteDown, alerts.KindSite5xx, alerts.KindSiteP95:
		return LogRef{Site: key}
	case alerts.KindUpstream:
		return LogRef{Site: head(key, "/")}
	case alerts.KindEgressNew, alerts.KindEgressNoDNS, alerts.KindEgressBlock, alerts.KindDNSNXDomain, alerts.KindDNSEntropy:
		w := head(key, "|")
		if name, ok := strings.CutPrefix(w, "container:"); ok {
			return LogRef{Container: name}
		}
		if sv, ok := strings.CutPrefix(w, "stack:"); ok {
			st, svc, _ := strings.Cut(sv, "/")
			return LogRef{Stack: st, Service: svc}
		}
	}
	return LogRef{}
}

func siteOf(kind, key string) string {
	switch kind {
	case alerts.KindSiteDown, alerts.KindSite5xx, alerts.KindSiteP95:
		return key
	case alerts.KindUpstream:
		return head(key, "/")
	case alerts.KindNewCountry:
		return head(key, "|")
	}
	return ""
}

func round(v float64) float64 {
	return float64(int64(v*10+0.5)) / 10
}

func (s *Service) collect(ctx context.Context, f alerts.IncidentFacts) incidentFacts {
	var out incidentFacts
	out.Incident.Kind, out.Incident.Title, out.Incident.Detail = f.Kind, audit.MaskText(f.Title), audit.MaskText(f.Detail)
	out.Incident.Severity, out.Incident.StartedAt = f.Severity, f.StartedAt
	if s.d.Metrics != nil {
		out.Host = map[string]stat{}
		for _, m := range hostMetrics {
			if w, ok := s.d.Metrics.Window(m, metricWindow); ok && w.Covered {
				out.Host[m] = stat{Avg: round(w.Avg), Max: round(w.Max), Last: round(w.Last)}
			}
		}
		if site := siteOf(f.Kind, f.Key); site != "" {
			if w, ok := s.d.Metrics.SiteWindows(metricWindow)[site]; ok {
				out.Site = &siteFacts{Name: site, Requests: w.Requests, Errors: w.Errors, P95: round(w.P95)}
			}
		}
	}
	if ref := refOf(f.Kind, f.Key); ref != (LogRef{}) && s.d.Logs != nil {
		name, lines := s.d.Logs(ctx, ref, f.StartedAt, logLines)
		out.Container = name
		for _, l := range lines {
			out.Logs = append(out.Logs, textx.Clip(audit.MaskText(l), logLineMax))
		}
	}
	since := f.StartedAt.Add(-lookBack)
	if rows, err := s.d.Store.Q.ListRecentAppReleases(ctx, db.ListRecentAppReleasesParams{CreatedAt: since, Limit: 10}); err == nil {
		for _, r := range rows {
			rf := releaseFact{App: r.AppName, Seq: r.Seq, Trigger: r.Trigger, Commit: r.CommitSha, Message: textx.Clip(audit.MaskText(r.Message), 200), Status: r.Status, Error: textx.Clip(audit.MaskText(r.Error), 300), Started: r.CreatedAt}
			if r.FinishedAt.Valid {
				rf.Finished = r.FinishedAt.Time
			}
			out.Releases = append(out.Releases, rf)
		}
	}
	if rows, err := s.d.Store.Q.ListAuditBetween(ctx, db.ListAuditBetweenParams{FromAt: since, ToAt: f.StartedAt.Add(time.Minute), Lim: 30}); err == nil {
		for _, r := range rows {
			if r.Operation == "" || strings.HasPrefix(r.Operation, "get") || strings.HasPrefix(r.Operation, "list") {
				continue
			}
			out.Changes = append(out.Changes, changeFact{At: r.CreatedAt, Operation: r.Operation, Target: textx.Clip(audit.MaskText(r.Target), 120), Actor: r.Actor, Status: r.Status})
		}
	}
	if s.d.Drift != nil {
		for _, d := range s.d.Drift() {
			if d.At.After(since) {
				out.Drift = append(out.Drift, driftLine(d))
			}
		}
	}
	if w := head(f.Key, "|"); s.d.Egress != nil && strings.Contains(f.Key, "|") {
		for _, e := range s.d.Egress() {
			if e.Workload == w && w+"|"+e.Target != f.Key && len(out.Egress) < 20 {
				out.Egress = append(out.Egress, e.Kind+" "+e.Target)
			}
		}
	}
	if f.Kind == alerts.KindLogin {
		out.SignIn, out.Usual = s.signIns(ctx, f)
	}
	return out
}

func driftLine(d drift.Item) string {
	return textx.Clip(audit.MaskText(strings.TrimSpace(d.Code+" "+strings.Join(d.Args, " "))), 200)
}

func (s *Service) geo(ip string) (string, string) {
	if s.d.GeoIP == nil {
		return "", ""
	}
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return "", ""
	}
	return s.d.GeoIP(addr)
}

func (s *Service) signIns(ctx context.Context, f alerts.IncidentFacts) (*signIn, []signIn) {
	cur := &signIn{IP: f.Key, UA: textx.Clip(f.Detail, 200)}
	cur.Country, cur.Network = s.geo(f.Key)
	rows, err := s.d.Store.Q.ListAuditBetween(ctx, db.ListAuditBetweenParams{FromAt: f.StartedAt.AddDate(0, 0, -signInDays), ToAt: f.StartedAt.Add(-time.Second), Lim: 2000})
	if err != nil {
		return cur, nil
	}
	var usual []signIn
	seen := map[string]bool{}
	for _, r := range rows {
		if !slices.Contains(signInOps, r.Operation) || r.Status >= 300 || r.IP == "" || r.IP == f.Key {
			continue
		}
		in := signIn{IP: r.IP}
		in.Country, in.Network = s.geo(r.IP)
		k := in.Country + "|" + in.Network
		if seen[k] || len(usual) >= 10 {
			continue
		}
		seen[k] = true
		usual = append(usual, in)
	}
	return cur, usual
}

func encode(v incidentFacts) string {
	for {
		raw, _ := json.MarshalIndent(v, "", " ")
		if len(raw) <= maxFacts {
			return string(raw)
		}
		switch {
		case len(v.Logs) > 10:
			v.Logs = slices.Clone(v.Logs[len(v.Logs)/4:])
		case len(v.Changes) > 5:
			v.Changes = v.Changes[:len(v.Changes)/2]
		case len(v.Egress) > 5:
			v.Egress = v.Egress[:5]
		case len(v.Drift) > 5:
			v.Drift = v.Drift[:5]
		default:
			v.Logs, v.Changes, v.Drift = nil, nil, nil
			raw, _ = json.MarshalIndent(v, "", " ")
			return string(raw)
		}
	}
}
