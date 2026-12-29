package hostres

import (
	"net/netip"
	"testing"
)

func TestPrivateNet(t *testing.T) {
	for s, want := range map[string]bool{
		"10.0.0.0/8": true, "10.9.8.0/24": true, "172.16.0.0/12": true, "172.31.255.0/24": true, "192.168.1.128/25": true, "fc00::/7": true, "fd00:1::/64": true, "192.168.1.7/32": true,
		"0.0.0.0/0": false, "10.0.0.0/7": false, "172.32.0.0/16": false, "192.0.2.0/24": false, "203.0.113.0/24": false, "100.64.0.0/10": false,
		"::/0": false, "2001:db8::/64": false, "fe80::/64": false, "::ffff:10.0.0.0/104": false,
	} {
		if got := PrivateNet(netip.MustParsePrefix(s)); got != want {
			t.Errorf("%s: %v, want %v", s, got, want)
		}
	}
}
