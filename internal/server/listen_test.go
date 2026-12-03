package server

import (
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/tlsutil"
)

func freePort(t *testing.T) string {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
}

func reachable(t *testing.T, addr string) bool {
	d := net.Dialer{Timeout: time.Second}
	c, err := d.DialContext(t.Context(), "tcp", addr)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func TestListenFamiliesAndDevices(t *testing.T) {
	var lc net.ListenConfig
	probe, err := lc.Listen(t.Context(), "tcp6", "[::1]:0")
	if err != nil {
		t.Skip("no IPv6 loopback")
	}
	probe.Close()
	port := freePort(t)
	v4, v6 := "127.0.0.1:"+port, "[::1]:"+port
	l := &listenSet{ctx: t.Context(), srv: &http.Server{}, tls: &tls.Config{}, open: map[string]net.Listener{}, index: map[string]int{}, errc: make(chan error, 1)}
	t.Cleanup(func() {
		l.want = nil
		l.reconcile()
	})
	step := func(name string, want []string, wantErr bool, reach4, reach6 bool) {
		t.Helper()
		l.want = want
		errs := l.reconcile()
		if wantErr != (len(errs) > 0) {
			t.Fatalf("%s: errors %v", name, errs)
		}
		for _, w := range want {
			if _, ok := l.open[w]; !ok && !wantErr {
				t.Fatalf("%s: %s not open", name, w)
			}
		}
		for addr := range l.open {
			if !slices.Contains(want, addr) {
				t.Fatalf("%s: %s stayed open", name, addr)
			}
		}
		if got := reachable(t, v4); got != reach4 {
			t.Fatalf("%s: IPv4 reachable %v, want %v", name, got, reach4)
		}
		if got := reachable(t, v6); got != reach6 {
			t.Fatalf("%s: IPv6 reachable %v, want %v", name, got, reach6)
		}
	}
	step("both", []string{":" + port}, false, true, true)
	step("ipv4 only", []string{"0.0.0.0:" + port}, false, true, false)
	step("ipv6 only", []string{"[::]:" + port}, false, false, true)
	step("unknown interface", []string{"0.0.0.0:" + port + "@nope0"}, true, false, false)
	l.want = []string{"0.0.0.0:" + port + "@lo"}
	if errs := l.reconcile(); len(errs) > 0 {
		if errors.Is(errs[0], syscall.EPERM) {
			t.Skip("SO_BINDTODEVICE needs CAP_NET_RAW here")
		}
		t.Fatal(errs)
	}
	step("ipv4 on lo", []string{"0.0.0.0:" + port + "@lo"}, false, true, false)
	step("both on lo", []string{":" + port + "@lo"}, false, true, true)
	step("both again", []string{":" + port}, false, true, true)
}

func TestParseBind(t *testing.T) {
	for spec, want := range map[string]bind{
		":24817":             {"tcp", ":24817", ""},
		"0.0.0.0:24817":      {"tcp4", "0.0.0.0:24817", ""},
		"[::]:24817@eth0":    {"tcp6", "[::]:24817", "eth0"},
		"192.0.2.1:1":        {"tcp4", "192.0.2.1:1", ""},
		"[2001:db8::1]:1@wg": {"tcp6", "[2001:db8::1]:1", "wg"},
	} {
		if got := parseBind(spec); got != want {
			t.Fatalf("%s: %+v, want %+v", spec, got, want)
		}
	}
}

func TestStartFailsWhenNoBindOpens(t *testing.T) {
	var lc net.ListenConfig
	taken, err := lc.Listen(t.Context(), "tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	port := strconv.Itoa(taken.Addr().(*net.TCPAddr).Port)
	for _, tc := range []struct {
		name, listen string
		want         []string
		failed       bool
	}{
		{"all interfaces", ":" + port, []string{":" + port}, true},
		{"ipv4 only", ":" + port, []string{"0.0.0.0:" + port}, true},
		{"interface that may come later", ":" + port, []string{"0.0.0.0:" + port + "@nope0"}, false},
		{"private network addresses", ":" + port, []string{"100.64.0.2:" + port}, false},
	} {
		l := &listenSet{ctx: t.Context(), srv: &http.Server{}, tls: &tls.Config{}, want: tc.want, open: map[string]net.Listener{}, index: map[string]int{}, errc: make(chan error, 1)}
		errs := l.reconcile()
		binds := tc.want
		if tc.name == "private network addresses" {
			binds = []string{tc.listen}
		}
		if got := l.startFailed(binds); got != tc.failed || len(errs) == 0 {
			t.Fatalf("%s: failed %v, want %v (errors %v)", tc.name, got, tc.failed, errs)
		}
		l.want = nil
		l.reconcile()
	}
}

func TestStopRightAfterListen(t *testing.T) {
	for range 200 {
		srv := &http.Server{}
		l := &listenSet{ctx: t.Context(), srv: srv, tls: &tls.Config{}, open: map[string]net.Listener{}, index: map[string]int{}, errc: make(chan error, 1), want: []string{"127.0.0.1:0"}}
		l.mu.Lock()
		if errs := l.reconcile(); len(errs) > 0 {
			t.Fatal(errs)
		}
		l.srv = nil
		l.mu.Unlock()
		if err := srv.Close(); err != nil {
			t.Fatal(err)
		}
		for _, ln := range l.open {
			ln.Close()
		}
	}
	time.Sleep(50 * time.Millisecond)
}

func TestRemovedListenerDropsItsConnections(t *testing.T) {
	s, _ := newGuardServer(t)
	dir := t.TempDir()
	cert, key := filepath.Join(dir, "c"), filepath.Join(dir, "k")
	if err := tlsutil.GenerateSelfSigned(cert, key, []string{"localhost"}, time.Hour); err != nil {
		t.Fatal(err)
	}
	cfg, err := tlsConfig(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	srv := httpServer(t.Context(), s.Handler())
	srv.ConnContext = deviceContext
	t.Cleanup(func() { _ = srv.Close() })
	port := freePort(t)
	addr, other := "127.0.0.1:"+port, "127.0.0.2:"+port
	l := &listenSet{ctx: t.Context(), srv: srv, tls: cfg, open: map[string]net.Listener{}, index: map[string]int{}, errc: make(chan error, 1)}
	t.Cleanup(func() {
		l.want = nil
		l.reconcile()
	})
	entry := "GET /guard-entry HTTP/1.1\r\nHost: x\r\n\r\n"
	h1 := func() *tls.Conn {
		t.Helper()
		d := tls.Dialer{Config: &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"http/1.1"}}} //nolint:gosec
		c, err := d.DialContext(t.Context(), "tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c.(*tls.Conn)
	}
	answers := func(c *tls.Conn) bool {
		t.Helper()
		_ = c.SetDeadline(time.Now().Add(2 * time.Second))
		if _, err := c.Write([]byte(entry)); err != nil {
			return false
		}
		buf := make([]byte, 4096)
		n, err := c.Read(buf)
		return err == nil && strings.HasPrefix(string(buf[:n]), "HTTP/1.1 302")
	}
	l.want = []string{addr}
	if errs := l.reconcile(); len(errs) > 0 {
		t.Fatal(errs)
	}
	c1 := h1()
	c2 := dialH2(t, addr, 65535)
	c2.get(1, "/guard-entry")
	c2.wait(t, "h2 entry", 2*time.Second, func() bool { return c2.end[1] })
	for _, step := range []struct {
		name string
		want []string
		live bool
	}{
		{"same set", []string{addr}, true},
		{"another address added", []string{addr, other}, true},
		{"address removed", []string{other}, false},
		{"address back", []string{addr, other}, false},
	} {
		l.want = step.want
		l.reconcile()
		if got := answers(c1); got != step.live {
			t.Fatalf("%s: old h1 connection answers %v, want %v", step.name, got, step.live)
		}
		if !step.live {
			c2.wait(t, step.name+": old h2 connection closed", 2*time.Second, func() bool { return c2.closed })
			continue
		}
		c2.mu.Lock()
		closed := c2.closed
		c2.mu.Unlock()
		if closed {
			t.Fatalf("%s: h2 connection closed", step.name)
		}
	}
	if !answers(h1()) {
		t.Fatal("a new connection after the address came back is not served")
	}
}

func (l *listenSet) trackedConns() int {
	n := 0
	for _, ln := range l.open {
		if t, ok := ln.(*trackedListener); ok {
			t.mu.Lock()
			n += len(t.conns)
			t.mu.Unlock()
		}
	}
	return n
}

func TestRebindKeepsConnectionsItStillAccepts(t *testing.T) {
	s, _ := newGuardServer(t)
	dir := t.TempDir()
	cert, key := filepath.Join(dir, "c"), filepath.Join(dir, "k")
	if err := tlsutil.GenerateSelfSigned(cert, key, []string{"localhost"}, time.Hour); err != nil {
		t.Fatal(err)
	}
	cfg, err := tlsConfig(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	srv := httpServer(t.Context(), s.Handler())
	srv.ConnContext = deviceContext
	t.Cleanup(func() { _ = srv.Close() })
	port := freePort(t)
	addr := "127.0.0.1:" + port
	l := &listenSet{ctx: t.Context(), srv: srv, tls: cfg, open: map[string]net.Listener{}, index: map[string]int{}, errc: make(chan error, 1)}
	t.Cleanup(func() {
		l.want = nil
		l.reconcile()
	})
	entry := "GET /guard-entry HTTP/1.1\r\nHost: x\r\n\r\n"
	answers := func(c *tls.Conn) bool {
		t.Helper()
		_ = c.SetDeadline(time.Now().Add(2 * time.Second))
		if _, err := c.Write([]byte(entry)); err != nil {
			return false
		}
		buf := make([]byte, 4096)
		n, err := c.Read(buf)
		return err == nil && strings.HasPrefix(string(buf[:n]), "HTTP/1.1 302")
	}
	l.want = []string{":" + port}
	if errs := l.reconcile(); len(errs) > 0 {
		t.Fatal(errs)
	}
	d := tls.Dialer{Config: &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"http/1.1"}}} //nolint:gosec
	nc, err := d.DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = nc.Close() })
	c1 := nc.(*tls.Conn)
	c2 := dialH2(t, addr, 65535)
	c2.get(1, "/guard-entry")
	c2.wait(t, "h2 entry", 2*time.Second, func() bool { return c2.end[1] })
	stream := uint32(3)
	for _, step := range []struct {
		name string
		want []string
		live bool
	}{
		{"both to ipv4", []string{"0.0.0.0:" + port}, true},
		{"ipv4 again", []string{"0.0.0.0:" + port}, true},
		{"ipv4 to one address", []string{addr}, true},
		{"back to both", []string{":" + port}, true},
		{"both to another address", []string{"127.0.0.2:" + port}, false},
		{"back to both after the drop", []string{":" + port}, false},
	} {
		l.want = step.want
		if errs := l.reconcile(); len(errs) > 0 {
			t.Fatalf("%s: %v", step.name, errs)
		}
		if got := answers(c1); got != step.live {
			t.Fatalf("%s: h1 connection answers %v, want %v", step.name, got, step.live)
		}
		if step.live {
			c2.get(stream, "/guard-entry")
			id := stream
			c2.wait(t, step.name+": h2 connection answers", 2*time.Second, func() bool { return c2.end[id] })
			stream += 2
		} else {
			c2.wait(t, step.name+": h2 connection closed", 2*time.Second, func() bool { return c2.closed })
		}
		want := 0
		if step.live {
			want = 2
		}
		if got := l.trackedConns(); got != want {
			t.Fatalf("%s: listeners track %d connections, want %d", step.name, got, want)
		}
		for a, ln := range l.open {
			if !slices.Contains(l.want, a) {
				t.Fatalf("%s: still listening on %s", step.name, a)
			}
			if tl, ok := ln.(*trackedListener); !ok || tl.bind != parseBind(a) {
				t.Fatalf("%s: listener %s is not tracked with its bind", step.name, a)
			}
		}
	}
}

