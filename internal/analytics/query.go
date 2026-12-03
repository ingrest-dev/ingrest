package analytics

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

var Ranges = map[string]struct {
	span time.Duration
	step time.Duration
}{
	"24h": {24 * time.Hour, time.Hour},
	"7d":  {7 * 24 * time.Hour, time.Hour},
	"30d": {30 * 24 * time.Hour, 24 * time.Hour},
	"90d": {90 * 24 * time.Hour, 24 * time.Hour},
}

type AnalyticsTotals struct {
	Requests   int64    `json:"requests"`
	Visitors   int64    `json:"visitors" doc:"Sum of daily unique visitors (IP and User-Agent hashed per day) over the days the range touches"`
	Bytes      int64    `json:"bytes"`
	S2xx       int64    `json:"s2xx"`
	S3xx       int64    `json:"s3xx"`
	S4xx       int64    `json:"s4xx"`
	S5xx       int64    `json:"s5xx"`
	Blocked    int64    `json:"blocked" doc:"Requests Shield blocked or rate limited"`
	Bots       int64    `json:"bots"`
	Humans     int64    `json:"humans" doc:"Requests neither blocked by Shield nor from a bot"`
	CacheRatio *float64 `json:"cache_ratio,omitempty" doc:"Cache hits divided by cache lookups; absent without cached locations"`
	P50        *float64 `json:"p50,omitempty" doc:"Upstream response time percentiles in milliseconds"`
	P95        *float64 `json:"p95,omitempty"`
	P99        *float64 `json:"p99,omitempty"`
}

type AnalyticsPoint struct {
	T        time.Time `json:"t"`
	Requests int64     `json:"requests"`
	S4xx     int64     `json:"s4xx"`
	S5xx     int64     `json:"s5xx"`
	Bytes    int64     `json:"bytes"`
	Blocked  int64     `json:"blocked"`
	Bots     int64     `json:"bots"`
	Visitors *int64    `json:"visitors,omitempty" doc:"Only for daily steps"`
	P95      *float64  `json:"p95,omitempty"`
}

type AnalyticsTop struct {
	Key   string `json:"key"`
	Count int64  `json:"count"`
}

type SiteAnalytics struct {
	Site      string                    `json:"site"`
	Range     string                    `json:"range" enum:"24h,7d,30d,90d"`
	From      time.Time                 `json:"from"`
	To        time.Time                 `json:"to"`
	Step      int                       `json:"step" doc:"Seconds per series point"`
	Totals    AnalyticsTotals           `json:"totals"`
	Previous  AnalyticsTotals           `json:"previous" doc:"Totals of the period right before the range"`
	Series    []AnalyticsPoint          `json:"series"`
	Tops      map[string][]AnalyticsTop `json:"tops" doc:"paths, referrers, countries, browsers, bots, tls (TLS stack family, (unknown) for an unlisted one) and ja4 (raw fingerprints) over the days the range touches; tls and ja4 count only requests with a TLS fingerprint"`
	TopTotals map[string]int64          `json:"top_totals" doc:"Count of every key of each tops kind over the same days, the base of a top's share"`
}

func percentile(hist []int64, q float64) *float64 {
	var total int64
	for _, v := range hist {
		total += v
	}
	if total == 0 {
		return nil
	}
	target := q * float64(total)
	var cum float64
	for i, v := range hist {
		if v == 0 {
			continue
		}
		if cum+float64(v) >= target {
			lo := 0.0
			if i > 0 {
				lo = latencyBounds[i-1]
			}
			hi := lo * 2
			if i < len(latencyBounds) {
				hi = latencyBounds[i]
			}
			r := lo + (hi-lo)*(target-cum)/float64(v)
			return &r
		}
		cum += float64(v)
	}
	last := latencyBounds[len(latencyBounds)-1]
	return &last
}

func addHist(dst []int64, raw string) {
	var h []int64
	if json.Unmarshal([]byte(raw), &h) != nil {
		return
	}
	for i := 0; i < len(h) && i < len(dst); i++ {
		dst[i] += h[i]
	}
}

