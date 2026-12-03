package hostres

import (
	"net/netip"
	"slices"
	"testing"
)

func TestVirtualIface(t *testing.T) {
	for name, want := range map[string]bool{"lo": true, "docker0": true, "br-0a1b": true, "veth12": true, "lxcbr0": true, "cali9": true, "eth0": false, "ens18": false, "wg0": false} {
		if VirtualIface(name) != want {
			t.Errorf("%s: want %v", name, want)
		}
	}
}

func TestGlobalAddrs(t *testing.T) {
	all := GlobalAddrs(nil)
	for _, a := range all {
		if VirtualIface(a.Iface) || !a.Addr.IsGlobalUnicast() || a.Addr.Is4In6() {
			t.Errorf("unexpected %+v", a)
		}
	}
	if got := GlobalAddrs(func(string) bool { return true }); len(got) != 0 {
		t.Fatalf("skip all kept %v", got)
	}
}

func TestParseRoutes(t *testing.T) {
	table := "Iface\tDestination\tGateway\tFlags\tRefCnt\tUse\tMetric\tMask\tMTU\tWindow\tIRTT\n" +
		"eth0\t00000000\t0101A8C0\t0003\t0\t0\t0\t00000000\t0\t0\t0\n" +
		"eth0\t0001A8C0\t00000000\t0001\t0\t0\t0\t00FFFFFF\t0\t0\t0\n" +
		"wg0\t0000080A\t00000000\t0001\t0\t0\t0\t0000FFFF\t0\t0\t0\n" +
		"br-ed20\t000010AC\t00000000\t0001\t0\t0\t0\t00FFFFFF\t0\t0\t0\n"
	got := parseRoutes(table)
	want := []netip.Prefix{netip.MustParsePrefix("192.168.1.0/24"), netip.MustParsePrefix("10.8.0.0/16")}
	if !slices.Equal(got, want) {
		t.Fatalf("routes %v, want %v", got, want)
	}
}

func TestParseRoutes6(t *testing.T) {
	table := "00000000000000000000000000000000 00 00000000000000000000000000000000 00 fe800000000000000000000000000001 00000400 00000001 00000000 00000003 eth0\n" +
		"fd123400000000000000000000000000 40 00000000000000000000000000000000 00 00000000000000000000000000000000 00000100 00000001 00000000 00000001 wg0\n" +
		"fe800000000000000000000000000000 40 00000000000000000000000000000000 00 00000000000000000000000000000000 00000100 00000001 00000000 00000001 eth0\n" +
		"fdaa0000000000000000000000000000 40 00000000000000000000000000000000 00 00000000000000000000000000000000 00000100 00000001 00000000 00000001 br-ed20\n" +
		"ff000000000000000000000000000000 08 00000000000000000000000000000000 00 00000000000000000000000000000000 00000100 00000001 00000000 00000001 eth0\n"
	got := parseRoutes6(table)
	want := []netip.Prefix{netip.MustParsePrefix("fd12:3400::/64")}
	if !slices.Equal(got, want) {
		t.Fatalf("routes %v, want %v", got, want)
	}
}

func TestHostNetworksCoverGlobalAddrs(t *testing.T) {
	addrs := GlobalAddrs(nil)
	if len(addrs) == 0 {
		t.Skip("no global address on this host")
	}
	nets := HostNetworks()
	for _, a := range addrs {
		if !slices.ContainsFunc(nets, func(p netip.Prefix) bool { return p.Contains(a.Addr) && p == p.Masked() }) {
			t.Errorf("%s on %s is in no host network: %v", a.Addr, a.Iface, nets)
		}
	}
}