func TestBindAccepts(t *testing.T) {
	conn := func(local string) net.Conn {
		return fakeLocal{addr: net.TCPAddrFromAddrPort(netip.MustParseAddrPort(local))}
	}
	for _, tc := range []struct {
		bind, local string
		want        bool
	}{
		{":443", "192.0.2.1:443", true},
		{":443", "[2001:db8::1]:443", true},
		{":443", "192.0.2.1:444", false},
		{"0.0.0.0:443", "192.0.2.1:443", true},
		{"0.0.0.0:443", "[::ffff:192.0.2.1]:443", true},
		{"0.0.0.0:443", "[2001:db8::1]:443", false},
		{"[::]:443", "[2001:db8::1]:443", true},
		{"[::]:443", "[::ffff:192.0.2.1]:443", false},
		{"192.0.2.1:443", "[::ffff:192.0.2.1]:443", true},
		{"192.0.2.1:443", "192.0.2.2:443", false},
		{"0.0.0.0:443@eth0", "192.0.2.1:443", false},
	} {
		if got := parseBind(tc.bind).accepts(conn(tc.local)); got != tc.want {
			t.Errorf("%s accepts %s = %v, want %v", tc.bind, tc.local, got, tc.want)
		}
	}
}

type fakeLocal struct {
	net.Conn
	addr net.Addr
}

func (f fakeLocal) LocalAddr() net.Addr { return f.addr }
