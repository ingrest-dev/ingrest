package resolver

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/miekg/dns"
	"golang.org/x/sync/singleflight"

	"github.com/ingrest-dev/ingrest/internal/crash"
)

const (
	aclRefresh     = 30 * time.Second
	exchangeBudget = 8 * time.Second
	staleWait      = 1800 * time.Millisecond
	closeDelay     = exchangeBudget + time.Second

	maxWaiting       = 4096
	maxWaitingSource = 1024
)

type state struct {
	cfg      *Config
	fwd      *forwarder
	cache    *cache
	enforced map[string]EnforcedWorkload
}

type listener struct {
	udp, tcp *dns.Server
	pc       net.PacketConn
	tl       net.Listener
}

type Server struct {
	mu        sync.Mutex
	st        atomic.Pointer[state]
	listeners map[string]*listener
	rec       *recorder
	flight    singleflight.Group
	waiting   *slots
	started   time.Time
	acl       atomic.Pointer[[]netip.Prefix]
	aclAt     atomic.Int64
	now       func() time.Time
	nft       func(ctx context.Context, script string) error
	sets      setCache
	port      string
}

func New() *Server {
	s := &Server{listeners: map[string]*listener{}, started: time.Now(), now: time.Now, port: "53", waiting: newSlots(maxWaitingSource, maxWaiting)}
	s.rec = newRecorder(s.now())
	s.nft = runNft
	return s
}

func (s *Server) Apply(c *Config) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.st.Load()
	keep := old != nil && slices.Equal(old.cfg.Upstreams, c.Upstreams) && slices.Equal(old.cfg.Fallback, c.Fallback) && slices.Equal(old.cfg.Bootstrap, c.Bootstrap) && sameRoutes(old.cfg.Routes, c.Routes)
	var fwd *forwarder
	if keep {
		fwd = old.fwd
	} else {
		var err error
		if fwd, err = newForwarder(c); err != nil {
			return err
		}
	}
	st := &state{cfg: c, fwd: fwd, enforced: c.Enforce}
	stale := time.Duration(c.Cache.Stale) * time.Second
	switch {
	case c.Passthrough || !c.Cache.Enabled:
	case old != nil && old.cache != nil && old.cache.size == sizeOf(c) && old.cache.stale == stale && keep:
		st.cache = old.cache
	default:
		st.cache = newCache(c.Cache.Size, stale)
	}
	if err := s.listen(c.Listen); err != nil {
		if !keep {
			fwd.close()
		}
		return err
	}
	s.st.Store(st)
	s.rec.setLogging(c.LogRaw && !c.Passthrough)
	if old != nil && !keep {
		time.AfterFunc(closeDelay, old.fwd.close)
	}
	sets := map[string]bool{}
	for _, e := range c.Enforce {
		sets[e.Set], sets[e.Set6] = true, true
	}
	s.sets.retain(sets)
	if old != nil {
		return s.revoke(old.enforced, c.Enforce)
	}
	return nil
}

func sameRoutes(a, b []Route) bool {
	return slices.EqualFunc(a, b, func(x, y Route) bool {
		return x.Domain == y.Domain && slices.Equal(x.Upstreams, y.Upstreams)
	})
}

func sizeOf(c *Config) int {
	if c.Cache.Size > 0 {
		return c.Cache.Size
	}
	return DefaultCacheSize
}

func (s *Server) listen(addrs []string) error {
	added := map[string]*listener{}
	for _, a := range addrs {
		if _, ok := s.listeners[a]; ok {
			continue
		}
		l, err := s.start(a)
		if err != nil {
			for _, n := range added {
				n.stop()
			}
			return err
		}
		added[a] = l
	}
	maps.Copy(s.listeners, added)
	for a, l := range s.listeners {
		if !slices.Contains(addrs, a) {
			l.stop()
			delete(s.listeners, a)
		}
	}
	return nil
}

func (s *Server) start(addr string) (*listener, error) {
	hp := net.JoinHostPort(addr, s.port)
	var lc net.ListenConfig
	pc, err := lc.ListenPacket(context.Background(), "udp", hp)
	if err != nil {
		return nil, err
	}
	tl, err := lc.Listen(context.Background(), "tcp", hp)
	if err != nil {
		_ = pc.Close()
		return nil, err
	}
	h := dns.HandlerFunc(s.handle)
	l := &listener{udp: &dns.Server{PacketConn: pc, Handler: h, UDPSize: 4096}, tcp: &dns.Server{Listener: tl, Handler: h, ReadTimeout: 5 * time.Second}, pc: pc, tl: tl}
	go serve(l.udp)
	go serve(l.tcp)
	return l, nil
}

