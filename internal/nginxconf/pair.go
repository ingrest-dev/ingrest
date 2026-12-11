package nginxconf

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
)

type locator func(f *File, path []string) *Node

type serverList struct {
	parent []string
	at     map[string]int
	texts  []string
	fresh  int
}

type pairing struct {
	lists map[string]*serverList
	order []string
}

func listID(path []string) string { return strings.Join(path, "\x00") }

func isServer(n *Node) bool { return n.Name == "server" && n.HasBlock }

func childLine(n *Node) string {
	switch n.Name {
	case "listen":
		return baseKey(n)
	case "server_name":
		return "server_name " + strings.Join(slices.Sorted(slices.Values(n.Values())), " ")
	}
	return summary(n)
}

func ident(server *Node) string {
	var ids []string
	for _, c := range server.Block {
		if c.Name == "listen" || c.Name == "server_name" {
			ids = append(ids, childLine(c))
		}
	}
	slices.Sort(ids)
	return strings.Join(ids, "\n")
}

func childLines(server *Node, withIdent bool) map[string]int {
	out := map[string]int{}
	for _, c := range server.Block {
		if withIdent || c.Name != "listen" && c.Name != "server_name" {
			out[childLine(c)]++
		}
	}
	return out
}

func shared(a, b map[string]int) int {
	n := 0
	for k, c := range a {
		n += min(c, b[k])
	}
	return n
}

func total(m map[string]int) int {
	n := 0
	for _, c := range m {
		n += c
	}
	return n
}

func equalServers(rf *File, ref []*Node, cf *File, conf []*Node, want func(i int) bool, claimed map[int]bool) map[int]int {
	out := map[int]int{}
	for i, n := range ref {
		if !isServer(n) || !want(i) {
			continue
		}
		for j, c := range conf {
			if isServer(c) && !claimed[j] && Equal(c, n, cf.Src, rf.Src) {
				out[i], claimed[j] = j, true
				break
			}
		}
	}
	return out
}

func pairServers(ref, conf []*Node, want func(i int) bool, claimed map[int]bool) map[int]int {
	type sig struct{ stem, id string }
	sigOf := func(n *Node) sig { return sig{baseKey(n), ident(n)} }
	refCount, confCount := map[sig]int{}, map[sig]int{}
	for _, n := range ref {
		if isServer(n) {
			refCount[sigOf(n)]++
		}
	}
	for j, n := range conf {
		if isServer(n) && !claimed[j] {
			confCount[sigOf(n)]++
		}
	}
	out := map[int]int{}
	for i, n := range ref {
		if !isServer(n) || !want(i) {
			continue
		}
		s := sigOf(n)
		if refCount[s] != 1 || confCount[s] != 1 {
			continue
		}
		for j, c := range conf {
			if isServer(c) && !claimed[j] && sigOf(c) == s {
				out[i], claimed[j] = j, true
				break
			}
		}
	}
	byOverlap(ref, conf, want, claimed, out, true)
	byOverlap(ref, conf, want, claimed, out, false)
	return out
}

func byOverlap(ref, conf []*Node, want func(i int) bool, claimed map[int]bool, out map[int]int, majority bool) {
	type cand struct{ i, j, cost int }
	var cands []cand
	for i, n := range ref {
		if _, done := out[i]; done || !isServer(n) || !want(i) {
			continue
		}
		li := childLines(n, majority)
		for j, c := range conf {
			if !isServer(c) || claimed[j] || baseKey(c) != baseKey(n) {
				continue
			}
			lj := childLines(c, majority)
			s, ni, nj := shared(li, lj), total(li), total(lj)
			if s > 0 && s*2 >= ni && (majority || s*2 >= nj) || majority && ni == 0 && nj == 0 {
				cands = append(cands, cand{i, j, ni + nj - 2*s})
			}
		}
	}
	slices.SortStableFunc(cands, func(a, b cand) int { return cmp.Compare(a.cost, b.cost) })
	for _, c := range cands {
		if _, done := out[c.i]; done || claimed[c.j] {
			continue
		}
		out[c.i], claimed[c.j] = c.j, true
	}
}

func newPairing(conf *File, refs ...*File) *pairing {
	p := &pairing{lists: map[string]*serverList{}}
	paths := map[string][]string{}
	var walk func(path []string, list []*Node)
	walk = func(path []string, list []*Node) {
		if slices.ContainsFunc(list, isServer) {
			paths[listID(path)] = path
		}
		for i, k := range keys(list) {
			if n := list[i]; n.HasBlock && !n.Lua && !isServer(n) {
				walk(append(slices.Clone(path), k), n.Block)
			}
		}
	}
	for _, ref := range refs {
		walk(nil, ref.Nodes)
	}
	for id := range paths {
		p.order = append(p.order, id)
	}
	slices.SortFunc(p.order, func(a, b string) int {
		return cmp.Or(cmp.Compare(len(paths[a]), len(paths[b])), cmp.Compare(a, b))
	})
	for _, id := range p.order {
		path := paths[id]
		l := &serverList{parent: path, fresh: -1}
		p.lists[id] = l
		list, ok := p.list(conf, path)
		if !ok {
			continue
		}
		l.at = map[string]int{}
		claimed := map[int]bool{}
		for r, ref := range refs {
			var rl []*Node
			if len(path) == 0 {
				rl = ref.Nodes
			} else if parent := Locate(ref, path); parent != nil {
				rl = parent.Block
			}
			rk := keys(rl)
			want := func(i int) bool { _, seen := l.at[rk[i]]; return !seen }
			var pairs map[int]int
			if r == 0 {
				pairs = pairServers(rl, list, want, claimed)
			} else {
				pairs = equalServers(ref, rl, conf, list, want, claimed)
			}
			for i, n := range rl {
				if !isServer(n) || !want(i) {
					continue
				}
				l.at[rk[i]] = -1
				if j, ok := pairs[i]; ok {
					l.at[rk[i]] = j
				}
			}
		}
		l.texts = texts(conf, list)
	}
	return p
}

