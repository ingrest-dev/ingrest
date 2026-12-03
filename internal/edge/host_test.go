package edge

import "testing"

func TestHostIPv6(t *testing.T) {
	lo := "00000000000000000000000000000001 01 80 10 80       lo\n"
	link := "fe800000000000000000000000000001 02 40 20 80     eth0\n"
	global := "2a010000000000000000000000000001 02 40 00 80     eth0\n"
	unreachable := "00000000000000000000000000000000 00 00000000000000000000000000000000 00 00000000000000000000000000000000 ffffffff 00000001 00000000 00200200       lo\n"
	def := "00000000000000000000000000000000 00 00000000000000000000000000000000 00 fe800000000000000000000000000001 00000400 00000001 00000000 00000003     eth0\n"
	cases := []struct {
		name          string
		addrs, routes string
		want          bool
	}{
		{"loopback only", lo, unreachable, false},
		{"link-local", lo + link, def, false},
		{"global without route", lo + global, unreachable, false},
		{"global with route", lo + link + global, unreachable + def, true},
	}
	for _, c := range cases {
		if got := hostIPv6(c.addrs, c.routes); got != c.want {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
}
