package hostres

import (
	"net/netip"
	"testing"
)

func TestPublicAddr(t *testing.T) {
	for addr, want := range map[string]bool{
		"8.8.8.8": true, "2606:4700::1": true, "127.0.0.1": false, "10.0.0.1": false, "192.168.1.1": false, "172.16.0.1": false,
		"169.254.169.254": false, "100.64.0.1": false, "0.0.0.0": false, "::1": false, "fe80::1": false, "fd00::1": false, "::ffff:127.0.0.1": false,
		"::ffff:10.0.0.1": false, "64:ff9b::a00:1": false, "64:ff9b::808:808": true, "64:ff9b::7f00:1": false, "2002:a00:1::": false, "224.0.0.1": false, "255.255.255.255": false,
		"0.1.2.3": false, "::127.0.0.1": false, "::ffff:0:7f00:1": false, "fec0::1": false, "64:ff9b:1::1": false, "2001::1": false, "192.88.99.1": false,
	} {
		if got := PublicAddr(netip.MustParseAddr(addr)); got != want {
			t.Errorf("PublicAddr(%s) = %v", addr, got)
		}
	}
}
