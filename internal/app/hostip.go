package app

import (
	"net/netip"

	"github.com/ingrest-dev/ingrest/internal/hostres"
	"github.com/ingrest-dev/ingrest/internal/mesh"
)

func hostIPs() []netip.Addr {
	var out []netip.Addr
	for _, a := range hostres.GlobalAddrs(mesh.ValidName) {
		out = append(out, a.Addr)
	}
	return out
}

func primaryIP() string {
	for _, a := range hostIPs() {
		if a.Is4() {
			return a.String()
		}
	}
	return ""
}
