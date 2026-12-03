package nginxconf

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

type Issue struct {
	Line      int    `json:"line"`
	Col       int    `json:"col"`
	Directive string `json:"directive,omitempty"`
	Msg       string `json:"message"`
}

var dataBlocks = []string{"map", "geo", "geoip2", "types", "split_clients", "charset_map", "match"}

func childContext(parent Context, name string) (Context, bool) {
	switch parent {
	case CtxMain:
		switch name {
		case "events":
			return CtxEvents, true
		case "http":
			return CtxHTTP, true
		case "stream":
			return CtxStream, true
		case "mail":
			return CtxMail, true
		}
	case CtxHTTP:
		switch name {
		case "server":
			return CtxServer, true
		case "upstream":
			return CtxUpstream, true
		}
	case CtxServer:
		switch name {
		case "location":
			return CtxLocation, true
		case "if":
			return CtxServerIf, true
		}
	case CtxLocation, CtxLocationIf:
		switch name {
		case "location":
			return CtxLocation, true
		case "if":
			return CtxLocationIf, true
		case "limit_except":
			return CtxLimitExcept, true
		}
	case CtxStream:
		switch name {
		case "server":
			return CtxStreamServer, true
		case "upstream":
			return CtxStreamUpstream, true
		}
	case CtxMail:
		if name == "server" {
			return CtxMailServer, true
		}
	}
	return "", false
}

func Validate(f *File, ctx Context, t *Table) []Issue {
	var issues []Issue
	validate(f, f.Nodes, ctx, t, &issues)
	return issues
}

func validate(f *File, nodes []*Node, ctx Context, t *Table, issues *[]Issue) {
	for _, n := range nodes {
		if msg := check(n, ctx, t); msg != "" {
			line, col := f.pos(n.Start)
			*issues = append(*issues, Issue{Line: line, Col: col, Directive: n.Name, Msg: msg})
			continue
		}
		if !n.HasBlock || n.Lua || slices.Contains(dataBlocks, n.Name) {
			continue
		}
		if child, ok := childContext(ctx, n.Name); ok {
			validate(f, n.Block, child, t, issues)
		}
	}
}

func check(n *Node, ctx Context, t *Table) string {
	if t == nil {
		return ""
	}
	forms, ok := t.Directives[n.Name]
	if !ok {
		return fmt.Sprintf("unknown directive %q", n.Name)
	}
	var here []Form
	for _, f := range forms {
		if slices.Contains(f.Contexts, ctx) {
			here = append(here, f)
		}
	}
	if len(here) == 0 {
		return fmt.Sprintf("%q is not allowed in %s", n.Name, ctxName(ctx))
	}
	var shape []Form
	for _, f := range here {
		if f.Block == n.HasBlock {
			shape = append(shape, f)
		}
	}
	if len(shape) == 0 {
		if n.HasBlock {
			return fmt.Sprintf("%q has no block, end it with \";\"", n.Name)
		}
		return fmt.Sprintf("%q needs a block", n.Name)
	}
	for _, f := range shape {
		if !f.accepts(len(n.Args)) {
			continue
		}
		if f.Flag {
			if v := strings.ToLower(n.Args[0].Value); v != "on" && v != "off" {
				return fmt.Sprintf("%q takes on or off, not %q", n.Name, n.Args[0].Value)
			}
		}
		return ""
	}
	return fmt.Sprintf("%q takes %s, got %d", n.Name, shape[0].Usage(), len(n.Args))
}

func ctxName(c Context) string {
	switch c {
	case CtxMain:
		return "the main context"
	case CtxServerIf, CtxLocationIf:
		return "if blocks"
	case CtxLimitExcept:
		return "limit_except blocks"
	case CtxStreamServer:
		return "stream server blocks"
	case CtxStreamUpstream:
		return "stream upstream blocks"
	case CtxMailServer:
		return "mail server blocks"
	}
	return string(c) + " blocks"
}

type Socket struct {
	Line, Col int
	Directive string
	Path      string
}

var (
	socketArg        = regexp.MustCompile(`unix:(/[^:;\s]+)`)
	socketDirectives = []string{"proxy_pass", "grpc_pass", "fastcgi_pass", "uwsgi_pass", "scgi_pass", "memcached_pass", "server"}
)

func UnixSockets(f *File) []Socket {
	var out []Socket
	var walk func(nodes []*Node)
	walk = func(nodes []*Node) {
		for _, n := range nodes {
			if n.Lua {
				continue
			}
			if slices.Contains(socketDirectives, n.Name) {
				for _, a := range n.Args {
					m := socketArg.FindStringSubmatch(a.Value)
					if m == nil || strings.Contains(m[1], "$") {
						continue
					}
					line, col := f.pos(a.Start)
					out = append(out, Socket{Line: line, Col: col, Directive: n.Name, Path: m[1]})
				}
			}
			walk(n.Block)
		}
	}
	walk(f.Nodes)
	return out
}

type ReadPath struct {
	Directive string
	Path      string
	Dir       bool
	Dynamic   bool
}

func ReadPaths(f *File, under string) []ReadPath {
	prefix := strings.TrimSuffix(under, "/") + "/"
	var out []ReadPath
	var walk func(nodes []*Node)
	walk = func(nodes []*Node) {
		for _, n := range nodes {
			if n.Lua {
				continue
			}
			dir := n.Name == "root" || n.Name == "alias"
			for i, a := range n.Args {
				v := a.Value
				dynamic := strings.Contains(v, "$")
				switch {
				case dir && i == 0 && dynamic && !strings.HasPrefix(v, prefix):
					out = append(out, ReadPath{Directive: n.Name, Dir: true, Dynamic: true})
				case !strings.HasPrefix(v, prefix):
				case dynamic:
					out = append(out, ReadPath{Directive: n.Name, Path: v[:strings.Index(v, "$")], Dir: dir, Dynamic: true})
				default:
					out = append(out, ReadPath{Directive: n.Name, Path: v, Dir: dir})
				}
			}
			walk(n.Block)
		}
	}
	walk(f.Nodes)
	return out
}
