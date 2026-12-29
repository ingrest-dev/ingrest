package shield

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"strconv"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/realtime"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type ShieldBucket struct {
	At         time.Time `json:"at"`
	Requests   int64     `json:"requests"`
	Blocked    int64     `json:"blocked"`
	Limited    int64     `json:"limited"`
	Logged     int64     `json:"logged"`
	Challenged int64     `json:"challenged" doc:"Requests answered with the browser check"`
}

type ShieldTotals struct {
	Requests   int64 `json:"requests"`
	Blocked    int64 `json:"blocked"`
	Limited    int64 `json:"limited"`
	Logged     int64 `json:"logged"`
	Challenged int64 `json:"challenged"`
	Passed     int64 `json:"passed" doc:"Solved browser checks"`
}

type ShieldRuleHits struct {
	RuleID string `json:"rule_id"`
	Hits   int64  `json:"hits"`
}

type ShieldOverview struct {
	Hours    int              `json:"hours"`
	Buckets  []ShieldBucket   `json:"buckets" doc:"30-minute buckets, oldest first; empty buckets are omitted"`
	Totals   ShieldTotals     `json:"totals"`
	RuleHits []ShieldRuleHits `json:"rule_hits"`
	Banned   int              `json:"banned" doc:"Addresses currently banned by Shield: firewall blocklist entries plus bans in the web server"`
	Autoban  Autoban          `json:"autoban"`
}

type ShieldSource struct {
	Key     string `json:"key" doc:"AS number with the AS prefix, or a country code"`
	Kind    string `json:"kind" enum:"asn,country"`
	Name    string `json:"name,omitempty" doc:"Organization of the autonomous system"`
	Country string `json:"country,omitempty"`
	Events  int64  `json:"events"`
	IPs     int64  `json:"ips"`
}

type ShieldIPInfo struct {
	IP          string          `json:"ip"`
	Country     string          `json:"country,omitempty"`
	ASN         uint32          `json:"asn,omitempty"`
	Org         string          `json:"org,omitempty"`
	Allowlisted *ListEntry      `json:"allowlisted,omitempty"`
	Banned      *ListEntry      `json:"banned,omitempty"`
	EdgeBans    []ShieldEdgeBan `json:"edge_bans,omitempty" doc:"Bans in the web server for sites behind a trusted proxy; absent on older nodes"`
	Events      []ShieldEvent   `json:"events"`
}

type shieldOverviewIn struct {
	Hours int `query:"hours" minimum:"1" maximum:"168" default:"24"`
}

type shieldOverviewOut struct {
	Body ShieldOverview
}

type shieldEventsIn struct {
	Before string `query:"before" maxLength:"36" doc:"Return events older than this id"`
	Limit  int    `query:"limit" minimum:"1" maximum:"500" default:"100"`
	IP     string `query:"ip" maxLength:"64"`
	Action string `query:"action" enum:"block,ban,limit,allow,autoban,waf,challenge"`
	Site   string `query:"site" maxLength:"40" doc:"Site name"`
}

type shieldEventsOut struct {
	Body struct {
		Items []ShieldEvent `json:"items"`
	}
}

type shieldTopOut struct {
	Body struct {
		Items []ShieldSource `json:"items"`
	}
}

type shieldIPIn struct {
	IP string `query:"ip" required:"true" maxLength:"64"`
}

type shieldIPOut struct {
	Body ShieldIPInfo
}

type shieldEdgeBansOut struct {
	Body struct {
		Items []ShieldEdgeBan `json:"items"`
	}
}

type shieldEdgeBanIn struct {
	ID string `path:"id" maxLength:"64"`
}

type shieldAutobanOut struct {
	Body Autoban
}

type shieldAutobanIn struct {
	Body Autoban
}

