package firewall

import (
	"context"
	"encoding/binary"
	"net"
	"net/netip"
	"slices"
	"syscall"

	"golang.org/x/sys/unix"
)

type ifaceNet struct {
	prefix netip.Prefix
	name   string
}

type hostIfaces struct {
	names map[int]string
	addrs map[netip.Addr][]string
	nets  []ifaceNet
	local []ifaceNet
}

func loadHostIfaces() hostIfaces {
	h := hostIfaces{names: map[int]string{}, addrs: map[netip.Addr][]string{}}
	ifs, err := net.Interfaces()
	if err != nil {
		return h
	}
	for _, ifc := range ifs {
		h.names[ifc.Index] = ifc.Name
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip, ok := netip.AddrFromSlice(n.IP)
			if !ok {
				continue
			}
			ip = ip.Unmap()
			if !slices.Contains(h.addrs[ip], ifc.Name) {
				h.addrs[ip] = append(h.addrs[ip], ifc.Name)
			}
			ones, _ := n.Mask.Size()
			h.nets = append(h.nets, ifaceNet{netip.PrefixFrom(ip, ones).Masked(), ifc.Name})
		}
	}
	for _, family := range []int{unix.AF_INET, unix.AF_INET6} {
		h.local = append(h.local, localRoutes(family, h.names)...)
	}
	return h
}

func localRoutes(family int, names map[int]string) []ifaceNet {
	rib, err := syscall.NetlinkRIB(syscall.RTM_GETROUTE, family)
	if err != nil {
		return nil
	}
	msgs, err := syscall.ParseNetlinkMessage(rib)
	if err != nil {
		return nil
	}
	var out []ifaceNet
	for _, m := range msgs {
		if m.Header.Type != syscall.RTM_NEWROUTE || len(m.Data) < unix.SizeofRtMsg {
			continue
		}
		dstLen, kind := int(m.Data[1]), m.Data[7]
		if kind != unix.RTN_LOCAL {
			continue
		}
		attrs, err := syscall.ParseNetlinkRouteAttr(&m)
		if err != nil {
			continue
		}
		var dst netip.Addr
		var oif int
		for _, a := range attrs {
			switch a.Attr.Type {
			case unix.RTA_DST:
				if ip, ok := netip.AddrFromSlice(a.Value); ok {
					dst = ip.Unmap()
				}
			case unix.RTA_OIF:
				if len(a.Value) >= 4 {
					oif = int(binary.NativeEndian.Uint32(a.Value))
				}
			}
		}
		if name := names[oif]; dst.IsValid() && name != "" {
			out = append(out, ifaceNet{netip.PrefixFrom(dst, dstLen).Masked(), name})
		}
	}
	return out
}

func (h hostIfaces) find(addr netip.Addr, ifindex uint32) []string {
	if name := h.names[int(ifindex)]; ifindex > 0 && name != "" {
		return []string{name}
	}
	addr = addr.Unmap()
	if !addr.IsValid() || addr.IsUnspecified() {
		return []string{}
	}
	if names := h.addrs[addr]; len(names) > 0 {
		return slices.Clone(names)
	}
	for _, list := range [][]ifaceNet{h.nets, h.local} {
		var out []string
		for _, n := range list {
			if n.prefix.Contains(addr) && !slices.Contains(out, n.name) {
				out = append(out, n.name)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return []string{}
}

func Uplinks(context.Context) ([]string, error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	names := map[int]string{}
	for _, ifc := range ifs {
		names[ifc.Index] = ifc.Name
	}
	var out []string
	add := func(index uint32) {
		if name := names[int(index)]; name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	for _, family := range []int{unix.AF_INET, unix.AF_INET6} {
		rib, err := syscall.NetlinkRIB(syscall.RTM_GETROUTE, family)
		if err != nil {
			return nil, err
		}
		msgs, err := syscall.ParseNetlinkMessage(rib)
		if err != nil {
			return nil, err
		}
		for _, m := range msgs {
			if m.Header.Type != syscall.RTM_NEWROUTE || len(m.Data) < unix.SizeofRtMsg {
				continue
			}
			if dstLen, table, kind := m.Data[1], m.Data[4], m.Data[7]; dstLen != 0 || table != unix.RT_TABLE_MAIN || kind != unix.RTN_UNICAST {
				continue
			}
			attrs, err := syscall.ParseNetlinkRouteAttr(&m)
			if err != nil {
				continue
			}
			for _, a := range attrs {
				switch {
				case a.Attr.Type == unix.RTA_OIF && len(a.Value) >= 4:
					add(binary.NativeEndian.Uint32(a.Value))
				case a.Attr.Type == unix.RTA_MULTIPATH:
					for b := a.Value; len(b) >= unix.SizeofRtNexthop; {
						add(binary.NativeEndian.Uint32(b[4:8]))
						n := int(binary.NativeEndian.Uint16(b[:2]))
						if n < unix.SizeofRtNexthop {
							break
						}
						b = b[min((n+3)&^3, len(b)):]
					}
				}
			}
		}
	}
	slices.Sort(out)
	return out, nil
}
