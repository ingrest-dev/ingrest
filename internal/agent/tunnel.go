package agent

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hashicorp/yamux"
	"golang.org/x/time/rate"
)

const (
	tunnelALPN       = "ingrest-tunnel/1"
	enrollALPN       = "http/1.1"
	handshakeTimeout = 5 * time.Second
	peerHandshakes   = 4
	wideHandshakes   = 16
)

var errNotConnected = errors.New("the agent of this node is not connected")

func tunnelConfig() *yamux.Config {
	c := yamux.DefaultConfig()
	c.AcceptBacklog = 256
	c.EnableKeepAlive = true
	c.KeepAliveInterval = 15 * time.Second
	c.ConnectionWriteTimeout = 10 * time.Second
	c.StreamOpenTimeout = 30 * time.Second
	c.StreamCloseTimeout = time.Minute
	c.LogOutput = nil
	c.Logger = slog.NewLogLogger(slog.Default().Handler(), slog.LevelDebug)
	return c
}

func peerAddr(c net.Conn) netip.Addr {
	if c == nil {
		return netip.Addr{}
	}
	ap, err := netip.ParseAddrPort(c.RemoteAddr().String())
	if err != nil {
		return netip.Addr{}
	}
	return ap.Addr().Unmap()
}

type inflight struct {
	mu  sync.Mutex
	max int
	n   map[netip.Prefix]int
}

func (f *inflight) take(p netip.Prefix) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.n == nil {
		f.n = map[netip.Prefix]int{}
	}
	if f.n[p] >= f.max {
		return false
	}
	f.n[p]++
	return true
}

func (f *inflight) give(p netip.Prefix) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.n[p] <= 1 {
		delete(f.n, p)
		return
	}
	f.n[p]--
}

func wideKey(ip netip.Addr) netip.Prefix {
	bits := 24
	if ip.Is6() {
		bits = 48
	}
	p, _ := ip.Prefix(bits)
	return p
}

func peerKey(ip netip.Addr) netip.Prefix {
	bits := 32
	if ip.Is6() {
		bits = 64
	}
	p, _ := ip.Prefix(bits)
	return p
}

type gate struct {
	mu     sync.Mutex
	limit  rate.Limit
	burst  int
	peers  map[netip.Prefix]*gateEntry
	lastGC time.Time
}

type gateEntry struct {
	lim  *rate.Limiter
	seen time.Time
}

func newGate(every time.Duration, burst int) *gate {
	return &gate{limit: rate.Every(every), burst: burst, peers: map[netip.Prefix]*gateEntry{}, lastGC: time.Now()}
}

func (g *gate) Allow(ip netip.Addr) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	if now.Sub(g.lastGC) > time.Minute || len(g.peers) > 4096 {
		for k, e := range g.peers {
			if now.Sub(e.seen) > 10*time.Minute || len(g.peers) > 4096 {
				delete(g.peers, k)
			}
		}
		g.lastGC = now
	}
	key := peerKey(ip)
	e, ok := g.peers[key]
	if !ok {
		e = &gateEntry{lim: rate.NewLimiter(g.limit, g.burst)}
		g.peers[key] = e
	}
	e.seen = now
	return e.lim.Allow()
}

type connQueue struct {
	ch     chan net.Conn
	addr   net.Addr
	closed chan struct{}
	once   sync.Once
}

func newConnQueue(addr net.Addr) *connQueue {
	return &connQueue{ch: make(chan net.Conn), addr: addr, closed: make(chan struct{})}
}

func (q *connQueue) push(ctx context.Context, c net.Conn) {
	select {
	case q.ch <- c:
	case <-q.closed:
		_ = c.Close()
	case <-ctx.Done():
		_ = c.Close()
	}
}

func (q *connQueue) Accept() (net.Conn, error) {
	select {
	case c := <-q.ch:
		return c, nil
	case <-q.closed:
		return nil, net.ErrClosed
	}
}

func (q *connQueue) Close() error {
	q.once.Do(func() { close(q.closed) })
	return nil
}

func (q *connQueue) Addr() net.Addr { return q.addr }

type firstAccept struct {
	net.Listener
	once sync.Once
	done atomic.Bool
	fn   func()
}

func (f *firstAccept) Accept() (net.Conn, error) {
	c, err := f.Listener.Accept()
	if err != nil {
		return nil, tunnelDown{err}
	}
	f.once.Do(func() {
		f.done.Store(true)
		f.fn()
	})
	return c, nil
}

type tunnelDown struct{ error }

func (e tunnelDown) Unwrap() error { return e.error }

func (f *firstAccept) fired() bool { return f.done.Load() }

var errRefused = errors.New("the controller does not know this server: it was removed there; revoke the controller here or reconnect with a new join code")

type readErr struct {
	net.Conn
	mu  sync.Mutex
	err error
}

func (r *readErr) Read(p []byte) (int, error) {
	n, err := r.Conn.Read(p)
	if err != nil {
		r.mu.Lock()
		if r.err == nil {
			r.err = err
		}
		r.mu.Unlock()
	}
	return n, err
}

func (r *readErr) refused() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.err != nil && strings.Contains(r.err.Error(), "remote error: tls: bad certificate")
}

func serverTLS(id *Identity) *tls.Config {
	return &tls.Config{
		MinVersion:             tls.VersionTLS13,
		Certificates:           []tls.Certificate{id.Cert},
		ClientAuth:             tls.RequireAnyClientCert,
		NextProtos:             []string{tunnelALPN, enrollALPN},
		SessionTicketsDisabled: true,
	}
}

func tunnelTLS(id *Identity, fp, proto string) *tls.Config {
	c := ClientTLS(id, fp)
	c.NextProtos = []string{proto}
	return c
}
