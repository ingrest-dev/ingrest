package metrics

import (
	"context"
	"log/slog"
	"math"
	"math/rand/v2"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/mounts"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	TopicMetrics = "metrics"

	Interval   = 10 * time.Second
	ringSize   = 361
	siteRing   = 60
	maxSamples = 1024
	maxSites   = 2000

	resMinute = 60
	resFive   = 300
	resHour   = 3600
	rollupLag = 5 * 60

	hostPrefix = "host."
	sitePrefix = "site:"
	fsPrefix   = "fs:"
)

var retention = map[int64]time.Duration{resMinute: 48 * time.Hour, resFive: 30 * 24 * time.Hour, resHour: 365 * 24 * time.Hour}

type agg struct {
	sum, max float64
	n        int
}

func (a *agg) add(v float64) {
	if a.n == 0 || v > a.max {
		a.max = v
	}
	a.sum += v
	a.n++
}

type siteMinute struct {
	ts       int64
	req, err int64
	p95      float64
}

type siteCur struct {
	req, err  int64
	durations []float64
	seen      int64
}

type Service struct {
	st        *store.Store
	broker    *events.Broker
	now       func() time.Time
	col       collector
	mu        sync.Mutex
	ring      []Sample
	minute    int64
	host      map[string]*agg
	sites     map[string]*siteCur
	siteRings map[string][]siteMinute
	tickReq   int64
	tick5xx   int64
	lastTick  time.Time
	mounts    []MetricsMount
	slopes    map[string]float64
	slopesAt  int64
	edge      EdgeSource
	sources   []Source
	procs     *procFeed
}

type Gauge struct {
	Series string
	Value  float64
}

type Source func(context.Context) []Gauge

func NewService(st *store.Store, broker *events.Broker) *Service {
	return &Service{
		st: st, broker: broker, now: func() time.Time { return time.Now().UTC() },
		host: map[string]*agg{}, sites: map[string]*siteCur{}, siteRings: map[string][]siteMinute{},
		procs: newProcFeed("/proc"),
	}
}

func (s *Service) SubscribeProcesses(ctx context.Context) <-chan []MetricsProcess {
	return s.procs.subscribe(ctx)
}

func (s *Service) AddSource(src Source) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sources = append(s.sources, src)
}

func (s *Service) Request(site string, status int, seconds float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tickReq++
	server := status >= 500
	if server {
		s.tick5xx++
	}
	if site == "" {
		return
	}
	c := s.sites[site]
	if c == nil {
		if len(s.sites) >= maxSites {
			return
		}
		c = &siteCur{}
		s.sites[site] = c
	}
	c.req++
	if server {
		c.err++
	}
	c.seen++
	ms := seconds * 1000
	if len(c.durations) < maxSamples {
		c.durations = append(c.durations, ms)
	} else if j := rand.Int64N(c.seen); j < maxSamples {
		c.durations[j] = ms
	}
}

func (s *Service) Run(ctx context.Context) {
	s.mu.Lock()
	s.lastTick = s.now()
	s.mu.Unlock()
	s.col.sample(ctx, s.now())
	s.refreshMounts(ctx)
	t := time.NewTicker(Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.tick(ctx)
		}
	}
}

func (s *Service) tick(ctx context.Context) {
	now := s.now()
	smp, ok := s.col.sample(ctx, now)
	s.mu.Lock()
	secs := now.Sub(s.lastTick).Seconds()
	s.lastTick = now
	if secs > 0 {
		smp.HTTPReq = float64(s.tickReq) / secs
		smp.HTTP5xx = float64(s.tick5xx) / secs
	}
	s.tickReq, s.tick5xx = 0, 0
	minute := now.Unix() / resMinute * resMinute
	if s.minute == 0 {
		s.minute = minute
	}
	var flush func(context.Context)
	if minute != s.minute {
		flush = s.takeMinute(s.minute)
		s.minute = minute
	}
	if ok {
		s.ring = append(s.ring, smp)
		if len(s.ring) > ringSize {
			s.ring = slices.Delete(s.ring, 0, len(s.ring)-ringSize)
		}
		for name, v := range hostValues(smp) {
			a := s.host[name]
			if a == nil {
				a = &agg{}
				s.host[name] = a
			}
			a.add(v)
		}
	}
	s.mu.Unlock()
	if ok && s.broker != nil {
		s.broker.Publish(TopicMetrics, "sample", smp)
	}
	if flush != nil {
		flush(ctx)
	}
}

