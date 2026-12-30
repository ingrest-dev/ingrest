package metrics

import (
	"context"
	"net/http"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/realtime"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const tag = "Metrics"

type MetricsSeries struct {
	Name   string      `json:"name"`
	Points [][]float64 `json:"points" doc:"[unix seconds, average, peak]"`
}

type MetricsSite struct {
	Site       string    `json:"site"`
	Requests   int64     `json:"requests"`
	PerMinute  float64   `json:"per_minute"`
	Errors     int64     `json:"errors" doc:"5xx responses"`
	ErrorRatio float64   `json:"error_ratio" doc:"Percent of 5xx responses"`
	P95        float64   `json:"p95" doc:"Request time p95 in milliseconds"`
	Spark      []float64 `json:"spark" doc:"Requests in equal buckets across the range, oldest first"`
}

const sparkBuckets = 30

var ranges = map[string]struct {
	span time.Duration
	res  int64
}{
	"1h": {time.Hour, resMinute}, "6h": {6 * time.Hour, resMinute}, "24h": {24 * time.Hour, resFive},
	"7d": {7 * 24 * time.Hour, resHour}, "30d": {30 * 24 * time.Hour, resHour},
}

type rangeIn struct {
	Range string `query:"range" enum:"1h,6h,24h,7d,30d" default:"1h"`
}

type metricsOut struct {
	Body struct {
		Range    string          `json:"range"`
		Step     int64           `json:"step" doc:"Seconds between points"`
		From     int64           `json:"from"`
		To       int64           `json:"to"`
		Interval int             `json:"interval" doc:"Collection interval in seconds"`
		CPUs     int             `json:"cpus"`
		Sample   *Sample         `json:"sample,omitempty" doc:"Latest live sample"`
		Series   []MetricsSeries `json:"series"`
		Mounts   []MetricsMount  `json:"mounts"`
	}
}

type siteMetricsOut struct {
	Body struct {
		Range string        `json:"range"`
		Items []MetricsSite `json:"items"`
	}
}

func (s *Service) Series(ctx context.Context, rng, prefix string) (int64, int64, int64, []MetricsSeries, error) {
	r, ok := ranges[rng]
	if !ok {
		r = ranges["1h"]
	}
	to := s.now().Unix()
	from := to - int64(r.span.Seconds())
	rows, err := s.st.Q.MetricPoints(ctx, db.MetricPointsParams{Res: r.res, FromTs: from / r.res * r.res, ToTs: to, PrefixFrom: prefix, PrefixTo: prefixEnd(prefix)})
	if err != nil {
		return 0, 0, 0, nil, err
	}
	out := []MetricsSeries{}
	for _, row := range rows {
		if len(out) == 0 || out[len(out)-1].Name != row.Series {
			out = append(out, MetricsSeries{Name: row.Series, Points: [][]float64{}})
		}
		last := &out[len(out)-1]
		last.Points = append(last.Points, []float64{float64(row.Ts), round(row.Avg), round(row.Max)})
	}
	return r.res, from, to, out, nil
}

func round(v float64) float64 {
	if v >= 1000 || v <= -1000 {
		return float64(int64(v))
	}
	f, _ := strconv.ParseFloat(strconv.FormatFloat(v, 'f', 3, 64), 64)
	return f
}

func (s *Service) Sites(ctx context.Context, rng string) ([]MetricsSite, error) {
	step, from, to, series, err := s.Series(ctx, rng, sitePrefix)
	if err != nil {
		return nil, err
	}
	type acc struct {
		req, err, p95w float64
	}
	sites := map[string]*acc{}
	reqAt := map[string]map[int64]float64{}
	for _, se := range series {
		name, kind, ok := cutLast(strings.TrimPrefix(se.Name, sitePrefix), ".")
		if !ok {
			continue
		}
		a := sites[name]
		if a == nil {
			a = &acc{}
			sites[name] = a
			reqAt[name] = map[int64]float64{}
		}
		for _, p := range se.Points {
			switch kind {
			case "req":
				a.req += p[1] * float64(step)
				reqAt[name][int64(p[0])] = p[1] * float64(step)
			case "5xx":
				a.err += p[1] * float64(step)
			}
		}
	}
	for _, se := range series {
		name, kind, ok := cutLast(strings.TrimPrefix(se.Name, sitePrefix), ".")
		if !ok || kind != "p95" {
			continue
		}
		for _, p := range se.Points {
			sites[name].p95w += p[1] * reqAt[name][int64(p[0])]
		}
	}
	minutes := float64(to-from) / 60
	out := []MetricsSite{}
	for name, a := range sites {
		m := MetricsSite{Site: name, Requests: int64(a.req + 0.5), Errors: int64(a.err + 0.5), PerMinute: round(a.req / minutes), Spark: make([]float64, sparkBuckets)}
		if span := to - from; span > 0 {
			for ts, v := range reqAt[name] {
				i := min(max(int((ts-from)*sparkBuckets/span), 0), sparkBuckets-1)
				m.Spark[i] += v
			}
			for i, v := range m.Spark {
				m.Spark[i] = round(v)
			}
		}
		if a.req > 0 {
			m.ErrorRatio = round(a.err / a.req * 100)
			m.P95 = round(a.p95w / a.req)
		}
		out = append(out, m)
	}
	slices.SortFunc(out, func(a, b MetricsSite) int { return int(b.Requests - a.Requests) })
	return out, nil
}

func cutLast(s, sep string) (string, string, bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return "", "", false
	}
	return s[:i], s[i+len(sep):], true
}

