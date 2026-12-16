package analytics

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/shield"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func TestHLL(t *testing.T) {
	h := newHLL()
	if h.count() != 0 {
		t.Fatal("empty sketch")
	}
	for _, n := range []int{10, 1000, 50000} {
		h := newHLL()
		for i := range n {
			h.add(hashKey("day", fmt.Sprint(i)))
			h.add(hashKey("day", fmt.Sprint(i)))
		}
		got := float64(h.count())
		if math.Abs(got-float64(n))/float64(n) > 0.05 {
			t.Fatalf("n=%d estimate %v", n, got)
		}
	}
	a, b := newHLL(), newHLL()
	for i := range 2000 {
		a.add(hashKey(fmt.Sprint(i)))
		b.add(hashKey(fmt.Sprint(i + 1000)))
	}
	a.merge(b)
	if c := a.count(); c < 2850 || c > 3150 {
		t.Fatalf("merged %d", c)
	}
}

func TestSketch(t *testing.T) {
	s := newSketch()
	for i := range 100 {
		s.add(hashKey(fmt.Sprint(i % 50)))
	}
	if s.count() != 50 || s.dense != nil {
		t.Fatalf("sparse count %d", s.count())
	}
	back, err := loadSketch(s.bytes())
	if err != nil || back.count() != 50 {
		t.Fatalf("reload %v %v", back, err)
	}
	big := newSketch()
	for i := range 3000 {
		big.add(hashKey("b", fmt.Sprint(i)))
	}
	if big.dense == nil {
		t.Fatal("not densified")
	}
	back.merge(big)
	if c := back.count(); c < 2900 || c > 3200 || len(back.bytes()) != hllM {
		t.Fatalf("merged %d", c)
	}
}

func TestClassify(t *testing.T) {
	for ua, want := range map[string][2]string{
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Safari/537.36":       {"Chrome", ""},
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0 Safari/537.36 Edg/130.0": {"Edge", ""},
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 14_5) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Safari/605.1.15":    {"Safari", ""},
		"Mozilla/5.0 (X11; Linux x86_64; rv:131.0) Gecko/20100101 Firefox/131.0":                                                {"Firefox", ""},
		"Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)":                                              {"", "Googlebot"},
		"Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; ClaudeBot/1.0; +claudebot@anthropic.com)":               {"", "ClaudeBot"},
		"curl/8.5.0": {"", "curl"},
		"":           {"", "(empty)"},
		"Mozilla/5.0 (compatible; FooCrawler/1.0)": {"", "Other bots"},
		"SomethingWeird/1.0":                       {"", "Other bots"},
	} {
		b, bot := Classify(ua)
		if b != want[0] || bot != want[1] {
			t.Errorf("%q: got %q %q, want %v", ua, b, bot, want)
		}
	}
}

func TestPercentile(t *testing.T) {
	h := make([]int64, len(latencyBounds)+1)
	if percentile(h, 0.5) != nil {
		t.Fatal("empty histogram")
	}
	h[latencyBucket(30)] = 90
	h[latencyBucket(800)] = 10
	p50, p99 := *percentile(h, 0.5), *percentile(h, 0.99)
	if p50 < 20 || p50 > 50 || p99 < 750 || p99 > 1000 {
		t.Fatalf("p50 %v p99 %v", p50, p99)
	}
}

