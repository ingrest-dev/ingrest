package analytics

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/accesslog"
	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/shield"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	KindPaths     = "paths"
	KindReferrers = "referrers"
	KindCountries = "countries"
	KindBrowsers  = "browsers"
	KindBots      = "bots"
	KindTLS       = "tls"
	KindJA4       = "ja4"

	SpoofedBot = "Spoofed browser"
	UnknownTLS = "(unknown)"

	OtherKey = "(other)"

	maxSites       = 500
	maxDelta       = 5000
	maxKeysPerDay  = 1000
	maxKeyLen      = 200
	flushEvery     = time.Minute
	statsRetention = 400 * 24 * time.Hour
	topsRetention  = 90 * 24 * time.Hour
)

var Kinds = []string{KindPaths, KindReferrers, KindCountries, KindBrowsers, KindBots, KindTLS, KindJA4}

var latencyBounds = []float64{1, 2, 5, 10, 20, 50, 100, 200, 300, 500, 750, 1000, 1500, 2000, 3000, 5000, 10000, 30000, 60000}

type hourKey struct {
	site string
	hour int64
}

type dayKey struct {
	site string
	day  int64
}

type topKey struct {
	site string
	day  int64
	kind string
}

type hourAgg struct {
	requests, s2xx, s3xx, s4xx, s5xx, bytes, blocked, bots, blockedBots, cacheHits, cacheLookups int64
	latency                                                                                      []int64
}

type Service struct {
	st      *store.Store
	geo     func(netip.Addr) string
	now     func() time.Time
	mu      sync.Mutex
	flushMu sync.Mutex
	hours   map[hourKey]*hourAgg
	days    map[dayKey]*sketch
	tops    map[topKey]map[string]int64
	sites   map[string]bool
	static  func(context.Context) ([]edge.StaticCount, error)
	failed  bool
}

func NewService(st *store.Store, geo func(netip.Addr) string) *Service {
	return &Service{st: st, geo: geo, now: time.Now, hours: map[hourKey]*hourAgg{}, days: map[dayKey]*sketch{}, tops: map[topKey]map[string]int64{}, sites: map[string]bool{}}
}

func dayOf(t time.Time) int64 { return t.UTC().Truncate(24*time.Hour).Unix() / 86400 }

func latencyBucket(ms float64) int {
	for i, b := range latencyBounds {
		if ms <= b {
			return i
		}
	}
	return len(latencyBounds)
}

func cleanPath(uri string) string {
	if i := strings.IndexAny(uri, "?#"); i >= 0 {
		uri = uri[:i]
	}
	if uri == "" {
		uri = "/"
	}
	return truncate(uri)
}

func truncate(s string) string {
	if len(s) > maxKeyLen {
		s = s[:maxKeyLen]
	}
	return strings.ToValidUTF8(s, "")
}

func refererHost(ref, host string) string {
	if ref == "" || ref == "-" {
		return ""
	}
	u, err := url.Parse(ref)
	if err != nil || u.Host == "" {
		return ""
	}
	h := strings.ToLower(strings.TrimPrefix(u.Hostname(), "www."))
	if h == strings.ToLower(strings.TrimPrefix(host, "www.")) {
		return ""
	}
	return truncate(h)
}

