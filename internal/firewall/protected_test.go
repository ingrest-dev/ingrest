package firewall

import (
	"context"
	"net/netip"
	"strings"
	"testing"
)

func TestProtectedAddressWithAZoneLoads(t *testing.T) {
	nft := &fakeNFT{}
	s := newService(t, nft)
	s.env.Protected = func(context.Context) []netip.Addr {
		return []netip.Addr{netip.MustParseAddr("fe80::1%eth0"), netip.MustParseAddr("198.51.100.7")}
	}
	cfg := Config{Enabled: true, Policy: "accept", Rules: []Rule{{Action: "only", Protocol: "tcp", Ports: "8022", Sources: []string{"203.0.113.0/24"}}}}
	if _, err := s.Apply(t.Context(), cfg, false); err != nil {
		t.Fatal(err)
	}
	if got := nft.script(); strings.Contains(got, "%") || !strings.Contains(got, "fe80::1") {
		t.Fatalf("protected addresses in the ruleset:\n%s", got)
	}
}

func TestProtectedZonedCallerKeepsAccess(t *testing.T) {
	s := newService(t, &fakeNFT{})
	s.env.Protected = func(context.Context) []netip.Addr {
		return []netip.Addr{netip.MustParseAddr("fe80::1%eth0")}
	}
	cfg := Config{Enabled: true, Policy: "accept", Rules: []Rule{{Action: "only", Protocol: "tcp", Ports: "8022", Sources: []string{"203.0.113.0/24"}}}}
	if err := normalize(&cfg); err != nil {
		t.Fatal(err)
	}
	me := Caller{IP: netip.MustParseAddr("fe80::1%eth0"), Ports: []int{8022}}
	if err := s.CheckAccess(t.Context(), cfg, me); err != nil {
		t.Fatalf("protected caller with a zone refused: %v", err)
	}
	other := Caller{IP: netip.MustParseAddr("fe80::2%eth0"), Ports: []int{8022}}
	if err := s.CheckAccess(t.Context(), cfg, other); err == nil {
		t.Fatal("unprotected caller let in")
	}
}
