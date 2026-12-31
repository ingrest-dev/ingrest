package server

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/tlsutil"
)

func TestPendingConnectionsAreCapped(t *testing.T) {
	perAddr, total := maxPendingPerAddr, maxPending
	maxPendingPerAddr, maxPending = 6, 10
	t.Cleanup(func() { maxPendingPerAddr, maxPending = perAddr, total })
	s, a := newGuardServer(t)
	raw, _, err := a.CreateToken(t.Context(), auth.TokenSpec{Name: "t", Scopes: []string{"*"}})
	if err != nil {
		t.Fatal(err)
	}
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
	addr := "127.0.0.1:" + freePort(t)
	l := &listenSet{ctx: t.Context(), srv: srv, tls: cfg, open: map[string]net.Listener{}, index: map[string]int{}, errc: make(chan error, 1), want: []string{addr}}
	l.proxy = func(ip netip.Addr) bool { return ip == netip.MustParseAddr("127.0.0.9") }
	if errs := l.reconcile(); len(errs) > 0 {
		t.Fatal(errs)
	}
	dial := func(from string) *tls.Conn {
		t.Helper()
		d := tls.Dialer{NetDialer: &net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(from)}}, Config: &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"http/1.1"}}} //nolint:gosec
		c, err := d.DialContext(context.Background(), "tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c.(*tls.Conn)
	}
	signIn := func(c *tls.Conn) int {
		t.Helper()
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := c.Write([]byte("GET /api/openapi.json HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer " + raw + "\r\n\r\n")); err != nil {
			return 0
		}
		res, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil {
			return 0
		}
		defer res.Body.Close()
		return res.StatusCode
	}
	open := func(conns []*tls.Conn) int {
		n := 0
		for _, c := range conns {
			_ = c.SetReadDeadline(time.Now().Add(30 * time.Millisecond))
			if _, err := c.Read(make([]byte, 1)); errors.Is(err, os.ErrDeadlineExceeded) {
				n++
			}
		}
		return n
	}
	working := dial("127.0.0.1")
	if code := signIn(working); code != http.StatusOK {
		t.Fatalf("signed-in connection: %d", code)
	}
	idle := func(from string, n int) []*tls.Conn {
		var out []*tls.Conn
		for range n {
			out = append(out, dial(from))
		}
		return out
	}
	one := idle("127.0.0.1", 20)
	if n := open(one); n != 6 {
		t.Fatalf("one address keeps %d idle connections, want 6", n)
	}
	proxied := idle("127.0.0.9", 9)
	if n := open(proxied); n != 9 {
		t.Fatalf("a trusted proxy keeps %d connections, want 9", n)
	}
	many := idle("127.0.0.2", 5)
	many = append(many, idle("127.0.0.3", 5)...)
	if n := open(one) + open(proxied) + open(many); n != 10 {
		t.Fatalf("%d idle connections in total, want 10", n)
	}
	if code := signIn(dial("127.0.0.1")); code != http.StatusOK {
		t.Fatalf("a new connection while the port is full: %d", code)
	}
	tl := l.open[addr].(*trackedListener)
	tl.mu.Lock()
	kept := 0
	for c := range tl.conns {
		if c.signedIn.Load() {
			kept++
		}
	}
	tl.mu.Unlock()
	if kept != 2 {
		t.Fatalf("%d signed-in connections kept, want 2", kept)
	}
}
