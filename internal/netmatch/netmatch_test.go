package netmatch

import (
	"net/netip"
	"testing"
)

const listID = "0193c7a0-5b1e-7c2d-8e3f-4a5b6c7d8e9f"

func TestNormalize(t *testing.T) {
	for in, want := range map[string]string{
		" 192.0.2.7 ":      "192.0.2.7",
		"192.0.2.7/32":     "192.0.2.7",
		"192.0.2.9/24":     "192.0.2.0/24",
		"::ffff:192.0.2.1": "192.0.2.1",
		"2001:db8::1/48":   "2001:db8::/48",
		"@country:xa":      "@country:XA",
		"@ASN:AS64500":     "@asn:64500",
		"@list:" + listID:  "@list:" + listID,
		"@list:0193C7A0-5B1E-7C2D-8E3F-4A5B6C7D8E9F":   "@list:" + listID,
		"@list:{0193c7a0-5b1e-7c2d-8e3f-4a5b6c7d8e9f}": "@list:" + listID,
		"@list:urn:uuid:" + listID:                     "@list:" + listID,
	} {
		if got, err := Normalize(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for _, in := range []string{"", "@country:XAB", "@asn:0", "@asn:x", "@list:trusted", "192.0.2.0/33", "::ffff:192.0.2.0/120", "fe80::1%eth0", "host"} {
		if got, err := Normalize(in); err == nil {
			t.Errorf("%q accepted as %q", in, got)
		}
	}
}

func TestMatch(t *testing.T) {
	r := Resolver{
		Lookup: func(a netip.Addr) (string, uint32) {
			if netip.MustParsePrefix("198.51.100.0/24").Contains(a) {
				return "xa", 64500
			}
			return "", 0
		},
		List: func(id string) []netip.Prefix {
			if id == listID {
				return []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}
			}
			return nil
		},
	}
	upper, err := Normalize("@list:0193C7A0-5B1E-7C2D-8E3F-4A5B6C7D8E9F")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		entries []string
		ip      string
		r       Resolver
		want    bool
	}{
		{[]string{"192.0.2.7"}, "192.0.2.7", r, true},
		{[]string{"192.0.2.7"}, "::ffff:192.0.2.7", r, true},
		{[]string{"192.0.2.0/24"}, "192.0.2.200", r, true},
		{[]string{"192.0.2.0/24"}, "192.0.3.1", r, false},
		{[]string{"@country:XA"}, "198.51.100.1", r, true},
		{[]string{"@country:XB"}, "198.51.100.1", r, false},
		{[]string{"@asn:64500"}, "198.51.100.1", r, true},
		{[]string{"@asn:64500"}, "192.0.2.1", r, false},
		{[]string{upper}, "203.0.113.5", r, true},
		{[]string{"@list:" + listID}, "198.51.100.1", r, false},
		{[]string{"@country:XA", "@asn:64500", "@list:" + listID}, "198.51.100.1", Resolver{}, false},
		{nil, "192.0.2.1", r, false},
	} {
		if got := Match(c.entries, netip.MustParseAddr(c.ip), c.r); got != c.want {
			t.Errorf("%q from %s: %v", c.entries, c.ip, got)
		}
	}
}
