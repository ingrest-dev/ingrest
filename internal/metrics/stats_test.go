package metrics

import (
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestStatsOverAWindow(t *testing.T) {
	s := newTestService(t)
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	put := func(series string, res int64, at time.Time, avg, mx float64) {
		t.Helper()
		if err := s.st.Q.UpsertMetricPoint(t.Context(), db.UpsertMetricPointParams{Series: series, Res: res, Ts: at.Unix() / res * res, Avg: avg, Max: mx}); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 100 {
		put("host.cpu", resMinute, now.Add(-time.Duration(i+1)*time.Minute), float64(i+1), float64(i+2))
	}
	put("host.cpu", resMinute, now.Add(-3*time.Hour), 1000, 1000)
	put("host.cpu", resHour, now.Add(-200*24*time.Hour), 7, 70)
	put("site:a.req", resMinute, now.Add(-time.Minute), 5, 5)

	got, from, err := s.Stats(t.Context(), hostPrefix, now.Add(-time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	if c := got["host.cpu"]; c.Points != 60 || c.Avg != 30.5 || c.P95 != 57 || c.Max != 61 || len(got) != 1 || !from.Equal(now.Add(-time.Hour)) {
		t.Fatalf("1h: %+v from %v", got, from)
	}
	if got, _, _ := s.Stats(t.Context(), hostPrefix, now.Add(-24*time.Hour), now); got["host.cpu"].Max != 1000 || got["host.cpu"].Points != 101 {
		t.Fatalf("1d: %+v", got)
	}
	got, from, _ = s.Stats(t.Context(), hostPrefix, now.Add(-400*24*time.Hour), now)
	if got["host.cpu"].Max != 70 || !from.Equal(now.Add(-retention[resHour])) {
		t.Fatalf("1y+: %+v from %v, want the hourly tier and its retention", got, from)
	}
}
