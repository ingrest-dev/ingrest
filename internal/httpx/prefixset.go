package httpx

import (
	"net/netip"
	"slices"
)

type addrRange struct{ lo, hi netip.Addr }

type PrefixSet struct {
	ranges []addrRange
}

func NewPrefixSet(prefixes []netip.Prefix) *PrefixSet {
	ranges := make([]addrRange, 0, len(prefixes))
	for _, p := range prefixes {
		if !p.IsValid() {
			continue
		}
		p = p.Masked()
		ranges = append(ranges, addrRange{p.Addr().Unmap(), lastAddr(p)})
	}
	slices.SortFunc(ranges, func(a, b addrRange) int { return a.lo.Compare(b.lo) })
	out := ranges[:0]
	for _, r := range ranges {
		if n := len(out); n > 0 && out[n-1].lo.BitLen() == r.lo.BitLen() && (r.lo.Compare(out[n-1].hi) <= 0 || out[n-1].hi.Next() == r.lo) {
			if r.hi.Compare(out[n-1].hi) > 0 {
				out[n-1].hi = r.hi
			}
			continue
		}
		out = append(out, r)
	}
	return &PrefixSet{ranges: slices.Clip(out)}
}

func lastAddr(p netip.Prefix) netip.Addr {
	a := p.Addr().Unmap()
	b := a.AsSlice()
	bits := p.Bits()
	if a.Is4() && p.Addr().Is4In6() {
		bits -= 96
	}
	for i := range b {
		for j := 7; j >= 0; j-- {
			if i*8+(7-j) >= bits {
				b[i] |= 1 << j
			}
		}
	}
	out, _ := netip.AddrFromSlice(b)
	return out
}

func (s *PrefixSet) Contains(ip netip.Addr) bool {
	if s == nil {
		return true
	}
	ip = ip.Unmap()
	i, found := slices.BinarySearchFunc(s.ranges, ip, func(r addrRange, a netip.Addr) int { return r.lo.Compare(a) })
	if found {
		return true
	}
	return i > 0 && s.ranges[i-1].lo.BitLen() == ip.BitLen() && ip.Compare(s.ranges[i-1].hi) <= 0
}

func (s *PrefixSet) Len() int {
	if s == nil {
		return 0
	}
	return len(s.ranges)
}
