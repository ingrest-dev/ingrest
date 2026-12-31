package nginxconf

import (
	"fmt"
	"slices"
	"strings"
)

const Marker = "# field: "

var firstArgKeys = []string{
	"add_header", "more_set_headers", "more_clear_headers", "proxy_set_header", "grpc_set_header", "fastcgi_param",
	"set", "proxy_hide_header", "fastcgi_hide_header", "proxy_pass_header", "allow", "deny", "include",
	"proxy_cache_path", "limit_req_zone", "limit_conn_zone", "sub_filter", "proxy_cache_valid", "fastcgi_cache_valid",
	"load_module", "log_format", "lua_shared_dict", "limit_req",
}

var allArgKeys = []string{"listen", "location", "if", "upstream", "map", "geo", "split_clients", "limit_except", "match", "geoip2"}

func baseKey(n *Node) string {
	vals := n.Values()
	switch {
	case n.Name == "listen":
		vals = slices.DeleteFunc(slices.Clone(vals), func(v string) bool { return v == "reuseport" })
		return n.Name + " " + strings.Join(vals, " ")
	case slices.Contains(allArgKeys, n.Name), n.Lua, strings.HasSuffix(n.Name, "_by_lua"):
		return n.Name + " " + strings.Join(vals, " ")
	case n.Name == "server" && n.HasBlock:
		if httpsRedirect(n) {
			return "server redirect"
		}
		return "server" + serverRole(n)
	case n.Name == "server" && len(vals) > 0:
		return "server " + vals[0]
	case n.Name == "more_set_headers" && len(vals) > 0:
		name, _, _ := strings.Cut(vals[len(vals)-1], ":")
		return n.Name + " " + strings.ToLower(name)
	case slices.Contains(firstArgKeys, n.Name) && len(vals) > 0:
		k := vals[0]
		if strings.HasSuffix(n.Name, "_header") || n.Name == "add_header" {
			k = strings.ToLower(k)
		}
		return n.Name + " " + k
	}
	return n.Name
}

func serverRole(server *Node) string {
	role := ""
	for _, l := range FindAll(server.Block, "listen") {
		vals := l.Values()
		if len(vals) == 0 {
			continue
		}
		if strings.HasPrefix(vals[0], "unix:") && (strings.HasSuffix(vals[0], "/api.sock") || strings.HasSuffix(vals[0], "/stream.sock")) {
			return " api"
		}
		if slices.Contains(vals, "default_server") {
			role = " default"
		}
	}
	return role
}

func httpsRedirect(server *Node) bool {
	loc := Find(server.Block, "location", "/")
	if loc == nil || len(loc.Args) != 1 {
		return false
	}
	ret := Find(loc.Block, "return")
	if ret == nil || len(ret.Args) != 2 {
		return false
	}
	code := ret.Args[0].Value
	return (code == "301" || code == "302" || code == "307" || code == "308") && strings.HasPrefix(ret.Args[1].Value, "https://")
}