func serve(srv *dns.Server) {
	if err := srv.ActivateAndServe(); err != nil && !strings.Contains(err.Error(), "closed") {
		slog.Error("dns listener stopped", "err", err)
	}
}

func (l *listener) stop() {
	_ = l.udp.Shutdown()
	_ = l.tcp.Shutdown()
	if l.pc != nil {
		_ = l.pc.Close()
	}
	if l.tl != nil {
		_ = l.tl.Close()
	}
}

func (s *Server) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range s.listeners {
		l.stop()
	}
	s.listeners = map[string]*listener{}
	if st := s.st.Load(); st != nil {
		st.fwd.close()
	}
}

func addrOf(a net.Addr) netip.Addr {
	switch v := a.(type) {
	case *net.UDPAddr:
		ip, _ := netip.AddrFromSlice(v.IP)
		return ip.Unmap()
	case *net.TCPAddr:
		ip, _ := netip.AddrFromSlice(v.IP)
		return ip.Unmap()
	}
	return netip.Addr{}
}

func bridgeInterface(name string, extra []string) bool {
	return strings.HasPrefix(name, "docker") || strings.HasPrefix(name, "br-") || slices.Contains(extra, name)
}

func (s *Server) nets() []netip.Prefix {
	now := s.now().UnixNano()
	if p := s.acl.Load(); p != nil && now-s.aclAt.Load() < int64(aclRefresh) {
		return *p
	}
	return s.refreshACL()
}

func (s *Server) refreshACL() []netip.Prefix {
	var extra []string
	if st := s.st.Load(); st != nil {
		extra = st.cfg.Bridges
	}
	local, bridges := HostNets(extra...)
	nets := slices.Clone(bridges)
	for _, ip := range local {
		nets = append(nets, netip.PrefixFrom(ip, ip.BitLen()))
	}
	s.acl.Store(&nets)
	s.aclAt.Store(s.now().UnixNano())
	return nets
}

func (s *Server) allowed(src netip.Addr, st *state) bool {
	if !src.IsValid() {
		return false
	}
	if src.IsLoopback() {
		return true
	}
	if p, err := netip.ParsePrefix(st.cfg.Subnet); err == nil && p.Contains(src) {
		return true
	}
	if slices.ContainsFunc(s.nets(), func(p netip.Prefix) bool { return p.Contains(src) }) {
		return true
	}
	if _, ok := st.cfg.Clients[src.String()]; ok {
		return true
	}
	if s.now().UnixNano()-s.aclAt.Load() > int64(time.Second) {
		return slices.ContainsFunc(s.refreshACL(), func(p netip.Prefix) bool { return p.Contains(src) })
	}
	return false
}

const (
	WorkloadHost    = "host"
	WorkloadUnknown = "unknown"
)

func (c *Config) onHost(dst, src netip.Addr, local func(netip.Addr) bool) bool {
	if src.IsLoopback() || src == dst || local(src) {
		return true
	}
	p, err := netip.ParsePrefix(c.Subnet)
	return err == nil && p.Contains(src)
}

func (c *Config) workload(dst, src netip.Addr, local func(netip.Addr) bool) string {
	if w := c.Addresses[dst.String()]; w != "" && c.onHost(dst, src, local) {
		return w
	}
	if w := c.Clients[src.String()]; w != "" {
		return w
	}
	if src.IsLoopback() || src == dst || local(src) {
		return WorkloadHost
	}
	return WorkloadUnknown
}

func (s *Server) local(a netip.Addr) bool {
	return slices.ContainsFunc(s.nets(), func(p netip.Prefix) bool { return p.IsSingleIP() && p.Addr() == a })
}

