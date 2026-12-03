package server

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/httpx"
)

func serveRaw(t *testing.T, h http.Handler) string {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := httpServer(t.Context(), h)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return ln.Addr().String()
}

func rawExchange(t *testing.T, addr, req string, wait time.Duration) (string, error) {
	t.Helper()
	c, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if _, err := c.Write([]byte(req)); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(wait))
	var out strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := c.Read(buf)
		out.Write(buf[:n])
		if err != nil {
			return out.String(), err
		}
	}
}

func closedSilently(t *testing.T, addr, req string) {
	t.Helper()
	got, err := rawExchange(t, addr, req, 5*time.Second)
	if got != "" || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("%q: answered %q (%v)", req, got, err)
	}
}

func TestStalledBodiesNeverHoldTheConnection(t *testing.T) {
	defer func(b, u time.Duration) { bodyTimeout, uploadTimeout = b, u }(bodyTimeout, uploadTimeout)
	bodyTimeout, uploadTimeout = 300*time.Millisecond, time.Minute
	s, _ := newGuardServer(t)
	s.MountPublic("/hooks/git/*", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusAccepted) }))
	main := serveRaw(t, s.Handler())
	pub := serveRaw(t, s.PublicHandler())
	_, port, _ := net.SplitHostPort(pub)
	n, _ := strconv.Atoi(port)
	entry := "Cookie: " + EntryCookie + "=" + s.entryToken() + "\r\n"
	stalled := func(method, path, extra string) string {
		return method + " " + path + " HTTP/1.1\r\nHost: x\r\n" + extra + "Content-Type: application/json\r\nContent-Length: 1000\r\n\r\n{"
	}
	upgrade := "Connection: Upgrade\r\nUpgrade: websocket\r\n"
	for _, step := range []struct {
		name  string
		setup func()
		addr  string
		req   string
		want  string
	}{
		{"upgrade header on an unknown path", nil, main, stalled("POST", "/x", upgrade), ""},
		{"upgrade header on a body reader", nil, main, stalled("POST", "/guard-raw", entry+upgrade), "HTTP/1.1 408"},
		{"upload before sign-in", nil, main, stalled("POST", uploadsPrefix, entry), "HTTP/1.1 "},
		{"outside the panel sources", func() {
			s.SetAllow(httpx.NewPrefixSet(prefixes(t, "198.51.100.0/24")))
		}, main, stalled("POST", "/guard-raw", entry), ""},
		{"rate limited without the entry cookie", func() {
			s.SetAllow(nil)
			s.limiter = newIPLimiter(0.0001, 1)
			s.limiter.Allow(netip.MustParseAddr("127.0.0.1"))
		}, main, stalled("POST", "/x", ""), ""},
		{"rate limited with the entry cookie", nil, main, stalled("POST", "/", entry), "HTTP/1.1 429"},
		{"public port, upgrade header", func() {
			s.pub.on.Store(true)
			s.pub.port.Store(int64(n))
		}, pub, stalled("POST", "/x", upgrade), ""},
		{"public port, rate limited", func() {
			s.pub.limiter = newIPLimiter(0.0001, 1)
			s.pub.limiter.Allow(netip.MustParseAddr("127.0.0.1"))
		}, pub, stalled("POST", "/hooks/git/app1", ""), "HTTP/1.1 429"},
	} {
		if step.setup != nil {
			step.setup()
		}
		start := time.Now()
		got, err := rawExchange(t, step.addr, step.req, 5*time.Second)
		if errors.Is(err, os.ErrDeadlineExceeded) || time.Since(start) > 3*time.Second {
			t.Fatalf("%s: connection held for %s, got %q", step.name, time.Since(start), got)
		}
		if !strings.HasPrefix(got, step.want) || step.want == "" && got != "" {
			t.Fatalf("%s: got %q, want %q", step.name, got, step.want)
		}
	}
	keepAlive := "GET / HTTP/1.1\r\nHost: x\r\n" + entry + "\r\n"
	got, _ := rawExchange(t, main, keepAlive+keepAlive, time.Second)
	if strings.Count(got, "HTTP/1.1 429") != 2 {
		t.Fatalf("pipelined requests over the limit: %q", got)
	}
}

func TestServersHideOptionsStar(t *testing.T) {
	s, _ := newGuardServer(t)
	for name, h := range map[string]http.Handler{"main": s.Handler(), "public": s.PublicHandler()} {
		t.Run(name, func(t *testing.T) {
			addr := serveRaw(t, h)
			for _, req := range []string{
				"OPTIONS * HTTP/1.1\r\nHost: x\r\n\r\n",
				"OPTIONS / HTTP/1.1\r\nHost: x\r\n\r\n",
				"GET /x HTTP/1.1\r\nHost: x\r\n\r\n",
			} {
				closedSilently(t, addr, req)
			}
		})
	}
}