func hostValues(s Sample) map[string]float64 {
	return map[string]float64{
		"host.cpu": s.CPU, "host.cpu.user": s.User, "host.cpu.system": s.System, "host.cpu.iowait": s.IOWait, "host.cpu.steal": s.Steal,
		"host.load1": s.Load1, "host.load5": s.Load5, "host.load15": s.Load15,
		"host.mem.used": s.MemUsed, "host.mem.cache": s.MemCache, "host.mem.total": s.MemTotal, "host.swap.used": s.SwapUsed, "host.swap.total": s.SwapTotal,
		"host.net.rx": s.NetRx, "host.net.tx": s.NetTx, "host.disk.read": s.DiskRead, "host.disk.write": s.DiskWrite,
		"host.http.req": s.HTTPReq, "host.http.5xx": s.HTTP5xx,
		"host.conntrack": s.Conntrack, "host.conntrack.max": s.CTMax,
	}
}

func (s *Service) takeMinute(ts int64) func(context.Context) {
	points := []db.UpsertMetricPointParams{}
	for name, a := range s.host {
		if a.n > 0 {
			points = append(points, db.UpsertMetricPointParams{Series: name, Res: resMinute, Ts: ts, Avg: a.sum / float64(a.n), Max: a.max})
		}
	}
	s.host = map[string]*agg{}
	for name, c := range s.sites {
		m := siteMinute{ts: ts, req: c.req, err: c.err, p95: percentile(c.durations, 0.95)}
		ring := append(s.siteRings[name], m)
		if len(ring) > siteRing {
			ring = slices.Delete(ring, 0, len(ring)-siteRing)
		}
		s.siteRings[name] = ring
		if c.req == 0 {
			continue
		}
		points = append(points,
			db.UpsertMetricPointParams{Series: sitePrefix + name + ".req", Res: resMinute, Ts: ts, Avg: float64(c.req) / resMinute, Max: float64(c.req) / resMinute},
			db.UpsertMetricPointParams{Series: sitePrefix + name + ".5xx", Res: resMinute, Ts: ts, Avg: float64(c.err) / resMinute, Max: float64(c.err) / resMinute},
			db.UpsertMetricPointParams{Series: sitePrefix + name + ".p95", Res: resMinute, Ts: ts, Avg: m.p95, Max: m.p95},
		)
	}
	for name, c := range s.sites {
		if c.req == 0 {
			delete(s.sites, name)
			continue
		}
		s.sites[name] = &siteCur{}
	}
	return func(ctx context.Context) {
		s.refreshMounts(ctx)
		s.mu.Lock()
		points = append(points, fsPoints(s.mounts, ts)...)
		sources := s.sources
		s.mu.Unlock()
		for _, src := range sources {
			for _, g := range src(ctx) {
				points = append(points, db.UpsertMetricPointParams{Series: g.Series, Res: resMinute, Ts: ts, Avg: g.Value, Max: g.Value})
			}
		}
		if err := s.write(ctx, ts, points); err != nil && ctx.Err() == nil {
			slog.Warn("metrics flush", "err", err)
		}
	}
}

