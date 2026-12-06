package server

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
)

type listenSet struct {
	name  string
	mu    sync.Mutex
	ctx   context.Context
	srv   *http.Server
	tls   *tls.Config
	want  []string
	open  map[string]net.Listener
	index map[string]int
	warn  map[string]bool
	errc  chan error
}

type bind struct {
	network, addr, dev string
}

func parseBind(spec string) bind {
	addr, dev, _ := strings.Cut(spec, "@")
	b := bind{network: "tcp", addr: addr, dev: dev}
	host, _, _ := net.SplitHostPort(addr)
	if ip, err := netip.ParseAddr(host); err == nil && !ip.Is4In6() {
		if ip.Is4() {
			b.network = "tcp4"
		} else {
			b.network = "tcp6"
		}
	}
	return b
}

func ifaceIndex(name string) int {
	if name == "" {
		return 0
	}
	i, err := net.InterfaceByName(name)
	if err != nil {
		return -1
	}
	return i.Index
}

func (b bind) listen(ctx context.Context) (net.Listener, error) {
	lc := net.ListenConfig{}
	if b.dev != "" {
		lc.Control = func(_, _ string, c syscall.RawConn) error {
			var serr error
			if err := c.Control(func(fd uintptr) {
				serr = syscall.SetsockoptString(int(fd), syscall.SOL_SOCKET, syscall.SO_BINDTODEVICE, b.dev)
			}); err != nil {
				return err
			}
			return serr
		}
	}
	ln, err := lc.Listen(ctx, b.network, b.addr)
	if err != nil || b.dev == "" || !exactDevice(b.dev) {
		return ln, err
	}
	return deviceListener{Listener: ln, dev: b.dev}, nil
}

func exactDevice(dev string) bool {
	kind, err := linkKind(dev)
	return err == nil && kind != "vrf"
}

type deviceListener struct {
	net.Listener
	dev string
}

func (l deviceListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &deviceConn{Conn: c, dev: l.dev}, nil
}

type deviceConn struct {
	net.Conn
	dev string
}

func deviceOf(c net.Conn) string {
	for {
		switch v := c.(type) {
		case *deviceConn:
			return v.dev
		case *tls.Conn:
			c = v.NetConn()
		case *sniffConn:
			c = v.Conn
		case *trackedConn:
			c = v.Conn
		default:
			return ""
		}
	}
}

type trackedListener struct {
	net.Listener
	mu      sync.Mutex
	conns   map[*trackedConn]struct{}
	dropped bool
	bind    bind
}

func track(ln net.Listener, b bind) *trackedListener {
	return &trackedListener{Listener: ln, conns: map[*trackedConn]struct{}{}, bind: b}
}

func (l *trackedListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.dropped {
		_ = c.Close()
		return nil, net.ErrClosed
	}
	tc := &trackedConn{Conn: c}
	tc.l.Store(l)
	l.conns[tc] = struct{}{}
	return tc, nil
}

func (l *trackedListener) drop(keep func(net.Conn) bool) []*trackedConn {
	_ = l.Close()
	l.mu.Lock()
	l.dropped = true
	conns := l.conns
	l.conns = nil
	l.mu.Unlock()
	var kept []*trackedConn
	for c := range conns {
		if keep != nil && keep(c) {
			kept = append(kept, c)
			continue
		}
		_ = c.Conn.Close()
	}
	return kept
}

func (l *trackedListener) take(c *trackedConn) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.dropped || c.closed.Load() {
		return c.closed.Load()
	}
	l.conns[c] = struct{}{}
	c.l.Store(l)
	return true
}

func drop(ln net.Listener, keep func(net.Conn) bool) []*trackedConn {
	if t, ok := ln.(*trackedListener); ok {
		return t.drop(keep)
	}
	_ = ln.Close()
	return nil
}

func (l *listenSet) wanted(c net.Conn) bool {
	return slices.ContainsFunc(l.want, func(addr string) bool { return parseBind(addr).accepts(c) })
}

func (l *listenSet) adopt(kept []*trackedConn) {
	for _, c := range kept {
		taken := false
		for _, ln := range l.open {
			if t, ok := ln.(*trackedListener); ok && t.bind.accepts(c) && t.take(c) {
				taken = true
				break
			}
		}
		if !taken {
			_ = c.Conn.Close()
		}
	}
}