func (s *Service) Record(e shield.AccessEntry) {
	if e.Site == "" {
		return
	}
	at := e.At
	if at.IsZero() {
		at = s.now()
	}
	browser, bot := Classify(e.UserAgent)
	if bot == "" && shield.Spoofed(e.UserAgent, e.JA4) {
		browser, bot = "", SpoofedBot
	}
	family := shield.TLSFamily(e.JA4)
	if family == shield.TLSUnknown {
		family = UnknownTLS
	}
	country := ""
	if s.geo != nil && e.IP.IsValid() && !e.IP.IsLoopback() && !e.IP.IsPrivate() {
		country = s.geo(e.IP)
	}
	day := dayOf(at)
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.sites[e.Site] {
		if len(s.sites) >= maxSites {
			return
		}
		s.sites[e.Site] = true
	}
	h := s.hour(e.Site, at)
	h.requests++
	switch {
	case e.Status >= 500:
		h.s5xx++
	case e.Status >= 400:
		h.s4xx++
	case e.Status >= 300:
		h.s3xx++
	case e.Status >= 200:
		h.s2xx++
	}
	h.bytes += e.Bytes
	if e.Blocked {
		h.blocked++
	}
	if bot != "" {
		h.bots++
		if e.Blocked {
			h.blockedBots++
		}
	}
	switch strings.ToUpper(e.Cache) {
	case "HIT", "STALE", "UPDATING", "REVALIDATED":
		h.cacheHits++
		h.cacheLookups++
	case "MISS", "EXPIRED", "BYPASS":
		h.cacheLookups++
	}
	if ms, ok := accesslog.UpstreamMS(e.UpstreamTime); ok {
		h.latency[latencyBucket(ms)]++
	}
	if bot == "" && e.IP.IsValid() && !e.Blocked {
		dk := dayKey{e.Site, day}
		sk := s.days[dk]
		if sk == nil {
			sk = newSketch()
			s.days[dk] = sk
		}
		sk.add(hashKey(strconv.FormatInt(day, 10), e.IP.String(), e.UserAgent))
	}
	s.top(e.Site, day, KindPaths, cleanPath(e.URI))
	s.top(e.Site, day, KindReferrers, refererHost(e.Referer, e.Host))
	s.top(e.Site, day, KindCountries, country)
	s.top(e.Site, day, KindBrowsers, browser)
	s.top(e.Site, day, KindBots, bot)
	s.top(e.Site, day, KindTLS, family)
	s.top(e.Site, day, KindJA4, truncate(e.JA4))
}

func (s *Service) hour(site string, at time.Time) *hourAgg {
	hk := hourKey{site, at.UTC().Truncate(time.Hour).Unix()}
	h := s.hours[hk]
	if h == nil {
		h = &hourAgg{latency: make([]int64, len(latencyBounds)+1)}
		s.hours[hk] = h
	}
	return h
}

func (s *Service) SetStatic(fn func(context.Context) ([]edge.StaticCount, error)) {
	s.static = fn
}

