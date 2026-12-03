package metrics

import (
	"context"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type MetricStat struct {
	Avg    float64 `json:"avg"`
	P95    float64 `json:"p95"`
	Max    float64 `json:"max"`
	Points int     `json:"-"`
}

func statsRes(span time.Duration) int64 {
	switch {
	case span <= retention[resMinute]:
		return resMinute
	case span <= retention[resFive]:
		return resFive
	}
	return resHour
}

func (s *Service) Stats(ctx context.Context, prefix string, from, to time.Time) (map[string]MetricStat, time.Time, error) {
	res := statsRes(to.Sub(from))
	if kept := to.Add(-retention[res]); from.Before(kept) {
		from = kept
	}
	rows, err := s.st.Q.MetricPoints(ctx, db.MetricPointsParams{Res: res, FromTs: from.Unix() / res * res, ToTs: to.Unix(), PrefixFrom: prefix, PrefixTo: prefixEnd(prefix)})
	if err != nil {
		return nil, from, err
	}
	avgs := map[string][]float64{}
	out := map[string]MetricStat{}
	for _, r := range rows {
		st := out[r.Series]
		if st.Points == 0 || r.Max > st.Max {
			st.Max = r.Max
		}
		st.Avg += r.Avg
		st.Points++
		out[r.Series] = st
		avgs[r.Series] = append(avgs[r.Series], r.Avg)
	}
	for name, st := range out {
		st.Avg = round(st.Avg / float64(st.Points))
		st.P95 = round(percentile(avgs[name], 0.95))
		st.Max = round(st.Max)
		out[name] = st
	}
	return out, from, nil
}
