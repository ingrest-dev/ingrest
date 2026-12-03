package resolver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/AdguardTeam/dnsproxy/upstream"
	"github.com/miekg/dns"

	"github.com/ingrest-dev/ingrest/internal/crash"
)

const (
	upstreamTimeout = 2 * time.Second
	failLimit       = 3
	failPause       = 30 * time.Second
	ewmaWeight      = 0.2
)

type UpstreamStatus struct {
	Address   string    `json:"address"`
	Fallback  bool      `json:"fallback"`
	Domain    string    `json:"domain,omitempty" doc:"Only names under this domain go to this server"`
	Healthy   bool      `json:"healthy"`
	Queries   uint64    `json:"queries"`
	Errors    uint64    `json:"errors"`
	LatencyMs float64   `json:"latency_ms"`
	LastError string    `json:"last_error,omitempty"`
	LastOK    time.Time `json:"last_ok,omitzero"`
}

type link struct {
	mu       sync.Mutex
	u        upstream.Upstream
	st       UpstreamStatus
	fails    int
	pausedTo time.Time
}

func (l *link) available(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return !now.Before(l.pausedTo)
}

func (l *link) report(latency time.Duration, err error, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.st.Queries++
	if err != nil {
		l.st.Errors++
		l.st.LastError = err.Error()
		l.fails++
		if l.fails >= failLimit {
			l.pausedTo = now.Add(failPause)
			l.st.Healthy = false
		}
		return
	}
	ms := float64(latency) / float64(time.Millisecond)
	if l.st.LatencyMs == 0 {
		l.st.LatencyMs = ms
	} else {
		l.st.LatencyMs += ewmaWeight * (ms - l.st.LatencyMs)
	}
	l.fails, l.pausedTo = 0, time.Time{}
	l.st.Healthy = true
	l.st.LastError = ""
	l.st.LastOK = now
}

type route struct {
	domain string
	fwd    *forwarder
}

type forwarder struct {
	links  []*link
	routes []route
}

func (f *forwarder) pick(m *dns.Msg) *forwarder {
	if len(m.Question) == 0 {
		return f
	}
	name := dns.CanonicalName(m.Question[0].Name)
	for _, r := range f.routes {
		if dns.IsSubDomain(r.domain, name) {
			return r.fwd
		}
	}
	return f
}

func bootstrapResolver(addrs []string) (upstream.Resolver, []string) {
	var ips []netip.Addr
	var names []string
	for _, a := range addrs {
		ip, err := netip.ParseAddr(a)
		if err == nil {
			ips = append(ips, ip)
			continue
		}
		names = append(names, a)
	}
	if len(ips) == 0 {
		return nil, names
	}
	var chain upstream.ParallelResolver
	for _, ip := range ips {
		r, err := upstream.NewUpstreamResolver(ip.String(), &upstream.Options{Timeout: upstreamTimeout})
		if err == nil {
			chain = append(chain, upstream.NewCachingResolver(r))
		}
	}
	return chain, names
}

func newForwarder(c *Config) (*forwarder, error) {
	boot, _ := bootstrapResolver(c.Bootstrap)
	opts := &upstream.Options{Timeout: upstreamTimeout, Bootstrap: boot, Logger: slog.New(slog.DiscardHandler)}
	f := &forwarder{}
	add := func(addr string, fallback bool) error {
		u, err := upstream.AddressToUpstream(addr, opts)
		if err != nil {
			return err
		}
		f.links = append(f.links, &link{u: u, st: UpstreamStatus{Address: addr, Fallback: fallback, Healthy: true}})
		return nil
	}
	for _, a := range c.Upstreams {
		if err := add(a, false); err != nil {
			f.close()
			return nil, err
		}
	}
	for _, a := range c.Fallback {
		if err := add(a, true); err != nil {
			f.close()
			return nil, err
		}
	}
	for _, r := range c.Routes {
		sub := &forwarder{}
		f.routes = append(f.routes, route{domain: dns.CanonicalName(r.Domain), fwd: sub})
		for _, a := range r.Upstreams {
			u, err := upstream.AddressToUpstream(a, opts)
			if err != nil {
				f.close()
				return nil, err
			}
			sub.links = append(sub.links, &link{u: u, st: UpstreamStatus{Address: a, Domain: r.Domain, Healthy: true}})
		}
	}
	slices.SortStableFunc(f.routes, func(a, b route) int { return len(b.domain) - len(a.domain) })
	return f, nil
}

func (f *forwarder) close() {
	for _, l := range f.links {
		_ = l.u.Close()
	}
	for _, r := range f.routes {
		r.fwd.close()
	}
}

func (f *forwarder) status() []UpstreamStatus {
	out := make([]UpstreamStatus, 0, len(f.links))
	for _, l := range f.links {
		l.mu.Lock()
		out = append(out, l.st)
		l.mu.Unlock()
	}
	for _, r := range f.routes {
		out = append(out, r.fwd.status()...)
	}
	return out
}

var (
	errNoUpstream = errors.New("no upstream answered")
	errEmptyReply = errors.New("upstream sent an empty reply")
)

func badRcode(r *dns.Msg) error {
	if r.Rcode == dns.RcodeServerFailure || r.Rcode == dns.RcodeRefused {
		return fmt.Errorf("upstream answered %s", dns.RcodeToString[r.Rcode])
	}
	return nil
}

func (l *link) exchange(ctx context.Context, m *dns.Msg) (r *dns.Msg, err error) {
	defer crash.Recover("resolver.upstream", func(rec any) { r, err = nil, fmt.Errorf("upstream exchange failed: %v", rec) })
	r, err = l.u.Exchange(ctx, m)
	if err == nil && r == nil {
		err = errEmptyReply
	}
	return r, err
}

func (f *forwarder) exchange(ctx context.Context, m *dns.Msg, now func() time.Time) (*dns.Msg, error) {
	f = f.pick(m)
	var last error
	var refused *dns.Msg
	try := func(l *link) *dns.Msg {
		start := now()
		r, err := l.exchange(ctx, m)
		if err == nil {
			if err = badRcode(r); err != nil {
				refused = r
			}
		}
		l.report(now().Sub(start), err, now())
		if err != nil {
			last = err
			return nil
		}
		return r
	}
	for _, l := range f.links {
		if !l.st.Fallback && l.available(now()) {
			if r := try(l); r != nil {
				return r, nil
			}
		}
	}
	for _, l := range f.links {
		if l.st.Fallback {
			if r := try(l); r != nil {
				return r, nil
			}
		}
	}
	for _, l := range f.links {
		if !l.st.Fallback && !l.available(now()) {
			if r := try(l); r != nil {
				return r, nil
			}
		}
	}
	if last == nil {
		last = errNoUpstream
	}
	return refused, last
}

func CheckUpstream(addr string) error {
	u, err := upstream.AddressToUpstream(addr, &upstream.Options{Timeout: upstreamTimeout, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		return err
	}
	return u.Close()
}

func usable(list []string) []string {
	out := make([]string, 0, len(list))
	for _, a := range list {
		if err := CheckUpstream(a); err != nil {
			slog.Error("skip dns upstream", "address", a, "err", err)
			continue
		}
		out = append(out, a)
	}
	return out
}

func (c *Config) dropBadUpstreams() *Config {
	out := *c
	out.Upstreams, out.Fallback = usable(c.Upstreams), usable(c.Fallback)
	out.Routes = make([]Route, len(c.Routes))
	for i, r := range c.Routes {
		out.Routes[i] = Route{Domain: r.Domain, Upstreams: usable(r.Upstreams)}
	}
	return &out
}
