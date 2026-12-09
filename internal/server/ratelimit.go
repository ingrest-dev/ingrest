package server

import (
	"net/netip"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/ingrest-dev/ingrest/internal/httpx"
)

var maxIPBuckets = 65536

type ipLimiter struct {
	mu      sync.Mutex
	clients map[netip.Addr]*ipBucket
	limit   rate.Limit
	burst   int
	lastGC  time.Time
}

type ipBucket struct {
	lim  *rate.Limiter
	seen time.Time
}

func (s *Server) limitOK(l *ipLimiter, ip netip.Addr) bool {
	return s.cfg.Dev.RateExempt(ip) || l.Allow(httpx.LimitAddr(ip))
}

func newIPLimiter(perSecond float64, burst int) *ipLimiter {
	return &ipLimiter{clients: map[netip.Addr]*ipBucket{}, limit: rate.Limit(perSecond), burst: burst, lastGC: time.Now()}
}

func (l *ipLimiter) Allow(ip netip.Addr) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if now.Sub(l.lastGC) > time.Minute {
		l.sweep(now, 10*time.Minute)
	}
	b, ok := l.clients[ip]
	if !ok {
		if len(l.clients) >= maxIPBuckets {
			l.makeRoom(now)
		}
		b = &ipBucket{lim: rate.NewLimiter(l.limit, l.burst)}
		l.clients[ip] = b
	}
	b.seen = now
	return b.lim.Allow()
}

func (l *ipLimiter) sweep(now time.Time, idle time.Duration) {
	for k, b := range l.clients {
		if now.Sub(b.seen) > idle {
			delete(l.clients, k)
		}
	}
	l.lastGC = now
}

func (l *ipLimiter) makeRoom(now time.Time) {
	l.sweep(now, time.Minute)
	keep := maxIPBuckets - maxIPBuckets/8
	for _, force := range []bool{false, true} {
		for k, b := range l.clients {
			if len(l.clients) < keep {
				return
			}
			if force || b.lim.TokensAt(now) >= 1 {
				delete(l.clients, k)
			}
		}
	}
}
