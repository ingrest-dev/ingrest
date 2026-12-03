package analytics

import (
	"context"
	"net/netip"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/shield"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func TestTotalsSumSitesInTheWindow(t *testing.T) {
	st := storetest.Open(t)
	now := time.Date(2026, 10, 23, 15, 30, 0, 0, time.UTC)
	s := NewService(st, nil)
	s.now = func() time.Time { return now }
	rec := func(site string, ago time.Duration, status int, blocked bool) {
		s.Record(shield.AccessEntry{Site: site, Host: site + ".example", At: now.Add(-ago), IP: netip.MustParseAddr("203.0.113.1"), URI: "/", Status: status, UserAgent: "curl/8.0", UpstreamTime: "0.050", Blocked: blocked})
	}
	for range 3 {
		rec("shop", time.Minute, 200, false)
	}
	rec("shop", 2*time.Hour, 502, false)
	rec("shop", 5*time.Hour, 404, true)
	rec("blog", 30*time.Minute, 500, false)
	rec("blog", 3*time.Hour, 200, false)
	rec("blog", 30*time.Hour, 200, false)

	gone, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.Totals(gone, now.Add(-6*time.Hour), now); err == nil {
		t.Fatal("a cancelled read should fail")
	}
	got, err := s.Totals(t.Context(), now.Add(-6*time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Site != "shop" || got[1].Site != "blog" {
		t.Fatalf("sites %+v", got)
	}
	if g := got[0]; g.Requests != 5 || g.S5xx != 1 || g.S4xx != 1 || g.Blocked != 1 || g.P95 == nil {
		t.Fatalf("shop %+v", g)
	}
	if g := got[1]; g.Requests != 2 || g.S5xx != 1 {
		t.Fatalf("blog %+v", g)
	}
	got, err = s.Totals(t.Context(), now.Add(-time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Requests != 3 || got[1].Requests != 1 {
		t.Fatalf("last hour %+v", got)
	}
}
