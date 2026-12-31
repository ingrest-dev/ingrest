package compose

import (
	"maps"
	"net/netip"
	"slices"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/ingrest-dev/ingrest/internal/hostres"
)

type NetworkSubnet struct{ Network, Subnet string }

func PublicSubnets(p *types.Project) []NetworkSubnet {
	var out []NetworkSubnet
	for _, name := range slices.Sorted(maps.Keys(p.Networks)) {
		for _, pool := range p.Networks[name].Ipam.Config {
			if pool == nil {
				continue
			}
			for _, s := range []string{pool.Subnet, pool.IPRange} {
				if prefix, err := netip.ParsePrefix(s); err == nil && !hostres.PrivateNet(prefix) {
					out = append(out, NetworkSubnet{Network: name, Subnet: s})
				}
			}
		}
	}
	return out
}
