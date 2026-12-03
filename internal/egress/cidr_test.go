package egress

import (
	"net/netip"
	"testing"
)

func TestPolicyCIDRs(t *testing.T) {
	for _, c := range []struct {
		cidr  string
		valid bool
		v4    bool
		in    []string
		out   []string
	}{
		{"10.1.0.0/16", true, true, []string{"10.1.2.3"}, []string{"10.2.0.1", "fd00::1"}},
		{"203.0.113.7", true, true, []string{"203.0.113.7"}, []string{"203.0.113.8"}},
		{"2001:db8::/32", true, false, []string{"2001:db8::1"}, []string{"2001:db9::1", "10.0.0.1"}},
		{"2001:db8::5", true, false, []string{"2001:db8::5"}, []string{"2001:db8::6"}},
		{"example.com", false, false, nil, []string{"10.0.0.1"}},
		{"10.0.0.0/33", false, false, nil, []string{"10.0.0.1"}},
	} {
		in := OutboundPolicyInput{Mode: ModeReport, CIDRs: []string{" " + c.cidr + " "}}
		if err := in.normalize(); (err == nil) != c.valid {
			t.Fatalf("%s: normalize %v", c.cidr, err)
		}
		p, ok := cidrPrefix(c.cidr)
		if ok != c.valid || ok && p.Addr().Is4() != c.v4 {
			t.Fatalf("%s: prefix %v %v", c.cidr, p, ok)
		}
		pol := OutboundPolicy{Mode: ModeReport, CIDRs: []string{c.cidr}}
		for _, ip := range c.in {
			if !pol.allows("", netip.MustParseAddr(ip)) {
				t.Errorf("%s does not allow %s", c.cidr, ip)
			}
		}
		for _, ip := range c.out {
			if pol.allows("", netip.MustParseAddr(ip)) {
				t.Errorf("%s allows %s", c.cidr, ip)
			}
		}
	}
}
