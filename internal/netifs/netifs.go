package netifs

import (
	"cmp"
	"net"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/hostres"
)

const (
	KindLoopback  = "loopback"
	KindPhysical  = "physical"
	KindVirtual   = "virtual"
	KindTailscale = "tailscale"
	KindNetBird   = "netbird"
	KindWireGuard = "wireguard"

	FamilyIPv4 = "ipv4"
	FamilyIPv6 = "ipv6"
)

type HostInterface struct {
	Name      string        `json:"name"`
	Kind      string        `json:"kind" enum:"loopback,physical,virtual,tailscale,netbird,wireguard" doc:"tailscale, netbird and wireguard are private network interfaces; virtual covers bridges, bonds, VLANs and tunnels"`
	Up        bool          `json:"up"`
	Addresses []HostAddress `json:"addresses" doc:"Addresses without link-local ones"`
}

type HostAddress struct {
	Address string `json:"address"`
	Family  string `json:"family" enum:"ipv4,ipv6"`
}

func (i HostInterface) Mesh() bool {
	return i.Kind == KindTailscale || i.Kind == KindNetBird || i.Kind == KindWireGuard
}

func (i HostInterface) Addrs() []string {
	out := make([]string, 0, len(i.Addresses))
	for _, a := range i.Addresses {
		out = append(out, a.Address)
	}
	return out
}

type Source func(keep ...string) []HostInterface

var meshRe = regexp.MustCompile(`^(tailscale[0-9]{0,6}|wt[0-9]{1,6}|wg[0-9A-Za-z_.-]{0,13})$`)

func MeshName(name string) bool { return meshRe.MatchString(name) }

func MeshKind(name string) string {
	switch {
	case strings.HasPrefix(name, "tailscale"):
		return KindTailscale
	case strings.HasPrefix(name, "wt"):
		return KindNetBird
	default:
		return KindWireGuard
	}
}

func containerLink(name string) bool {
	return name != "lo" && hostres.VirtualIface(name) || strings.HasPrefix(name, "podman")
}

func kindOf(ifc net.Interface) string {
	switch {
	case ifc.Flags&net.FlagLoopback != 0:
		return KindLoopback
	case MeshName(ifc.Name):
		return MeshKind(ifc.Name)
	}
	if _, err := os.Stat("/sys/class/net/" + ifc.Name + "/device"); err == nil {
		return KindPhysical
	}
	return KindVirtual
}

func addressOf(a netip.Addr) HostAddress {
	a = a.Unmap()
	fam := FamilyIPv4
	if a.Is6() {
		fam = FamilyIPv6
	}
	return HostAddress{Address: a.String(), Family: fam}
}

func List(keep ...string) []HostInterface {
	ifs, err := net.Interfaces()
	if err != nil {
		return []HostInterface{}
	}
	out := make([]HostInterface, 0, len(ifs))
	for _, ifc := range ifs {
		if containerLink(ifc.Name) && !slices.Contains(keep, ifc.Name) {
			continue
		}
		h := HostInterface{Name: ifc.Name, Kind: kindOf(ifc), Up: ifc.Flags&net.FlagUp != 0, Addresses: []HostAddress{}}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			p, err := netip.ParsePrefix(a.String())
			if err != nil || p.Addr().IsLinkLocalUnicast() {
				continue
			}
			h.Addresses = append(h.Addresses, addressOf(p.Addr()))
		}
		out = append(out, h)
	}
	Sort(out)
	return out
}

func Sort(list []HostInterface) {
	slices.SortStableFunc(list, func(a, b HostInterface) int {
		return cmp.Compare(rank(a.Kind), rank(b.Kind))
	})
}

func rank(kind string) int {
	switch kind {
	case KindPhysical:
		return 0
	case KindLoopback:
		return 3
	case KindVirtual:
		return 2
	}
	return 1
}

func Find(list []HostInterface, name string) (HostInterface, bool) {
	i := slices.IndexFunc(list, func(h HostInterface) bool { return h.Name == name })
	if i < 0 {
		return HostInterface{}, false
	}
	return list[i], true
}

func Owner(list []HostInterface, addr netip.Addr) string {
	want := addr.Unmap().String()
	for _, h := range list {
		if slices.ContainsFunc(h.Addresses, func(a HostAddress) bool { return a.Address == want }) {
			return h.Name
		}
	}
	return ""
}
