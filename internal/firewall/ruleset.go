package firewall

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

const deltaHead = "add table inet " + Table + "\n"

type nftObject struct {
	kind   string
	name   string
	lines  []string
	header string
	elems  string
	key    string
}

type ruleset struct {
	objs []nftObject
}

var elemTimeoutRe = regexp.MustCompile(` timeout \d+s`)

func parseScript(script string) (rs *ruleset, rest string, ok bool) {
	body, found := strings.CutPrefix(script, resetScript())
	if !found {
		return nil, "", false
	}
	head := "table inet " + Table + " {\n"
	if !strings.HasPrefix(body, head) {
		return nil, body, true
	}
	end := strings.Index(body, "\n}\n")
	if end < 0 {
		return nil, "", false
	}
	inner, rest := body[len(head):end+1], body[end+3:]
	rs = &ruleset{}
	var cur *nftObject
	for line := range strings.Lines(inner) {
		line = strings.TrimSuffix(line, "\n")
		switch {
		case cur == nil:
			decl, open := strings.CutSuffix(strings.TrimPrefix(line, "    "), " {")
			kind, name, two := strings.Cut(decl, " ")
			if !open || !strings.HasPrefix(line, "    ") || strings.HasPrefix(line, "     ") || !two || strings.Contains(name, " ") {
				return nil, "", false
			}
			cur = &nftObject{kind: kind, name: name}
		case line == "    }":
			cur.finish()
			rs.objs = append(rs.objs, *cur)
			cur = nil
		default:
			cur.lines = append(cur.lines, line)
		}
	}
	if cur != nil || rs.String()+rest != script {
		return nil, "", false
	}
	return rs, rest, true
}

func (o *nftObject) finish() {
	var decl []string
	for _, l := range o.lines {
		t := strings.TrimSpace(l)
		if o.kind == "chain" {
			if strings.HasPrefix(t, "type ") {
				o.header = t
			}
			continue
		}
		if e, ok := strings.CutPrefix(t, "elements = { "); ok {
			o.elems = strings.TrimSuffix(e, " }")
			continue
		}
		decl = append(decl, t)
	}
	if o.kind != "chain" {
		o.header = strings.Join(decl, "\n")
		o.key = elemTimeoutRe.ReplaceAllString(o.elems, "")
	}
}

func (rs *ruleset) String() string {
	var b strings.Builder
	b.WriteString(resetScript())
	rs.table(&b, func(nftObject) bool { return true })
	return b.String()
}

func (rs *ruleset) table(b *strings.Builder, keep func(nftObject) bool) {
	b.WriteString("table inet " + Table + " {\n")
	for _, o := range rs.objs {
		if keep(o) {
			o.write(b)
		}
	}
	b.WriteString("}\n")
}

func (o nftObject) write(b *strings.Builder) {
	fmt.Fprintf(b, "    %s %s {\n", o.kind, o.name)
	for _, l := range o.lines {
		b.WriteString(l)
		b.WriteByte('\n')
	}
	b.WriteString("    }\n")
}

func (rs *ruleset) find(name string) (nftObject, bool) {
	for _, o := range rs.objs {
		if o.name == name {
			return o, true
		}
	}
	return nftObject{}, false
}

func (rs *ruleset) dirty(name string) {
	for i := range rs.objs {
		if rs.objs[i].name == name {
			rs.objs[i].key = "\x00"
		}
	}
}

func (rs *ruleset) delta(prev *ruleset) string {
	var b strings.Builder
	b.WriteString(deltaHead)
	ref := "inet " + Table + " "
	redeclared := func(o nftObject) bool {
		n, ok := rs.find(o.name)
		return !ok || n.kind != o.kind || n.header != o.header
	}
	fresh := func(o nftObject) bool {
		p, ok := prev.find(o.name)
		return o.kind == "chain" || !ok || p.kind != o.kind || p.header != o.header
	}
	var adds []string
	for _, o := range prev.objs {
		if o.kind == "chain" {
			fmt.Fprintf(&b, "flush chain %s%s\n", ref, o.name)
		}
	}
	for _, o := range rs.objs {
		p, _ := prev.find(o.name)
		if fresh(o) || p.key == o.key {
			continue
		}
		fmt.Fprintf(&b, "flush %s %s%s\n", o.kind, ref, o.name)
		if o.elems != "" {
			adds = append(adds, fmt.Sprintf("add element %s%s { %s }\n", ref, o.name, o.elems))
		}
	}
	for _, kind := range []bool{false, true} {
		for _, o := range prev.objs {
			if (o.kind == "chain") == kind && redeclared(o) {
				fmt.Fprintf(&b, "delete %s %s%s\n", o.kind, ref, o.name)
			}
		}
	}
	if slices.ContainsFunc(rs.objs, fresh) {
		rs.table(&b, fresh)
	}
	for _, a := range adds {
		b.WriteString(a)
	}
	return b.String()
}

func (rs *ruleset) resync(prev *ruleset) (string, bool) {
	if prev == nil || len(rs.objs) != len(prev.objs) {
		return "", false
	}
	var b strings.Builder
	b.WriteString(deltaHead)
	ref := "inet " + Table + " "
	for i, o := range rs.objs {
		p := prev.objs[i]
		if p.kind != o.kind || p.name != o.name || p.header != o.header || o.kind == "chain" && !slices.Equal(p.lines, o.lines) {
			return "", false
		}
		if o.kind != "set" && o.kind != "map" || strings.Contains(o.header, "flags dynamic") {
			continue
		}
		fmt.Fprintf(&b, "flush %s %s%s\n", o.kind, ref, o.name)
		if o.elems != "" {
			fmt.Fprintf(&b, "add element %s%s { %s }\n", ref, o.name, o.elems)
		}
	}
	return b.String(), true
}
