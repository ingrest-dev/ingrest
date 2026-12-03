package server

import (
	"crypto/tls"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/tlsutil"
)

type h2client struct {
	c      net.Conn
	wmu    sync.Mutex
	mu     sync.Mutex
	rst    map[uint32]bool
	data   map[uint32]int
	end    map[uint32]bool
	closed bool
}

func dialH2(t *testing.T, addr string, window uint32) *h2client {
	t.Helper()
	d := tls.Dialer{Config: &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"h2"}}} //nolint:gosec
	nc, err := d.DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	if p := nc.(*tls.Conn).ConnectionState().NegotiatedProtocol; p != "h2" {
		t.Fatalf("ALPN %q", p)
	}
	t.Cleanup(func() { _ = nc.Close() })
	c := &h2client{c: nc, rst: map[uint32]bool{}, data: map[uint32]int{}, end: map[uint32]bool{}}
	if _, err := nc.Write([]byte("PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	c.frame(0x4, 0, 0, binary.BigEndian.AppendUint32([]byte{0, 4}, window))
	go c.read()
	return c
}

func (c *h2client) frame(typ, flags byte, stream uint32, p []byte) {
	h := []byte{byte(len(p) >> 16), byte(len(p) >> 8), byte(len(p)), typ, flags}
	h = binary.BigEndian.AppendUint32(h, stream)
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_, _ = c.c.Write(append(h, p...))
}

func (c *h2client) get(stream uint32, path string, extra ...string) {
	var b []byte
	fields := append([]string{":method", "GET", ":scheme", "https", ":authority", "x", ":path", path}, extra...)
	for i := 0; i < len(fields); i += 2 {
		b = append(append(append(b, 0, byte(len(fields[i]))), fields[i]...), byte(len(fields[i+1])))
		b = append(b, fields[i+1]...)
	}
	c.frame(0x1, 0x1|0x4, stream, b)
}

func (c *h2client) read() {
	hdr := make([]byte, 9)
	defer func() {
		c.mu.Lock()
		c.closed = true
		c.mu.Unlock()
	}()
	for {
		if _, err := io.ReadFull(c.c, hdr); err != nil {
			return
		}
		p := make([]byte, int(hdr[0])<<16|int(hdr[1])<<8|int(hdr[2]))
		if _, err := io.ReadFull(c.c, p); err != nil {
			return
		}
		stream := binary.BigEndian.Uint32(hdr[5:]) & 0x7fffffff
		c.mu.Lock()
		switch typ, flags := hdr[3], hdr[4]; typ {
		case 0x0:
			c.data[stream] += len(p)
			c.end[stream] = c.end[stream] || flags&1 != 0
		case 0x1:
			c.end[stream] = c.end[stream] || flags&1 != 0
		case 0x3:
			c.rst[stream] = true
		case 0x4:
			if flags&1 == 0 {
				go c.frame(0x4, 1, 0, nil)
			}
		case 0x6:
			if flags&1 == 0 {
				go c.frame(0x6, 1, 0, p)
			}
		}
		c.mu.Unlock()
	}
}

func (c *h2client) wait(t *testing.T, what string, d time.Duration, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		c.mu.Lock()
		done := ok()
		c.mu.Unlock()
		if done {
			return
		}
	}
	t.Fatalf("%s: rst %v data %v end %v", what, c.rst, c.data, c.end)
}

func serveTLS(t *testing.T, h http.Handler) string {
	t.Helper()
	dir := t.TempDir()
	cert, key := filepath.Join(dir, "c"), filepath.Join(dir, "k")
	if err := tlsutil.GenerateSelfSigned(cert, key, []string{"localhost"}, time.Hour); err != nil {
		t.Fatal(err)
	}
	cfg, err := tlsConfig(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := httpServer(t.Context(), h)
	go func() { _ = srv.Serve(newTLSListener(ln, cfg)) }()
	t.Cleanup(func() { _ = srv.Close() })
	return ln.Addr().String()
}

func TestStalledReadersFreeTheirStreams(t *testing.T) {
	defer func(d time.Duration) { writeTimeout = d }(writeTimeout)
	writeTimeout = 300 * time.Millisecond
	s, token := publicRig(t)
	s.Mount("/guard-stream", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("a"))
		_ = http.NewResponseController(w).Flush()
		time.Sleep(3 * writeTimeout)
		_, _ = w.Write([]byte("b"))
	}))
	main := serveTLS(t, s.Handler())
	pub := serveTLS(t, s.PublicHandler())

	open := dialH2(t, main, 65535)
	open.get(1, "/guard-stream", "authorization", "Bearer "+token)
	open.wait(t, "a signed-in stream outlives the write timeout", 5*time.Second, func() bool { return open.end[1] })
	if open.rst[1] || open.data[1] != 2 {
		t.Fatalf("signed-in stream: rst %v, %d bytes", open.rst[1], open.data[1])
	}

	h1 := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec
		TLSNextProto:    map[string]func(string, *tls.Conn) http.RoundTripper{},
	}}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+main+"/guard-stream", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := h1.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || string(body) != "ab" || resp.ProtoMajor != 1 {
		t.Fatalf("signed-in stream over %s: %q %v", resp.Proto, body, err)
	}

	stalled := dialH2(t, main, 0)
	stalled.get(1, "/")
	stalled.wait(t, "a denied stream is reset", 2*time.Second, func() bool { return stalled.rst[1] })
	stalled.get(3, "/", "te", "x")
	stalled.wait(t, "a net/http 400 to a reader that never reads", 3*time.Second, func() bool { return stalled.rst[3] })

	_, port, _ := net.SplitHostPort(pub)
	n, _ := strconv.Atoi(port)
	s.pub.on.Store(true)
	s.pub.port.Store(int64(n))
	p := dialH2(t, pub, 0)
	for i := range uint32(20) {
		p.get(2*i+1, "/api/v1/guard-read", "authorization", "Bearer igt_bogus")
	}
	p.wait(t, "refused bearer tokens to a reader that never reads", 3*time.Second, func() bool { return len(p.rst) == 20 })
}
