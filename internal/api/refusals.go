package api

import (
	"net/netip"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/ingrest-dev/ingrest/internal/httpx"
)

const (
	refusalBurst      = 10
	refusalGap        = time.Minute
	refusalTotalBurst = 100
	refusalTotalGap   = 10 * time.Second
	refusalAddrs      = 4096
)

type refusals struct {
	mu      sync.Mutex
	addrs   map[netip.Addr]*rate.Limiter
	total   *rate.Limiter
	skipped int
}

func newRefusals() *refusals {
	return &refusals{addrs: map[netip.Addr]*rate.Limiter{}, total: rate.NewLimiter(rate.Every(refusalTotalGap), refusalTotalBurst)}
}

func (r *refusals) record(ip netip.Addr, now time.Time) (skipped int, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ip = httpx.LimitAddr(ip)
	lim := r.addrs[ip]
	if lim == nil {
		if len(r.addrs) >= refusalAddrs {
			clear(r.addrs)
		}
		lim = rate.NewLimiter(rate.Every(refusalGap), refusalBurst)
		r.addrs[ip] = lim
	}
	if !lim.AllowN(now, 1) || !r.total.AllowN(now, 1) {
		r.skipped++
		return 0, false
	}
	skipped, r.skipped = r.skipped, 0
	return skipped, true
}
