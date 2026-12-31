package sites

import (
	"context"
	"slices"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/nginxconf"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

var accessDirectives = []string{"allow", "deny", "satisfy", "auth_basic", "auth_basic_user_file"}

func regexLocation(n *node) bool {
	if n.Name != "location" {
		return false
	}
	v := n.Values()
	switch len(v) {
	case 1:
		return strings.HasPrefix(v[0], "~")
	case 2:
		return v[0] == "~" || v[0] == "~*"
	}
	return false
}

func locKey(n *node) string { return strings.Join(n.Values(), " ") }

func shellInner(n *node) *node {
	v := n.Values()
	if n.Name != "location" || len(v) != 2 || v[0] != "^~" {
		return nil
	}
	for _, c := range n.Block {
		if c.Name == "location" && slices.Equal(c.Values(), []string{v[1]}) {
			return c
		}
	}
	return nil
}

type accessFill struct{ satisfy, rules, auth, authFile []string }

func fillOf(f *nginxconf.File, block []*node) accessFill {
	var a accessFill
	for _, n := range block {
		switch n.Name {
		case "satisfy":
			a.satisfy = append(a.satisfy, f.NodeText(n))
		case "allow", "deny":
			a.rules = append(a.rules, f.NodeText(n))
		case "auth_basic":
			a.auth = append(a.auth, f.NodeText(n))
		case "auth_basic_user_file":
			a.authFile = append(a.authFile, f.NodeText(n))
		}
	}
	return a
}

func nestedCopy(text string, fill accessFill) string {
	f, err := nginxconf.ParseString(text)
	if err != nil || len(f.Nodes) != 1 {
		return text
	}
	n := f.Nodes[0]
	has := func(names ...string) bool {
		return slices.ContainsFunc(n.Block, func(d *node) bool { return slices.Contains(names, d.Name) })
	}
	if !has(accessDirectives...) {
		return text
	}
	or := func(lines []string, def string) []string {
		if len(lines) == 0 {
			return []string{def}
		}
		return lines
	}
	var add []string
	if !has("satisfy") {
		add = append(add, or(fill.satisfy, "satisfy all;")...)
	}
	if !has("allow", "deny") {
		add = append(add, or(fill.rules, "allow all;")...)
	}
	authOn := len(fill.auth) > 0
	if a := find(n.Block, "auth_basic"); a != nil {
		authOn = !isOff(a)
	} else {
		add = append(add, or(fill.auth, "auth_basic off;")...)
	}
	if authOn && !has("auth_basic_user_file") {
		add = append(add, fill.authFile...)
	}
	if len(add) == 0 {
		return text
	}
	if f, err = f.Insert(n, nil, strings.Join(add, "\n")); err != nil {
		return text
	}
	return f.String()
}

type regexWant struct {
	order []string
	text  map[string]string
	src   map[string]string
}

func regexCopiesOf(f *nginxconf.File) regexWant {
	w := regexWant{text: map[string]string{}, src: map[string]string{}}
	if f == nil {
		return w
	}
	fill := fillOf(f, serverBlock(f))
	for _, n := range fileLocations(f) {
		if k := locKey(n); regexLocation(n) && w.text[k] == "" {
			w.order = append(w.order, k)
			w.src[k] = f.NodeText(n)
			w.text[k] = nestedCopy(w.src[k], fill)
		}
	}
	return w
}

func generatedShells(base *nginxconf.File) map[string]*node {
	out := map[string]*node{}
	for _, n := range fileLocations(base) {
		if shellInner(n) != nil && strings.HasPrefix(base.Tag(n), "spec.locations[") {
			out[n.Values()[1]] = n
		}
	}
	return out
}

func sameText(f *nginxconf.File, n *node, text string) bool {
	t, err := nginxconf.ParseString(text)
	return err == nil && len(t.Nodes) == 1 && nginxconf.Equal(n, t.Nodes[0], f.Src, t.Src)
}

func syncProtected(conf, prev, base string) string {
	bf, err := nginxconf.ParseString(base)
	if err != nil {
		return conf
	}
	shells := generatedShells(bf)
	if len(shells) == 0 {
		return conf
	}
	f, err := nginxconf.ParseString(conf)
	if err != nil {
		return conf
	}
	pf, err := nginxconf.ParseString(prev)
	if err != nil {
		pf = nil
	}
	want, before := regexCopiesOf(f), regexCopiesOf(pf)
	had := map[string]map[string]bool{}
	if pf != nil {
		for _, n := range fileLocations(pf) {
			if shellInner(n) != nil {
				keys := map[string]bool{}
				for _, c := range n.Block {
					if regexLocation(c) {
						keys[locKey(c)] = true
					}
				}
				had[n.Values()[1]] = keys
			}
		}
	}
	for i := range fileLocations(f) {
		for range 256 {
			n := fileLocations(f)[i]
			if shellInner(n) == nil {
				break
			}
			bs := shells[n.Values()[1]]
			if bs == nil {
				break
			}
			generated := map[string]*node{}
			for _, c := range bs.Block {
				if regexLocation(c) {
					generated[locKey(c)] = c
				}
			}
			next, done := syncStep(f, n, bf, generated, want, before, had[n.Values()[1]])
			if done {
				f = arrangeCopies(f, n, generated, want)
				break
			}
			f = next
		}
	}
	return f.String()
}

func syncStep(f *nginxconf.File, n *node, bf *nginxconf.File, generated map[string]*node, want, before regexWant, had map[string]bool) (*nginxconf.File, bool) {
	present := map[string]bool{}
	for _, c := range n.Block {
		if !regexLocation(c) {
			continue
		}
		k := locKey(c)
		present[k] = true
		g := generated[k]
		untouched := g != nil && nginxconf.Equal(c, g, f.Src, bf.Src) || before.text[k] != "" && sameText(f, c, before.text[k])
		if !untouched {
			continue
		}
		w, managed := want.text[k]
		switch {
		case managed && !sameText(f, c, w):
			if next, err := f.Replace(c, w); err == nil {
				return next, false
			}
		case !managed:
			if next, err := f.Delete(c); err == nil {
				return next, false
			}
		}
	}
	inner := shellInner(n)
	for _, k := range want.order {
		if present[k] || generated[k] != nil || !copyDue(k, want, before, had) {
			continue
		}
		var after *node
		if j := slices.Index(n.Block, inner); j > 0 {
			after = n.Block[j-1]
		}
		if next, err := f.Insert(n, after, want.text[k]); err == nil {
			return next, false
		}
	}
	return f, true
}

func arrangeCopies(f *nginxconf.File, n *node, generated map[string]*node, want regexWant) *nginxconf.File {
	var list []*node
	for _, k := range want.order {
		if i := slices.IndexFunc(n.Block, func(c *node) bool { return regexLocation(c) && locKey(c) == k }); i >= 0 && generated[k] != nil && sameText(f, n.Block[i], want.text[k]) {
			list = append(list, n.Block[i])
		}
	}
	if next, err := f.Arrange(list); err == nil {
		return next
	}
	return f
}

func copyDue(k string, want, before regexWant, had map[string]bool) bool {
	switch {
	case had == nil, before.src[k] == "":
		return true
	case had[k]:
		return false
	}
	a, errA := nginxconf.ParseString(before.src[k])
	b, errB := nginxconf.ParseString(want.src[k])
	return errA != nil || errB != nil || len(a.Nodes) != 1 || len(b.Nodes) != 1 || !nginxconf.Equal(a.Nodes[0], b.Nodes[0], a.Src, b.Src)
}

type blockItem struct {
	start   int
	text    string
	node    *node
	comment bool
}

func blockItems(f *nginxconf.File, n *node) []blockItem {
	var items []blockItem
	for _, c := range n.Block {
		items = append(items, blockItem{start: c.Start, text: f.NodeText(c), node: c})
	}
	for _, cm := range f.Comments {
		if cm.Parent == n {
			items = append(items, blockItem{start: cm.Start, text: cm.Text, comment: true})
		}
	}
	slices.SortFunc(items, func(a, b blockItem) int { return a.start - b.start })
	for i := len(items) - 2; i >= 0; i-- {
		if items[i].node == nil {
			items[i].node = items[i+1].node
		}
	}
	return items
}

func indented(items []blockItem, indent string, keep func(*node) bool) []string {
	var out []string
	for _, it := range items {
		if keep(it.node) {
			out = append(out, indent+nginxconf.Reindent(it.text, indent))
		}
	}
	return out
}

func isAccess(n *node) bool { return n != nil && slices.Contains(accessDirectives, n.Name) }

func shellText(f *nginxconf.File, n *node) string {
	items := blockItems(f, n)
	path := n.Args[0].Raw
	out := append([]string{"location ^~ " + path + " {"}, indented(items, "    ", isAccess)...)
	out = append(out, "    location "+path+" {")
	out = append(out, indented(items, "        ", func(c *node) bool { return !isAccess(c) })...)
	return strings.Join(append(out, "    }", "}"), "\n")
}

func wrapRoutes(text string, paths []string) string {
	for _, p := range paths {
		f, err := nginxconf.ParseString(text)
		if err != nil {
			return text
		}
		locs := fileLocations(f)
		i := slices.IndexFunc(locs, func(n *node) bool { return slices.Equal(n.Values(), []string{p}) })
		if i < 0 {
			continue
		}
		if f, err = f.Replace(locs[i], shellText(f, locs[i])); err != nil {
			return text
		}
		text = f.String()
	}
	return text
}

func shellRoutes(s Site) []string {
	if s.Spec.Maintenance || s.Type == TypeStream || s.Spec.Custom != "" {
		return nil
	}
	var paths []string
	for _, l := range s.Spec.Locations {
		if (l.Match == "" || l.Match == "prefix") && l.Action == "inherit" {
			paths = append(paths, l.Path)
		}
	}
	return paths
}

func flatText(f *nginxconf.File, n *node) string {
	inner := shellInner(n)
	copies := regexCopiesOf(f)
	out := []string{"location " + n.Args[1].Raw + " {"}
	for _, it := range blockItems(f, n) {
		switch {
		case it.node == inner && !it.comment:
			out = append(out, indented(blockItems(f, inner), "    ", func(*node) bool { return true })...)
		case it.node != nil && regexLocation(it.node) && sameText(f, it.node, copies.text[locKey(it.node)]):
		default:
			out = append(out, "    "+nginxconf.Reindent(it.text, "    "))
		}
	}
	return strings.Join(append(out, "}"), "\n")
}

func flatRoutes(text string, paths []string) string {
	for _, p := range paths {
		f, err := nginxconf.ParseString(text)
		if err != nil {
			return text
		}
		locs := fileLocations(f)
		i := slices.IndexFunc(locs, func(n *node) bool { return shellInner(n) != nil && n.Values()[1] == p })
		if i < 0 {
			continue
		}
		if f, err = f.Replace(locs[i], flatText(f, locs[i])); err != nil {
			return text
		}
		text = f.String()
	}
	return text
}

func matchShapes(conf, base, next string) (string, string) {
	bf, err := nginxconf.ParseString(base)
	if err != nil {
		return conf, base
	}
	nf, err := nginxconf.ParseString(next)
	if err != nil {
		return conf, base
	}
	was, now := generatedShells(bf), generatedShells(nf)
	var wrap, flat []string
	for p := range now {
		if was[p] == nil {
			wrap = append(wrap, p)
		}
	}
	for p := range was {
		if now[p] == nil {
			flat = append(flat, p)
		}
	}
	slices.Sort(wrap)
	slices.Sort(flat)
	wrap, flat = flatPaths(base, wrap), flatPaths(next, flat)
	if len(wrap) == 0 && len(flat) == 0 {
		return conf, base
	}
	return flatRoutes(wrapRoutes(conf, wrap), flat), flatRoutes(wrapRoutes(base, wrap), flat)
}

func flatPaths(text string, paths []string) []string {
	f, err := nginxconf.ParseString(text)
	if err != nil {
		return nil
	}
	locs := fileLocations(f)
	return slices.DeleteFunc(slices.Clone(paths), func(p string) bool {
		return !slices.ContainsFunc(locs, func(n *node) bool { return slices.Equal(n.Values(), []string{p}) })
	})
}

func wrapFile(f SiteFile, paths []string) SiteFile {
	if paths = flatPaths(f.Base, paths); len(paths) == 0 {
		return f
	}
	base := wrapRoutes(f.Base, paths)
	conf := wrapRoutes(f.Conf, paths)
	out := SiteFile{Conf: syncProtected(conf, "", base), Base: syncProtected(base, "", base), Gen: f.Gen}
	if f.GenFrom != "" {
		from := wrapRoutes(f.GenFrom, paths)
		out.GenFrom = syncProtected(from, "", from)
	}
	return out
}

func (s *Service) wrapShells(ctx context.Context, list []Site) error {
	files, err := s.loadFiles(ctx)
	if err != nil {
		return err
	}
	return s.st.Tx(ctx, func(q *db.Queries) error {
		for _, site := range list {
			f, ok := files[site.ID]
			if !ok {
				continue
			}
			next := wrapFile(f, shellRoutes(site))
			if next == f {
				continue
			}
			if err := q.UpsertSiteFile(ctx, db.UpsertSiteFileParams{SiteID: site.ID, Conf: next.Conf, Base: next.Base, Gen: next.Gen, GenFrom: next.GenFrom}); err != nil {
				return err
			}
		}
		return nil
	})
}
