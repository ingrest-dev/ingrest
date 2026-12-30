package firewall

import (
	"encoding/binary"
	"fmt"
	"math/bits"
	"net/netip"
	"slices"
	"strings"
)

const (
	chainIntelDrop = "intel_drop"
	mapIntel       = "intel"
	intelHitPrefix = "intel_"
)

type intelSource struct {
	chain    string
	key      string
	comment  string
	field    string
	prefixes []netip.Prefix
}

func (in renderInput) intelSources() []intelSource {
	var out []intelSource
	for _, code := range in.Config.GeoBlock {
		out = append(out, intelSource{chain: intelHitPrefix + "geo_" + strings.ToLower(code), key: KeyGeo + ":" + code, comment: KeyGeo, field: "geo_block", prefixes: in.Countries[code]})
	}
	for _, n := range in.Config.ASNBlock {
		out = append(out, intelSource{chain: fmt.Sprintf("%sasn_%d", intelHitPrefix, n), key: fmt.Sprintf("%s:%d", KeyASN, n), comment: KeyASN, field: "asn_block", prefixes: in.ASNs[n]})
	}
	for _, i := range in.activeLists() {
		l := in.Config.Lists[i]
		if l.source() {
			continue
		}
		id := l.ID
		if id == "" {
			id = fmt.Sprint(i)
		}
		key := listKeyPrefix + l.ID
		out = append(out, intelSource{chain: intelHitPrefix + "list_" + id, key: key, comment: key, field: fmt.Sprintf("lists[%d]", i), prefixes: in.Lists[l.ID]})
	}
	return out
}

type u128 struct{ hi, lo uint64 }

func (a u128) less(b u128) bool { return a.hi < b.hi || a.hi == b.hi && a.lo < b.lo }

func (a u128) or(b u128) u128 { return u128{a.hi | b.hi, a.lo | b.lo} }

func (a u128) and(b u128) u128 { return u128{a.hi & b.hi, a.lo & b.lo} }

func (a u128) xor(b u128) u128 { return u128{a.hi ^ b.hi, a.lo ^ b.lo} }

func (a u128) not() u128 { return u128{^a.hi, ^a.lo} }

func (a u128) add1() u128 {
	lo, carry := bits.Add64(a.lo, 1, 0)
	return u128{a.hi + carry, lo}
}

func (a u128) sub1() u128 {
	lo, borrow := bits.Sub64(a.lo, 1, 0)
	return u128{a.hi - borrow, lo}
}

func ones(n int) u128 {
	switch {
	case n <= 0:
		return u128{}
	case n < 64:
		return u128{0, 1<<n - 1}
	case n == 64:
		return u128{0, ^uint64(0)}
	case n < 128:
		return u128{1<<(n-64) - 1, ^uint64(0)}
	}
	return u128{^uint64(0), ^uint64(0)}
}

func addrU(a netip.Addr) u128 {
	if a.Is4() {
		b := a.As4()
		return u128{0, uint64(binary.BigEndian.Uint32(b[:]))}
	}
	b := a.As16()
	return u128{binary.BigEndian.Uint64(b[:8]), binary.BigEndian.Uint64(b[8:])}
}

func uAddr(u u128, v6 bool) netip.Addr {
	if !v6 {
		var b [8]byte
		binary.BigEndian.PutUint64(b[:], u.lo)
		return netip.AddrFrom4([4]byte(b[4:]))
	}
	var b [16]byte
	binary.BigEndian.PutUint64(b[:8], u.hi)
	binary.BigEndian.PutUint64(b[8:], u.lo)
	return netip.AddrFrom16(b)
}

type addrRange struct {
	from, to u128
	v6       bool
	src      int
}

func intelRanges(sources []intelSource, v6 bool) []addrRange {
	type event struct {
		at    u128
		src   int
		delta int
	}
	width := 32
	if v6 {
		width = 128
	}
	top := ones(width)
	var events []event
	for k, s := range sources {
		for _, p := range s.prefixes {
			if p.Addr().Is4In6() && p.Bits() >= 96 {
				p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
			}
			if !p.IsValid() || p.Addr().Is6() != v6 {
				continue
			}
			host := ones(width - p.Bits())
			first := addrU(p.Addr()).and(host.not())
			events = append(events, event{at: first, src: k, delta: 1})
			if last := first.or(host); last != top {
				events = append(events, event{at: last.add1(), src: k, delta: -1})
			}
		}
	}
	slices.SortFunc(events, func(a, b event) int {
		switch {
		case a.at.less(b.at):
			return -1
		case b.at.less(a.at):
			return 1
		}
		return 0
	})
	active := make([]int, len(sources))
	var out []addrRange
	open := false
	for i := 0; i < len(events); {
		at := events[i].at
		for ; i < len(events) && events[i].at == at; i++ {
			active[events[i].src] += events[i].delta
		}
		src := slices.IndexFunc(active, func(n int) bool { return n > 0 })
		if open {
			if out[len(out)-1].src == src {
				continue
			}
			out[len(out)-1].to = at.sub1()
			open = false
		}
		if src >= 0 {
			out = append(out, addrRange{from: at, v6: v6, src: src})
			open = true
		}
	}
	if open {
		out[len(out)-1].to = top
	}
	return out
}

func (r addrRange) String() string {
	from := uAddr(r.from, r.v6)
	if r.from == r.to {
		return from.String()
	}
	x := r.from.xor(r.to)
	if n := bits.OnesCount64(x.hi) + bits.OnesCount64(x.lo); x == ones(n) && r.from.and(x) == (u128{}) {
		return netip.PrefixFrom(from, from.BitLen()-n).String()
	}
	return from.String() + "-" + uAddr(r.to, r.v6).String()
}

func intelMaps(w *writer, in renderInput) {
	sources := in.intelSources()
	for _, fam := range []string{"4", "6"} {
		w.open("map %s%s", mapIntel, fam)
		w.line("type ipv%s_addr : verdict", fam)
		w.line("flags interval")
		ranges := intelRanges(sources, fam == "6")
		if len(ranges) > 0 {
			elems := make([]string, len(ranges))
			for i, r := range ranges {
				elems[i] = r.String() + " : goto " + sources[r.src].chain
			}
			w.line("elements = { %s }", strings.Join(elems, ", "))
		}
		w.close()
	}
}

func intelHitChains(w *writer, in renderInput) {
	for _, s := range in.intelSources() {
		w.open("chain %s", s.chain)
		w.field(s.field)
		w.line("counter %s comment %q", w.verdict("drop", s.key), s.comment)
		w.close()
	}
	w.open("chain %s", chainIntelDrop)
	w.line("ip saddr vmap @%s4", mapIntel)
	w.line("ip6 saddr vmap @%s6", mapIntel)
	w.close()
}
