package app

import (
	"net"
	"testing"
)

func TestRequestHost(t *testing.T) {
	for in, want := range map[string]string{
		"panel.test":       "panel.test",
		"panel.test:8443":  "panel.test",
		"192.0.2.1":        "192.0.2.1",
		"192.0.2.1:8443":   "192.0.2.1",
		"[2001:db8::1]":    "2001:db8::1",
		"[2001:db8::1]:80": "2001:db8::1",
	} {
		got := requestHost(in)
		if got != want {
			t.Fatalf("%q: %q, want %q", in, got, want)
		}
		if url := net.JoinHostPort(got, "8443"); url[0] == '[' && url[1] == '[' {
			t.Fatalf("%q: doubled brackets in %q", in, url)
		}
	}
}
