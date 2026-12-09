package server

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/httpx/httpxtest"
)

func floodKey(i int) netip.Addr {
	return netip.AddrFrom16([16]byte{0x20, 0x01, 0x0d, 0xb8, byte(i >> 24), byte(i >> 16), byte(i >> 8), byte(i)})
}

func TestIPLimiterStaysBoundedUnderAFlood(t *testing.T) {
	defer func(n int) { maxIPBuckets = n }(maxIPBuckets)
	maxIPBuckets = 64
	l := newIPLimiter(1, 2)
	owner := netip.MustParseAddr("192.0.2.1")
	shrinks, steps := 0, 0
	prev := 0
	for i := range 2000 {
		ip := floodKey(i)
		if i%3 == 0 {
			ip = owner
		}
		before := l.clients[ip]
		denied := before != nil && before.lim.Tokens() < 1
		allowed := l.Allow(ip)
		steps++
		n := len(l.clients)
		if n > maxIPBuckets {
			t.Fatalf("step %d: %d buckets over the cap %d", i, n, maxIPBuckets)
		}
		if n < prev {
			shrinks++
		}
		prev = n
		after := l.clients[ip]
		if after == nil {
			t.Fatalf("step %d: the caller has no bucket", i)
		}
		if after == before && denied && allowed {
			t.Fatalf("step %d: a kept bucket lost its state", i)
		}
	}
	if shrinks > steps/7 {
		t.Fatalf("%d evictions in %d steps: the limiter makes room on every call", shrinks, steps)
	}
}

func TestIPLimiterAtTheCapStaysCheap(t *testing.T) {
	l := newIPLimiter(30, 120)
	for i := range maxIPBuckets {
		l.Allow(floodKey(i))
	}
	start := time.Now()
	for i := range 20000 {
		l.Allow(floodKey(maxIPBuckets + i))
		l.Allow(floodKey(i % 100))
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("40000 calls at the cap took %s", took)
	}
	if n := len(l.clients); n > maxIPBuckets {
		t.Fatalf("%d buckets over the cap", n)
	}
}

func TestOnlyCompressedAssetsSkipTheLimiter(t *testing.T) {
	s, _ := newGuardServer(t)
	s.limiter = newIPLimiter(0.0001, 2)
	h := s.Handler()
	get := func(path, encoding string) int {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		req.AddCookie(&http.Cookie{Name: EntryCookie, Value: s.entryToken()})
		if encoding != "" {
			req.Header.Set("Accept-Encoding", encoding)
		}
		rec := httptest.NewRecorder()
		if httpxtest.Aborted(h, rec, req) {
			return 0
		}
		return rec.Code
	}
	limited := 0
	for i := range 30 {
		if code := get("/assets/app.js", "gzip, deflate, br"); code == http.StatusTooManyRequests {
			t.Fatalf("step %d: a browser asset load was rate limited", i)
		}
		if get("/assets/app.js", "") == http.StatusTooManyRequests {
			limited++
		}
		if get("/assets/app.js", "identity") == http.StatusTooManyRequests {
			limited++
		}
	}
	if limited < 55 {
		t.Fatalf("only %d of 60 uncompressed asset loads were limited", limited)
	}
	if code := get("/", "gzip"); code != http.StatusTooManyRequests {
		t.Fatalf("the page itself: %d", code)
	}
}

func TestIPLimiterKeepsDeniedBucketsWhileOthersCanGo(t *testing.T) {
	defer func(n int) { maxIPBuckets = n }(maxIPBuckets)
	maxIPBuckets = 64
	l := newIPLimiter(0.0001, 2)
	owner := netip.MustParseAddr("192.0.2.1")
	for l.Allow(owner) {
	}
	for i := range 2000 {
		l.Allow(floodKey(i))
		if l.Allow(owner) {
			t.Fatalf("step %d: a flood of single requests gave a denied address a fresh bucket", i)
		}
		if n := len(l.clients); n > maxIPBuckets {
			t.Fatalf("step %d: %d buckets over the cap %d", i, n, maxIPBuckets)
		}
	}
}

func TestRateLimitExemptAddresses(t *testing.T) {
	s := &Server{cfg: &config.Config{Dev: config.Dev{RateLimitExempt: []string{"192.168.1.241", "fd00::5"}}}}
	l := newIPLimiter(0.0001, 1)
	exempt := func(step string) {
		t.Helper()
		for _, addr := range []string{"192.168.1.241", "fd00::5"} {
			for range 50 {
				if !s.limitOK(l, netip.MustParseAddr(addr)) {
					t.Fatalf("%s: %s limited", step, addr)
				}
			}
		}
	}
	exempt("start")
	for _, addr := range []string{"192.168.1.242", "fd00::6"} {
		ip := netip.MustParseAddr(addr)
		if !s.limitOK(l, ip) {
			t.Fatalf("%s: first request refused: exempt traffic used its bucket", addr)
		}
		if s.limitOK(l, ip) {
			t.Fatalf("%s skipped the limit", addr)
		}
		exempt("after " + addr + " is limited")
	}
}