func (s *Service) write(ctx context.Context, ts int64, points []db.UpsertMetricPointParams) error {
	return s.st.Tx(ctx, func(q *db.Queries) error {
		for _, p := range points {
			if err := q.UpsertMetricPoint(ctx, p); err != nil {
				return err
			}
		}
		five := ts / resFive * resFive
		if err := q.RollupMetricPoints(ctx, db.RollupMetricPointsParams{ToRes: resFive, Bucket: five, FromRes: resMinute, BucketEnd: five + resFive}); err != nil {
			return err
		}
		hour := ts / resHour * resHour
		if err := q.RollupMetricPoints(ctx, db.RollupMetricPointsParams{ToRes: resHour, Bucket: hour, FromRes: resFive, BucketEnd: hour + resHour}); err != nil {
			return err
		}
		if ts%resHour != 0 {
			return nil
		}
		for res, keep := range retention {
			if err := q.PruneMetricPoints(ctx, db.PruneMetricPointsParams{Res: res, Ts: ts - int64(keep.Seconds())}); err != nil {
				return err
			}
		}
		return nil
	})
}

func percentile(v []float64, p float64) float64 {
	if len(v) == 0 {
		return 0
	}
	c := slices.Clone(v)
	sort.Float64s(c)
	i := int(math.Ceil(p*float64(len(c)))) - 1
	return c[max(0, min(i, len(c)-1))]
}

func fsPoints(ms []MetricsMount, ts int64) []db.UpsertMetricPointParams {
	var out []db.UpsertMetricPointParams
	for _, m := range ms {
		if m.Stale {
			continue
		}
		out = append(out, db.UpsertMetricPointParams{Series: fsPrefix + m.Path, Res: resMinute, Ts: ts, Avg: float64(m.Used), Max: float64(m.Used)})
	}
	return out
}

func (s *Service) refreshMounts(ctx context.Context) {
	tab, err := mounts.Read(ctx)
	if err != nil {
		slog.Warn("read the mount table", "err", err)
		s.mu.Lock()
		for i := range s.mounts {
			s.mounts[i].Stale = true
		}
		s.mu.Unlock()
		return
	}
	s.mu.Lock()
	prev := s.mounts
	s.mu.Unlock()
	ms := fromTable(tab, prev)
	s.mu.Lock()
	s.mounts = ms
	s.mu.Unlock()
}

func (s *Service) Latest() (Sample, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.ring) == 0 {
		return Sample{}, false
	}
	return s.ring[len(s.ring)-1], true
}

var metricValues = map[string]func(Sample) float64{
	"cpu":        func(s Sample) float64 { return s.CPU },
	"iowait":     func(s Sample) float64 { return s.IOWait },
	"load1":      func(s Sample) float64 { return s.Load1 },
	"load15":     func(s Sample) float64 { return s.Load15 },
	"mem":        func(s Sample) float64 { return ratio(s.MemUsed, s.MemTotal) },
	"swap":       func(s Sample) float64 { return ratio(s.SwapUsed, s.SwapTotal) },
	"net_rx":     func(s Sample) float64 { return s.NetRx * 8 / 1e6 },
	"net_tx":     func(s Sample) float64 { return s.NetTx * 8 / 1e6 },
	"disk_read":  func(s Sample) float64 { return s.DiskRead / 1e6 },
	"disk_write": func(s Sample) float64 { return s.DiskWrite / 1e6 },
	"http_req":   func(s Sample) float64 { return s.HTTPReq },
	"http_5xx":   func(s Sample) float64 { return s.HTTP5xx },
	"conntrack":  func(s Sample) float64 { return ratio(s.Conntrack, s.CTMax) },
}

func KnownMetric(name string) bool { _, ok := metricValues[name]; return ok }

func ratio(a, b float64) float64 {
	if b <= 0 {
		return 0
	}
	return a / b * 100
}

type WindowStats struct {
	Min, Max, Avg, Last float64
	Covered             bool
}

