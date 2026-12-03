package server

import (
	"crypto/tls"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/tlsutil"
)

func TestSlowBodyTLS(t *testing.T) {
	bodyTimeout = 300 * time.Millisecond
	t.Cleanup(func() { bodyTimeout = time.Minute })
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
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(newTLSListener(ln, cfg)) }()
	defer srv.Close()
	d := tls.Dialer{Config: &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"http/1.1"}}}
	c, err := d.DialContext(t.Context(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	req := "POST /guard-raw HTTP/1.1\r\nHost: x\r\nCookie: " + EntryCookie + "=" + s.entryToken() + "\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{"
	if _, err := c.Write([]byte(req)); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	start := time.Now()
	buf := make([]byte, 512)
	n, err := c.Read(buf)
	if !strings.Contains(string(buf[:n]), " 408 ") || time.Since(start) > 2*time.Second {
		t.Fatalf("no answer to a stalled body after %v: %v", time.Since(start), err)
	}
}
