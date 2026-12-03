package analytics

import (
	"context"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const trafficHours = 24

type SiteTraffic struct {
	Site     string   `json:"site" doc:"Site name"`
	Requests int64    `json:"requests"`
	S5xx     int64    `json:"s5xx"`
	P95      *float64 `json:"p95,omitempty" doc:"Upstream response time in milliseconds"`
	Hours    []int64  `json:"hours" doc:"Requests per hour, oldest first"`
	Errors   []int64  `json:"errors" doc:"5xx responses per hour, oldest first"`
}

func (s *Service) Traffic(ctx context.Context) ([]SiteTraffic, error) {
	s.Flush(ctx)
	to := s.now().UTC().Truncate(time.Hour).Add(time.Hour)
	from := to.Add(-trafficHours * time.Hour)
	rows, err := s.st.Q.ListAllSiteStats(ctx, db.ListAllSiteStatsParams{FromHour: from.Unix(), ToHour: to.Unix()})
	if err != nil {
		return nil, err
	}
	out := []SiteTraffic{}
	var hist []int64
	finish := func() {
		if len(out) > 0 {
			out[len(out)-1].P95 = percentile(hist, 0.95)
		}
	}
	for _, r := range rows {
		if len(out) == 0 || out[len(out)-1].Site != r.Site {
			finish()
			out = append(out, SiteTraffic{Site: r.Site, Hours: make([]int64, trafficHours), Errors: make([]int64, trafficHours)})
			hist = make([]int64, len(latencyBounds)+1)
		}
		t := &out[len(out)-1]
		t.Requests += r.Requests
		t.S5xx += r.S5xx
		addHist(hist, r.Latency)
		if i := int(time.Unix(r.Hour, 0).Sub(from) / time.Hour); i >= 0 && i < trafficHours {
			t.Hours[i] += r.Requests
			t.Errors[i] += r.S5xx
		}
	}
	finish()
	return out, nil
}
