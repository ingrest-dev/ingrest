package nginxconf

import (
	"slices"
	"strings"
)

func ordered(n *Node) bool {
	switch n.Name {
	case "allow", "deny":
		return true
	case "if":
		return n.HasBlock
	case "location":
		return n.HasBlock && len(n.Args) > 0 && strings.HasPrefix(n.Args[0].Value, "~")
	}
	return false
}

func only(keys, among []string) []string {
	in := make(map[string]bool, len(among))
	for _, k := range among {
		in[k] = true
	}
	return slices.DeleteFunc(slices.Clone(keys), func(k string) bool { return !in[k] })
}

type run struct {
	id   string
	tag  string
	keys []string
}

func (f *File) runs(list []*Node, ks []string) []run {
	var out []run
	at := map[string]int{}
	for i, n := range list {
		if !ordered(n) {
			continue
		}
		tag := f.Tag(n)
		if group, _, ok := strings.Cut(tag, "["); ok && n.Name == "location" {
			tag = group + ".list"
		}
		id := tag
		if n.HasBlock {
			id = n.Name + " " + tag
		}
		j, ok := at[id]
		if !ok {
			j = len(out)
			at[id] = j
			out = append(out, run{id: id, tag: tag})
		}
		out[j].keys = append(out[j].keys, ks[i])
	}
	return out
}

func moved(a, b []string) bool { return !slices.Equal(only(a, b), only(b, a)) }

func (o op) arrange(f *File, force bool) (*File, bool, error) {
	var parent *Node
	if len(o.path) > 0 {
		if parent = Locate(f, o.path); parent == nil {
			return f, true, nil
		}
	}
	here := only(only(keys(children(f, parent)), o.was), o.order)
	switch {
	case slices.Equal(here, only(o.order, here)):
		return f, true, nil
	case !force && !slices.Equal(here, only(o.was, here)):
		return f, false, nil
	}
	out, err := f.reorder(parent, o.order)
	return out, true, err
}

func (f *File) reorder(parent *Node, order []string) (*File, error) {
	list := children(f, parent)
	at := make(map[string]*Node, len(list))
	for i, k := range keys(list) {
		at[k] = list[i]
	}
	var want []*Node
	for _, k := range order {
		if n := at[k]; n != nil {
			want = append(want, n)
		}
	}
	return f.Arrange(want)
}

func (f *File) Arrange(want []*Node) (*File, error) {
	slots := slices.Clone(want)
	slices.SortFunc(slots, func(a, b *Node) int { return a.Start - b.Start })
	return f.permute(slots, want)
}

func (f *File) permute(slots, want []*Node) (*File, error) {
	if slices.Equal(slots, want) {
		return f, nil
	}
	whole := !slices.ContainsFunc(slots, func(n *Node) bool { return !f.startsLine(n) || !f.restOfLineBlank(n.End) })
	span := func(n *Node) (int, int) {
		if whole {
			return f.notesAbove(n), f.lineEnd(n.End)
		}
		return n.Start, n.End
	}
	var src []byte
	pos := 0
	for i, n := range slots {
		start, end := span(n)
		from, to := span(want[i])
		src = append(append(src, f.Src[pos:start]...), f.Src[from:to]...)
		pos = end
	}
	return Parse(append(src, f.Src[pos:]...))
}

func (f *File) notesAbove(n *Node) int {
	start := n.Start
	for i := len(f.Comments) - 1; i >= 0; i-- {
		c := f.Comments[i]
		if c.Parent != n.Parent || c.Start >= start {
			continue
		}
		ls := f.lineStart(c.Start)
		if strings.HasPrefix(c.Text, Marker) || strings.TrimSpace(string(f.Src[ls:c.Start])) != "" || f.lineEnd(c.Start)+1 != f.lineStart(start) {
			break
		}
		start = c.Start
	}
	return start
}