func (m *Monitor) Overview(ctx context.Context, hours int) (*ShieldOverview, error) {
	since := m.now().Add(-time.Duration(hours) * time.Hour).Truncate(statsBucket)
	rows, err := m.st.Q.ListShieldStats(ctx, db.ListShieldStatsParams{NodeID: store.LocalNode, Bucket: since})
	if err != nil {
		return nil, err
	}
	out := &ShieldOverview{Hours: hours, Buckets: []ShieldBucket{}, RuleHits: []ShieldRuleHits{}}
	for _, r := range rows {
		b := ShieldBucket{At: r.Bucket.UTC(), Requests: r.Requests, Blocked: r.Blocked, Limited: r.Limited, Logged: r.Logged, Challenged: r.Challenged}
		out.Buckets = append(out.Buckets, b)
		out.Totals.Challenged += b.Challenged
		out.Totals.Passed += r.Passed
		out.Totals.Requests += b.Requests
		out.Totals.Blocked += b.Blocked
		out.Totals.Limited += b.Limited
		out.Totals.Logged += b.Logged
	}
	hits, err := m.st.Q.SumShieldRuleHits(ctx, db.SumShieldRuleHitsParams{NodeID: store.LocalNode, Bucket: m.now().Add(-time.Duration(hours) * time.Hour).Truncate(hitsBucket)})
	if err != nil {
		return nil, err
	}
	for _, h := range hits {
		out.RuleHits = append(out.RuleHits, ShieldRuleHits{RuleID: h.RuleID, Hits: h.Hits})
	}
	if m.deps.Lists != nil {
		entries, err := m.deps.Lists(ctx)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if e.Set == "blocklist" && e.Source == "shield" {
				out.Banned++
			}
		}
	}
	if m.deps.Edge != nil {
		n, err := m.st.Q.CountActiveEdgeBans(ctx, db.CountActiveEdgeBansParams{NodeID: store.LocalNode, ExpiresAt: m.now()})
		if err != nil {
			return nil, err
		}
		out.Banned += int(n)
	}
	if out.Autoban, err = m.Autoban(ctx); err != nil {
		return nil, err
	}
	return out, nil
}

func (m *Monitor) Events(ctx context.Context, in shieldEventsIn) ([]ShieldEvent, error) {
	before := in.Before
	if before == "" {
		before = "~"
	}
	rows, err := m.st.Q.ListShieldEvents(ctx, db.ListShieldEventsParams{NodeID: store.LocalNode, Before: before, IP: in.IP, Action: in.Action, Site: in.Site, Lim: int64(in.Limit)})
	if err != nil {
		return nil, err
	}
	out := make([]ShieldEvent, 0, len(rows))
	for _, r := range rows {
		out = append(out, eventOut(r))
	}
	return out, nil
}

func (m *Monitor) Top(ctx context.Context, hours, limit int) ([]ShieldSource, error) {
	since := m.now().Add(-time.Duration(hours) * time.Hour)
	asns, err := m.st.Q.TopShieldASN(ctx, db.TopShieldASNParams{NodeID: store.LocalNode, At: since, Limit: int64(limit)})
	if err != nil {
		return nil, err
	}
	countries, err := m.st.Q.TopShieldCountries(ctx, db.TopShieldCountriesParams{NodeID: store.LocalNode, At: since, Limit: int64(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]ShieldSource, 0, len(asns)+len(countries))
	for _, a := range asns {
		src := ShieldSource{Key: "AS" + strconv.FormatInt(a.Asn, 10), Kind: "asn", Country: a.Country, Events: a.Events, IPs: a.Ips}
		if ip, err := netip.ParseAddr(a.SampleIp); err == nil && m.deps.Geo != nil {
			_, _, src.Name = m.deps.Geo(ip)
		}
		out = append(out, src)
	}
	for _, c := range countries {
		out = append(out, ShieldSource{Key: c.Country, Kind: "country", Country: c.Country, Events: c.Events, IPs: c.Ips})
	}
	return out, nil
}

func (m *Monitor) IPInfo(ctx context.Context, raw string) (*ShieldIPInfo, error) {
	ip, err := netip.ParseAddr(raw)
	if err != nil {
		return nil, invalid("ip", "not an IP address")
	}
	ip = ip.Unmap()
	out := &ShieldIPInfo{IP: ip.String()}
	if m.deps.Geo != nil {
		out.Country, out.ASN, out.Org = m.deps.Geo(ip)
	}
	if m.deps.Lists != nil {
		entries, err := m.deps.Lists(ctx)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			p, err := netip.ParsePrefix(e.CIDR)
			if err != nil {
				a, aerr := netip.ParseAddr(e.CIDR)
				if aerr != nil {
					continue
				}
				p = netip.PrefixFrom(a, a.BitLen())
			}
			if !p.Contains(ip) {
				continue
			}
			entry := e
			if e.Set == "allowlist" {
				out.Allowlisted = &entry
			} else {
				out.Banned = &entry
			}
		}
	}
	if m.deps.Edge != nil {
		if out.EdgeBans, err = m.deps.Edge.For(ctx, ip); err != nil {
			return nil, err
		}
	}
	if out.Events, err = m.Events(ctx, shieldEventsIn{IP: out.IP, Limit: 50}); err != nil {
		return nil, err
	}
	return out, nil
}