func (s *Server) handle(w dns.ResponseWriter, r *dns.Msg) {
	sent := false
	defer crash.Recover("resolver.handle", func(any) {
		if !sent {
			sent = true
			defer crash.Recover("resolver.servfail", nil)
			refuse(w, r, dns.RcodeServerFailure)
		}
	})
	st := s.st.Load()
	if st == nil || len(r.Question) != 1 || r.Opcode != dns.OpcodeQuery {
		sent = true
		refuse(w, r, dns.RcodeRefused)
		return
	}
	src, dst := addrOf(w.RemoteAddr()), addrOf(w.LocalAddr())
	if !s.allowed(src, st) {
		s.rec.count(true, false)
		sent = true
		refuse(w, r, dns.RcodeRefused)
		return
	}
	start := s.now()
	resp, q := s.resolve(r, st, dst, src)
	if resp == nil {
		s.rec.count(false, true)
		resp = new(dns.Msg)
		resp.SetRcode(r, dns.RcodeServerFailure)
		q.rcode = dns.RcodeServerFailure
	}
	resp.Id = r.Id
	if _, udp := w.RemoteAddr().(*net.UDPAddr); udp {
		size := dns.MinMsgSize
		if o := r.IsEdns0(); o != nil {
			size = max(int(o.UDPSize()), dns.MinMsgSize)
		}
		resp.Truncate(size)
	}
	if st.cfg.Passthrough {
		_ = w.WriteMsg(resp)
		sent = true
		return
	}
	s.enforce(st, q.workload, r.Question[0].Name, resp)
	_ = w.WriteMsg(resp)
	sent = true
	q.source = src.String()
	q.name = r.Question[0].Name
	q.qtype = r.Question[0].Qtype
	q.rcode = resp.Rcode
	q.latency = s.now().Sub(start)
	q.answers = resp
	q.at = start
	s.rec.add(q)
}

func withOwnID(r *dns.Msg) *dns.Msg {
	m := r.Copy()
	m.Id = dns.Id()
	return m
}

func isOPT(rr dns.RR) bool { return rr.Header().Rrtype == dns.TypeOPT }

func reply(m, r *dns.Msg) *dns.Msg {
	rcode := m.Rcode
	m.SetReply(r)
	m.Rcode = rcode
	if r.IsEdns0() == nil {
		m.Extra = slices.DeleteFunc(m.Extra, isOPT)
	}
	return m
}

func refuse(w dns.ResponseWriter, r *dns.Msg, code int) {
	m := new(dns.Msg)
	m.SetRcode(r, code)
	_ = w.WriteMsg(m)
}

func (s *Server) resolve(r *dns.Msg, st *state, dst, src netip.Addr) (*dns.Msg, query) {
	var q query
	cfg := st.cfg
	q.workload = cfg.workload(dst, src, s.local)
	asker := q.workload
	if asker == WorkloadUnknown {
		asker = src.String()
	}
	if cfg.Passthrough {
		if !s.waiting.take(asker) {
			return nil, q
		}
		defer s.waiting.free(asker)
		ctx, cancel := context.WithTimeout(context.Background(), exchangeBudget)
		defer cancel()
		resp, _ := st.fwd.exchange(ctx, withOwnID(r), s.now)
		return resp, q
	}
	if rule := Match(cfg.Rules, q.workload, r.Question[0].Name); rule != nil {
		q.blocked = rule.Action == ActionBlock
		return applyRule(r, rule), q
	}
	o := r.IsEdns0()
	key := cacheKey(r.Question[0], o != nil && o.Do())
	var stale *dns.Msg
	var wait <-chan time.Time
	if st.cache != nil {
		if m, ok := st.cache.get(key); ok {
			q.cached = true
			return reply(m, r), q
		}
		if m, ok := st.cache.getStale(key); ok {
			stale = m
			t := time.NewTimer(staleWait)
			defer t.Stop()
			wait = t.C
		}
	}
	if !s.waiting.take(asker) {
		if stale == nil {
			return nil, q
		}
		q.stale = true
		return reply(stale, r), q
	}
	req := withOwnID(r)
	ch := s.flight.DoChan(key, func() (v any, err error) {
		defer crash.Recover("resolver.exchange", func(rec any) { v, err = nil, fmt.Errorf("upstream exchange failed: %v", rec) })
		ctx, cancel := context.WithTimeout(context.Background(), exchangeBudget)
		defer cancel()
		resp, err := st.fwd.exchange(ctx, req, s.now)
		if err == nil && st.cache != nil {
			st.cache.put(key, resp)
		}
		return resp, err
	})
	select {
	case res := <-ch:
		s.waiting.free(asker)
		m, _ := res.Val.(*dns.Msg)
		if m != nil && (res.Err == nil || stale == nil) {
			return reply(m.Copy(), r), q
		}
		if stale == nil {
			return nil, q
		}
	case <-wait:
		go func() {
			<-ch
			s.waiting.free(asker)
		}()
	}
	q.stale = true
	return reply(stale, r), q
}