func (s *Service) Query(ctx context.Context, site, rng string) (*SiteAnalytics, error) {
	r, ok := Ranges[rng]
	if !ok {
		return nil, fmt.Errorf("unknown range %q", rng)
	}
	s.Flush(ctx)
	now := s.now().UTC()
	to := now.Truncate(r.step).Add(r.step)
	from := to.Add(-r.span)
	out := &SiteAnalytics{Site: site, Range: rng, From: from, To: to, Step: int(r.step / time.Second), Tops: map[string][]AnalyticsTop{}, TopTotals: map[string]int64{}}
	var err error
	if out.Totals, out.Series, err = s.window(ctx, site, from, to, r.step, true); err != nil {
		return nil, err
	}
	if out.Previous, _, err = s.window(ctx, site, from.Add(-r.span), from, r.step, false); err != nil {
		return nil, err
	}
	fromDay, toDay := dayOf(from), dayOf(to.Add(-time.Second))+1
	totals, err := s.st.Q.SiteTopTotals(ctx, db.SiteTopTotalsParams{Site: site, FromDay: fromDay, ToDay: toDay})
	if err != nil {
		return nil, err
	}
	for _, row := range totals {
		out.TopTotals[row.Kind] = row.Total
	}
	for _, kind := range Kinds {
		rows, err := s.st.Q.SiteTops(ctx, db.SiteTopsParams{Site: site, Kind: kind, FromDay: fromDay, ToDay: toDay, Lim: 10})
		if err != nil {
			return nil, err
		}
		list := make([]AnalyticsTop, 0, len(rows))
		for _, row := range rows {
			list = append(list, AnalyticsTop{Key: row.Key, Count: row.Total})
		}
		out.Tops[kind] = list
	}
	return out, nil
}

func (s *Service) window(ctx context.Context, site string, from, to time.Time, step time.Duration, series bool) (AnalyticsTotals, []AnalyticsPoint, error) {
	var t AnalyticsTotals
	rows, err := s.st.Q.ListSiteStats(ctx, db.ListSiteStatsParams{Site: site, FromHour: from.Unix(), ToHour: to.Unix()})
	if err != nil {
		return t, nil, err
	}
	n := int(to.Sub(from) / step)
	points := make([]AnalyticsPoint, n)
	hists := make([][]int64, n)
	for i := range points {
		points[i].T = from.Add(time.Duration(i) * step)
		hists[i] = make([]int64, len(latencyBounds)+1)
	}
	total := make([]int64, len(latencyBounds)+1)
	var hits, lookups, blockedBots int64
	for _, r := range rows {
		t.Requests += r.Requests
		t.Bytes += r.Bytes
		t.S2xx += r.S2xx
		t.S3xx += r.S3xx
		t.S4xx += r.S4xx
		t.S5xx += r.S5xx
		t.Blocked += r.Blocked
		t.Bots += r.Bots
		blockedBots += r.BlockedBots
		hits += r.CacheHits
		lookups += r.CacheLookups
		addHist(total, r.Latency)
		i := int(time.Unix(r.Hour, 0).Sub(from) / step)
		if i < 0 || i >= n {
			continue
		}
		p := &points[i]
		p.Requests += r.Requests
		p.S4xx += r.S4xx
		p.S5xx += r.S5xx
		p.Bytes += r.Bytes
		p.Blocked += r.Blocked
		p.Bots += r.Bots
		addHist(hists[i], r.Latency)
	}
	t.Humans = max(0, t.Requests-t.Blocked-t.Bots+blockedBots)
	if lookups > 0 {
		ratio := float64(hits) / float64(lookups)
		t.CacheRatio = &ratio
	}
	t.P50, t.P95, t.P99 = percentile(total, 0.5), percentile(total, 0.95), percentile(total, 0.99)
	vis, err := s.st.Q.ListSiteVisitors(ctx, db.ListSiteVisitorsParams{Site: site, FromDay: dayOf(from), ToDay: dayOf(to.Add(-time.Second)) + 1})
	if err != nil {
		return t, nil, err
	}
	for _, v := range vis {
		t.Visitors += v.Count
		if step >= 24*time.Hour {
			i := int(time.Unix(v.Day*86400, 0).Sub(from) / step)
			if i >= 0 && i < n {
				c := v.Count
				points[i].Visitors = &c
			}
		}
	}
	if !series {
		return t, nil, nil
	}
	for i := range points {
		points[i].P95 = percentile(hists[i], 0.95)
	}
	return t, points, nil
}