var keyEscape = strings.NewReplacer(`\`, `\\`, "#", `\#`)

func keys(nodes []*Node) []string {
	out := make([]string, len(nodes))
	seen := map[string]int{}
	for i, n := range nodes {
		k := keyEscape.Replace(baseKey(n))
		if c := seen[k]; c > 0 {
			out[i] = fmt.Sprintf("%s#%d", k, c)
		} else {
			out[i] = k
		}
		seen[k]++
	}
	return out
}

func children(f *File, parent *Node) []*Node {
	if parent == nil {
		return f.Nodes
	}
	return parent.Block
}

func Locate(f *File, path []string) *Node {
	var cur *Node
	for _, k := range path {
		list := children(f, cur)
		i := slices.Index(keys(list), k)
		if i < 0 {
			return nil
		}
		cur = list[i]
	}
	return cur
}

func keyIn(list []*Node, n *Node) string {
	if list == nil {
		return ""
	}
	return keys(list)[slices.Index(list, n)]
}

func (f *File) Path(n *Node) []string {
	var path []string
	for c := n; c != nil; c = c.Parent {
		list := f.Nodes
		if c.Parent != nil {
			list = c.Parent.Block
		}
		path = append([]string{keyIn(list, c)}, path...)
	}
	return path
}

func sameArg(a, b string) bool {
	if a == b {
		return true
	}
	x, y := strings.TrimSuffix(a, "s"), strings.TrimSuffix(b, "s")
	return x == y && x != "" && strings.Trim(x, "0123456789") == ""
}

func sameArgs(a, b []string) bool { return slices.EqualFunc(a, b, sameArg) }

func Equal(a, b *Node, src, srcB []byte) bool {
	if a.Name != b.Name || a.HasBlock != b.HasBlock || a.Lua != b.Lua || !sameArgs(a.Values(), b.Values()) {
		return false
	}
	if a.Lua {
		return luaShape(a, src) == luaShape(b, srcB)
	}
	if len(a.Block) != len(b.Block) {
		return false
	}
	for i := range a.Block {
		if !Equal(a.Block[i], b.Block[i], src, srcB) {
			return false
		}
	}
	return true
}

func luaShape(n *Node, src []byte) string {
	words := func(start, end int) string { return strings.Join(strings.Fields(string(src[start:end])), " ") }
	lx := &lexer{src: src}
	if !n.HasBlock || n.Close <= n.Open {
		return ""
	}
	if _, err := lx.luaBlock(n.Open); err != nil {
		return words(n.Open+1, n.Close)
	}
	var b strings.Builder
	at := n.Open + 1
	for _, s := range lx.strs {
		b.WriteString(words(at, s[0]))
		b.WriteByte(0)
		b.Write(src[s[0]:s[1]])
		b.WriteByte(0)
		at = s[1]
	}
	b.WriteString(words(at, n.Close))
	return b.String()
}

func (f *File) Tag(n *Node) string {
	for c := n; c != nil; c = c.Parent {
		tag := ""
		for _, cm := range f.Comments {
			if cm.Parent == c.Parent && cm.Start < c.Start && strings.HasPrefix(cm.Text, Marker) {
				tag = strings.TrimSpace(strings.TrimPrefix(cm.Text, Marker))
			}
		}
		if tag != "" {
			return tag
		}
	}
	return ""
}

func (f *File) NodeText(n *Node) string {
	indent := f.Indent(n)
	marker := map[int]bool{}
	for _, cm := range f.Comments {
		if cm.Start > n.Start && cm.Start < n.End && strings.HasPrefix(cm.Text, Marker) {
			marker[cm.Start] = true
		}
	}
	quoted := f.quotedLines([]*Node{n})
	lines := strings.Split(string(f.Src[n.Start:n.End]), "\n")
	out := lines[:1]
	pos := n.Start + len(lines[0]) + 1
	for _, l := range lines[1:] {
		start, at := pos, pos+len(l)-len(strings.TrimLeft(l, " \t"))
		pos += len(l) + 1
		switch {
		case quoted[start]:
			out = append(out, l)
		case !marker[at]:
			out = append(out, strings.TrimPrefix(l, indent))
		}
	}
	return strings.Join(out, "\n")
}

func StripMarkers(src string) string {
	lines := strings.SplitAfter(src, "\n")
	out := lines[:0]
	for _, l := range lines {
		if !strings.HasPrefix(strings.TrimSpace(l), Marker) {
			out = append(out, l)
		}
	}
	return strings.Join(out, "")
}

type opKind int

const (
	opSet opKind = iota
	opReplace
	opDelete
	opInsert
	opOrder
)

type op struct {
	kind  opKind
	path  []string
	after string
	from  *Node
	to    *Node
	tag   string
	was   []string
	order []string
}

func diff(base, next *File, path []string, a, b []*Node, ops *[]op) {
	ka, kb := keys(a), keys(b)
	first := make(map[string]int, len(ka))
	for i, k := range slices.Backward(ka) {
		first[k] = i
	}
	inNext := make(map[string]bool, len(kb))
	for _, k := range kb {
		inNext[k] = true
	}
	for j, n := range b {
		p := append(slices.Clone(path), kb[j])
		i, found := first[kb[j]]
		if !found {
			after := ""
			if j > 0 {
				after = kb[j-1]
			}
			*ops = append(*ops, op{kind: opInsert, path: p, after: after, to: n})
			continue
		}
		old := a[i]
		switch {
		case Equal(old, n, base.Src, next.Src):
		case old.HasBlock && n.HasBlock && !old.Lua && !n.Lua && slices.Equal(old.Values(), n.Values()):
			diff(base, next, p, old.Block, n.Block, ops)
		case !old.HasBlock && !n.HasBlock:
			*ops = append(*ops, op{kind: opSet, path: p, from: old, to: n})
		default:
			*ops = append(*ops, op{kind: opReplace, path: p, from: old, to: n})
		}
	}
	for i, k := range slices.Backward(ka) {
		if !inNext[k] {
			*ops = append(*ops, op{kind: opDelete, path: append(slices.Clone(path), k), from: a[i]})
		}
	}
	was := base.runs(a, ka)
	for _, r := range next.runs(b, kb) {
		if i := slices.IndexFunc(was, func(w run) bool { return w.id == r.id }); i >= 0 && moved(was[i].keys, r.keys) {
			*ops = append(*ops, op{kind: opOrder, path: slices.Clone(path), tag: r.tag, was: was[i].keys, order: r.keys})
		}
	}
}

type PatchResult struct {
	File      *File
	Base      *File
	Conflicts []string
}

func Patch(conf, base, next *File, force bool) (PatchResult, error) {
	return mergeFile(conf, base, next, force, false)
}

func PatchHold(conf, base, next *File, force bool) (PatchResult, error) {
	return mergeFile(conf, base, next, force, true)
}

func mergeFile(conf, base, next *File, force, hold bool) (PatchResult, error) {
	var ops []op
	diff(base, next, nil, base.Nodes, next.Nodes, &ops)
	res := PatchResult{File: conf, Base: next}
	var held []op
	conflict := func(o op) {
		tag := o.tag
		if o.to != nil {
			tag = next.Tag(o.to)
		}
		if tag == "" && o.from != nil {
			tag = base.Tag(o.from)
		}
		if tag == "" {
			tag = "conf"
		}
		if !slices.Contains(res.Conflicts, tag) {
			res.Conflicts = append(res.Conflicts, tag)
		}
		if hold || o.kind == opDelete {
			held = append(held, o)
		}
	}
	var err error
	f := conf
	for _, o := range ops {
		if o.kind == opOrder {
			var done bool
			if f, done, err = o.arrange(f, force); err != nil {
				return res, err
			}
			if !done {
				conflict(o)
			}
			continue
		}
		cur := Locate(f, o.path)
		switch o.kind {
		case opDelete:
			switch {
			case cur == nil:
			case Equal(cur, o.from, f.Src, base.Src) || force:
				f, err = f.Delete(cur)
			default:
				conflict(o)
			}
		case opSet, opReplace:
			switch {
			case cur == nil && force:
				f, err = place(f, next, o.path)
			case cur == nil:
				conflict(o)
			case Equal(cur, o.to, f.Src, next.Src):
			case Equal(cur, o.from, f.Src, base.Src) && o.kind == opSet:
				raws := make([]string, len(o.to.Args))
				for i, a := range o.to.Args {
					raws[i] = a.Raw
				}
				f, err = f.setRaw(cur, raws)
			case Equal(cur, o.from, f.Src, base.Src) || force:
				f, err = f.Replace(cur, next.NodeText(o.to))
			default:
				conflict(o)
			}
		case opInsert:
			parentPath := o.path[:len(o.path)-1]
			switch {
			case cur != nil && Equal(cur, o.to, f.Src, next.Src):
			case cur != nil && force:
				f, err = f.Replace(cur, next.NodeText(o.to))
			case cur != nil:
				conflict(o)
			case len(parentPath) > 0 && Locate(f, parentPath) == nil && !force:
				conflict(o)
			default:
				f, err = place(f, next, o.path)
			}
		}
		if err != nil {
			return res, err
		}
	}
	res.File = f
	for _, o := range held {
		if res.Base, err = unapplied(res.Base, base, o); err != nil {
			return res, err
		}
	}
	return res, nil
}

func unapplied(nb, base *File, o op) (*File, error) {
	switch o.kind {
	case opDelete:
		return keep(nb, base, o)
	case opOrder:
		if parent := Locate(nb, o.path); parent != nil || len(o.path) == 0 {
			return nb.reorder(parent, o.was)
		}
		return nb, nil
	}
	cur := Locate(nb, o.path)
	switch {
	case cur == nil:
		return nb, nil
	case o.kind == opInsert:
		return nb.Delete(cur)
	}
	return nb.Replace(cur, base.NodeText(o.from))
}

func Rebase(conf, next *File, take func(tag string) bool) (*File, error) {
	var ops []op
	diff(conf, next, nil, conf.Nodes, next.Nodes, &ops)
	f := conf
	var err error
	for _, o := range ops {
		cur := Locate(f, o.path)
		switch o.kind {
		case opSet, opReplace:
			if cur != nil && take(next.Tag(o.to)) {
				f, err = f.Replace(cur, next.NodeText(o.to))
			}
		case opInsert:
			if cur == nil && take(next.Tag(o.to)) {
				f, err = place(f, next, o.path)
			}
		}
		if err != nil {
			return f, err
		}
	}
	return f, nil
}

func place(f, next *File, path []string) (*File, error) {
	k := len(path) - 1
	for k > 0 && Locate(f, path[:k]) == nil {
		k--
	}
	node := Locate(next, path[:k+1])
	if node == nil || Locate(f, path[:k+1]) != nil {
		return f, nil
	}
	return insertLike(f, path[:k], next, node)
}

func keep(nb, base *File, o op) (*File, error) {
	parentPath := o.path[:len(o.path)-1]
	var parent *Node
	if len(parentPath) > 0 {
		if parent = Locate(nb, parentPath); parent == nil {
			return nb, nil
		}
	}
	text := base.NodeText(o.from)
	tag := base.Tag(o.from)
	after, ok := anchor(nb, parent, parentPath, base, o.from)
	list := children(nb, parent)
	var following *Node
	switch {
	case !ok:
	case after == nil && len(list) > 0:
		following = list[0]
	case after != nil:
		if i := slices.Index(list, after); i+1 < len(list) {
			following = list[i+1]
		}
	}
	if tag != "" {
		text = Marker + tag + "\n" + text
		if following != nil {
			if t := nb.Tag(following); t != tag {
				text += "\n" + Marker + t
			}
		}
	}
	if !ok {
		return nb.Append(parent, text)
	}
	return nb.Insert(parent, after, text)
}

func insertLike(f *File, parentPath []string, src *File, node *Node) (*File, error) {
	var parent *Node
	if len(parentPath) > 0 {
		parent = Locate(f, parentPath)
	}
	after, ok := anchor(f, parent, parentPath, src, node)
	if !ok {
		return f.Append(parent, src.NodeText(node))
	}
	return f.Insert(parent, after, src.NodeText(node))
}

func anchor(f *File, parent *Node, parentPath []string, src *File, node *Node) (*Node, bool) {
	siblings := children(src, node.Parent)
	ks := keys(siblings)
	i := slices.Index(siblings, node)
	for j := i - 1; j >= 0; j-- {
		if n := Locate(f, append(slices.Clone(parentPath), ks[j])); n != nil {
			return n, true
		}
	}
	list := children(f, parent)
	for j := i + 1; j < len(siblings); j++ {
		n := Locate(f, append(slices.Clone(parentPath), ks[j]))
		if n == nil {
			continue
		}
		if idx := slices.Index(list, n); idx > 0 {
			return list[idx-1], true
		}
		return nil, true
	}
	return nil, false
}

func Same(a, b string) bool {
	fa, err := ParseString(a)
	if err != nil {
		return false
	}
	fb, err := ParseString(b)
	if err != nil || len(fa.Nodes) != len(fb.Nodes) {
		return false
	}
	for i := range fa.Nodes {
		if !Equal(fa.Nodes[i], fb.Nodes[i], fa.Src, fb.Src) {
			return false
		}
	}
	return true
}

func Drift(conf, base *File) []string {
	var out []string
	for _, c := range Changes(conf, base) {
		if c.Tag != "" && !c.Nested && !slices.Contains(out, c.Tag) {
			out = append(out, c.Tag)
		}
	}
	return out
}

func (f *File) NodeAt(line int) *Node {
	var best *Node
	Walk(f.Nodes, func(n *Node) bool {
		start, _ := f.pos(n.Start)
		end, _ := f.pos(max(n.End-1, n.Start))
		if line >= start && line <= end {
			best = n
			return true
		}
		return false
	})
	return best
}
