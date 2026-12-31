package nginxconf

import (
	"reflect"
	"slices"
	"strings"
)

type Reader[T any] struct {
	Tag  string
	Read func(f *File, v *T) bool
}

type Render[T any] func(T) (string, error)

const maxPasses = 3

func covers(tag string, list []string) bool {
	return slices.ContainsFunc(list, func(t string) bool {
		return t == tag || strings.HasPrefix(t, tag+".") || strings.HasPrefix(t, tag+"[")
	})
}

func subset(a, b []string) bool {
	return !slices.ContainsFunc(a, func(t string) bool { return !slices.Contains(b, t) })
}

// Adopt moves values from a hand-edited file into v. A value is kept only when
// rendering it reproduces the file, so a form never claims what the file does not say.
func Adopt[T any](conf string, v T, readers []Reader[T], clone func(T) T, render Render[T]) (T, []string) {
	cf, err := ParseString(conf)
	if err != nil {
		return v, nil
	}
	text, err := render(v)
	if err != nil {
		return v, nil
	}
	base, err := ParseString(text)
	if err != nil {
		return v, nil
	}
	cur := Drift(cf, base)
	v = clone(v)
	var adopted []string
	for pass, changed := 0, true; changed && pass < maxPasses; pass++ {
		changed = false
		for _, r := range readers {
			next := clone(v)
			if !r.Read(cf, &next) {
				continue
			}
			if next = clone(next); reflect.DeepEqual(next, v) {
				continue
			}
			text, err := render(next)
			if err != nil {
				continue
			}
			nf, err := ParseString(text)
			if err != nil {
				continue
			}
			res, err := Patch(cf, base, nf, false)
			if err != nil || covers(r.Tag, res.Conflicts) {
				continue
			}
			after := Drift(res.File, nf)
			if covers(r.Tag, after) || !subset(after, cur) {
				continue
			}
			v, base, cf, cur, changed = next, nf, res.File, after, true
			if !slices.Contains(adopted, r.Tag) {
				adopted = append(adopted, r.Tag)
			}
		}
	}
	return v, adopted
}

type Item struct {
	Line int    `json:"line"`
	Text string `json:"text"`
}

func summary(n *Node) string {
	return strings.Join(append([]string{n.Name}, n.Values()...), " ")
}

func Extra(conf, base *File) []Item {
	var out []Item
	var walk func(path []string, list []*Node)
	walk = func(path []string, list []*Node) {
		for i, k := range keys(list) {
			n := list[i]
			p := append(slices.Clone(path), k)
			b := Locate(base, p)
			switch {
			case b == nil:
				out = append(out, Item{Line: n.Line, Text: summary(n)})
			case n.HasBlock && b.HasBlock && !n.Lua:
				walk(p, n.Block)
			}
		}
	}
	walk(nil, conf.Nodes)
	return out
}

type Change struct {
	Tag     string
	Text    string
	Missing bool
	Nested  bool
	Now     []string
	Was     []string
}

func Changes(conf, base *File) []Change {
	var out []Change
	var gone func(list []*Node)
	gone = func(list []*Node) {
		for _, n := range list {
			out = append(out, Change{Tag: base.Tag(n), Text: summary(n), Missing: true, Nested: true})
			if !n.Lua {
				gone(n.Block)
			}
		}
	}
	var walk func(path []string, list []*Node)
	walk = func(path []string, list []*Node) {
		ks := keys(list)
		var parent *Node
		if len(path) > 0 {
			parent = Locate(conf, path)
		}
		now := keys(children(conf, parent))
		for _, r := range base.runs(list, ks) {
			if moved(r.keys, now) {
				out = append(out, Change{Tag: r.tag, Text: "order of " + strings.Join(r.keys, ", ")})
			}
		}
		for i, k := range ks {
			n := list[i]
			p := append(slices.Clone(path), k)
			c := Locate(conf, p)
			switch {
			case c == nil:
				out = append(out, Change{Tag: base.Tag(n), Text: summary(n), Missing: true})
				if !n.Lua {
					gone(n.Block)
				}
			case c.HasBlock != n.HasBlock, !sameArgs(c.Values(), n.Values()):
				out = append(out, Change{Tag: base.Tag(n), Text: summary(n), Now: c.Values(), Was: n.Values()})
			case n.Lua:
				if !Equal(c, n, conf.Src, base.Src) {
					out = append(out, Change{Tag: base.Tag(n), Text: summary(n), Now: c.Values()})
				}
			case n.HasBlock:
				walk(p, n.Block)
			}
		}
	}
	walk(nil, base.Nodes)
	return out
}

func (f *File) Inner(n *Node) string {
	if !n.HasBlock || n.Close <= n.Open {
		return ""
	}
	indent := f.childIndent(n)
	lines := strings.Split(string(f.Src[n.Open+1:n.Close]), "\n")
	var out []string
	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		out = append(out, strings.TrimRight(strings.TrimPrefix(l, indent), " \t\r"))
	}
	return strings.Join(out, "\n")
}
