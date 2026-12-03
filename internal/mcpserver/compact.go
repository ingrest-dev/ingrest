package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ingrest-dev/ingrest/internal/auth"
)

const (
	KindRead    = "read"
	KindWrite   = "write"
	KindDestroy = "destroy"

	searchTool = "ingrest_search"
	metaPrefix = "ingrest_"
)

func kindOf(t *tool) string {
	switch {
	case t.op.ReadOnly:
		return KindRead
	case t.op.Destructive:
		return KindDestroy
	}
	return KindWrite
}

var kindOrder = map[string]int{KindRead: 0, KindWrite: 1, KindDestroy: 2}

type compactView struct {
	s       *Server
	p       *auth.Principal
	set     MCPSettings
	conn    Conn
	remotes bool
	tools   []*tool
	hidden  int
}

func (s *Server) compactView(p *auth.Principal, set MCPSettings, c Conn, remotes bool) *compactView {
	v := &compactView{s: s, p: p, set: set, conn: c, remotes: remotes}
	for _, t := range s.allTools() {
		if !c.allows(t) || !allowed(t, p, set) {
			continue
		}
		if runnable(t, p) {
			v.tools = append(v.tools, t)
		} else {
			v.hidden++
		}
	}
	return v
}

func (v *compactView) def(t *tool) *mcp.Tool {
	if v.remotes && t.nodeDef != nil {
		return t.nodeDef
	}
	return t.def
}

func (v *compactView) lookup(name string) (*tool, string) {
	for _, t := range v.tools {
		if t.def.Name == name {
			return t, ""
		}
	}
	for _, t := range v.s.allTools() {
		if t.def.Name == name && visible(t, v.p, v.set) {
			return nil, v.conn.refusal()
		}
	}
	msg := fmt.Sprintf("unknown tool %q", name)
	if near := v.match(tokens(name), name, "", 3); len(near) > 0 {
		names := make([]string, 0, len(near))
		for _, t := range near {
			names = append(names, t.def.Name)
		}
		msg += "; similar: " + strings.Join(names, ", ")
	}
	return nil, msg + "; find tools with " + searchTool
}

func (v *compactView) has(kind string) bool {
	return slices.ContainsFunc(v.tools, func(t *tool) bool { return kindOf(t) == kind })
}

func (v *compactView) match(query []string, raw, domain string, limit int) []*tool {
	type hit struct {
		t           *tool
		hits, score int
	}
	var out []hit
	for _, t := range v.tools {
		if domain != "" && t.domain != domain {
			continue
		}
		if len(query) == 0 && raw == "" {
			out = append(out, hit{t: t})
			continue
		}
		h, sc := v.s.searchDocs()[t].score(t.def.Name, t.domain, query, raw)
		if h > 0 {
			out = append(out, hit{t, h, sc})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.hits != b.hits {
			return a.hits > b.hits
		}
		if a.score != b.score {
			return a.score > b.score
		}
		if ka, kb := kindOrder[kindOf(a.t)], kindOrder[kindOf(b.t)]; ka != kb {
			return ka < kb
		}
		return a.t.def.Name < b.t.def.Name
	})
	out = out[:min(len(out), limit)]
	res := make([]*tool, 0, len(out))
	for _, h := range out {
		res = append(res, h.t)
	}
	return res
}

func (v *compactView) domains() map[string]int {
	out := map[string]int{}
	for _, t := range v.tools {
		out[t.domain]++
	}
	return out
}

func required(def *mcp.Tool) []string {
	schema, _ := def.InputSchema.(map[string]any)
	switch r := schema["required"].(type) {
	case []string:
		return r
	case []any:
		out := make([]string, 0, len(r))
		for _, x := range r {
			out = append(out, fmt.Sprint(x))
		}
		return out
	}
	return nil
}

func (v *compactView) summary(t *tool) map[string]any {
	item := map[string]any{"name": t.def.Name, "title": cut(t.op.Summary, searchTitleMax), "kind": kindOf(t), "domain": t.domain}
	if r := required(v.def(t)); len(r) > 0 {
		item["required"] = r
	}
	if t.dryRun {
		item["dry_run"] = true
	}
	return item
}

func (v *compactView) detail(t *tool) map[string]any {
	def := v.def(t)
	return map[string]any{
		"name": def.Name, "title": def.Title, "kind": kindOf(t), "domain": t.domain,
		"description": def.Description, "input_schema": def.InputSchema, "annotations": def.Annotations,
		"call": fmt.Sprintf("%s%s with tool=%q and arguments matching input_schema", metaPrefix, kindOf(t), def.Name),
	}
}

func (v *compactView) search(_ context.Context, _ *auth.Principal, args map[string]any) (any, error) {
	if name, _ := args["tool"].(string); name != "" {
		t, msg := v.lookup(name)
		if t == nil {
			return nil, errors.New(msg)
		}
		return v.detail(t), nil
	}
	query, _ := args["query"].(string)
	domain, _ := args["domain"].(string)
	limit := min(max(argInt(args, limitArg), 0), searchMaxLimit)
	if limit == 0 {
		limit = searchLimit
	}
	offset := argInt(args, offsetArg)
	out := v.searchMatches(query, domain, limit, offset)
	if v.hidden > 0 {
		out["hidden"] = fmt.Sprintf("%d destructive tools without a dry-run preview are hidden from this connection: %s", v.hidden, destructiveHelp)
	}
	return out, nil
}

