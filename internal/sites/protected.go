package sites

import (
	"regexp"
	"slices"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/nginxconf"
)

var accessDirectives = []string{"allow", "deny", "satisfy", "auth_basic", "auth_basic_user_file"}

func regexLocation(n *node) bool {
	v := n.Values()
	switch len(v) {
	case 1:
		return strings.HasPrefix(v[0], "~")
	case 2:
		return v[0] == "~" || v[0] == "~*"
	}
	return false
}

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

func nestedCopy(text string) string {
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
	var add []string
	if !has("satisfy") {
		add = append(add, "satisfy all;")
	}
	if !has("allow", "deny") {
		add = append(add, "allow all;")
	}
	if !has("auth_basic") {
		add = append(add, "auth_basic off;")
	}
	if len(add) == 0 {
		return text
	}
	if f, err = f.Insert(n, nil, strings.Join(add, "\n")); err != nil {
		return text
	}
	return f.String()
}

func syncProtected(text string) string {
	f, err := nginxconf.ParseString(text)
	if err != nil {
		return text
	}
	var copies []string
	for _, n := range fileLocations(f) {
		if regexLocation(n) {
			copies = append(copies, nestedCopy(f.NodeText(n)))
		}
	}
	want, err := nginxconf.ParseString(strings.Join(copies, "\n"))
	if err != nil {
		return text
	}
	for i := range fileLocations(f) {
		for {
			n := fileLocations(f)[i]
			inner := shellInner(n)
			if inner == nil {
				break
			}
			cur := slices.DeleteFunc(slices.Clone(n.Block), func(c *node) bool { return c.Name != "location" || !regexLocation(c) })
			if slices.EqualFunc(cur, want.Nodes, func(a, b *node) bool { return nginxconf.Equal(a, b, f.Src, want.Src) }) {
				break
			}
			if len(cur) > 0 {
				if f, err = f.Delete(cur[len(cur)-1]); err != nil {
					return text
				}
				continue
			}
			var after *node
			if k := slices.Index(n.Block, inner); k > 0 {
				after = n.Block[k-1]
			}
			if f, err = f.Insert(n, after, strings.Join(copies, "\n")); err != nil {
				return text
			}
			break
		}
	}
	return f.String()
}

var accessField = regexp.MustCompile(`(?m)^[ \t]*# field: spec\.locations\[\d+\]\.access$`)

func accessPaths(bases ...string) []string {
	var paths []string
	for _, base := range bases {
		f, err := nginxconf.ParseString(base)
		if err != nil {
			continue
		}
		for _, n := range fileLocations(f) {
			if v := n.Values(); len(v) == 1 && accessField.MatchString(f.Text(n)) && !slices.Contains(paths, v[0]) {
				paths = append(paths, v[0])
			}
		}
	}
	return paths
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
			out = append(out, indent+strings.ReplaceAll(it.text, "\n", "\n"+indent))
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

func flatText(f *nginxconf.File, n, inner *node) string {
	out := []string{"location " + n.Args[1].Raw + " {"}
	for _, it := range blockItems(f, n) {
		switch {
		case it.node == inner && !it.comment:
			out = append(out, indented(blockItems(f, inner), "    ", func(*node) bool { return true })...)
		case it.node == nil || it.node.Name != "location" || !regexLocation(it.node):
			out = append(out, "    "+strings.ReplaceAll(it.text, "\n", "\n    "))
		}
	}
	return strings.Join(append(out, "}"), "\n")
}

func shellPaths(text string) []string {
	f, err := nginxconf.ParseString(text)
	if err != nil {
		return nil
	}
	var paths []string
	for _, n := range fileLocations(f) {
		if shellInner(n) != nil {
			paths = append(paths, n.Values()[1])
		}
	}
	return paths
}

func flatten(text string) string {
	for {
		f, err := nginxconf.ParseString(text)
		if err != nil {
			return text
		}
		i := slices.IndexFunc(fileLocations(f), func(n *node) bool { return shellInner(n) != nil })
		if i < 0 {
			return text
		}
		n := fileLocations(f)[i]
		if f, err = f.Replace(n, flatText(f, n, shellInner(n))); err != nil {
			return text
		}
		text = f.String()
	}
}

func guardAccessPaths(text string, paths []string) string {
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
	return syncProtected(text)
}
