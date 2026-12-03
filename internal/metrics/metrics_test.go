package metrics

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"

	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/mounts"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func newTestService(t *testing.T) *Service {
	t.Helper()
	st := storetest.Open(t)
	return NewService(st, nil)
}

func TestCPUPercent(t *testing.T) {
	a := cpu.TimesStat{User: 100, System: 50, Idle: 800, Iowait: 50}
	b := cpu.TimesStat{User: 130, System: 60, Idle: 850, Iowait: 60}
	user, system, iowait, _, busy := cpuPercent(a, b)
	if user != 30 || system != 10 || iowait != 10 || busy != 40 {
		t.Fatalf("user %v system %v iowait %v busy %v", user, system, iowait, busy)
	}
	if _, _, _, _, busy := cpuPercent(b, a); busy != 0 {
		t.Fatalf("negative delta gave %v", busy)
	}
}

func TestPercentile(t *testing.T) {
	v := []float64{}
	for i := 1; i <= 100; i++ {
		v = append(v, float64(i))
	}
	if p := percentile(v, 0.95); p != 95 {
		t.Fatalf("p95 = %v", p)
	}
	if p := percentile(nil, 0.95); p != 0 {
		t.Fatalf("empty p95 = %v", p)
	}
}

func TestFilters(t *testing.T) {
	for name, want := range map[string]bool{"eth0": true, "ens18": true, "lo": false, "veth12ab": false, "docker0": false, "br-1a2b": false, "tailscale0": true} {
		if physicalInterface(name) != want {
			t.Fatalf("%s: want %v", name, want)
		}
	}
	dir := t.TempDir()
	c := collector{sysDir: dir}
	if c.wholeDisk("sda") {
		t.Fatal("missing device counted")
	}
	if err := os.Mkdir(filepath.Join(dir, "sda"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !c.wholeDisk("sda") || c.wholeDisk("loop0") {
		t.Fatal("wrong whole disk detection")
	}
}

func TestFlushAndRollups(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	base := time.Date(2026, 10, 23, 10, 0, 5, 0, time.UTC)
	now := base
	s.now = func() time.Time { return now }
	s.lastTick = base
	s.col.sample(ctx, base.Add(-10*time.Second))
	for range 30 {
		s.Request("shop", 200, 0.05)
	}
	for range 3 {
		s.Request("shop", 502, 0.4)
	}
	now = base.Add(10 * time.Second)
	s.tick(ctx)
	if _, ok := s.Latest(); !ok {
		t.Fatal("no live sample")
	}
	smp, _ := s.Latest()
	if smp.HTTPReq != 3.3 || smp.HTTP5xx != 0.3 {
		t.Fatalf("http rates %v %v", smp.HTTPReq, smp.HTTP5xx)
	}
	w, ok := s.Window("http_5xx", time.Minute)
	if !ok || w.Last != 0.3 {
		t.Fatalf("window %+v %v", w, ok)
	}
	calls := 0
	s.AddSource(func(context.Context) []Gauge {
		calls++
		return []Gauge{{Series: "pgb:x/app.tps", Value: 12.5}}
	})
	now = base.Add(70 * time.Second)
	s.tick(ctx)
	if calls != 1 {
		t.Fatalf("source called %d times in one minute", calls)
	}
	now = base.Add(80 * time.Second)
	s.tick(ctx)
	if calls != 1 {
		t.Fatalf("source called within the minute: %d", calls)
	}
	if _, _, _, pgb, err := s.Series(ctx, "1h", "pgb:x/"); err != nil || len(pgb) != 1 || pgb[0].Name != "pgb:x/app.tps" || pgb[0].Points[0][1] != 12.5 {
		t.Fatalf("source series %v %v", pgb, err)
	}

	for _, res := range []int64{resMinute, resFive, resHour} {
		rows, err := s.st.Q.MetricPoints(ctx, db.MetricPointsParams{Res: res, FromTs: 0, ToTs: now.Unix(), PrefixFrom: hostPrefix, PrefixTo: prefixEnd(hostPrefix)})
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, r := range rows {
			found = found || r.Series == "host.http.req" && r.Avg == 3.3
		}
		if !found {
			t.Fatalf("res %d: no host.http.req point in %v", res, rows)
		}
	}
	sites, err := s.Sites(ctx, "1h")
	if err != nil {
		t.Fatal(err)
	}
	if len(sites) != 1 || sites[0].Site != "shop" || sites[0].Requests != 33 || sites[0].Errors != 3 || sites[0].P95 != 400 {
		t.Fatalf("sites %+v", sites)
	}
	if w := s.SiteWindows(5 * time.Minute)["shop"]; w.Requests != 33 || w.Errors != 3 {
		t.Fatalf("site window %+v", w)
	}
	_, _, _, series, err := s.Series(ctx, "1h", hostPrefix)
	if err != nil || len(series) == 0 {
		t.Fatalf("series %v %v", series, err)
	}
}

func TestBacktestAndGrowth(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	start := now.Add(-2 * time.Hour).Unix()
	values := []float64{10, 95, 96, 97, 98, 99, 97, 20, 95, 96, 10}
	for i, v := range values {
		if err := s.st.Q.UpsertMetricPoint(ctx, db.UpsertMetricPointParams{Series: "host.cpu", Res: resMinute, Ts: start + int64(i)*60, Avg: v, Max: v}); err != nil {
			t.Fatal(err)
		}
	}
	fired, hours, err := s.Backtest(ctx, "cpu", ">", 90, 5*time.Minute)
	if err != nil || fired != 1 || hours != 0 {
		t.Fatalf("fired %d hours %d err %v", fired, hours, err)
	}
	fired, _, _ = s.Backtest(ctx, "cpu", ">", 90, time.Minute)
	if fired != 2 {
		t.Fatalf("1m window fired %d", fired)
	}
	rows := []db.MetricPointsRow{}
	for i := range 10 {
		rows = append(rows, db.MetricPointsRow{Ts: int64(i) * 3600, Avg: float64(1000 + i*3600)})
	}
	if g := growth(rows); g < 0.99 || g > 1.01 {
		t.Fatalf("growth %v", g)
	}
	if g := growth(rows[:3]); g != 0 {
		t.Fatalf("short history growth %v", g)
	}
}

func TestPrometheus(t *testing.T) {
	s := newTestService(t)
	s.ring = []Sample{{At: time.Now(), CPU: 12.5, MemTotal: 1024}}
	out := s.prometheus(t.Context())
	if !strings.Contains(out, "# TYPE ingrest_cpu_busy_percent gauge\ningrest_cpu_busy_percent 12.5\n") {
		t.Fatalf("exposition:\n%s", out)
	}
}

type fakeEdge struct{ http, stream *edge.Stats }

func (f fakeEdge) Stats(_ context.Context, stream bool) (*edge.Stats, error) {
	if stream {
		return f.stream, nil
	}
	return f.http, nil
}

func (f fakeEdge) Usage(context.Context) edge.EdgeUsage {
	return edge.EdgeUsage{Connections: &edge.EdgeConnections{Accepted: 10, Active: 3, Idle: 1}, Zones: []edge.EdgeZone{{Name: "ingrest_stats", Kind: "stats", Used: 4096}}}
}

func TestPrometheusEdge(t *testing.T) {
	s := newTestService(t)
	s.SetEdge(fakeEdge{
		http: &edge.Stats{
			Peers: map[string]map[string]map[string]int64{"shop_app": {"10.0.0.2:80": {"req": 5, "2xx": 4, "5xx": 1, "rt": 250, "rtn": 5, "active": -1, "unhealthy": 1}}},
			Cache: map[string]map[string]int64{"shop": {"hit": 7, "miss": 2}},
		},
		stream: &edge.Stats{Peers: map[string]map[string]map[string]int64{"db_pg": {"127.0.0.1:5432": {"req": 2}}}},
	})
	out := s.prometheus(t.Context())
	for _, want := range []string{
		"# TYPE ingrest_edge_connections_accepted_total counter\ningrest_edge_connections_accepted_total 10\n",
		`ingrest_edge_connections{state="active"} 2`,
		`ingrest_edge_shm_used_bytes{zone="ingrest_stats"} 4096`,
		`ingrest_upstream_requests_total{subsystem="http",upstream="shop_app",server="10.0.0.2:80"} 5`,
		`ingrest_upstream_requests_total{subsystem="stream",upstream="db_pg",server="127.0.0.1:5432"} 2`,
		`ingrest_upstream_response_seconds_sum{subsystem="http",upstream="shop_app",server="10.0.0.2:80"} 0.25`,
		`ingrest_upstream_active{subsystem="http",upstream="shop_app",server="10.0.0.2:80"} 0`,
		`ingrest_upstream_responses_total{subsystem="http",upstream="shop_app",server="10.0.0.2:80",class="5xx"} 1`,
		`ingrest_upstream_up{subsystem="http",upstream="shop_app",server="10.0.0.2:80"} 0`,
		`ingrest_upstream_up{subsystem="stream",upstream="db_pg",server="127.0.0.1:5432"} 1`,
		`ingrest_cache_requests_total{site="shop",status="hit"} 7`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Count(out, "# TYPE ingrest_upstream_requests_total") != 1 || t.Failed() {
		t.Fatal(out)
	}
}

func TestConntrackFill(t *testing.T) {
	dir := t.TempDir()
	c := collector{procDir: dir}
	if used, limit := c.conntrack(); used != 0 || limit != 0 {
		t.Fatalf("no module: %v %v", used, limit)
	}
	nf := filepath.Join(dir, "sys/net/netfilter")
	if err := os.MkdirAll(nf, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]string{"nf_conntrack_max": "262144\n", "nf_conntrack_count": "209715\n"} {
		if err := os.WriteFile(filepath.Join(nf, name), []byte(v), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	used, limit := c.conntrack()
	if used != 209715 || limit != 262144 {
		t.Fatalf("read %v of %v", used, limit)
	}
	if got := metricValues["conntrack"](Sample{Conntrack: used, CTMax: limit}); got < 79.9 || got > 80.1 {
		t.Fatalf("fill %v", got)
	}
	if got := metricValues["conntrack"](Sample{}); got != 0 {
		t.Fatalf("no table must read 0, got %v", got)
	}
	if _, ok := backtestSeries["conntrack"]; !ok {
		t.Fatal("conntrack has no backtest series")
	}
}

func TestMountGrowthCachedPerHour(t *testing.T) {
	s := newTestService(t)
	now := time.Date(2026, 11, 11, 12, 30, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	s.mounts = []MetricsMount{{Path: "/", Total: 100 << 30, Free: 36 * 86400 * 24}}
	point := func(ts int64, avg float64) {
		t.Helper()
		if err := s.st.Q.UpsertMetricPoint(t.Context(), db.UpsertMetricPointParams{Series: fsPrefix + "/", Res: resHour, Ts: ts, Avg: avg, Max: avg}); err != nil {
			t.Fatal(err)
		}
	}
	days := func(step string) float64 {
		t.Helper()
		ms := s.Mounts(t.Context())
		if len(ms) != 1 || ms[0].Path != "/" || ms[0].Free != 36*86400*24 {
			t.Fatalf("%s: mounts %+v", step, ms)
		}
		return ms[0].Days
	}
	if d := days("no history"); d != 0 {
		t.Fatalf("no history: %v days", d)
	}
	base := now.Unix()/resHour*resHour - 10*resHour
	for i := range int64(8) {
		point(base+i*resHour, float64(i*resHour*24))
	}
	if d := days("same hour"); d != 0 {
		t.Fatalf("points within the cached hour change the result: %v", d)
	}
	now = now.Add(time.Hour)
	if d := days("next hour"); d != 36 {
		t.Fatalf("next hour: %v days", d)
	}
	point(base+8*resHour, float64(8*resHour*48))
	if d := days("cached"); d != 36 {
		t.Fatalf("cached: %v days", d)
	}
	now = now.Add(time.Hour)
	if d := days("recomputed"); d == 36 || d <= 0 {
		t.Fatalf("recomputed: %v days", d)
	}
}

func TestMountGrowthNearlyFullKeepsADay(t *testing.T) {
	s := newTestService(t)
	now := time.Date(2026, 11, 11, 12, 30, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	s.mounts = []MetricsMount{{Path: "/", Total: 100 << 30, Free: 50 << 20}}
	base := now.Unix()/resHour*resHour - 10*resHour
	for i := range int64(8) {
		if err := s.st.Q.UpsertMetricPoint(t.Context(), db.UpsertMetricPointParams{Series: fsPrefix + "/", Res: resHour, Ts: base + i*resHour, Avg: float64(i) * (1 << 30), Max: float64(i) * (1 << 30)}); err != nil {
			t.Fatal(err)
		}
	}
	if d := s.Mounts(t.Context())[0].Days; d <= 0 || d > 0.1 {
		t.Fatalf("a filesystem filling within minutes reports %v days", d)
	}
}

func TestMinuteWritesKeepOrderAndRollups(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	start := time.Date(2026, 10, 23, 9, 0, 0, 0, time.UTC).Unix()
	names := []string{"host.mem.used", "host.cpu", "host.net.rx"}
	for m := range int64(7) {
		ts := start + m*resMinute
		points := []db.UpsertMetricPointParams{}
		for i, name := range names {
			points = append(points, db.UpsertMetricPointParams{Series: name, Res: resMinute, Ts: ts, Avg: float64(m*10 + int64(i)), Max: float64(m*10 + int64(i) + 1)})
		}
		if err := s.write(ctx, ts, points); err != nil {
			t.Fatal(err)
		}
		if err := s.write(ctx, ts, points[:1]); err != nil {
			t.Fatal(err)
		}
		for _, res := range []int64{resMinute, resFive, resHour} {
			rows, err := s.st.Q.MetricPoints(ctx, db.MetricPointsParams{Res: res, FromTs: 0, ToTs: ts, PrefixFrom: hostPrefix, PrefixTo: prefixEnd(hostPrefix)})
			if err != nil {
				t.Fatal(err)
			}
			for i := 1; i < len(rows); i++ {
				a, b := rows[i-1], rows[i]
				if a.Series > b.Series || a.Series == b.Series && a.Ts >= b.Ts {
					t.Fatalf("minute %d res %d: rows out of order at %d: %+v %+v", m, res, i, a, b)
				}
			}
			want := map[int64]int{resMinute: int(m+1) * len(names), resFive: len(names), resHour: len(names)}[res]
			if m >= 5 && res == resFive {
				want = 2 * len(names)
			}
			if len(rows) != want {
				t.Fatalf("minute %d res %d: %d rows, want %d", m, res, len(rows), want)
			}
		}
	}
	rows, err := s.st.Q.MetricPoints(ctx, db.MetricPointsParams{Res: resFive, FromTs: start, ToTs: start, PrefixFrom: "host.cpu", PrefixTo: "host.cpu\x00"})
	if err != nil || len(rows) != 1 || rows[0].Avg != 21 || rows[0].Max != 42 {
		t.Fatalf("five-minute rollup %+v %v", rows, err)
	}
	rows, err = s.st.Q.MetricPoints(ctx, db.MetricPointsParams{Res: resHour, FromTs: start, ToTs: start, PrefixFrom: "host.cpu", PrefixTo: "host.cpu\x00"})
	if err != nil || len(rows) != 1 || rows[0].Avg != 38.5 || rows[0].Max != 62 {
		t.Fatalf("hour rollup %+v %v", rows, err)
	}
	later := start + int64(retention[resMinute].Seconds()) + 2*resHour
	if err := s.write(ctx, later, []db.UpsertMetricPointParams{{Series: "host.cpu", Res: resMinute, Ts: later, Avg: 1, Max: 1}}); err != nil {
		t.Fatal(err)
	}
	rows, err = s.st.Q.MetricPoints(ctx, db.MetricPointsParams{Res: resMinute, FromTs: 0, ToTs: later, PrefixFrom: hostPrefix, PrefixTo: prefixEnd(hostPrefix)})
	if err != nil || len(rows) != 1 || rows[0].Ts != later {
		t.Fatalf("after prune %+v %v", rows, err)
	}
}

func TestFromTableKeepsStaleMountsAtLastSizes(t *testing.T) {
	raw := `1 0 8:1 / / rw - ext4 /dev/sda1 rw
2 1 8:2 / /data rw - xfs /dev/sdb1 rw
3 1 8:2 /srv /srv rw - xfs /dev/sdb1 rw
4 1 0:40 / /mnt/share rw - nfs4 nas:/e rw
6 1 0:41 / /mnt/new rw - nfs4 nas:/n rw
`
	answering := map[string]bool{"/": true, "/data": true, "/mnt/share": true}
	build := func() mounts.Table {
		t := mounts.Group(mounts.Parse(raw))
		t.Measure(func(p string) (mounts.Usage, bool) {
			return mounts.Usage{Total: 100, Used: uint64(len(p)), Free: 100 - uint64(len(p))}, answering[p]
		}, nil)
		return t
	}
	paths := func(ms []MetricsMount) []string {
		var out []string
		for _, m := range ms {
			out = append(out, m.Path)
		}
		return out
	}
	first := fromTable(build(), nil)
	if want := []string{"/", "/data", "/mnt/share"}; !slices.Equal(paths(first), want) {
		t.Fatalf("first %v, want %v (no never-answered mount)", paths(first), want)
	}
	if first[0].Remote || first[1].Remote || !first[2].Remote {
		t.Fatalf("remote flags %+v", first)
	}
	if !slices.Equal(first[1].Also, []string{"/srv"}) {
		t.Fatalf("also %v", first[1].Also)
	}
	answering["/mnt/share"] = false
	second := fromTable(build(), first)
	if !slices.Equal(paths(second), paths(first)) || !second[2].Stale || second[2].Used != first[2].Used {
		t.Fatalf("stale mount %+v, want its last sizes", second[2])
	}
	answering["/mnt/share"], answering["/mnt/new"] = true, true
	third := fromTable(build(), second)
	if want := []string{"/", "/data", "/mnt/new", "/mnt/share"}; !slices.Equal(paths(third), want) || third[3].Stale {
		t.Fatalf("third %+v", third)
	}
}

func TestFsPointsSkipStaleMounts(t *testing.T) {
	ms := []MetricsMount{{Path: "/", Used: 5}, {Path: "/mnt/share", Used: 7, Stale: true}, {Path: "/x-test-data", Used: 9}}
	var series []string
	for _, p := range fsPoints(ms, 60) {
		series = append(series, p.Series)
	}
	if want := []string{fsPrefix + "/", fsPrefix + "/x-test-data"}; !slices.Equal(series, want) {
		t.Fatalf("series %v, want %v", series, want)
	}
}

func TestUnreadableMountTableWritesNoFsPoints(t *testing.T) {
	dir := t.TempDir()
	info := filepath.Join(dir, "mountinfo")
	old := mounts.MountinfoPath
	mounts.MountinfoPath = info
	t.Cleanup(func() { mounts.MountinfoPath = old })
	if err := os.WriteFile(info, []byte("1 0 8:1 / / rw - ext4 /dev/sda1 rw\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := newTestService(t)
	for i, step := range []struct {
		readable bool
		points   int
	}{{true, 1}, {false, 0}, {false, 0}, {true, 1}} {
		if !step.readable {
			if err := os.Remove(info); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(info, []byte("1 0 8:1 / / rw - ext4 /dev/sda1 rw\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		s.refreshMounts(t.Context())
		s.mu.Lock()
		ms := slices.Clone(s.mounts)
		s.mu.Unlock()
		if got := len(fsPoints(ms, 60)); got != step.points || len(ms) != 1 {
			t.Fatalf("step %d: %d points from %+v, want %d", i, got, ms, step.points)
		}
	}
}