func (b bind) accepts(c net.Conn) bool {
	local, ok := c.LocalAddr().(*net.TCPAddr)
	if !ok {
		return false
	}
	ap := local.AddrPort()
	ip := ap.Addr().Unmap()
	host, port, err := net.SplitHostPort(b.addr)
	if err != nil || port != strconv.Itoa(int(ap.Port())) {
		return false
	}
	if b.dev != "" && deviceOf(c) != b.dev {
		return false
	}
	if host == "" {
		return true
	}
	want, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	switch want = want.Unmap(); {
	case want.IsUnspecified() && want.Is4():
		return ip.Is4()
	case want.IsUnspecified():
		return ip.Is6()
	default:
		return want == ip
	}
}

type trackedConn struct {
	net.Conn
	l      atomic.Pointer[trackedListener]
	closed atomic.Bool
}

func (c *trackedConn) Close() error {
	c.closed.Store(true)
	for {
		l := c.l.Load()
		l.mu.Lock()
		if c.l.Load() == l {
			delete(l.conns, c)
			l.mu.Unlock()
			break
		}
		l.mu.Unlock()
	}
	return c.Conn.Close()
}

type deviceKey struct{}

func deviceContext(ctx context.Context, c net.Conn) context.Context {
	return WithListenDevice(ctx, deviceOf(c))
}

func WithListenDevice(ctx context.Context, dev string) context.Context {
	if dev == "" {
		return ctx
	}
	return context.WithValue(ctx, deviceKey{}, dev)
}

func ListenDevice(ctx context.Context) string {
	dev, _ := ctx.Value(deviceKey{}).(string)
	return dev
}

func (s *Server) SetListen(addrs []string) {
	s.ls.mu.Lock()
	defer s.ls.mu.Unlock()
	s.ls.want = slices.Clone(addrs)
	s.ls.reconcile()
}

func (s *Server) Reconcile() {
	s.ls.mu.Lock()
	s.ls.reconcile()
	s.ls.mu.Unlock()
	s.pub.reconcile()
}

func (s *Server) Listening() []string {
	s.ls.mu.Lock()
	defer s.ls.mu.Unlock()
	return s.ls.listening()
}

func (l *listenSet) listening() []string {
	out := make([]string, 0, len(l.open))
	for addr := range l.open {
		out = append(out, addr)
	}
	slices.Sort(out)
	return out
}

type ifaceMissing string

func (e ifaceMissing) Error() string { return "interface " + string(e) + " not found" }

func (l *listenSet) reconcile() []error {
	if l.srv == nil {
		return nil
	}
	var kept []*trackedConn
	for addr, ln := range l.open {
		wanted := slices.Contains(l.want, addr)
		if !wanted || l.index[addr] != ifaceIndex(parseBind(addr).dev) {
			var keep func(net.Conn) bool
			if !wanted {
				keep = l.wanted
			}
			kept = append(kept, drop(ln, keep)...)
			delete(l.open, addr)
			delete(l.index, addr)
			slog.Info(l.name+" stopped listening", "addr", addr)
		}
	}
	defer l.adopt(kept)
	var errs []error
	for _, addr := range l.want {
		if _, ok := l.open[addr]; ok {
			continue
		}
		b := parseBind(addr)
		index := ifaceIndex(b.dev)
		var ln net.Listener
		var err error = ifaceMissing(b.dev)
		if index >= 0 {
			ln, err = b.listen(l.ctx)
		}
		if err == nil {
			ln = track(ln, b)
		}
		if err != nil {
			if !l.warn[addr] {
				slog.Warn(l.name+" listen", "addr", addr, "err", err)
			}
			l.warned(addr, true)
			errs = append(errs, err)
			continue
		}
		l.warned(addr, false)
		l.open[addr] = ln
		l.index[addr] = index
		slog.Info(l.name+" listening", "addr", addr)
		srv, cfg := l.srv, l.tls
		go func() {
			err := srv.Serve(newTLSListener(ln, cfg))
			if err == nil || errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
				return
			}
			select {
			case l.errc <- err:
			default:
				slog.Warn(l.name, "err", err)
			}
		}()
	}
	return errs
}

func (l *listenSet) startFailed(binds []string) bool {
	return len(l.open) == 0 && slices.Equal(l.want, binds) && !slices.ContainsFunc(l.want, func(a string) bool { return parseBind(a).dev != "" })
}

func (l *listenSet) warned(addr string, on bool) {
	if l.warn == nil {
		l.warn = map[string]bool{}
	}
	if on {
		l.warn[addr] = true
	} else {
		delete(l.warn, addr)
	}
}

func LocalAddr(ctx context.Context) netip.Addr {
	a, ok := ctx.Value(http.LocalAddrContextKey).(net.Addr)
	if !ok {
		return netip.Addr{}
	}
	ap, err := netip.ParseAddrPort(a.String())
	if err != nil {
		return netip.Addr{}
	}
	return ap.Addr().Unmap()
}
