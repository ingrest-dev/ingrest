package egress

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/resolver"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

var ranges = map[string]time.Duration{"1h": time.Hour, "24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour, "30d": 30 * 24 * time.Hour}

func (s *Service) since(r string) time.Time {
	d, ok := ranges[r]
	if !ok {
		d = 24 * time.Hour
	}
	return s.now().UTC().Add(-d)
}

type Filter struct {
	Range    string
	Workload string
	Query    string
	Limit    int
	After    time.Time
}

func destFrom(r db.EgressDestination) OutboundDestination {
	return OutboundDestination{
		ID: r.ID, Workload: r.Workload, Host: r.Host, Uncertain: r.Uncertain != 0, IP: r.IP, Port: int(r.Port), Proto: r.Proto, ASN: int(r.Asn), Org: r.Org, Country: r.Country,
		Binary: r.Binary, Category: r.Category, Conns: r.Conns, FirstSeen: r.FirstSeen, LastSeen: r.LastSeen,
	}
}

func (s *Service) Destinations(ctx context.Context, f Filter) ([]OutboundDestination, error) {
	rows, err := s.d.Store.Q.ListEgressDestinations(ctx, db.ListEgressDestinationsParams{NodeID: store.LocalNode, Since: s.since(f.Range), Workload: f.Workload, Query: f.Query, Lim: int64(f.Limit)})
	if err != nil {
		return nil, err
	}
	out := make([]OutboundDestination, 0, len(rows))
	for _, r := range rows {
		out = append(out, destFrom(r))
	}
	return out, nil
}

func (s *Service) Names(ctx context.Context, f Filter) ([]OutboundName, error) {
	rows, err := s.d.Store.Q.ListDNSNames(ctx, db.ListDNSNamesParams{NodeID: store.LocalNode, Since: s.since(f.Range), Workload: f.Workload, Query: f.Query, Lim: int64(f.Limit)})
	if err != nil {
		return nil, err
	}
	out := make([]OutboundName, 0, len(rows))
	for _, r := range rows {
		n := OutboundName{ID: r.ID, Workload: r.Workload, Name: r.Name, Category: r.Category, Queries: r.Queries, NXDomain: r.Nxdomain, ServFail: r.Servfail, Blocked: r.Blocked, Cached: r.Cached, FirstSeen: r.FirstSeen, LastSeen: r.LastSeen}
		if r.Queries > 0 {
			n.LatencyMs = float64(r.LatencyUs) / float64(r.Queries) / 1000
		}
		out = append(out, n)
	}
	return out, nil
}

func (s *Service) RawQueries(ctx context.Context, f Filter) ([]resolver.RawQuery, bool, error) {
	st, err := s.load(ctx)
	if err != nil {
		return nil, false, err
	}
	if !st.DNS.Enabled || !st.DNSConfig.LogRaw {
		return []resolver.RawQuery{}, !f.After.IsZero(), nil
	}
	list, err := s.ctl.Raw(ctx)
	if err != nil {
		return nil, false, err
	}
	q := strings.ToLower(f.Query)
	out, reset := pickRaw(list, f.After, f.Limit, func(r *resolver.RawQuery) bool {
		r.Workload = s.tables.attribute(r.Workload, r.Source)
		return (f.Workload == "" || r.Workload == f.Workload) && (q == "" || strings.Contains(r.Name, q))
	})
	return out, reset, nil
}

func pickRaw(list []resolver.RawQuery, after time.Time, limit int, keep func(*resolver.RawQuery) bool) ([]resolver.RawQuery, bool) {
	reset := !after.IsZero() && (len(list) == 0 || list[0].At.After(after))
	if reset {
		after = time.Time{}
	}
	out := []resolver.RawQuery{}
	for _, r := range slices.Backward(list) {
		if !after.IsZero() && !r.At.After(after) {
			break
		}
		if keep(&r) {
			out = append(out, r)
			if limit > 0 && len(out) >= limit {
				return out, true
			}
		}
	}
	return out, reset
}

func (s *Service) Summary(ctx context.Context, r string) (*OutboundSummary, error) {
	rows, err := s.d.Store.Q.ListEgressStats(ctx, db.ListEgressStatsParams{NodeID: store.LocalNode, Since: s.since(r).Truncate(time.Hour)})
	if err != nil {
		return nil, err
	}
	byW := map[string]*OutboundWorkloadStat{}
	byH := map[time.Time]*OutboundHourStat{}
	for _, row := range rows {
		w := byW[row.Workload]
		if w == nil {
			w = &OutboundWorkloadStat{Workload: row.Workload}
			byW[row.Workload] = w
		}
		h := byH[row.Hour]
		if h == nil {
			h = &OutboundHourStat{Hour: row.Hour}
			byH[row.Hour] = h
		}
		w.Conns, w.Queries, w.NXDomain, w.ServFail, w.Blocked, w.Cached = w.Conns+row.Conns, w.Queries+row.Queries, w.NXDomain+row.Nxdomain, w.ServFail+row.Servfail, w.Blocked+row.Blocked, w.Cached+row.Cached
		h.Conns, h.Queries, h.NXDomain, h.ServFail, h.Blocked, h.Cached = h.Conns+row.Conns, h.Queries+row.Queries, h.NXDomain+row.Nxdomain, h.ServFail+row.Servfail, h.Blocked+row.Blocked, h.Cached+row.Cached
	}
	out := &OutboundSummary{Workloads: []OutboundWorkloadStat{}, Hours: []OutboundHourStat{}}
	for _, w := range byW {
		out.Workloads = append(out.Workloads, *w)
	}
	for _, h := range byH {
		out.Hours = append(out.Hours, *h)
	}
	slices.SortFunc(out.Workloads, func(a, b OutboundWorkloadStat) int { return int((b.Conns + b.Queries) - (a.Conns + a.Queries)) })
	slices.SortFunc(out.Hours, func(a, b OutboundHourStat) int { return a.Hour.Compare(b.Hour) })
	return out, nil
}
