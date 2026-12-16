package hints

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/shield"
	"github.com/ingrest-dev/ingrest/internal/sites"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

const chrome = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0 Safari/537.36"

var now = time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)

type line struct {
	at                                      time.Time
	site, ip, method, uri, proto, ua, ctype string
	enc, cc, upstream, utime, cache         string
	scheme, hidden                          string
	status                                  int
	bytes                                   int64
}

func (l line) String() string {
	l.site = or(l.site, "web")
	l.ip = or(l.ip, "203.0.113.5")
	l.method = or(l.method, "GET")
	l.uri = or(l.uri, "/")
	l.proto = or(l.proto, "HTTP/2.0")
	l.ua = or(l.ua, chrome)
	if l.status == 0 {
		l.status = 200
	}
	if l.at.IsZero() {
		l.at = now.Add(-time.Hour)
	}
	return fmt.Sprintf(`{"time":"%s","remote_addr":"%s","host":"web.test","server":"web.test","method":"%s","uri":"%s","protocol":"%s","scheme":"%s","status":%d,"bytes":%d,"request_time":0.010,"upstream_addr":"%s","upstream_status":"","upstream_time":"%s","referer":"","user_agent":"%s","site":"%s","shield":"","hidden":"%s","cache":"%s","ctype":"%s","enc":"%s","cc":"%s","gzip":""}`,
		l.at.Format(time.RFC3339), l.ip, l.method, l.uri, l.proto, or(l.scheme, "https"), l.status, l.bytes, l.upstream, l.utime, l.ua, l.site, or(l.hidden, "0"), l.cache, l.ctype, l.enc, l.cc)
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func repeat(n int, l line) []line {
	out := make([]line, n)
	for i := range out {
		out[i] = l
	}
	return out
}

func lines(ls ...[]line) string {
	var b strings.Builder
	for _, group := range ls {
		for _, l := range group {
			b.WriteString(l.String())
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func writeLog(t *testing.T, dir, name, body string, mtime time.Time) {
	t.Helper()
	data := []byte(body)
	if strings.HasSuffix(name, ".gz") {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		_, _ = zw.Write(data)
		_ = zw.Close()
		data = buf.Bytes()
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func scanDir(t *testing.T, dir string, limit int64) *Traffic {
	t.Helper()
	tr, err := scanner{dir: dir, now: func() time.Time { return now }, limit: limit}.scan(t.Context(), "web")
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

func TestScanReadsRotatedLogsOfTheWindow(t *testing.T) {
	dir := t.TempDir()
	writeLog(t, dir, "access.log", lines(
		repeat(5, line{}),
		repeat(2, line{site: "other"}),
		repeat(2, line{ip: "127.0.0.1"}),
	), now)
	writeLog(t, dir, "access.log.1", lines(repeat(4, line{at: now.Add(-30 * time.Hour)})), now.Add(-24*time.Hour))
	writeLog(t, dir, "access.log.2.gz", lines(
		repeat(5, line{at: now.Add(-3 * 24 * time.Hour)}),
		repeat(6, line{at: now.Add(-8 * 24 * time.Hour)}),
	), now.Add(-2*24*time.Hour))
	writeLog(t, dir, "access.log.3.gz", lines(repeat(7, line{at: now.Add(-9 * 24 * time.Hour)})), now.Add(-8*24*time.Hour))
	writeLog(t, dir, "access.log.4.gz", lines(repeat(8, line{at: now.Add(-2 * time.Hour)})), now.Add(-9*24*time.Hour))
	writeLog(t, dir, "error.log", lines(repeat(9, line{})), now)

	tr := scanDir(t, dir, 0)
	if tr.Requests != 14 || tr.Partial {
		t.Fatalf("requests %d partial %v, want 14 lines of web inside the window", tr.Requests, tr.Partial)
	}
	if want := now.Add(-3 * 24 * time.Hour); !tr.From.Equal(want) {
		t.Fatalf("from %v, want %v", tr.From, want)
	}
}

func TestScanPrefersCompressedCopyDuringRotation(t *testing.T) {
	dir := t.TempDir()
	writeLog(t, dir, "access.log", lines(repeat(3, line{})), now)
	writeLog(t, dir, "access.log.2", lines(repeat(4, line{at: now.Add(-30 * time.Hour)})), now.Add(-24*time.Hour))
	writeLog(t, dir, "access.log.2.gz", lines(repeat(4, line{at: now.Add(-30 * time.Hour)})), now.Add(-24*time.Hour))
	if tr := scanDir(t, dir, 0); tr.Requests != 7 {
		t.Fatalf("requests %d, want the rotated file counted once", tr.Requests)
	}
}

func TestScanMarksUnreadableRestPartial(t *testing.T) {
	dir := t.TempDir()
	writeLog(t, dir, "access.log", lines(repeat(3, line{}))+strings.Repeat("x", 2<<20)+"\n"+lines(repeat(3, line{})), now)
	if tr := scanDir(t, dir, 0); !tr.Partial || tr.Requests != 3 {
		t.Fatalf("requests %d partial %v, want the lines before the overlong one and partial", tr.Requests, tr.Partial)
	}
}

func TestScanCanceledIsAnError(t *testing.T) {
	dir := t.TempDir()
	writeLog(t, dir, "access.log", lines(repeat(3, line{})), now)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := (scanner{dir: dir, now: func() time.Time { return now }}).scan(ctx, "web"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v, want canceled", err)
	}
}

func TestScanStopsAtTheBudget(t *testing.T) {
	dir := t.TempDir()
	body := lines(repeat(100, line{}))
	writeLog(t, dir, "access.log", body, now)
	writeLog(t, dir, "access.log.1", lines(repeat(100, line{at: now.Add(-48 * time.Hour)})), now.Add(-24*time.Hour))
	tr := scanDir(t, dir, int64(len(body))+10)
	if !tr.Partial || tr.Requests != 100 {
		t.Fatalf("requests %d partial %v, want the first file only and partial", tr.Requests, tr.Partial)
	}
}

func TestScanReadsTheNewestPartOfALargeLog(t *testing.T) {
	dir := t.TempDir()
	old := lines(repeat(100, line{at: now.Add(-5 * time.Hour)}))
	fresh := lines(repeat(100, line{at: now.Add(-time.Hour)}))
	writeLog(t, dir, "access.log", old+fresh, now)
	tr := scanDir(t, dir, int64(len(fresh))+10)
	if !tr.Partial || tr.Requests != 100 || !tr.From.Equal(now.Add(-time.Hour)) || !tr.To.Equal(now.Add(-time.Hour)) {
		t.Fatalf("requests %d partial %v window %v-%v, want the newest 100 lines", tr.Requests, tr.Partial, tr.From, tr.To)
	}
}

func TestScanPartialWindowStartsAtTheLastCompleteFile(t *testing.T) {
	dir := t.TempDir()
	body := lines(repeat(50, line{at: now.Add(-time.Hour)}))
	writeLog(t, dir, "access.log", body, now)
	writeLog(t, dir, "access.log.1.gz", lines(repeat(50, line{at: now.Add(-48 * time.Hour)}), repeat(50, line{at: now.Add(-30 * time.Hour)})), now.Add(-24*time.Hour))
	tr := scanDir(t, dir, int64(len(body)*2))
	if !tr.Partial || !tr.From.Equal(now.Add(-time.Hour)) {
		t.Fatalf("partial %v from %v, want the window to start at the complete file", tr.Partial, tr.From)
	}
}

func TestScanWithoutALogDirectory(t *testing.T) {
	tr := scanDir(t, filepath.Join(t.TempDir(), "missing"), 0)
	if tr.Requests != 0 || tr.Partial {
		t.Fatalf("requests %d partial %v", tr.Requests, tr.Partial)
	}
}

func TestScanSkipsLongLivedConnectionsInLatency(t *testing.T) {
	dir := t.TempDir()
	writeLog(t, dir, "access.log", lines(
		repeat(600, line{uri: "/api", upstream: "10.0.0.2:80", utime: "0.020"}),
		repeat(100, line{uri: "/ws", status: 101, upstream: "10.0.0.2:80", utime: "120.000"}),
		repeat(100, line{uri: "/events", ctype: "text/event-stream", upstream: "10.0.0.2:80", utime: "60.000"}),
	), now)
	tr := scanDir(t, dir, 0)
	if tr.Proxied != 800 || tr.P95() >= 1000 {
		t.Fatalf("proxied %d p95 %v, want websockets and event streams out of the latency", tr.Proxied, tr.P95())
	}
}

func TestScanCountsSignals(t *testing.T) {
	dir := t.TempDir()
	writeLog(t, dir, "access.log", lines(
		repeat(2, line{uri: "/app.js", ctype: "application/javascript", bytes: 4000}),
		repeat(1, line{uri: "/app.js", ctype: "application/javascript", bytes: 1500, enc: "br"}),
		repeat(1, line{uri: "/api", ctype: "application/json", bytes: 3000, enc: "gzip", upstream: "10.0.0.2:80", utime: "0.2"}),
		repeat(1, line{uri: "/small.css", ctype: "text/css", bytes: 500}),
		repeat(1, line{uri: "/assets/index-3f9a2b7c.js?v=1", ctype: "text/javascript", cc: "max-age=3600"}),
		repeat(1, line{uri: "/assets/index-3f9a2b7c.js", ctype: "text/javascript", cc: "max-age=31536000, immutable"}),
		repeat(1, line{uri: "/assets/theme-deadbeef01.css", ctype: "text/css", upstream: "10.0.0.2:80", utime: "0.01"}),
		repeat(1, line{uri: "/assets/logo-deadbeef01.png", ctype: "image/png"}),
		repeat(2, line{uri: "/css/main.css", ctype: "text/css"}),
		repeat(1, line{uri: "/proxied/main.css", ctype: "text/css", upstream: "10.0.0.2:80", utime: "0.01"}),
		repeat(1, line{uri: "/plain", proto: "HTTP/1.1", scheme: "http"}),
		repeat(1, line{uri: "/assets/old-3f9a2b7c.js"}),
		repeat(1, line{uri: "/hero.jpg", ctype: "image/jpeg", bytes: 300 << 10}),
		repeat(1, line{uri: "/small.png", ctype: "image/png", bytes: 50 << 10}),
		repeat(2, line{uri: "/wp-login.php", status: 404}),
		repeat(1, line{uri: "/.env", status: 404, hidden: "1"}),
		repeat(1, line{uri: "/.env.example", status: 200}),
		repeat(1, line{uri: "/wp-login.php", status: 200}),
		repeat(1, line{proto: "HTTP/1.1"}),
		repeat(1, line{proto: "HTTP/1.1", ua: "curl/8.0"}),
		repeat(1, line{proto: "HTTP/1.1", status: 301}),
		repeat(2, line{uri: "/page?id=1", upstream: "10.0.0.2:80", utime: "0.300"}),
		repeat(1, line{uri: "/page", upstream: "10.0.0.2:80", utime: "0.300", cc: "private"}),
		repeat(1, line{uri: "/page", cache: "HIT"}),
		repeat(1, line{uri: "/assets/app-0123abcd.js", ctype: "application/javascript", bytes: 4000, enc: "gzip", cache: "STALE"}),
		repeat(1, line{uri: "/page", upstream: "10.0.0.2:80", utime: "0.300", cache: "MISS"}),
	), now)
	tr := scanDir(t, dir, 0)
	check := func(name string, got, want int64) {
		t.Helper()
		if got != want {
			t.Errorf("%s = %d, want %d", name, got, want)
		}
	}
	check("plain count", tr.PlainCount, 2)
	check("plain bytes", tr.PlainBytes, 8000)
	check("disk text", tr.DiskText["/app.js"], 1500)
	check("disk text of proxied", tr.DiskText["/api"], 0)
	check("hashed disk", tr.HashedDisk, 2)
	check("hashed disk short", tr.HashedDiskShort, 1)
	check("hashed proxy short", tr.HashedProxyShort, 2)
	check("hashed image", tr.HashedPaths["/assets/logo-deadbeef01.png"], 0)
	check("unhashed disk assets", tr.UnhashedDisk, 6)
	check("unhashed path", tr.UnhashedPaths["/css/main.css"], 2)
	check("hashed paths of lines before the new log fields", tr.HashedPaths["/assets/old-3f9a2b7c.js"], 0)
	check("disk text of cache hit", tr.DiskText["/assets/app-0123abcd.js"], 0)
	check("images", tr.ImageCount, 1)
	check("image bytes", tr.ImageBytes, 300<<10)
	check("wordpress probes", tr.Probes["wordpress-probes"], 2)
	check("secret probes", tr.Probes["generic"], 1)
	check("served wordpress paths", tr.ProbeServed["wordpress-probes"], 1)
	check("served secret paths", tr.ProbeServed["generic"], 0)
	check("http/1.1 browsers", tr.Proto["HTTP/1.1"], 1)
	check("browsers", tr.Browser, tr.Requests-1)
	check("http/2 browsers", tr.Proto["HTTP/2.0"], tr.Browser-3)
	check("cacheable /page?id=1", tr.Cacheable["/page?id=1"], 2)
	check("cacheable time /page?id=1", tr.CacheableTime["/page?id=1"], 600)
	check("cacheable /page", tr.Cacheable["/page"], 0)
	check("cache hits", tr.CacheHits, 2)
	check("cache lookups", tr.CacheLookups, 3)
	check("proxied", tr.Proxied, 9)
}

func traffic(f func(t *Traffic)) *Traffic {
	t := newTraffic()
	t.Requests = 10000
	f(t)
	return t
}

func keys(rs []SiteRecommendation) []string {
	out := []string{}
	for _, r := range rs {
		out = append(out, r.Key)
	}
	return out
}

func TestRecommendRules(t *testing.T) {
	static := sites.Site{ID: "s1", Name: "web", Type: sites.TypeStatic}
	proxy := sites.Site{ID: "s1", Name: "web", Type: sites.TypeProxy}
	with := func(s sites.Site, f func(sp *sites.Spec)) sites.Site {
		f(&s.Spec)
		return s
	}
	tls := func(sp *sites.Spec) { sp.TLS = &sites.TLS{Certificate: "c"} }
	plain := func(n, b int64) func(*Traffic) { return func(t *Traffic) { t.PlainCount, t.PlainBytes = n, b } }
	cases := []struct {
		name    string
		site    sites.Site
		traffic *Traffic
		shield  ShieldView
		want    string
		fix     string
	}{
		{"compression", static, traffic(plain(200, 5<<20)), ShieldView{}, KeyCompression, FixCompression},
		{"compression below bytes", static, traffic(plain(200, 5<<20-1)), ShieldView{}, "", ""},
		{"compression below requests", static, traffic(plain(199, 50<<20)), ShieldView{}, "", ""},
		{"compression already on", with(static, func(sp *sites.Spec) { sp.Compression = true }), traffic(plain(500, 50<<20)), ShieldView{}, "", ""},
		{"too little traffic", static, func() *Traffic { t := traffic(plain(400, 50<<20)); t.Requests = MinRequests - 1; return t }(), ShieldView{}, "", ""},
		{"stream site", sites.Site{Type: sites.TypeStream}, traffic(plain(400, 50<<20)), ShieldView{}, "", ""},
		{"custom config drops the fix", with(static, func(sp *sites.Spec) { sp.Custom = "server {}" }), traffic(plain(400, 50<<20)), ShieldView{}, KeyCompression, ""},

		{"asset cache", static, traffic(func(t *Traffic) { t.HashedDisk, t.HashedDiskShort = 100, 100 }), ShieldView{}, KeyAssetCache, FixImmutable},
		{"asset cache below", static, traffic(func(t *Traffic) { t.HashedDisk, t.HashedDiskShort = 100, 99 }), ShieldView{}, "", ""},
		{"asset cache immutable with a short term", with(static, func(sp *sites.Spec) { sp.Browser = &sites.BrowserCache{Assets: "1h", Immutable: true} }), traffic(func(t *Traffic) { t.HashedDisk, t.HashedDiskShort = 100, 100 }), ShieldView{}, KeyAssetCache, FixImmutable},
		{"asset cache immutable with a long term in hours", with(static, func(sp *sites.Spec) { sp.Browser = &sites.BrowserCache{Assets: "720h", Immutable: true} }), traffic(func(t *Traffic) { t.HashedDisk, t.HashedDiskShort = 100, 100 }), ShieldView{}, "", ""},
		{"asset cache immutable with a long term", with(static, func(sp *sites.Spec) { sp.Browser = &sites.BrowserCache{Assets: "1y", Immutable: true} }), traffic(func(t *Traffic) { t.HashedDisk, t.HashedDiskShort = 100, 100 }), ShieldView{}, "", ""},
		{"asset cache proxied is advice", proxy, traffic(func(t *Traffic) { t.HashedProxy, t.HashedProxyShort = 200, 200 }), ShieldView{}, KeyAssetCache, ""},

		{"http3", with(static, tls), traffic(func(t *Traffic) { t.Browser = 1000 }), ShieldView{}, KeyHTTP3, FixHTTP3},
		{"http3 below", with(static, tls), traffic(func(t *Traffic) { t.Browser = 999 }), ShieldView{}, "", ""},
		{"http3 needs tls", static, traffic(func(t *Traffic) { t.Browser = 5000 }), ShieldView{}, "", ""},
		{"http3 not with listen addresses", with(static, func(sp *sites.Spec) { tls(sp); sp.Listen = []string{"192.0.2.1"} }), traffic(func(t *Traffic) { t.Browser = 5000 }), ShieldView{}, "", ""},
		{"http3 not on private", with(static, func(sp *sites.Spec) { tls(sp); sp.Private = "tailscale0" }), traffic(func(t *Traffic) { t.Browser = 5000 }), ShieldView{}, "", ""},
		{"http3 already on", with(static, func(sp *sites.Spec) { tls(sp); sp.TLS.HTTP3 = true }), traffic(func(t *Traffic) { t.Browser = 5000 }), ShieldView{}, "", ""},

		{"http1", with(static, func(sp *sites.Spec) { tls(sp); sp.TLS.HTTP3 = true }), traffic(func(t *Traffic) { t.Browser = 1000; t.Proto["HTTP/1.1"] = 300; t.Proto["HTTP/2.0"] = 700 }), ShieldView{}, KeyHTTP1, ""},
		{"http1 below", with(static, func(sp *sites.Spec) { tls(sp); sp.TLS.HTTP3 = true }), traffic(func(t *Traffic) { t.Browser = 1000; t.Proto["HTTP/1.1"] = 299; t.Proto["HTTP/2.0"] = 701 }), ShieldView{}, "", ""},

		{"proxy cache", proxy, traffic(func(t *Traffic) { t.Cacheable["/p"] = 1000; t.CacheableTime["/p"] = 100000 }), ShieldView{}, KeyProxyCache, FixProxyCache},
		{"proxy cache fast backend", proxy, traffic(func(t *Traffic) { t.Cacheable["/p"] = 1000; t.CacheableTime["/p"] = 99999 }), ShieldView{}, "", ""},
		{"proxy cache few requests", proxy, traffic(func(t *Traffic) { t.Cacheable["/p"] = 999; t.CacheableTime["/p"] = 999000 }), ShieldView{}, "", ""},
		{"proxy cache already on", with(proxy, func(sp *sites.Spec) { sp.Cache = &sites.Cache{} }), traffic(func(t *Traffic) { t.Cacheable["/p"] = 5000; t.CacheableTime["/p"] = 5000000 }), ShieldView{}, "", ""},

		{"cache low", with(proxy, func(sp *sites.Spec) { sp.Cache = &sites.Cache{} }), traffic(func(t *Traffic) { t.CacheLookups, t.CacheHits = 1000, 199 }), ShieldView{}, KeyCacheLow, ""},
		{"cache fine", with(proxy, func(sp *sites.Spec) { sp.Cache = &sites.Cache{} }), traffic(func(t *Traffic) { t.CacheLookups, t.CacheHits = 1000, 200 }), ShieldView{}, "", ""},

		{"probes", static, traffic(func(t *Traffic) { t.Probes["wordpress-probes"] = 100 }), ShieldView{On: true}, KeyShieldProbes, FixPreset},
		{"probes below", static, traffic(func(t *Traffic) { t.Probes["wordpress-probes"] = 99 }), ShieldView{On: true}, "", ""},
		{"probes of paths the site serves", static, traffic(func(t *Traffic) { t.Probes["wordpress-probes"] = 500; t.ProbeServed["wordpress-probes"] = 1 }), ShieldView{On: true}, "", ""},
		{"probes preset on", static, traffic(func(t *Traffic) { t.Probes["wordpress-probes"] = 500 }), ShieldView{On: true, Presets: map[string]bool{"wordpress-probes": true}}, "", ""},

		{"images", static, traffic(func(t *Traffic) { t.ImageBytes = 100 << 20 }), ShieldView{}, KeyImages, ""},
		{"images below", static, traffic(func(t *Traffic) { t.ImageBytes = 100<<20 - 1 }), ShieldView{}, "", ""},

		{"skip static drops asset cache", with(static, func(sp *sites.Spec) { sp.Logs = &sites.SiteLogs{SkipStatic: true} }), traffic(func(t *Traffic) { t.HashedDisk, t.HashedDiskShort = 100, 100 }), ShieldView{}, "", ""},
		{"skip static drops images", with(static, func(sp *sites.Spec) { sp.Logs = &sites.SiteLogs{SkipStatic: true} }), traffic(func(t *Traffic) { t.ImageBytes = 200 << 20 }), ShieldView{}, "", ""},
		{"skip static drops cache low", with(proxy, func(sp *sites.Spec) { sp.Cache = &sites.Cache{}; sp.Logs = &sites.SiteLogs{SkipStatic: true} }), traffic(func(t *Traffic) { t.CacheLookups, t.CacheHits = 1000, 10 }), ShieldView{}, "", ""},
		{"skip static keeps compression", with(static, func(sp *sites.Spec) { sp.Logs = &sites.SiteLogs{SkipStatic: true} }), traffic(plain(200, 5<<20)), ShieldView{}, KeyCompression, FixCompression},

		{"slow upstream", proxy, traffic(func(t *Traffic) { t.Proxied = 1000; t.ProxyLatency[7] = 1000 }), ShieldView{}, KeySlowUpstream, ""},
		{"fast upstream", proxy, traffic(func(t *Traffic) { t.Proxied = 1000; t.ProxyLatency[6] = 1000 }), ShieldView{}, "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Recommend(Input{Site: c.site, Traffic: c.traffic, Shield: c.shield, QUIC: true})
			if c.want == "" {
				if len(got) != 0 {
					t.Fatalf("got %v, want nothing", keys(got))
				}
				return
			}
			if len(got) != 1 || got[0].Key != c.want || got[0].Fix != c.fix {
				t.Fatalf("got %+v, want %s with fix %q", got, c.want, c.fix)
			}
		})
	}
}

func TestShieldOffIsReported(t *testing.T) {
	got := Recommend(Input{Site: sites.Site{Type: sites.TypeStatic}, Traffic: traffic(func(t *Traffic) { t.Probes["generic"] = 300 })})
	if len(got) != 1 || got[0].Preset != "generic" || got[0].Numbers["shield_off"] != 1 {
		t.Fatalf("got %+v", got)
	}
}

func TestReadyCopiesChecksTheDisk(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "public")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"app.js", "app.css", "app.css.br", "index.html"} {
		if err := os.WriteFile(filepath.Join(root, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "escape.js"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.js")
	if err := os.WriteFile(outside, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "link.js")); err != nil {
		t.Fatal(err)
	}
	site := sites.Site{Type: sites.TypeStatic, Dir: dir, Spec: sites.Spec{Compression: true}}
	tr := traffic(func(t *Traffic) {
		t.DiskText["/app.js"] = 30 << 20
		t.DiskText["/app.css"] = 90 << 20
		t.DiskText["/"] = 20 << 20
		t.DiskText["/gone.js"] = 90 << 20
		t.DiskText["/../escape.js"] = 90 << 20
		t.DiskText["/link.js"] = 90 << 20
	})
	got := Recommend(Input{Site: site, Traffic: tr})
	if len(got) != 1 || got[0].Key != KeyReadyCopies || got[0].Numbers["bytes"] != 50<<20 || !slices.Equal(got[0].Paths, []string{"/app.js", "/"}) {
		t.Fatalf("got %+v", got)
	}
	skip := site
	skip.Spec.Logs = &sites.SiteLogs{SkipStatic: true}
	if got := Recommend(Input{Site: skip, Traffic: tr}); len(got) != 0 || !slices.Equal(unchecked(skip), []string{KeyReadyCopies, KeyAssetCache, KeyImages, KeyCacheLow}) || unchecked(site) != nil {
		t.Fatalf("skip static: got %v, unchecked %v", keys(got), unchecked(skip))
	}
	_ = os.WriteFile(filepath.Join(root, "app.js.gz"), []byte("x"), 0o600)
	if got := Recommend(Input{Site: site, Traffic: tr}); len(got) != 0 {
		t.Fatalf("got %v after the copy appeared", keys(got))
	}
}

func TestShieldFor(t *testing.T) {
	cfg := shield.Config{Sites: map[string]string{"s1": shield.ModeOn}, Rules: []shield.ShieldRule{
		{Managed: "generic/secrets"},
		{Managed: "wordpress-probes/paths", Sites: []string{"s2"}},
		{Managed: "api/limit", Disabled: true},
		{Name: "own"},
	}}
	v := ShieldFor(cfg, sites.Site{ID: "s1"})
	if !v.On || !v.Presets["generic"] || v.Presets["wordpress-probes"] || !v.Presets["api"] || len(v.Presets) != 2 {
		t.Fatalf("got %+v", v)
	}
	if ShieldFor(cfg, sites.Site{ID: "s3"}).On {
		t.Fatal("a site without a mode has Shield off")
	}
}

func TestServiceHidesAndCaches(t *testing.T) {
	st := storetest.Open(t)
	site := sites.Site{ID: "0190a000-0000-7000-8000-000000000001", Name: "web", Type: sites.TypeStatic}
	if err := st.Q.InsertSite(t.Context(), db.InsertSiteParams{ID: site.ID, NodeID: store.LocalNode, Name: site.Name, Type: string(site.Type), Enabled: 1, Spec: "{}", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	js := line{uri: "/app.js", ctype: "application/javascript", bytes: 40 << 10}
	writeLog(t, dir, "access.log", lines(repeat(400, js), repeat(100, line{uri: "/wp-login.php", status: 404})), now)
	clock := now
	svc := NewService(Deps{
		Store: st, LogDir: dir, Now: func() time.Time { return clock },
		Site: func(_ context.Context, id string) (sites.Site, error) {
			if id != site.ID {
				return sites.Site{}, errNotFound
			}
			return site, nil
		},
	})
	get := func(refresh bool) *SiteHints {
		t.Helper()
		h, err := svc.Get(t.Context(), site.ID, refresh)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	h := get(false)
	if !h.Enough || h.Window.Requests != 500 || !slices.Equal(keys(h.Items), []string{KeyCompression, KeyShieldProbes}) || len(h.Hidden) != 0 {
		t.Fatalf("first scan: %+v", h)
	}

	steps := []struct {
		name    string
		do      func()
		items   []string
		hidden  []string
		request int64
	}{
		{"hide compression", func() { must(t, svc.SetHidden(t.Context(), site.ID, KeyCompression, true)) }, []string{KeyShieldProbes}, []string{KeyCompression}, 500},
		{"hide it twice", func() { must(t, svc.SetHidden(t.Context(), site.ID, KeyCompression, true)) }, []string{KeyShieldProbes}, []string{KeyCompression}, 500},
		{"new traffic stays cached", func() { appendLog(t, dir, lines(repeat(10, js))) }, []string{KeyShieldProbes}, []string{KeyCompression}, 500},
		{"cache expires", func() { clock = clock.Add(cacheFor) }, []string{KeyShieldProbes}, []string{KeyCompression}, 510},
		{"hide probes", func() { must(t, svc.SetHidden(t.Context(), site.ID, KeyShieldProbes, true)) }, []string{}, []string{KeyCompression, KeyShieldProbes}, 510},
		{"show compression", func() { must(t, svc.SetHidden(t.Context(), site.ID, KeyCompression, false)) }, []string{KeyCompression}, []string{KeyShieldProbes}, 510},
		{"show it twice", func() { must(t, svc.SetHidden(t.Context(), site.ID, KeyCompression, false)) }, []string{KeyCompression}, []string{KeyShieldProbes}, 510},
		{"compression turned on", func() { site.Spec.Compression = true }, []string{}, []string{KeyShieldProbes}, 510},
		{"site serves wordpress paths", func() {
			appendLog(t, dir, lines(repeat(1, line{uri: "/wp-content/themes/a.css", ctype: "text/css"})))
			clock = clock.Add(cacheFor)
		}, []string{}, []string{}, 511},
	}
	for _, s := range steps {
		s.do()
		h := get(false)
		if !slices.Equal(keys(h.Items), s.items) || !slices.Equal(keys(h.Hidden), s.hidden) || h.Window.Requests != s.request {
			t.Fatalf("%s: items %v hidden %v requests %d, want %v %v %d", s.name, keys(h.Items), keys(h.Hidden), h.Window.Requests, s.items, s.hidden, s.request)
		}
	}
	appendLog(t, dir, lines(repeat(5, js)))
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := svc.Get(gone, site.ID, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled refresh: %v", err)
	}
	if h := get(false); h.Window.Requests != 511 {
		t.Fatalf("after canceled refresh: %d requests, want the old scan kept", h.Window.Requests)
	}
	if h := get(true); h.Window.Requests != 516 {
		t.Fatalf("refresh: %d requests", h.Window.Requests)
	}
	if err := svc.SetHidden(t.Context(), "missing", KeyImages, true); !errors.Is(err, errNotFound) {
		t.Fatalf("unknown site: %v", err)
	}
	if _, err := st.DB.ExecContext(t.Context(), "DELETE FROM sites WHERE id = ?", site.ID); err != nil {
		t.Fatal(err)
	}
	left, err := st.Q.ListSiteHintHidden(t.Context(), site.ID)
	if err != nil || len(left) != 0 {
		t.Fatalf("hidden rows left after the site was deleted: %v %v", left, err)
	}
}

var errNotFound = errors.New("not found")

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func appendLog(t *testing.T, dir, body string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(dir, "access.log"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(body); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(filepath.Join(dir, "access.log"), now, now)
}

func TestResponseHeaderRules(t *testing.T) {
	for p, want := range map[string]bool{
		"/assets/index-3f9a2b7c.js":   true,
		"/assets/index-C8nTzEyR.js":   true,
		"/assets/index-DiwrgTda.css":  true,
		"/assets/font-B-3_xY9q.woff2": true,
		"/js/my-carousel.js":          false,
		"/js/my-Carousel.js":          false,
		"/js/my-component.js":         false,
		"/css/main.css":               false,
	} {
		if hashed(p) != want {
			t.Errorf("hashed(%q) = %v", p, !want)
		}
	}
	for cc, want := range map[string]bool{
		"":                            true,
		"public, immutable":           true,
		"max-age=3600, immutable":     true,
		"max-age=31536000":            false,
		"max-age=31536000, immutable": false,
		"public, s-maxage=31536000":   true,
	} {
		if shortCache(cc) != want {
			t.Errorf("shortCache(%q) = %v", cc, !want)
		}
	}
	for cc, want := range map[string]bool{
		"":                                   false,
		"public, max-age=60":                 false,
		"no-cache":                           true,
		"No-Cache":                           true,
		"private, max-age=60":                true,
		"no-store":                           true,
		"max-age=0":                          true,
		"public, max-age=0, must-revalidate": true,
		"s-maxage=0, max-age=60":             true,
		"s-maxage=60, max-age=0":             false,
	} {
		if uncacheable(cc) != want {
			t.Errorf("uncacheable(%q) = %v", cc, !want)
		}
	}
}

func TestAssetCacheWithUnhashedAssetsIsAdvice(t *testing.T) {
	site := sites.Site{Type: sites.TypeStatic}
	tr := traffic(func(t *Traffic) { t.HashedDisk, t.HashedDiskShort = 200, 200 })
	if got := Recommend(Input{Site: site, Traffic: tr}); len(got) != 1 || got[0].Fix != FixImmutable {
		t.Fatalf("only hashed assets: %+v", got)
	}
	tr.UnhashedDisk = 1
	got := Recommend(Input{Site: site, Traffic: tr})
	if len(got) != 1 || got[0].Key != KeyAssetCache || got[0].Fix != "" || got[0].Numbers["unhashed"] != 1 {
		t.Fatalf("with an unhashed asset: %+v", got)
	}
}

func TestCustomPresetIsAdvice(t *testing.T) {
	site := sites.Site{ID: "c", Type: sites.TypeStatic}
	tr := traffic(func(t *Traffic) { t.Probes["generic"] = 300 })
	rule := func(managed string, sites []string, f func(*shield.ShieldRule)) shield.ShieldRule {
		r := shield.ShieldRule{Managed: managed, Sites: sites}
		if f != nil {
			f(&r)
		}
		return r
	}
	cases := []struct {
		name  string
		rules []shield.ShieldRule
		fix   bool
	}{
		{"preset off", nil, true},
		{"same scope on other sites", []shield.ShieldRule{rule("generic/secrets", []string{"b", "a"}, nil), rule("generic/scanners", []string{"a", "b"}, nil)}, true},
		{"scopes differ", []shield.ShieldRule{rule("generic/secrets", []string{"a"}, nil), rule("generic/scanners", []string{"a", "b"}, nil)}, false},
		{"one rule log only", []shield.ShieldRule{rule("generic/secrets", []string{"a"}, func(r *shield.ShieldRule) { r.LogOnly = true }), rule("generic/scanners", []string{"a"}, nil)}, false},
		{"one rule disabled", []shield.ShieldRule{rule("generic/secrets", []string{"a"}, nil), rule("generic/scanners", []string{"a"}, func(r *shield.ShieldRule) { r.Disabled = true })}, false},
		{"orphaned rules", []shield.ShieldRule{rule("generic/secrets", nil, func(r *shield.ShieldRule) { r.Orphaned, r.Disabled = true, true }), rule("generic/scanners", nil, func(r *shield.ShieldRule) { r.Orphaned, r.Disabled = true, true })}, true},
		{"other preset differs", []shield.ShieldRule{rule("wordpress-probes/paths", nil, func(r *shield.ShieldRule) { r.LogOnly = true })}, true},
	}
	for _, c := range cases {
		view := ShieldFor(shield.Config{Rules: c.rules}, site)
		got := Recommend(Input{Site: site, Traffic: tr, Shield: view})
		if len(got) != 1 || got[0].Key != KeyShieldProbes {
			t.Fatalf("%s: %+v", c.name, got)
		}
		if (got[0].Fix == FixPreset) != c.fix || (got[0].Numbers["preset_custom"] == 1) == c.fix {
			t.Fatalf("%s: fix %q numbers %v, want fix %v", c.name, got[0].Fix, got[0].Numbers, c.fix)
		}
	}
}

func TestCompactKeepsTheTop(t *testing.T) {
	tr := newTraffic()
	for i := range 300 {
		p := fmt.Sprintf("/p%03d", i)
		tr.Cacheable[p] = int64(i + 1)
		tr.CacheableTime[p] = int64(i+1) * 500
		tr.DiskText[p] = int64(i + 1)
		tr.HashedPaths[p] = int64(i + 1)
	}
	tr.CacheableTime["/gone"] = 1
	tr.compact()
	if len(tr.Cacheable) != 200 || len(tr.CacheableTime) != 200 || len(tr.DiskText) != 200 || len(tr.HashedPaths) != 20 {
		t.Fatalf("sizes %d %d %d %d", len(tr.Cacheable), len(tr.CacheableTime), len(tr.DiskText), len(tr.HashedPaths))
	}
	if tr.Cacheable["/p299"] != 300 || tr.CacheableTime["/p299"] != 150000 || tr.Cacheable["/p099"] != 0 || tr.HashedPaths["/p280"] != 281 {
		t.Fatalf("lost the top: %v", tr.HashedPaths)
	}
}

func TestStreamSiteIsNotScanned(t *testing.T) {
	svc := NewService(Deps{
		LogDir: "/nonexistent", Now: func() time.Time { return now },
		Site: func(context.Context, string) (sites.Site, error) {
			return sites.Site{ID: "s", Type: sites.TypeStream}, nil
		},
	})
	h, err := svc.Get(t.Context(), "s", true)
	if err != nil || h.Enough || len(h.Items) != 0 || len(svc.cache) != 0 {
		t.Fatalf("%+v %v", h, err)
	}
}

func TestServiceKeepsOnlyTheTopInCache(t *testing.T) {
	dir := t.TempDir()
	var ls []line
	for i := range 300 {
		ls = append(ls, line{uri: fmt.Sprintf("/api/%d", i), upstream: "10.0.0.2:80", utime: "0.1"})
	}
	writeLog(t, dir, "access.log", lines(ls), now)
	svc := NewService(Deps{
		LogDir: dir, Now: func() time.Time { return now },
		Site: func(context.Context, string) (sites.Site, error) {
			return sites.Site{ID: "s", Name: "web", Type: sites.TypeProxy}, nil
		},
	})
	c, err := svc.traffic(t.Context(), sites.Site{ID: "s", Name: "web", Type: sites.TypeProxy}, false)
	if err != nil {
		t.Fatal(err)
	}
	if c.traffic.Requests != 300 || len(c.traffic.Cacheable) != 200 || len(svc.cache["s"].traffic.CacheableTime) != 200 {
		t.Fatalf("requests %d cacheable %d", c.traffic.Requests, len(c.traffic.Cacheable))
	}
}

func TestHTTP3HintWithoutQUIC(t *testing.T) {
	site := sites.Site{Type: sites.TypeStatic, Spec: sites.Spec{TLS: &sites.TLS{Certificate: "c"}}}
	tr := traffic(func(t *Traffic) { t.Browser = 1000 })
	for _, quic := range []bool{true, false, true} {
		got := Recommend(Input{Site: site, Traffic: tr, QUIC: quic})
		want := ""
		if quic {
			want = FixHTTP3
		}
		if len(got) != 1 || got[0].Key != KeyHTTP3 || got[0].Fix != want {
			t.Fatalf("quic %v: %+v, the fix must be offered only while QUIC is allowed", quic, got)
		}
	}
}
