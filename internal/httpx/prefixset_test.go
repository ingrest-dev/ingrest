package httpx

import (
	"math/rand/v2"
	"net/netip"
	"testing"
)

func TestPrefixSetMatchesALinearScan(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	addr := func() netip.Addr {
		if r.IntN(2) == 0 {
			return netip.AddrFrom4([4]byte{byte(r.IntN(4)), byte(r.IntN(256)), byte(r.IntN(256)), byte(r.IntN(256))})
		}
		var b [16]byte
		b[0], b[1], b[15] = 0x20, byte(r.IntN(3)), byte(r.IntN(256))
		return netip.AddrFrom16(b)
	}
	for round := range 300 {
		var list []netip.Prefix
		for range r.IntN(12) {
			a := addr()
			list = append(list, netip.PrefixFrom(a, r.IntN(a.BitLen()+1)).Masked())
		}
		if round%7 == 0 {
			list = append(list, netip.MustParsePrefix("::ffff:1.2.3.0/120"))
		}
		set := NewPrefixSet(list)
		for range 200 {
			ip := addr()
			if got, want := set.Contains(ip), contains(list, ip) || round%7 == 0 && netip.MustParsePrefix("1.2.3.0/24").Contains(ip); got != want {
				t.Fatalf("%v in %v: got %v", ip, list, got)
			}
		}
	}
	var open *PrefixSet
	if !open.Contains(netip.MustParseAddr("192.0.2.1")) {
		t.Fatal("a nil set lets everyone in")
	}
	if NewPrefixSet(nil).Contains(netip.MustParseAddr("192.0.2.1")) {
		t.Fatal("an empty set lets someone in")
	}
	full := NewPrefixSet([]netip.Prefix{netip.MustParsePrefix("0.0.0.0/0")})
	if !full.Contains(netip.MustParseAddr("255.255.255.255")) || full.Contains(netip.MustParseAddr("::1")) {
		t.Fatal("families mix")
	}
}
