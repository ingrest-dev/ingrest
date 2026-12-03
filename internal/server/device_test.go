package server

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestDeviceOfUnwrapsTheServingChain(t *testing.T) {
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	bound := &deviceConn{Conn: a, dev: "wg0"}
	for name, c := range map[string]net.Conn{
		"plain":       bound,
		"sniff":       &sniffConn{Conn: bound},
		"tls":         tls.Server(&sniffConn{Conn: bound}, &tls.Config{}),
		"unbound":     a,
		"unbound tls": tls.Server(&sniffConn{Conn: a}, &tls.Config{}),
	} {
		want := "wg0"
		if name == "unbound" || name == "unbound tls" {
			want = ""
		}
		ctx := deviceContext(t.Context(), c)
		if got := ListenDevice(ctx); got != want {
			t.Fatalf("%s: device %q, want %q", name, got, want)
		}
	}
	if ListenDevice(WithListenDevice(t.Context(), "")) != "" {
		t.Fatal("an empty device was stored")
	}
}

func TestBoundListenerTellsItsDevice(t *testing.T) {
	ln, err := parseBind("127.0.0.1:0@lo").listen(t.Context())
	if errors.Is(err, syscall.EPERM) {
		t.Skip("SO_BINDTODEVICE needs CAP_NET_RAW here")
	}
	if err != nil {
		t.Fatal(err)
	}
	plain, err := parseBind("127.0.0.1:0").listen(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	seen := make(chan string, 2)
	srv := &http.Server{
		ConnContext: deviceContext,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seen <- ListenDevice(r.Context())
		}),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() { _ = srv.Serve(ln) }()
	go func() { _ = srv.Serve(plain) }()
	t.Cleanup(func() { _ = srv.Close() })
	get := func(addr string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return <-seen
	}
	if got := get(ln.Addr().String()); got != "lo" {
		t.Fatalf("bound listener device %q", got)
	}
	if got := get(plain.Addr().String()); got != "" {
		t.Fatalf("wildcard listener device %q", got)
	}
}

func TestVRFListenerFallsBack(t *testing.T) {
	old := linkKind
	t.Cleanup(func() { linkKind = old })
	for kind, wrapped := range map[string]bool{"": true, "vlan": true, "bridge": true, "vrf": false, "error": false} {
		linkKind = func(string) (string, error) {
			if kind == "error" {
				return "", errors.New("netlink refused")
			}
			return kind, nil
		}
		ln, err := parseBind("127.0.0.1:0@lo").listen(t.Context())
		if errors.Is(err, syscall.EPERM) {
			t.Skip("SO_BINDTODEVICE needs CAP_NET_RAW here")
		}
		if err != nil {
			t.Fatal(err)
		}
		_, ok := ln.(deviceListener)
		ln.Close()
		if ok != wrapped {
			t.Fatalf("kind %q: device listener %v, want %v", kind, ok, wrapped)
		}
	}
}

func TestNetlinkKind(t *testing.T) {
	if got, err := netlinkKind("lo"); got != "" || err != nil {
		t.Fatalf("lo kind %q %v", got, err)
	}
	if _, err := netlinkKind("no-such-if0"); err == nil {
		t.Fatal("a missing link has a kind")
	}
	if os.Getenv("INGREST_VRF_TEST") == "" || os.Getuid() != 0 {
		return
	}
	const name = "ingrest-vrf-t"
	if out, err := exec.CommandContext(t.Context(), "ip", "link", "add", name, "type", "vrf", "table", "1011").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.CommandContext(context.Background(), "ip", "link", "del", name).Run() })
	if got, err := netlinkKind(name); got != "vrf" || err != nil {
		t.Fatalf("vrf kind %q %v", got, err)
	}
	if got, err := netlinkKind("lo"); got != "" || err != nil {
		t.Fatalf("lo kind next to a vrf %q %v", got, err)
	}
}
