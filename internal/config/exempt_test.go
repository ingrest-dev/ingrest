package config

import (
	"net/netip"
	"strings"
	"testing"
)

func TestRateLimitExempt(t *testing.T) {
	for _, c := range []struct {
		entry   string
		proxies []string
		ok      bool
	}{
		{"192.168.1.241", nil, true},
		{"fd00::5", nil, true},
		{"::ffff:192.168.1.241", nil, true},
		{"10.0.0.5", []string{"10.0.1.0/24"}, true},
		{"10.0.0.5", []string{"10.0.0.0/24"}, false},
		{"127.0.0.1", nil, false},
		{"::1", nil, false},
		{"10.1.0.0/16", nil, false},
		{"fd00::/64", nil, false},
		{"8.8.8.8", nil, false},
		{"2001:db8::1", nil, false},
		{"fe80::1%eth0", nil, false},
		{"not an address", nil, false},
	} {
		cfg := &Config{TrustedProxies: c.proxies, Dev: Dev{RateLimitExempt: []string{c.entry}}}
		err := cfg.Validate()
		bad := err != nil && strings.Contains(err.Error(), "dev.rate_limit_exempt")
		if bad == c.ok {
			t.Fatalf("%q with proxies %v: ok %v, got %v", c.entry, c.proxies, c.ok, err)
		}
	}
	d := Dev{RateLimitExempt: []string{"192.168.1.241", "fd00::5"}}
	for addr, want := range map[string]bool{
		"192.168.1.241":        true,
		"::ffff:192.168.1.241": true,
		"192.168.1.242":        false,
		"fd00::5":              true,
		"fd00::6":              false,
		"203.0.113.9":          false,
	} {
		if got := d.RateExempt(netip.MustParseAddr(addr)); got != want {
			t.Fatalf("%s: %v", addr, got)
		}
	}
	if (Dev{}).RateExempt(netip.MustParseAddr("192.168.1.241")) || d.RateExempt(netip.Addr{}) {
		t.Fatal("empty list or invalid address must not be exempt")
	}
}
