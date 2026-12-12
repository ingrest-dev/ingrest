package nginxconf

import (
	"slices"
	"strings"
)

const indentUnit = "    "

func Quote(arg string) string {
	if arg != "" && !strings.ContainsAny(arg, " \t\r\n;{}\"'") && arg[0] != '#' {
		return arg
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`, "\r", `\r`).Replace(arg) + `"`
}

func (f *File) Splice(start, end int, text string) (*File, error) {
	src := make([]byte, 0, len(f.Src)-(end-start)+len(text))
	src = append(src, f.Src[:start]...)
	src = append(src, text...)
	src = append(src, f.Src[end:]...)
	return Parse(src)
}

func (f *File) lineStart(pos int) int {
	for pos > 0 && f.Src[pos-1] != '\n' {
		pos--
	}
	return pos
}

func (f *File) lineEnd(pos int) int {
	for pos < len(f.Src) && f.Src[pos] != '\n' {
		pos++
	}
	return pos
}

func (f *File) Indent(n *Node) string {
	ls := f.lineStart(n.Start)
	prefix := string(f.Src[ls:n.Start])
	if strings.TrimLeft(prefix, " \t") != "" {
		return leading(prefix)
	}
	return prefix
}

func leading(s string) string {
	return s[:len(s)-len(strings.TrimLeft(s, " \t"))]
}

func (f *File) childIndent(parent *Node) string {
	var children []*Node
	if parent == nil {
		children = f.Nodes
	} else {
		children = parent.Block
	}
	if len(children) > 0 && (parent == nil || f.startsLine(children[0])) {
		return f.Indent(children[0])
	}
	if parent == nil {
		return ""
	}
	return f.Indent(parent) + indentUnit
}

func (f *File) startsLine(n *Node) bool {
	return strings.TrimLeft(string(f.Src[f.lineStart(n.Start):n.Start]), " \t") == ""
}

func Reindent(text, indent string) string { return reindent(text, indent) }

func reindent(text, indent string) string {
	text = strings.TrimRight(text, "\n")
	var quoted map[int]bool
	if f, err := ParseString(text); err == nil {
		quoted = f.quotedLines(f.Nodes)
	}
	lines := strings.Split(text, "\n")
	pos := 0
	for i, l := range lines {
		start := pos
		pos += len(l) + 1
		if i > 0 && l != "" && !quoted[start] {
			lines[i] = indent + l
		}
	}
	return strings.Join(lines, "\n")
}

func (f *File) quotedLines(nodes []*Node) map[int]bool {
	out := map[int]bool{}
	mark := func(start, end int) {
		for i := start; i < end; i++ {
			if f.Src[i] == '\n' {
				out[i+1] = true
			}
		}
	}
	Walk(nodes, func(n *Node) bool {
		mark(n.Start, n.NameEnd)
		for _, a := range n.Args {
			mark(a.Start, a.End)
		}
		return true
	})
	for _, s := range f.luaStrs {
		mark(s[0], s[1])
	}
	return out
}

func (f *File) QuotedLines() map[int]bool { return f.quotedLines(f.Nodes) }

func IndentLines(text, indent string) string {
	var quoted map[int]bool
	if f, err := ParseString(text); err == nil {
		quoted = f.quotedLines(f.Nodes)
	}
	lines := strings.Split(text, "\n")
	pos := 0
	for i, l := range lines {
		start := pos
		pos += len(l) + 1
		if !quoted[pos] {
			l = strings.TrimRight(l, " \t\r")
		}
		if !quoted[start] {
			l = indent + l
		}
		lines[i] = l
	}
	return strings.Join(lines, "\n")
}

func (f *File) restOfLineBlank(pos int) bool {
	rest := strings.TrimLeft(string(f.Src[pos:f.lineEnd(pos)]), " \t\r")
	return rest == "" || rest[0] == '#'
}

func (f *File) SetArgs(n *Node, args ...string) (*File, error) {
	raws := make([]string, len(args))
	for i, a := range args {
		raws[i] = Quote(a)
		if i < len(n.Args) && n.Args[i].Value == a {
			raws[i] = n.Args[i].Raw
		}
	}
	return f.setRaw(n, raws)
}

func (f *File) setRaw(n *Node, raws []string) (*File, error) {
	text := strings.Join(raws, " ")
	if len(n.Args) == 0 {
		if text == "" {
			return f, nil
		}
		return f.Splice(n.NameEnd, n.NameEnd, " "+text)
	}
	start := n.Args[0].Start
	end := n.Args[len(n.Args)-1].End
	if text == "" {
		start = n.NameEnd
	}
	return f.Splice(start, end, text)
}

func (f *File) Insert(parent, after *Node, text string) (*File, error) {
	indent := f.childIndent(parent)
	if after != nil && f.startsLine(after) {
		indent = f.Indent(after)
	}
	body := reindent(text, indent)
	var pos int
	switch {
	case after != nil:
		pos = after.End
	case parent == nil:
		return f.Splice(0, 0, body+"\n")
	default:
		pos = parent.Open + 1
	}
	ins := "\n" + indent + body
	if f.restOfLineBlank(pos) {
		pos = f.lineEnd(pos)
		return f.Splice(pos, pos, ins)
	}
	end := pos
	for end < len(f.Src) && (f.Src[end] == ' ' || f.Src[end] == '\t') {
		end++
	}
	if parent != nil && end == parent.Close {
		return f.Splice(pos, end, ins+"\n"+f.Indent(parent))
	}
	return f.Splice(pos, end, ins+"\n"+indent)
}

func (f *File) Append(parent *Node, text string) (*File, error) {
	var children []*Node
	if parent == nil {
		children = f.Nodes
	} else {
		children = parent.Block
	}
	if len(children) == 0 {
		if parent == nil {
			text = strings.TrimRight(text, "\n") + "\n"
			if len(f.Src) > 0 && f.Src[len(f.Src)-1] != '\n' {
				text = "\n" + text
			}
			return f.Splice(len(f.Src), len(f.Src), text)
		}
		return f.Insert(parent, nil, text)
	}
	return f.Insert(parent, children[len(children)-1], text)
}

func (f *File) Delete(n *Node) (*File, error) {
	start, end := n.Start, n.End
	ls := f.lineStart(start)
	if strings.TrimLeft(string(f.Src[ls:start]), " \t") == "" && f.restOfLineBlank(end) {
		start = ls
		end = f.lineEnd(end)
		if end < len(f.Src) {
			end++
		} else if start > 0 {
			start--
		}
	}
	return f.Splice(start, end, "")
}

func (f *File) Replace(n *Node, text string) (*File, error) {
	return f.Splice(n.Start, n.End, reindent(text, f.Indent(n)))
}

func Find(nodes []*Node, name string, args ...string) *Node {
	for _, n := range nodes {
		if n.Name == name && len(n.Args) >= len(args) && slices.Equal(n.Values()[:len(args)], args) {
			return n
		}
	}
	return nil
}

func FindAll(nodes []*Node, name string) []*Node {
	var out []*Node
	for _, n := range nodes {
		if n.Name == name {
			out = append(out, n)
		}
	}
	return out
}
