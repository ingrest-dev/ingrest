package metrics

import (
	"context"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

var backtestSeries = map[string]struct {
	series, total string
	scale         float64
}{
	"cpu": {"host.cpu", "", 1}, "iowait": {"host.cpu.iowait", "", 1}, "load1": {"host.load1", "", 1}, "load15": {"host.load15", "", 1},
	"mem": {"host.mem.used", "host.mem.total", 100}, "swap": {"host.swap.used", "host.swap.total", 100},
	"net_rx": {"host.net.rx", "", 8 / 1e6}, "net_tx": {"host.net.tx", "", 8 / 1e6},
	"disk_read": {"host.disk.read", "", 1 / 1e6}, "disk_write": {"host.disk.write", "", 1 / 1e6},
	"http_req": {"host.http.req", "", 1}, "http_5xx": {"host.http.5xx", "", 1},
	"conntrack": {"host.conntrack", "host.conntrack.max", 100},
}

func (s *Service) Backtest(ctx context.Context, metric, op string, threshold float64, window time.Duration) (fired int, hours int, err error) {
	b, ok := backtestSeries[metric]
	if !ok {
		return 0, 0, nil
	}
	to := s.now().Unix()
	from := to - int64(retention[resMinute].Seconds())
	rows, err := s.st.Q.MetricPoints(ctx, db.MetricPointsParams{Res: resMinute, FromTs: from, ToTs: to, PrefixFrom: hostPrefix, PrefixTo: prefixEnd(hostPrefix)})
	if err != nil {
		return 0, 0, err
	}
	values := map[int64]float64{}
	totals := map[int64]float64{}
	var first, last int64
	for _, r := range rows {
		switch r.Series {
		case b.series:
			values[r.Ts] = r.Avg
			if first == 0 || r.Ts < first {
				first = r.Ts
			}
			last = max(last, r.Ts)
		case b.total:
			totals[r.Ts] = r.Avg
		}
	}
	if len(values) == 0 {
		return 0, 0, nil
	}
	need := int64(window.Seconds())
	var run int64
	counted := false
	for ts := first; ts <= last; ts += resMinute {
		v, ok := values[ts]
		if ok && b.total != "" {
			t := totals[ts]
			ok = t > 0
			if ok {
				v = v / t
			}
		}
		v *= b.scale
		if !ok || !(op == ">" && v > threshold || op == "<" && v < threshold) {
			run, counted = 0, false
			continue
		}
		run += resMinute
		if run >= need && !counted {
			fired++
			counted = true
		}
	}
	return fired, int((last - first + resMinute) / 3600), nil
}