func (s *Service) takeStatic(ctx context.Context) {
	if s.static == nil {
		return
	}
	got, err := s.static(ctx)
	if failed := err != nil; failed != s.failed {
		s.failed = failed
		if failed {
			slog.Warn("read skipped static requests from the web server", "err", err)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range got {
		if c.Site == "" || c.Hour <= 0 || c.Requests <= 0 {
			continue
		}
		if !s.sites[c.Site] {
			if len(s.sites) >= maxSites {
				continue
			}
			s.sites[c.Site] = true
		}
		h := s.hour(c.Site, time.Unix(c.Hour, 0))
		h.requests += c.Requests
		h.bytes += c.Bytes
		h.s2xx += c.S2xx
		h.s3xx += c.S3xx
	}
}

func (s *Service) top(site string, day int64, kind, key string) {
	if key == "" {
		return
	}
	tk := topKey{site, day, kind}
	m := s.tops[tk]
	if m == nil {
		m = map[string]int64{}
		s.tops[tk] = m
	}
	if _, ok := m[key]; !ok && len(m) >= maxDelta {
		key = OtherKey
	}
	m[key]++
}

func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(flushEvery)
	defer t.Stop()
	lastPurge := time.Time{}
	for {
		select {
		case <-ctx.Done():
			fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			s.takeStatic(fctx)
			s.Flush(fctx)
			cancel()
			return
		case <-t.C:
		}
		s.takeStatic(ctx)
		s.Flush(ctx)
		if now := s.now(); now.Sub(lastPurge) > 6*time.Hour {
			lastPurge = now
			s.purge(ctx, now)
		}
	}
}

func (s *Service) purge(ctx context.Context, now time.Time) {
	err := errors.Join(
		s.st.Q.PruneSiteStats(ctx, now.Add(-statsRetention).Unix()),
		s.st.Q.PruneSiteVisitors(ctx, dayOf(now.Add(-statsRetention))),
		s.st.Q.PruneSiteTops(ctx, dayOf(now.Add(-topsRetention))),
	)
	if err != nil && ctx.Err() == nil {
		slog.Error("purge site analytics", "err", err)
	}
}

func (s *Service) Flush(ctx context.Context) {
	s.flushMu.Lock()
	defer s.flushMu.Unlock()
	s.mu.Lock()
	hours, days, tops := s.hours, s.days, s.tops
	s.hours, s.days, s.tops = map[hourKey]*hourAgg{}, map[dayKey]*sketch{}, map[topKey]map[string]int64{}
	s.mu.Unlock()
	if len(hours)+len(days)+len(tops) == 0 {
		return
	}
	ctx = context.WithoutCancel(ctx)
	err := s.st.Tx(ctx, func(q *db.Queries) error {
		for k, h := range hours {
			if err := flushHour(ctx, q, k, h); err != nil {
				return err
			}
		}
		for k, sk := range days {
			if err := flushDay(ctx, q, k, sk); err != nil {
				return err
			}
		}
		for k, m := range tops {
			if err := flushTops(ctx, q, k, m); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		slog.Error("flush site analytics", "err", err)
	}
}

func flushHour(ctx context.Context, q *db.Queries, k hourKey, h *hourAgg) error {
	row, err := q.GetSiteStat(ctx, db.GetSiteStatParams{Site: k.site, Hour: k.hour})
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	lat := make([]int64, len(latencyBounds)+1)
	if row.Latency != "" {
		var prev []int64
		if json.Unmarshal([]byte(row.Latency), &prev) == nil {
			copy(lat, prev)
		}
	}
	for i, v := range h.latency {
		lat[i] += v
	}
	raw, _ := json.Marshal(lat)
	return q.UpsertSiteStat(ctx, db.UpsertSiteStatParams{
		Site: k.site, Hour: k.hour, Requests: row.Requests + h.requests,
		S2xx: row.S2xx + h.s2xx, S3xx: row.S3xx + h.s3xx, S4xx: row.S4xx + h.s4xx, S5xx: row.S5xx + h.s5xx,
		Bytes: row.Bytes + h.bytes, Blocked: row.Blocked + h.blocked, Bots: row.Bots + h.bots,
		BlockedBots: row.BlockedBots + h.blockedBots, CacheHits: row.CacheHits + h.cacheHits, CacheLookups: row.CacheLookups + h.cacheLookups, Latency: string(raw),
	})
}

func flushDay(ctx context.Context, q *db.Queries, k dayKey, sk *sketch) error {
	row, err := q.GetSiteVisitors(ctx, db.GetSiteVisitorsParams{Site: k.site, Day: k.day})
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil {
		if prev, err := loadSketch(row.Sketch); err == nil {
			sk.merge(prev)
		}
	}
	return q.UpsertSiteVisitors(ctx, db.UpsertSiteVisitorsParams{Site: k.site, Day: k.day, Sketch: sk.bytes(), Count: sk.count()})
}

func flushTops(ctx context.Context, q *db.Queries, k topKey, m map[string]int64) error {
	keys, err := q.SiteTopKeys(ctx, db.SiteTopKeysParams{Site: k.site, Day: k.day, Kind: k.kind})
	if err != nil {
		return err
	}
	known := make(map[string]bool, len(keys))
	for _, key := range keys {
		known[key] = true
	}
	other := int64(0)
	for key, n := range m {
		if !known[key] {
			if len(known) >= maxKeysPerDay && key != OtherKey {
				other += n
				continue
			}
			known[key] = true
		}
		if err := q.AddSiteTop(ctx, db.AddSiteTopParams{Site: k.site, Day: k.day, Kind: k.kind, Key: key, Count: n}); err != nil {
			return err
		}
	}
	if other > 0 {
		return q.AddSiteTop(ctx, db.AddSiteTopParams{Site: k.site, Day: k.day, Kind: k.kind, Key: OtherKey, Count: other})
	}
	return nil
}
