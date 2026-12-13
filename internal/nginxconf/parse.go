package nginxconf

import "strings"

type Arg struct {
	Raw        string
	Value      string
	Start, End int
}

type Node struct {
	Name       string
	NameEnd    int
	Args       []Arg
	Start, End int
	Block      []*Node
	HasBlock   bool
	Open       int
	Close      int
	Lua        bool
	Line       int
	Parent     *Node
}

type Comment struct {
	Text   string
	Start  int
	Parent *Node
}

type File struct {
	Src      []byte
	Nodes    []*Node
	Comments []Comment
	lines    []int
	luaStrs  [][2]int
}

const maxDepth = 64

func (f *File) pos(off int) (line, col int) {
	if f.lines == nil {
		f.lines = lineStarts(f.Src)
	}
	return lineCol(f.lines, off)
}

func (n *Node) Values() []string {
	out := make([]string, len(n.Args))
	for i, a := range n.Args {
		out[i] = a.Value
	}
	return out
}

func (n *Node) Body(src []byte) string {
	if !n.HasBlock {
		return ""
	}
	return string(src[n.Open+1 : n.Close])
}

func (f *File) String() string { return string(f.Src) }

func (f *File) Text(n *Node) string { return string(f.Src[n.Start:n.End]) }

func Parse(src []byte) (*File, error) {
	p := parser{lx: lexer{src: src}, lines: lineStarts(src)}
	nodes, err := p.block(nil, 0)
	if err != nil {
		return nil, err
	}
	return &File{Src: src, Nodes: nodes, Comments: p.comments, lines: p.lines, luaStrs: p.lx.strs}, nil
}

func ParseString(s string) (*File, error) { return Parse([]byte(s)) }

type parser struct {
	lx       lexer
	comments []Comment
	lines    []int
}

func (p *parser) block(parent *Node, depth int) ([]*Node, error) {
	inner := depth > 0
	var nodes []*Node
	var cur *Node
	src := p.lx.src
	for {
		tok, err := p.lx.next()
		if err != nil {
			return nil, err
		}
		switch tok.kind {
		case tokComment:
			if cur == nil {
				p.comments = append(p.comments, Comment{Text: string(src[tok.start:tok.end]), Start: tok.start, Parent: parent})
			}
			continue
		case tokEOF:
			if cur != nil {
				return nil, p.lx.errAt(tok.start, "unexpected end of file, expecting \";\" or \"{\"")
			}
			if inner {
				return nil, p.lx.errAt(tok.start, "unexpected end of file, expecting \"}\"")
			}
			return nodes, nil
		case tokWord:
			raw := string(src[tok.start:tok.end])
			if cur == nil {
				line, _ := lineCol(p.lines, tok.start)
				cur = &Node{Name: unquote(raw, tok.quoted), Start: tok.start, NameEnd: tok.end, Line: line, Parent: parent}
				continue
			}
			cur.Args = append(cur.Args, Arg{Raw: raw, Value: unquote(raw, tok.quoted), Start: tok.start, End: tok.end})
		case tokSemi:
			if cur == nil {
				return nil, p.lx.errAt(tok.start, "unexpected \";\"")
			}
			cur.End = tok.end
			nodes = append(nodes, cur)
			cur = nil
		case tokOpen:
			if cur == nil {
				return nil, p.lx.errAt(tok.start, "unexpected \"{\"")
			}
			cur.HasBlock, cur.Open = true, tok.start
			if strings.HasSuffix(cur.Name, "_by_lua_block") {
				end, err := p.lx.luaBlock(tok.start)
				if err != nil {
					return nil, err
				}
				cur.Lua, cur.Close, cur.End = true, end, end+1
			} else {
				if depth >= maxDepth {
					return nil, p.lx.errAt(tok.start, "blocks are nested too deeply")
				}
				children, err := p.block(cur, depth+1)
				if err != nil {
					return nil, err
				}
				cur.Block = children
				cur.Close, cur.End = p.lx.pos-1, p.lx.pos
			}
			nodes = append(nodes, cur)
			cur = nil
		case tokClose:
			if cur != nil {
				return nil, p.lx.errAt(tok.start, "unexpected \"}\", expecting \";\"")
			}
			if !inner {
				return nil, p.lx.errAt(tok.start, "unexpected \"}\"")
			}
			return nodes, nil
		}
	}
}

func Walk(nodes []*Node, fn func(n *Node) bool) {
	for _, n := range nodes {
		if fn(n) {
			Walk(n.Block, fn)
		}
	}
}
