package api

import (
	"net/netip"
	"testing"
	"time"
)

func TestRefusalRowsAreBounded(t *testing.T) {
	r := newRefusals()
	now := time.Now()
	one := netip.MustParseAddr("203.0.113.7")
	rows, skipped := 0, 0
	for i := range 24 * 60 * 60 * 2 {
		if n, ok := r.record(one, now.Add(time.Duration(i)*500*time.Millisecond)); ok {
			rows++
			skipped += n
		}
	}
	if rows < 1440 || rows > 1460 {
		t.Fatalf("a day of refusals from one address left %d rows", rows)
	}
	if missing := 24*60*60*2 - rows - skipped; missing > 120 {
		t.Fatalf("%d refusals are neither recorded nor counted", missing)
	}

	r = newRefusals()
	rows = 0
	ip := netip.MustParseAddr("2001:db8::")
	for i := range 20000 {
		b := ip.As16()
		b[5], b[6] = byte(i>>8), byte(i)
		if _, ok := r.record(netip.AddrFrom16(b), now); ok {
			rows++
		}
	}
	if rows != refusalTotalBurst {
		t.Fatalf("%d rows from many addresses at once, want %d", rows, refusalTotalBurst)
	}
	if len(r.addrs) > refusalAddrs {
		t.Fatalf("%d addresses kept", len(r.addrs))
	}
	if _, ok := r.record(one, now.Add(time.Minute)); !ok {
		t.Fatal("a new address is not recorded after the burst")
	}
}
