package mmdbtest

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

type Record struct {
	Prefix string
	Data   map[string]any
}

type node struct {
	child [2]*node
	data  int
}

func Build(dbType string, records []Record) []byte {
	var data bytes.Buffer
	root := &node{data: -1}
	for _, r := range records {
		p := netip.MustParsePrefix(r.Prefix)
		if !p.Addr().Is4() {
			panic("mmdbtest supports IPv4 prefixes only")
		}
		off := data.Len()
		encode(&data, r.Data)
		n := root
		a := p.Addr().As4()
		for i := range p.Bits() {
			bit := (a[i/8] >> (7 - i%8)) & 1
			if n.child[bit] == nil {
				n.child[bit] = &node{data: -1}
			}
			n = n.child[bit]
		}
		n.data = off
	}
	var nodes []*node
	index := map[*node]int{}
	queue := []*node{root}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		if n.data >= 0 {
			continue
		}
		index[n] = len(nodes)
		nodes = append(nodes, n)
		for _, c := range n.child {
			if c != nil {
				queue = append(queue, c)
			}
		}
	}
	count := len(nodes)
	record := func(c *node) uint32 {
		switch {
		case c == nil:
			return uint32(count)
		case c.data >= 0:
			return uint32(count + 16 + c.data)
		}
		return uint32(index[c])
	}
	var out bytes.Buffer
	for _, n := range nodes {
		for _, c := range n.child {
			v := record(c)
			out.Write([]byte{byte(v >> 16), byte(v >> 8), byte(v)})
		}
	}
	out.Write(make([]byte, 16))
	out.Write(data.Bytes())
	out.WriteString("\xab\xcd\xefMaxMind.com")
	encode(&out, map[string]any{
		"node_count":                  uint32(count),
		"record_size":                 uint16(24),
		"ip_version":                  uint16(4),
		"database_type":               dbType,
		"languages":                   []any{"en"},
		"binary_format_major_version": uint16(2),
		"binary_format_minor_version": uint16(0),
		"build_epoch":                 uint64(1_700_000_000),
		"description":                 map[string]any{"en": "test"},
	})
	return out.Bytes()
}

func control(b *bytes.Buffer, typ, size int) {
	ext := 0
	if typ > 7 {
		ext, typ = typ-7, 0
	}
	switch {
	case size < 29:
		b.WriteByte(byte(typ<<5 | size))
	case size < 29+256:
		b.WriteByte(byte(typ<<5 | 29))
		defer b.WriteByte(byte(size - 29))
	default:
		panic("mmdbtest: value too large")
	}
	if ext > 0 {
		b.WriteByte(byte(ext))
	}
}

func uintBytes(v uint64) []byte {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], v)
	i := 0
	for i < 8 && buf[i] == 0 {
		i++
	}
	return buf[i:]
}

func encode(b *bytes.Buffer, v any) {
	switch x := v.(type) {
	case string:
		control(b, 2, len(x))
		b.WriteString(x)
	case uint16:
		raw := uintBytes(uint64(x))
		control(b, 5, len(raw))
		b.Write(raw)
	case uint32:
		raw := uintBytes(uint64(x))
		control(b, 6, len(raw))
		b.Write(raw)
	case uint64:
		raw := uintBytes(x)
		control(b, 9, len(raw))
		b.Write(raw)
	case []any:
		control(b, 11, len(x))
		for _, e := range x {
			encode(b, e)
		}
	case map[string]any:
		control(b, 7, len(x))
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			encode(b, k)
			encode(b, x[k])
		}
	default:
		panic(fmt.Sprintf("mmdbtest: unsupported type %T", v))
	}
}

func Country(records map[string]string) []byte {
	var rs []Record
	for prefix, cc := range records {
		rs = append(rs, Record{Prefix: prefix, Data: map[string]any{"country": map[string]any{"iso_code": cc}}})
	}
	slices.SortFunc(rs, func(a, b Record) int { return strings.Compare(a.Prefix, b.Prefix) })
	return Build("Country (compat=GeoLite2-Country)", rs)
}

type AS struct {
	Number uint32
	Org    string
}

func ASN(records map[string]AS) []byte {
	var rs []Record
	for prefix, as := range records {
		rs = append(rs, Record{Prefix: prefix, Data: map[string]any{"autonomous_system_number": as.Number, "autonomous_system_organization": as.Org}})
	}
	slices.SortFunc(rs, func(a, b Record) int { return strings.Compare(a.Prefix, b.Prefix) })
	return Build("ASN (compat=GeoLite2-ASN)", rs)
}
