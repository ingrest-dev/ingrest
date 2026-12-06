package netifstest

import (
	"net/netip"

	"github.com/ingrest-dev/ingrest/internal/netifs"
)

func Iface(name string, up bool, addrs ...string) netifs.HostInterface {
	kind := netifs.KindPhysical
	switch {
	case name == "lo":
		kind = netifs.KindLoopback
	case netifs.MeshName(name):
		kind = netifs.MeshKind(name)
	}
	h := netifs.HostInterface{Name: name, Kind: kind, Up: up, Addresses: []netifs.HostAddress{}}
	for _, a := range addrs {
		fam := netifs.FamilyIPv4
		if netip.MustParseAddr(a).Is6() {
			fam = netifs.FamilyIPv6
		}
		h.Addresses = append(h.Addresses, netifs.HostAddress{Address: a, Family: fam})
	}
	return h
}

func Source(list ...netifs.HostInterface) netifs.Source {
	return func(...string) []netifs.HostInterface { return list }
}