func RegisterMonitor(r *api.Registry, m *Monitor) {
	tag := "Shield"
	api.Register(r, api.Op{
		ID: "getShieldOverview", Method: http.MethodGet, Path: "/shield/overview", Tag: tag, Scope: "shield:read", ReadOnly: true,
		Summary: "Traffic and decision counters, rule hits and autoban settings",
	}, func(ctx context.Context, in *shieldOverviewIn) (*shieldOverviewOut, error) {
		o, err := m.Overview(ctx, in.Hours)
		if err != nil {
			return nil, err
		}
		return &shieldOverviewOut{Body: *o}, nil
	})

	api.Register(r, api.Op{
		ID: "listShieldEvents", Method: http.MethodGet, Path: "/shield/events", Tag: tag, Scope: "shield:read", ReadOnly: true,
		Summary: "Shield decisions, SSH failures and bans, newest first",
	}, func(ctx context.Context, in *shieldEventsIn) (*shieldEventsOut, error) {
		items, err := m.Events(ctx, *in)
		if err != nil {
			return nil, err
		}
		out := &shieldEventsOut{}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "listShieldTopSources", Method: http.MethodGet, Path: "/shield/top", Tag: tag, Scope: "shield:read", ReadOnly: true,
		Summary: "Autonomous systems and countries with the most blocked events",
	}, func(ctx context.Context, in *shieldOverviewIn) (*shieldTopOut, error) {
		items, err := m.Top(ctx, in.Hours, 10)
		if err != nil {
			return nil, err
		}
		out := &shieldTopOut{}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "getShieldIP", Method: http.MethodGet, Path: "/shield/ip", Tag: tag, Scope: "shield:read", ReadOnly: true,
		Summary: "Geo data, firewall lists and recent events of an address",
	}, func(ctx context.Context, in *shieldIPIn) (*shieldIPOut, error) {
		info, err := m.IPInfo(ctx, in.IP)
		if err != nil {
			var fe *fielderr.Error
			if errors.As(err, &fe) {
				return nil, api.BadRequest("invalid_ip", fe.Msg)
			}
			return nil, err
		}
		return &shieldIPOut{Body: *info}, nil
	})

	api.Register(r, api.Op{
		ID: "getShieldAutoban", Method: http.MethodGet, Path: "/shield/autoban", Tag: tag, Scope: "shield:read", ReadOnly: true,
		Summary: "Autoban thresholds",
	}, func(ctx context.Context, _ *shieldEmpty) (*shieldAutobanOut, error) {
		a, err := m.Autoban(ctx)
		if err != nil {
			return nil, err
		}
		return &shieldAutobanOut{Body: a}, nil
	})

	if m.deps.Edge != nil {
		registerEdgeBans(r, m.deps.Edge, tag)
	}

	api.Register(r, api.Op{
		ID: "updateShieldAutoban", Method: http.MethodPut, Path: "/shield/autoban", Tag: tag, Scope: "shield:write", Idempotent: true, Destructive: true, SudoIf: "the change turns autoban on, or makes it ban sooner or for longer",
		Summary:     "Change autoban thresholds",
		Description: "Bans go to the firewall blocklist with a TTL; an address that came through a trusted proxy (site real IP settings) is banned in the web server instead. Allowlisted addresses, loopback and addresses of active panel sessions are never banned.",
	}, func(ctx context.Context, in *shieldAutobanIn) (*shieldAutobanOut, error) {
		if err := m.SetAutoban(ctx, in.Body, auth.Elevated(ctx)); err != nil {
			return nil, apiErr(err)
		}
		return &shieldAutobanOut{Body: in.Body}, nil
	})
}

func registerEdgeBans(r *api.Registry, e *EdgeBans, tag string) {
	api.Register(r, api.Op{
		ID: "listShieldEdgeBans", Method: http.MethodGet, Path: "/shield/edge-bans", Tag: tag, Scope: "shield:read", ReadOnly: true,
		Summary:     "Active bans in the web server",
		Description: "Addresses that reached a site through a trusted proxy (real IP from a header) cannot be banned in the firewall; Shield refuses them in the web server on every site with the same real IP settings.",
	}, func(ctx context.Context, _ *shieldEmpty) (*shieldEdgeBansOut, error) {
		items, err := e.List(ctx)
		if err != nil {
			return nil, err
		}
		out := &shieldEdgeBansOut{}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "deleteShieldEdgeBan", Method: http.MethodDelete, Path: "/shield/edge-bans/{id}", Tag: tag, Scope: "shield:write", Destructive: true,
		Sudo: true, Idempotent: true, Summary: "Lift a ban in the web server",
	}, func(ctx context.Context, in *shieldEdgeBanIn) (*shieldEmpty, error) {
		return nil, apiErr(e.Unban(ctx, in.ID))
	})
}

func RegisterRealtime(h *realtime.Hub, m *Monitor) {
	h.Forward(TopicEvents, "shield:read", m.broker)
}
