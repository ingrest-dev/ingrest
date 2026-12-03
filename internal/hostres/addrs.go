package hostres

import (
	"encoding/binary"
	"encoding/hex"
	"math/bits"
	"net"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
)

type IfaceAddr struct {
	Iface string
	Addr  netip.Addr
}

var virtualIfaces = []string{"lo", "docker", "br-", "veth", "cni", "virbr", "lxc", "flannel", "cali"}

func VirtualIface(name string) bool {
	return slices.ContainsFunc(virtualIfaces, func(p string) bool { return strings.HasPrefix(name, p) })
}

type ifacePrefix struct {
	iface  string
	prefix netip.Prefix
}

func globalPrefixes(skip func(iface string) bool) []ifacePrefix {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []ifacePrefix
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 || VirtualIface(iface.Name) || skip != nil && skip(iface.Name) {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().Unmap().IsGlobalUnicast() {
				out = append(out, ifacePrefix{iface: iface.Name, prefix: p})
			}
		}
	}
	return out
}

func GlobalAddrs(skip func(iface string) bool) []IfaceAddr {
	var out []IfaceAddr
	for _, p := range globalPrefixes(skip) {
		out = append(out, IfaceAddr{Iface: p.iface, Addr: p.prefix.Addr().Unmap()})
	}
	return out
}

func HostNetworks() []netip.Prefix {
	var out []netip.Prefix
	for _, p := range globalPrefixes(nil) {
		out = append(out, p.prefix.Masked())
	}
	if b, err := os.ReadFile("/proc/net/route"); err == nil {
		out = append(out, parseRoutes(string(b))...)
	}
	if b, err := os.ReadFile("/proc/net/ipv6_route"); err == nil {
		out = append(out, parseRoutes6(string(b))...)
	}
	return out
}

func parseRoutes6(table string) []netip.Prefix {
	var out []netip.Prefix
	for line := range strings.Lines(table) {
		f := strings.Fields(line)
		if len(f) < 10 || VirtualIface(f[9]) {
			continue
		}
		dst, err1 := hex.DecodeString(f[0])
		plen, err2 := strconv.ParseUint(f[1], 16, 8)
		if err1 != nil || err2 != nil || len(dst) != 16 || plen == 0 || plen > 128 {
			continue
		}
		a := netip.AddrFrom16([16]byte(dst))
		if !a.IsGlobalUnicast() {
			continue
		}
		out = append(out, netip.PrefixFrom(a, int(plen)).Masked())
	}
	return out
}

func parseRoutes(table string) []netip.Prefix {
	var out []netip.Prefix
	for _, line := range strings.Split(table, "\n")[1:] {
		f := strings.Fields(line)
		if len(f) < 8 || VirtualIface(f[0]) {
			continue
		}
		dst, err1 := strconv.ParseUint(f[1], 16, 32)
		mask, err2 := strconv.ParseUint(f[7], 16, 32)
		if err1 != nil || err2 != nil || mask == 0 {
			continue
		}
		var a [4]byte
		binary.LittleEndian.PutUint32(a[:], uint32(dst))
		out = append(out, netip.PrefixFrom(netip.AddrFrom4(a), bits.OnesCount32(uint32(mask))).Masked())
	}
	return out
}