func texts(f *File, list []*Node) []string {
	out := make([]string, len(list))
	for i, n := range list {
		out[i] = f.Text(n)
	}
	return out
}

func (p *pairing) list(f *File, path []string) ([]*Node, bool) {
	if len(path) == 0 {
		return f.Nodes, true
	}
	parent := p.locate(f, path)
	if parent == nil {
		return nil, false
	}
	return parent.Block, true
}

func (p *pairing) locate(f *File, path []string) *Node {
	var cur *Node
	for i, k := range path {
		list := children(f, cur)
		if l := p.lists[listID(path[:i])]; l != nil && l.at != nil {
			if j, ok := l.at[k]; ok {
				if j < 0 || j >= len(list) {
					return nil
				}
				cur = list[j]
				continue
			}
		}
		j := slices.Index(keys(list), k)
		if j < 0 {
			return nil
		}
		cur = list[j]
	}
	return cur
}

func (p *pairing) keysOf(path []string, list []*Node) []string {
	ks := keys(list)
	l := p.lists[listID(path)]
	if l == nil || l.at == nil {
		return ks
	}
	inv := make(map[int]string, len(l.at))
	for k, j := range l.at {
		if j >= 0 {
			inv[j] = k
		}
	}
	for i, n := range list {
		if !isServer(n) {
			continue
		}
		if k, ok := inv[i]; ok {
			ks[i] = k
		} else {
			ks[i] = "server\x00own#" + strconv.Itoa(i)
		}
	}
	return ks
}

func (p *pairing) path(f *File, n *Node) []string {
	var chain []*Node
	for c := n; c != nil; c = c.Parent {
		chain = append(chain, c)
	}
	var path []string
	for _, c := range slices.Backward(chain) {
		list := children(f, c.Parent)
		path = append(path, p.keysOf(path, list)[slices.Index(list, c)])
	}
	return path
}

func (p *pairing) sync(f *File) {
	for _, id := range p.order {
		l := p.lists[id]
		l.fresh = -1
		if l.at == nil {
			continue
		}
		list, ok := p.list(f, l.parent)
		if !ok {
			l.at = nil
			continue
		}
		now := texts(f, list)
		old := l.texts
		l.texts = now
		if slices.Equal(old, now) {
			continue
		}
		pre := 0
		for pre < len(old) && pre < len(now) && old[pre] == now[pre] {
			pre++
		}
		suf := 0
		for suf < len(old)-pre && suf < len(now)-pre && old[len(old)-1-suf] == now[len(now)-1-suf] {
			suf++
		}
		gone, added := len(old)-pre-suf, len(now)-pre-suf
		if gone == 0 && added == 1 {
			l.fresh = pre
		}
		for k, j := range l.at {
			switch {
			case j < pre:
			case j >= len(old)-suf:
				l.at[k] = j + len(now) - len(old)
			case j-pre >= added:
				l.at[k] = -1
			}
		}
	}
}

func (p *pairing) placed(path []string) {
	if len(path) == 0 {
		return
	}
	l := p.lists[listID(path[:len(path)-1])]
	if l == nil || l.at == nil || l.fresh < 0 {
		return
	}
	k := path[len(path)-1]
	if j, ok := l.at[k]; ok && j < 0 {
		l.at[k] = l.fresh
	}
}

func BaseOf(conf, base *File, n *Node) *Node {
	return Locate(base, newPairing(conf, base).path(conf, n))
}

func defaultAddrs(server *Node) []string {
	var out []string
	for _, c := range server.Block {
		if v := c.Values(); c.Name == "listen" && len(v) > 0 && slices.Contains(v, "default_server") {
			out = append(out, v[0])
		}
	}
	return out
}

func (p *pairing) clash(f *File, parentPath []string, server *Node) bool {
	if server == nil || !isServer(server) {
		return false
	}
	addrs := defaultAddrs(server)
	l := p.lists[listID(parentPath)]
	if len(addrs) == 0 || l == nil || l.at == nil {
		return false
	}
	list, ok := p.list(f, parentPath)
	if !ok {
		return false
	}
	paired := map[int]bool{}
	for _, j := range l.at {
		paired[j] = true
	}
	for j, c := range list {
		if isServer(c) && !paired[j] && slices.ContainsFunc(defaultAddrs(c), func(a string) bool { return slices.Contains(addrs, a) }) {
			return true
		}
	}
	return false
}