func (s *Service) Window(metric string, d time.Duration) (WindowStats, bool) {
	fn, ok := metricValues[metric]
	if !ok {
		return WindowStats{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.ring) == 0 {
		return WindowStats{}, false
	}
	last := s.ring[len(s.ring)-1].At
	from := last.Add(-d)
	var w WindowStats
	n := 0
	for i := len(s.ring) - 1; i >= 0 && !s.ring[i].At.Before(from); i-- {
		v := fn(s.ring[i])
		if n == 0 {
			w.Min, w.Max, w.Last = v, v, v
		}
		w.Min, w.Max = min(w.Min, v), max(w.Max, v)
		w.Avg += v
		n++
		w.Covered = !s.ring[i].At.After(from.Add(Interval + time.Second))
	}
	w.Avg /= float64(n)
	return w, true
}

type SiteWindow struct {
	Requests, Errors int64
	Minutes          int
	P95              float64
}

func (s *Service) SiteWindows(d time.Duration) map[string]SiteWindow {
	s.mu.Lock()
	defer s.mu.Unlock()
	from := s.minute - int64(d.Seconds())
	out := map[string]SiteWindow{}
	for name, ring := range s.siteRings {
		var w SiteWindow
		for _, m := range ring {
			if m.ts >= from {
				w.Requests += m.req
				w.Errors += m.err
				w.P95 += m.p95 * float64(m.req)
				w.Minutes++
			}
		}
		if w.Requests > 0 {
			w.P95 /= float64(w.Requests)
		}
		if w.Minutes > 0 {
			out[name] = w
		}
	}
	return out
}

func (s *Service) Mounts(ctx context.Context) []MetricsMount {
	s.mu.Lock()
	ms := slices.Clone(s.mounts)
	s.mu.Unlock()
	if ms == nil {
		if tab, err := mounts.Read(ctx); err == nil {
			ms = fromTable(tab, nil)
		}
	}
	slopes := s.growthSlopes(ctx)
	for i := range ms {
		if slope := slopes[ms[i].Path]; slope > 0 {
			ms[i].Days = math.Max(0.1, math.Round(float64(ms[i].Free)/slope/86400*10)/10)
		}
	}
	return ms
}

func (s *Service) growthSlopes(ctx context.Context) map[string]float64 {
	now := s.now().Unix()
	bucket := (now - rollupLag) / resHour
	s.mu.Lock()
	if s.slopes != nil && s.slopesAt == bucket {
		out := s.slopes
		s.mu.Unlock()
		return out
	}
	s.mu.Unlock()
	rows, err := s.st.Q.MetricPoints(ctx, db.MetricPointsParams{Res: resHour, FromTs: now - 7*86400, ToTs: now, PrefixFrom: fsPrefix, PrefixTo: prefixEnd(fsPrefix)})
	if err != nil {
		return nil
	}
	byPath := map[string][]db.MetricPointsRow{}
	for _, r := range rows {
		p := strings.TrimPrefix(r.Series, fsPrefix)
		byPath[p] = append(byPath[p], r)
	}
	out := make(map[string]float64, len(byPath))
	for p, rs := range byPath {
		out[p] = growth(rs)
	}
	s.mu.Lock()
	s.slopes, s.slopesAt = out, bucket
	s.mu.Unlock()
	return out
}

func growth(rows []db.MetricPointsRow) float64 {
	if len(rows) < 6 || rows[len(rows)-1].Ts-rows[0].Ts < 6*3600 {
		return 0
	}
	var sx, sy, sxx, sxy float64
	n := float64(len(rows))
	for _, r := range rows {
		x := float64(r.Ts - rows[0].Ts)
		sx += x
		sy += r.Avg
		sxx += x * x
		sxy += x * r.Avg
	}
	den := n*sxx - sx*sx
	if den == 0 {
		return 0
	}
	return (n*sxy - sx*sy) / den
}

func prefixEnd(p string) string { return p[:len(p)-1] + string(p[len(p)-1]+1) }