func TestRecordFlushQuery(t *testing.T) {
	st := storetest.Open(t)
	now := time.Date(2026, 10, 23, 15, 30, 0, 0, time.UTC)
	s := NewService(st, func(netip.Addr) string { return "DE" })
	s.now = func() time.Time { return now }
	chrome := "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0 Safari/537.36"
	rec := func(at time.Time, ip, uri string, status int, extra func(*shield.AccessEntry)) {
		e := shield.AccessEntry{Site: "shop", Host: "shop.example", At: at, IP: netip.MustParseAddr(ip), URI: uri, Status: status, Bytes: 100, UserAgent: chrome, UpstreamTime: "0.020"}
		if extra != nil {
			extra(&e)
		}
		s.Record(e)
	}
	for i := range 20 {
		rec(now.Add(-time.Duration(i)*time.Minute), fmt.Sprintf("203.0.113.%d", i%5), "/cart?id=1", 200, nil)
	}
	s.Flush(t.Context())
	rec(now.Add(-2*time.Hour), "203.0.113.1", "/api", 502, func(e *shield.AccessEntry) {
		e.UpstreamTime = "1.200, 0.300"
		e.Referer = "https://www.google.com/search"
	})
	rec(now.Add(-3*time.Hour), "198.51.100.7", "/admin", 403, func(e *shield.AccessEntry) { e.Blocked = true; e.UserAgent = "curl/8.0"; e.UpstreamTime = "" })
	rec(now.Add(-time.Hour), "203.0.113.2", "/img.png", 200, func(e *shield.AccessEntry) { e.Cache = "HIT"; e.Referer = "https://shop.example/" })
	rec(now.Add(-time.Hour), "203.0.113.2", "/img2.png", 200, func(e *shield.AccessEntry) { e.Cache = "MISS" })
	rec(now.Add(-30*time.Hour), "203.0.113.9", "/old", 200, nil)

	res, err := s.Query(t.Context(), "shop", "24h")
	if err != nil {
		t.Fatal(err)
	}
	tot := res.Totals
	if tot.Requests != 24 || tot.S5xx != 1 || tot.S4xx != 1 || tot.Blocked != 1 || tot.Bots != 1 || tot.Bytes != 2400 {
		t.Fatalf("totals %+v", tot)
	}
	if tot.Visitors != 6 {
		t.Fatalf("visitors %d", tot.Visitors)
	}
	if tot.CacheRatio == nil || *tot.CacheRatio != 0.5 || tot.P50 == nil || tot.P99 == nil || *tot.P99 < 1000 {
		t.Fatalf("cache/latency %+v", tot)
	}
	if res.Previous.Requests != 1 || len(res.Series) != 24 || res.Series[23].Requests != 20 {
		t.Fatalf("previous %+v series %d last %+v", res.Previous, len(res.Series), res.Series[23])
	}
	top := func(kind string) map[string]int64 {
		m := map[string]int64{}
		for _, x := range res.Tops[kind] {
			m[x.Key] = x.Count
		}
		return m
	}
	if top(KindPaths)["/cart"] != 20 || top(KindReferrers)["google.com"] != 1 || len(top(KindReferrers)) != 1 {
		t.Fatalf("tops %+v", res.Tops)
	}
	if top(KindCountries)["DE"] != 25 || top(KindBots)["curl"] != 1 || top(KindBrowsers)["Chrome"] != 24 {
		t.Fatalf("tops %+v", res.Tops)
	}
	month, err := s.Query(t.Context(), "shop", "30d")
	if err != nil {
		t.Fatal(err)
	}
	if month.Totals.Requests != 25 || month.Step != 86400 || len(month.Series) != 30 || month.Series[29].Visitors == nil || *month.Series[29].Visitors != 5 {
		t.Fatalf("month %+v", month.Totals)
	}
	if _, err := s.Query(t.Context(), "shop", "1y"); err == nil {
		t.Fatal("unknown range accepted")
	}
	traffic, err := s.Traffic(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(traffic) != 1 || traffic[0].Site != "shop" || traffic[0].Requests != 24 || traffic[0].S5xx != 1 || traffic[0].Hours[23] != 20 || traffic[0].Errors[21] != 1 || traffic[0].P95 == nil {
		t.Fatalf("traffic %+v", traffic)
	}
}

func TestNewCountries(t *testing.T) {
	st := storetest.Open(t)
	now := time.Date(2026, 10, 23, 15, 30, 0, 0, time.UTC)
	s := NewService(st, nil)
	s.now = func() time.Time { return now }
	today := dayOf(now)
	add := func(site string, day int64, key string, n int64) {
		if err := st.Q.AddSiteTop(t.Context(), db.AddSiteTopParams{Site: site, Day: day, Kind: KindCountries, Key: key, Count: n}); err != nil {
			t.Fatal(err)
		}
	}
	add("shop", today-20, "DE", 100)
	add("shop", today-3, "FR", 5)
	add("shop", today, "DE", 50)
	add("shop", today, "FR", 40)
	add("shop", today, "BR", 30)
	add("shop", today, "JP", 3)
	add("shop", today, OtherKey, 90)
	add("young", today-2, "DE", 10)
	add("young", today, "BR", 30)
	got, err := s.NewCountries(t.Context(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || len(got["shop"]) != 1 || got["shop"][0] != (NewCountry{Country: "BR", Requests: 30}) {
		t.Fatalf("new countries %+v", got)
	}
}

func TestFingerprintTops(t *testing.T) {
	st := storetest.Open(t)
	now := time.Date(2026, 11, 21, 15, 30, 0, 0, time.UTC)
	s := NewService(st, nil)
	s.now = func() time.Time { return now }
	chrome := "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/158.0 Safari/537.36"
	const real, curl, odd = "t13d1516h2_8daaf6152771_02713d6af862", "t13d3013h2_1d37bd780c83_8537cf56674e", "t13d0909h2_0123456789ab_0123456789ab"
	for i, c := range []struct{ ua, ja4 string }{
		{chrome, real}, {chrome, real}, {chrome, curl}, {"curl/8.14.1", curl}, {chrome, odd}, {chrome, ""},
	} {
		s.Record(shield.AccessEntry{Site: "shop", At: now.Add(-time.Minute), IP: netip.MustParseAddr(fmt.Sprintf("203.0.113.%d", i+1)), URI: "/", Status: 200, UserAgent: c.ua, JA4: c.ja4})
	}
	res, err := s.Query(t.Context(), "shop", "24h")
	if err != nil {
		t.Fatal(err)
	}
	top := func(kind string) map[string]int64 {
		m := map[string]int64{}
		for _, x := range res.Tops[kind] {
			m[x.Key] = x.Count
		}
		return m
	}
	if got := top(KindTLS); len(got) != 3 || got["chromium"] != 2 || got["openssl"] != 2 || got[UnknownTLS] != 1 {
		t.Fatalf("tls %v", got)
	}
	if got := top(KindJA4); len(got) != 3 || got[real] != 2 || got[curl] != 2 || got[odd] != 1 {
		t.Fatalf("ja4 %v", got)
	}
	if got := top(KindBots); got[SpoofedBot] != 1 || got["curl"] != 1 {
		t.Fatalf("bots %v", got)
	}
	if got := top(KindBrowsers); got["Chrome"] != 4 {
		t.Fatalf("browsers %v", got)
	}
	if res.Totals.Bots != 2 || res.Totals.Visitors != 4 {
		t.Fatalf("totals %+v", res.Totals)
	}
}

func TestAudienceSplit(t *testing.T) {
	st := storetest.Open(t)
	now := time.Date(2026, 11, 21, 15, 30, 0, 0, time.UTC)
	s := NewService(st, nil)
	s.now = func() time.Time { return now }
	chrome := "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/158.0 Safari/537.36"
	steps := []struct {
		ua      string
		blocked bool
	}{{chrome, false}, {chrome, true}, {"curl/8.14.1", true}, {"curl/8.14.1", false}, {chrome, false}, {"Googlebot/2.1", false}}
	for i, c := range steps {
		s.Record(shield.AccessEntry{Site: "shop", At: now.Add(-time.Duration(i) * time.Minute), IP: netip.MustParseAddr(fmt.Sprintf("203.0.113.%d", i+1)), URI: fmt.Sprintf("/p%d", i%2), Status: 200, UserAgent: c.ua, Blocked: c.blocked})
		res, err := s.Query(t.Context(), "shop", "24h")
		if err != nil {
			t.Fatal(err)
		}
		var humans, bots, blocked int64
		for _, d := range steps[:i+1] {
			switch {
			case d.blocked:
				blocked++
			case d.ua != chrome:
				bots++
			default:
				humans++
			}
		}
		tot := res.Totals
		if tot.Humans != humans || tot.Blocked != blocked || tot.Requests-tot.Humans-tot.Blocked != bots {
			t.Fatalf("step %d: totals %+v, want humans %d bots %d blocked %d", i, tot, humans, bots, blocked)
		}
		if res.TopTotals[KindPaths] != tot.Requests || res.TopTotals[KindBots] != tot.Bots || res.TopTotals[KindBrowsers] != tot.Requests-tot.Bots {
			t.Fatalf("step %d: top totals %v, totals %+v", i, res.TopTotals, tot)
		}
		var sum int64
		for _, x := range res.Tops[KindPaths] {
			sum += x.Count
		}
		if sum != res.TopTotals[KindPaths] {
			t.Fatalf("step %d: paths %v sum %d, total %d", i, res.Tops[KindPaths], sum, res.TopTotals[KindPaths])
		}
	}
}

func TestSkippedStaticCounts(t *testing.T) {
	st := storetest.Open(t)
	now := time.Date(2026, 10, 23, 15, 30, 0, 0, time.UTC)
	s := NewService(st, nil)
	s.now = func() time.Time { return now }
	chrome := "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0 Safari/537.36"
	for i := range 3 {
		s.Record(shield.AccessEntry{Site: "shop", At: now, IP: netip.MustParseAddr("203.0.113.5"), URI: fmt.Sprintf("/p%d", i), Status: 200, Bytes: 100, UserAgent: chrome})
	}
	var answers [][]edge.StaticCount
	var fail error
	s.SetStatic(func(context.Context) ([]edge.StaticCount, error) {
		if fail != nil {
			return nil, fail
		}
		if len(answers) == 0 {
			return nil, nil
		}
		a := answers[0]
		answers = answers[1:]
		return a, nil
	})
	hour := func(back int) int64 { return now.Truncate(time.Hour).Add(-time.Duration(back) * time.Hour).Unix() }
	answers = append(answers, []edge.StaticCount{
		{Site: "shop", Hour: hour(0), Requests: 10, Bytes: 5000, S2xx: 7, S3xx: 3},
		{Site: "shop", Hour: hour(3), Requests: 6, Bytes: 600, S2xx: 6},
		{Site: "", Hour: hour(0), Requests: 4, Bytes: 1, S2xx: 4},
		{Site: "shop", Requests: 9, S2xx: 9},
		{Site: "idle", Hour: hour(0)},
	})
	s.takeStatic(t.Context())
	s.Flush(t.Context())
	fail = errors.New("edge down")
	s.takeStatic(t.Context())
	if !s.failed {
		t.Fatal("failure not remembered")
	}
	fail = nil
	s.takeStatic(t.Context())
	answers = append(answers, []edge.StaticCount{{Site: "shop", Hour: hour(3), Requests: 2, Bytes: 10, S2xx: 2}})
	s.takeStatic(t.Context())
	s.Flush(t.Context())
	if s.failed {
		t.Fatal("recovery not remembered")
	}
	res, err := s.Query(t.Context(), "shop", "24h")
	if err != nil {
		t.Fatal(err)
	}
	tot := res.Totals
	if tot.Requests != 21 || tot.Bytes != 5910 || tot.S2xx != 18 || tot.S3xx != 3 || tot.Visitors != 1 {
		t.Fatalf("totals %+v", tot)
	}
	if res.Series[23].Requests != 13 || res.Series[20].Requests != 8 {
		t.Fatalf("skipped requests in the wrong hours: now %+v, 3 h ago %+v", res.Series[23], res.Series[20])
	}
	if paths := res.Tops[KindPaths]; len(paths) != 3 {
		t.Fatalf("skipped requests reached top paths: %+v", paths)
	}
	traffic, err := s.Traffic(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(traffic) != 1 || traffic[0].Site != "shop" || traffic[0].Requests != 21 || traffic[0].Hours[20] != 8 {
		t.Fatalf("traffic %+v", traffic)
	}

	for i := range maxSites {
		s.sites[fmt.Sprintf("s%d", i)] = true
	}
	answers = append(answers, []edge.StaticCount{{Site: "new", Hour: hour(0), Requests: 1, S2xx: 1}, {Site: "shop", Hour: hour(0), Requests: 1, S2xx: 1}})
	s.takeStatic(t.Context())
	if _, ok := s.hours[hourKey{"new", now.Truncate(time.Hour).Unix()}]; ok || s.hours[hourKey{"shop", now.Truncate(time.Hour).Unix()}] == nil {
		t.Fatalf("site cap: %v", s.hours)
	}
}
