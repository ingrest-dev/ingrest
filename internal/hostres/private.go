package hostres

import (
	"net/netip"
	"slices"
)

const PrivateRanges = "10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16 or fc00::/7"

var privateNets = []netip.Prefix{
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("fc00::/7"),
}

func PrivateNet(p netip.Prefix) bool {
	return slices.ContainsFunc(privateNets, func(n netip.Prefix) bool { return n.Bits() <= p.Bits() && n.Contains(p.Addr()) })
}