func (v *compactView) searchMatches(query, domain string, limit, offset int) map[string]any {
	doms := v.domains()
	if domain != "" && doms[domain] == 0 {
		return map[string]any{"matches": []any{}, "domains": doms, "hint": fmt.Sprintf("no tools in domain %q for this connection", domain)}
	}
	all := v.match(tokens(query), strings.TrimSpace(query), domain, len(v.tools))
	if len(all) == 0 {
		return map[string]any{"matches": []any{}, "domains": doms, "hint": "nothing matched; search by a domain or other words"}
	}
	start := min(offset, len(all))
	end := min(start+limit, len(all))
	items := make([]map[string]any, 0, end-start)
	for _, t := range all[start:end] {
		items = append(items, v.summary(t))
	}
	out := map[string]any{"matches": items, "total": len(all)}
	if end < len(all) {
		out["next_offset"] = end
	}
	out["hint"] = "get the full input schema with " + searchTool + " tool=<name>, then call " + metaPrefix + "read, " + metaPrefix + "write or " + metaPrefix + "destroy by kind"
	return out
}

func (v *compactView) dispatch(kind string) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		name, raw, msg := metaArgs(req.Params.Arguments)
		if msg != "" {
			return errorResult(msg), nil
		}
		t, msg := v.lookup(name)
		if t == nil {
			return errorResult(msg), nil
		}
		if k := kindOf(t); k != kind {
			return errorResult(fmt.Sprintf("%s is a %s tool: call it with %s%s", name, k, metaPrefix, k)), nil
		}
		inner := &mcp.CallToolRequest{Session: req.Session, Params: &mcp.CallToolParamsRaw{Name: t.def.Name, Arguments: raw, Meta: req.Params.Meta}}
		return v.s.handler(t, v.p)(ctx, inner)
	}
}

func metaArgs(in json.RawMessage) (string, json.RawMessage, string) {
	var outer map[string]json.RawMessage
	if len(in) == 0 || json.Unmarshal(in, &outer) != nil || outer == nil {
		return "", nil, "arguments must be an object with tool and arguments"
	}
	for k := range outer {
		if k != "tool" && k != "arguments" {
			return "", nil, fmt.Sprintf("unknown argument %q; pass the tool's own arguments inside arguments", k)
		}
	}
	var name string
	if json.Unmarshal(outer["tool"], &name) != nil || name == "" {
		return "", nil, "tool is required: a name from " + searchTool
	}
	raw := bytes.TrimSpace(outer["arguments"])
	if len(raw) > 0 && raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil && strings.HasPrefix(strings.TrimSpace(s), "{") {
			raw = []byte(s)
		}
	}
	if bytes.Equal(raw, []byte("null")) {
		raw = nil
	}
	return name, raw, ""
}

var metaSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"tool":      map[string]any{"type": "string", "description": "Tool name from " + searchTool},
		"arguments": map[string]any{"type": "object", "description": "Arguments of that tool, as its input_schema from " + searchTool + " describes"},
	},
	"required":             []string{"tool"},
	"additionalProperties": false,
}

func (v *compactView) openWorld(kind string) bool {
	return slices.ContainsFunc(v.tools, func(t *tool) bool { return kindOf(t) == kind && t.op.External })
}

type metaTool struct {
	def *mcp.Tool
	run mcp.ToolHandler
}

func (v *compactView) metaTools() []metaTool {
	f, tr := false, true
	search := nativeTool(searchTool, "Find Ingrest tools",
		"Searches every operation of this connection by words, a domain, or an exact tool name. Without tool it returns matches with name, kind and required arguments; with tool it returns that tool's description and input schema. Call the tool with "+metaPrefix+"read, "+metaPrefix+"write or "+metaPrefix+"destroy according to its kind.",
		map[string]any{
			"query":   map[string]any{"type": "string", "description": "Words such as \"restart container\" or \"postgres backup\""},
			"domain":  map[string]any{"type": "string", "description": "Only this domain, for example sites or postgres; alone it lists the domain"},
			"tool":    map[string]any{"type": "string", "description": "Exact tool name: returns its description and input schema"},
			offsetArg: map[string]any{"type": "integer", "minimum": 0, "description": "Matches to skip"},
			limitArg:  map[string]any{"type": "integer", "minimum": 1, "maximum": searchMaxLimit, "description": "Most matches to return, 25 by default"},
		}, nil, v.search)
	out := []metaTool{{def: search.def, run: v.s.handler(search, v.p)}}
	for _, m := range []struct {
		kind, title, desc string
		ann               *mcp.ToolAnnotations
	}{
		{KindRead, "Run a read tool", "Runs a tool of kind read. Reads change nothing.", &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, DestructiveHint: &f, OpenWorldHint: new(v.openWorld(KindRead))}},
		{KindWrite, "Run a write tool", "Runs a tool of kind write: changes that keep data, such as creating, updating, starting or deploying.", &mcp.ToolAnnotations{DestructiveHint: &f, OpenWorldHint: new(v.openWorld(KindWrite))}},
		{KindDestroy, "Run a destructive tool", "Runs a tool of kind destroy: data loss, outage, removed protection or arbitrary code. The first call returns plan_id; call again with the same tool, the same arguments and plan_id inside arguments to apply it. Tools with dry_run can preview without a plan.", &mcp.ToolAnnotations{DestructiveHint: &tr, OpenWorldHint: new(v.openWorld(KindDestroy))}},
	} {
		if !v.has(m.kind) {
			continue
		}
		def := &mcp.Tool{Name: metaPrefix + m.kind, Title: m.title, Description: m.title + "\n\n" + m.desc, InputSchema: maps.Clone(metaSchema), Annotations: m.ann}
		out = append(out, metaTool{def: def, run: v.dispatch(m.kind)})
	}
	return out
}
