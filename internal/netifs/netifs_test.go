package netifs

import (
	"net/netip"
	"slices"
	"testing"
)

func TestListHost(t *testing.T) {
	list := List()
	lo, ok := Find(list, "lo")
	if !ok || lo.Kind != KindLoopback {
		t.Fatalf("lo = %+v, %v", lo, ok)
	}
	if !slices.Contains(lo.Addresses, HostAddress{Address: "127.0.0.1", Family: FamilyIPv4}) {
		t.Fatalf("lo addresses = %+v", lo.Addresses)
	}
	if list[len(list)-1].Kind != KindLoopback {
		t.Fatalf("loopback is not last: %+v", list)
	}
	for _, h := range list {
		if containerLink(h.Name) {
			t.Errorf("container link %s listed", h.Name)
		}
		for _, a := range h.Addresses {
			ip := netip.MustParseAddr(a.Address)
			if ip.IsLinkLocalUnicast() || ip.Is4In6() || ip.Is6() != (a.Family == FamilyIPv6) {
				t.Errorf("%s: bad address %+v", h.Name, a)
			}
		}
	}
}

func TestContainerLink(t *testing.T) {
	for name, want := range map[string]bool{
		"lo": false, "eth0": false, "tailscale0": false, "docker0": true, "br-1a2b": true, "veth12": true, "podman0": true, "cni0": true, "docker_gwbridge": true, "wg0": false, "virbr0": false, "lxcbr0": false, "flannel.1": false,
	} {
		if containerLink(name) != want {
			t.Errorf("containerLink(%s) = %v", name, !want)
		}
	}
}

func TestMeshKind(t *testing.T) {
	for name, want := range map[string]string{"tailscale0": KindTailscale, "wt0": KindNetBird, "wg0": KindWireGuard, "wgmesh": KindWireGuard, "wg-home": KindWireGuard} {
		if !MeshName(name) || MeshKind(name) != want {
			t.Errorf("%s: mesh %v kind %s", name, MeshName(name), MeshKind(name))
		}
	}
	for _, name := range []string{"eth0", "wt", "tailscale1234567", "lo", "docker0", "wg0;rm"} {
		if MeshName(name) {
			t.Errorf("%s is not a mesh name", name)
		}
	}
}

func TestSortAndOwner(t *testing.T) {
	list := []HostInterface{
		{Name: "lo", Kind: KindLoopback, Addresses: []HostAddress{{Address: "127.0.0.1", Family: FamilyIPv4}}},
		{Name: "br0", Kind: KindVirtual},
		{Name: "tailscale0", Kind: KindTailscale, Addresses: []HostAddress{{Address: "100.64.0.2", Family: FamilyIPv4}}},
		{Name: "eth0", Kind: KindPhysical, Addresses: []HostAddress{{Address: "2001:db8::1", Family: FamilyIPv6}}},
	}
	Sort(list)
	var names []string
	for _, h := range list {
		names = append(names, h.Name)
	}
	if !slices.Equal(names, []string{"eth0", "tailscale0", "br0", "lo"}) {
		t.Fatalf("order = %v", names)
	}
	if got := Owner(list, netip.MustParseAddr("::ffff:100.64.0.2")); got != "tailscale0" {
		t.Fatalf("owner = %q", got)
	}
	if got := Owner(list, netip.MustParseAddr("192.0.2.1")); got != "" {
		t.Fatalf("owner of a foreign address = %q", got)
	}
}
