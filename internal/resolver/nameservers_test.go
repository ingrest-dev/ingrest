package resolver

import (
	"net/netip"
	"slices"
	"testing"
)

func TestNameservers(t *testing.T) {
	got := Nameservers([]byte("# c\nnameserver 1.1.1.1\nsearch lan\nnameserver ::1\nnameserver fe80::1%eth0\nnameserver ::ffff:9.9.9.9\nnameserver bogus\nnameserver\n"))
	want := []netip.Addr{netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("::1"), netip.MustParseAddr("fe80::1%eth0"), netip.MustParseAddr("9.9.9.9")}
	if !slices.Equal(got, want) {
		t.Fatalf("%v, want %v", got, want)
	}
}