func Register(r *api.Registry, svc *Service) {
	api.Register(r, api.Op{
		ID: "getMetrics", Method: http.MethodGet, Path: "/metrics", Tag: tag, Scope: "metrics:read", ReadOnly: true,
		Summary:     "Host metrics",
		Description: "Rollups of host CPU, load, memory, network, disk I/O, web server requests and used bytes per mount (fs:<path>) for the range (1 min points up to 6 h, 5 min for a day, 1 h beyond), the latest 10 s sample and mounted file systems with a fill forecast.",
	}, func(ctx context.Context, in *rangeIn) (*metricsOut, error) {
		step, from, to, series, err := svc.Series(ctx, in.Range, hostPrefix)
		if err != nil {
			return nil, err
		}
		_, _, _, fs, err := svc.Series(ctx, in.Range, fsPrefix)
		if err != nil {
			return nil, err
		}
		series = append(series, fs...)
		out := &metricsOut{}
		out.Body.Range, out.Body.Step, out.Body.From, out.Body.To, out.Body.Series = in.Range, step, from, to, series
		out.Body.Interval, out.Body.CPUs = int(Interval.Seconds()), runtime.NumCPU()
		if smp, ok := svc.Latest(); ok {
			out.Body.Sample = &smp
		}
		out.Body.Mounts = svc.Mounts(ctx)
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "getSiteMetrics", Method: http.MethodGet, Path: "/metrics/sites", Tag: tag, Scope: "metrics:read", ReadOnly: true,
		Summary:     "Requests per site",
		Description: "Requests, requests per minute, 5xx share and p95 request time per site over the range, from the access log.",
	}, func(ctx context.Context, in *rangeIn) (*siteMetricsOut, error) {
		items, err := svc.Sites(ctx, in.Range)
		if err != nil {
			return nil, err
		}
		out := &siteMetricsOut{}
		out.Body.Range, out.Body.Items = in.Range, items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "getProcessMetrics", Method: http.MethodGet, Path: "/metrics/processes", Tag: tag, Scope: "metrics:read", ReadOnly: true, NoMCP: true,
		Summary:     "Processes that use the most CPU and memory",
		Description: "CPU needs two reads of the process table, so the first answer takes about a second. Command lines are left out: they may hold passwords.",
	}, func(ctx context.Context, in *processesIn) (*processesOut, error) {
		top, err := svc.TopProcesses(ctx, in.Limit)
		if err != nil {
			return nil, err
		}
		return &processesOut{Body: top}, nil
	})

	api.Register(r, api.Op{
		ID: "getPrometheusMetrics", Produces: []string{"text/plain"}, Method: http.MethodGet, Path: "/metrics/prometheus", Tag: tag, Scope: "metrics:read", ReadOnly: true, NoMCP: true,
		Summary:     "Prometheus exposition",
		Description: "Current host metrics and web server counters (connections, upstream servers of proxied sites and streams, health, proxy cache) in the Prometheus text format. Scrape it with an API token that has metrics:read.",
	}, func(ctx context.Context, _ *struct{}) (*huma.StreamResponse, error) {
		body := svc.prometheus(ctx)
		return &huma.StreamResponse{Body: func(hc huma.Context) {
			hc.SetHeader("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
			_, _ = hc.BodyWriter().Write([]byte(body))
		}}, nil
	})
}

func (s *Service) prometheus(ctx context.Context) string {
	var p promWriter
	gauge := func(name, help string, v float64, labels ...string) { p.metric(name, "gauge", help, v, labels...) }
	if smp, ok := s.Latest(); ok {
		gauge("ingrest_cpu_busy_percent", "Busy CPU percent without iowait.", smp.CPU)
		gauge("ingrest_cpu_iowait_percent", "CPU iowait percent.", smp.IOWait)
		gauge("ingrest_load1", "Load average over 1 minute.", smp.Load1)
		gauge("ingrest_load5", "Load average over 5 minutes.", smp.Load5)
		gauge("ingrest_load15", "Load average over 15 minutes.", smp.Load15)
		gauge("ingrest_memory_used_bytes", "Used memory.", smp.MemUsed)
		gauge("ingrest_memory_cache_bytes", "Buffers and page cache.", smp.MemCache)
		gauge("ingrest_memory_total_bytes", "Total memory.", smp.MemTotal)
		gauge("ingrest_swap_used_bytes", "Used swap.", smp.SwapUsed)
		gauge("ingrest_network_receive_bytes_per_second", "Received bytes per second.", smp.NetRx)
		gauge("ingrest_network_transmit_bytes_per_second", "Transmitted bytes per second.", smp.NetTx)
		gauge("ingrest_disk_read_bytes_per_second", "Disk read bytes per second.", smp.DiskRead)
		gauge("ingrest_disk_write_bytes_per_second", "Disk write bytes per second.", smp.DiskWrite)
		gauge("ingrest_http_requests_per_second", "Web server requests per second.", smp.HTTPReq)
		gauge("ingrest_http_5xx_per_second", "Web server 5xx responses per second.", smp.HTTP5xx)
	}
	ms := s.Mounts(ctx)
	for _, m := range ms {
		gauge("ingrest_filesystem_size_bytes", "File system size.", float64(m.Total), "mountpoint", m.Path)
	}
	for _, m := range ms {
		gauge("ingrest_filesystem_used_bytes", "File system used bytes.", float64(m.Used), "mountpoint", m.Path)
	}
	s.writeEdge(ctx, &p)
	return p.b.String()
}

func RegisterRealtime(h *realtime.Hub, svc *Service) {
	h.Handle(TopicMetrics, "metrics:read", func(ctx context.Context, _ *auth.Principal, _ string, _ int64, emit realtime.Emit) error {
		if smp, ok := svc.Latest(); ok {
			if err := emit("sample", smp); err != nil {
				return err
			}
		}
		for e := range svc.broker.Subscribe(ctx, TopicMetrics) {
			if err := emit("sample", e.Data); err != nil {
				return err
			}
		}
		return nil
	})
	h.Handle(TopicProcesses, "metrics:read", func(ctx context.Context, p *auth.Principal, _ string, _ int64, emit realtime.Emit) error {
		for smp := range svc.procs.subscribe(ctx) {
			if err := emit("processes", processesFor(p, smp.items)); err != nil {
				return err
			}
		}
		return nil
	})
}

func processesFor(p *auth.Principal, items []MetricsProcess) []MetricsProcess {
	if p != nil && p.Allows("containers:write") {
		return items
	}
	out := slices.Clone(items)
	for i := range out {
		if prog, rest, ok := strings.Cut(out[i].Cmd, " "); ok && strings.TrimSpace(rest) != "" {
			out[i].Cmd = prog + " ••••"
		}
	}
	return out
}
