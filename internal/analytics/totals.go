package analytics

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type SiteTotal struct {
	Site     string
	Requests int64
	S4xx     int64
	S5xx     int64
	Blocked  int64
	P95      *float64
}

func (s *Service) Totals(ctx context.Context, from, to time.Time) ([]SiteTotal, error) {
	s.Flush(ctx)
	rows, err := s.st.Q.ListAllSiteStats(ctx, db.ListAllSiteStatsParams{FromHour: from.UTC().Truncate(time.Hour).Unix(), ToHour: to.Unix() + 1})
	if err != nil {
		return nil, err
	}
	out := []SiteTotal{}
	hists := map[string][]int64{}
	idx := map[string]int{}
	for _, r := range rows {
		i, ok := idx[r.Site]
		if !ok {
			i = len(out)
			idx[r.Site] = i
			out = append(out, SiteTotal{Site: r.Site})
			hists[r.Site] = make([]int64, len(latencyBounds)+1)
		}
		t := &out[i]
		t.Requests += r.Requests
		t.S4xx += r.S4xx
		t.S5xx += r.S5xx
		t.Blocked += r.Blocked
		addHist(hists[r.Site], r.Latency)
	}
	for i := range out {
		out[i].P95 = percentile(hists[out[i].Site], 0.95)
	}
	slices.SortFunc(out, func(a, b SiteTotal) int {
		return cmp.Or(cmp.Compare(b.Requests, a.Requests), strings.Compare(a.Site, b.Site))
	})
	return out, nil
}
