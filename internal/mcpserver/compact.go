package mcpserver

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/textx"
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
	name = textx.Cut(name, maxCallName)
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
		t     *tool
		score float64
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
		if sc := v.s.searchDocs().score(t, query, raw); sc > 0 {
			out = append(out, hit{t, sc})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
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

func (v *compactView) summary(t *tool) string {
	line := fmt.Sprintf("%s (%s): %s", t.def.Name, kindOf(t), cut(t.op.Summary, searchTitleMax))
	schema, _ := v.def(t).InputSchema.(map[string]any)
	if args := argSummary(schema); args != "" {
		line += " | args: " + args
	}
	return line
}

var briefSpec = map[string]struct{ tool, arg string }{"sites_patch": {"sites_update", "spec"}}

func (v *compactView) briefInput(t *tool) map[string]any {
	schema, _ := v.def(t).InputSchema.(map[string]any)
	from, ok := briefSpec[t.def.Name]
	if !ok {
		return schema
	}
	i := slices.IndexFunc(v.s.allTools(), func(x *tool) bool { return x.def.Name == from.tool })
	if i < 0 {
		return schema
	}
	src, _ := v.s.allTools()[i].def.InputSchema.(map[string]any)
	srcProps, _ := schemaProps(src)
	props, _ := schemaProps(schema)
	ref, _ := srcProps[from.arg].(map[string]any)
	own, _ := props[from.arg].(map[string]any)
	if ref == nil || own == nil {
		return schema
	}
	merged := maps.Clone(ref)
	if d, ok := own["description"]; ok {
		merged["description"] = d
	}
	props = maps.Clone(props)
	props[from.arg] = merged
	defs := map[string]any{}
	for _, d := range []any{src["$defs"], schema["$defs"]} {
		if m, ok := d.(map[string]any); ok {
			maps.Copy(defs, m)
		}
	}
	out := maps.Clone(schema)
	out["properties"] = props
	out["$defs"] = defs
	return out
}

func (v *compactView) detail(t *tool, types string) (map[string]any, error) {
	def := v.def(t)
	schema := v.briefInput(t)
	if types != "" {
		var names []string
		for n := range strings.SplitSeq(types, ",") {
			if n = strings.TrimSpace(n); n != "" {
				names = append(names, n)
			}
		}
		text, unknown := briefTypes(schema, names)
		var note string
		if len(unknown) > 0 {
			note = fmt.Sprintf("no type %s in %s; types: %s", strings.Join(unknown, ", "), def.Name, cmp.Or(strings.Join(newBrief(schema).typeNames(), ", "), "none"))
		}
		if text != "" {
			out := map[string]any{"name": def.Name, "types": text}
			if note != "" {
				out["type_note"] = note
			}
			return out, nil
		}
		out, err := v.detail(t, "")
		if out != nil {
			out["type_note"] = note
		}
		return out, err
	}
	args, cut := briefSchema(schema)
	out := map[string]any{
		"name": def.Name, "kind": kindOf(t), "domain": t.domain, "description": def.Description,
		"args": args,
		"call": fmt.Sprintf("%s%s with tool=%q and arguments {...}; * marks required", metaPrefix, kindOf(t), def.Name),
	}
	if cut {
		out["types"] = fmt.Sprintf("Name{...} lists the fields of a nested type; %s tool=%q type=Name1,Name2 shows their types", searchTool, def.Name)
	}
	return out, nil
}

func (v *compactView) search(_ context.Context, _ *auth.Principal, args map[string]any) (any, error) {
	types, _ := args["type"].(string)
	if raw, _ := args["tool"].(string); strings.TrimSpace(raw) != "" {
		names := splitToolNames(raw)
		if len(names) == 0 {
			return nil, errors.New("tool needs a name, or several separated by commas")
		}
		if len(names) > 1 {
			if types != "" {
				return nil, errors.New("type works with one tool: pass tool=<name> type=Name1,Name2")
			}
			return v.details(names)
		}
		t, msg := v.lookup(names[0])
		if t == nil {
			return nil, errors.New(msg)
		}
		return v.detail(t, types)
	}
	if types != "" {
		return nil, errors.New("type needs tool: the type names come from that tool's args")
	}
	query, _ := args["query"].(string)
	domain, _ := args["domain"].(string)
	queries, err := searchQueries(query, args["queries"])
	if err != nil {
		return nil, err
	}
	limit := min(max(argInt(args, limitArg), 0), searchMaxLimit)
	_, paged := args[limitArg]
	if _, ok := args[offsetArg]; ok {
		paged = true
	}
	var out map[string]any
	switch {
	case len(queries) == 0 && domain == "" && !paged:
		out = v.overview()
	case len(queries) > 1:
		out = v.searchGroups(queries, domain, cmp.Or(limit, searchGroupLimit))
	default:
		if len(queries) == 1 {
			query = queries[0]
		}
		var page []*tool
		out, page = v.searchMatches(query, domain, cmp.Or(limit, searchLimit), argInt(args, offsetArg))
		if lists := v.idLists(page[:min(len(page), idListsFrom)], page); len(lists) > 0 {
			out["ids_from"] = lists
		}
	}
	if v.hidden > 0 {
		out["hidden"] = fmt.Sprintf("%d destructive tools without a dry-run preview are hidden from this connection: %s", v.hidden, destructiveHelp)
	}
	return out, nil
}

var startTools = []string{"report_get", "panel_doctor", "mcp_whoami"}

func (v *compactView) overview() map[string]any {
	var start []string
	for _, name := range startTools {
		if i := slices.IndexFunc(v.tools, func(t *tool) bool { return t.def.Name == name }); i >= 0 {
			start = append(start, v.summary(v.tools[i]))
		}
	}
	out := map[string]any{
		"domains": v.domains(),
		"total":   len(v.tools),
		"next":    "search by words, queries for several steps or a domain from domains; limit and offset page through every tool",
	}
	if len(start) > 0 {
		out["start"] = start
	}
	return out
}

func splitToolNames(raw string) []string {
	var out []string
	seen := map[string]bool{}
	for n := range strings.SplitSeq(raw, ",") {
		if n = strings.TrimSpace(n); n != "" && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

func (v *compactView) details(names []string) (any, error) {
	if len(names) > len(v.tools) {
		return nil, fmt.Errorf("%d names, but this connection has %d tools: ask for fewer", len(names), len(v.tools))
	}
	var tools []map[string]any
	var unknown, left []string
	used, rest := 0, len(strings.Join(names, ","))
	for i, n := range names {
		rest = max(rest-len(n)-1, 0)
		t, msg := v.lookup(n)
		var d map[string]any
		size := len(msg)
		if t != nil {
			var err error
			if d, err = v.detail(t, ""); err != nil {
				return nil, err
			}
			size = len(mustJSON(d))
		}
		if used+size+rest > replyBudget && len(tools)+len(unknown) > 0 {
			left = names[i:]
			break
		}
		used += size
		if t == nil {
			unknown = append(unknown, msg)
			continue
		}
		tools = append(tools, d)
	}
	more := ""
	if len(left) > 0 {
		more = fmt.Sprintf("%d tools did not fit in this reply: %s tool=%s", len(left), searchTool, strings.Join(left, ","))
	}
	if len(tools) == 0 {
		return nil, errors.New(strings.Join(append(unknown, more), "; "))
	}
	out := map[string]any{"tools": tools}
	if len(unknown) > 0 {
		out["unknown"] = unknown
	}
	if more != "" {
		out["left_out"] = more
	}
	return out, nil
}

func searchQueries(query string, raw any) ([]string, error) {
	var out []string
	if strings.TrimSpace(query) != "" {
		out = append(out, query)
	}
	if raw == nil {
		return out, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, errors.New("queries is a list of strings, one search per step")
	}
	seen := map[string]bool{}
	for _, q := range out {
		seen[q] = true
	}
	for _, q := range list {
		s, ok := q.(string)
		if !ok {
			return nil, errors.New("queries is a list of strings, one search per step")
		}
		if s = strings.TrimSpace(s); s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out, nil
}

func (v *compactView) searchGroups(queries []string, domain string, limit int) map[string]any {
	seen := map[string]bool{}
	missed := false
	var from, shown []*tool
	groups := make([]map[string]any, 0, len(queries))
	var left []string
	used := 0
	for i, q := range queries {
		g, page := v.searchMatches(q, domain, limit, 0)
		if _, ok := g["domains"]; ok {
			missed = true
			delete(g, "domains")
		}
		g["query"] = textx.Cut(q, maxQuery)
		if page != nil {
			items := make([]string, 0, len(page))
			for _, t := range page {
				if seen[t.def.Name] {
					items = append(items, t.def.Name+" (above)")
					continue
				}
				seen[t.def.Name] = true
				items = append(items, v.summary(t))
			}
			g["matches"] = items
		}
		if used += len(mustJSON(g)); used > replyBudget && len(groups) > 0 {
			left = queries[i:]
			break
		}
		from = append(from, page[:min(len(page), idListsFrom)]...)
		shown = append(shown, page...)
		groups = append(groups, g)
	}
	out := map[string]any{"results": groups}
	if len(left) > 0 {
		out["left_out"] = map[string]any{"note": fmt.Sprintf("%d queries did not fit in this reply: send them again from this one on", len(left)), "from": left[0], "count": len(left)}
	}
	if lists := v.idLists(from, shown); len(lists) > 0 {
		out["ids_from"] = lists
	}
	if missed {
		out["domains"] = v.domains()
	}
	return out
}

func (v *compactView) searchMatches(query, domain string, limit, offset int) (map[string]any, []*tool) {
	doms := v.domains()
	if domain != "" && doms[domain] == 0 {
		return map[string]any{"matches": []any{}, "domains": doms, "hint": fmt.Sprintf("no tools in domain %q for this connection", domain)}, nil
	}
	query = textx.Cut(query, maxQuery)
	all := v.match(queryTokens(query), strings.TrimSpace(query), domain, len(v.tools))
	if len(all) == 0 {
		return map[string]any{"matches": []any{}, "domains": doms, "hint": "nothing matched; search by a domain or other words"}, nil
	}
	start := min(offset, len(all))
	end := min(start+limit, len(all))
	page := all[start:end]
	items := make([]string, 0, len(page))
	for _, t := range page {
		items = append(items, v.summary(t))
	}
	out := map[string]any{"matches": items, "total": len(all)}
	if end < len(all) {
		out["next_offset"] = end
	}
	return out, page
}

const (
	idListsFrom = 5
	idListsMax  = 3
)

func (v *compactView) idLists(from, page []*tool) []string {
	shown := map[string]bool{}
	for _, t := range page {
		shown[t.def.Name] = true
	}
	var out []string
	for _, t := range from {
		schema, _ := v.def(t).InputSchema.(map[string]any)
		for _, name := range listRefs(schema) {
			if shown[name] {
				continue
			}
			shown[name] = true
			if i := slices.IndexFunc(v.tools, func(x *tool) bool { return x.def.Name == name }); i >= 0 && len(out) < idListsMax {
				out = append(out, v.summary(v.tools[i]))
			}
		}
	}
	return out
}

func (v *compactView) dispatch(kind string) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		start := time.Now()
		refuse := func(tool, msg string) (*mcp.CallToolResult, error) {
			res := errorResult(msg)
			v.s.recordCall(ctx, v.p, callRecord{tool: cmp.Or(tool, metaPrefix+kind), reqBytes: len(req.Params.Arguments), res: res, start: start})
			return res, nil
		}
		name, raw, msg := metaArgs(req.Params.Arguments)
		if msg != "" {
			return refuse("", msg)
		}
		t, msg := v.lookup(name)
		if t == nil {
			return refuse(name, msg)
		}
		if msg := kindRefusal(t, kind, raw); msg != "" {
			return refuse(name, msg)
		}
		inner := &mcp.CallToolRequest{Session: req.Session, Params: &mcp.CallToolParamsRaw{Name: t.def.Name, Arguments: raw, Meta: req.Params.Meta}}
		return v.s.handler(t, v.p)(ctx, inner)
	}
}

func kindRefusal(t *tool, kind string, raw json.RawMessage) string {
	k := kindOf(t)
	switch {
	case k == kind || kindOrder[k] < kindOrder[kind]:
		return ""
	case k == KindDestroy && kind == KindWrite:
		var args map[string]any
		_ = json.Unmarshal(raw, &args)
		if _, ok := args[planIDArg]; !ok {
			return ""
		}
	}
	return fmt.Sprintf("%s is a %s tool: call it with %s%s", t.def.Name, k, metaPrefix, k)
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
		"arguments": map[string]any{"type": "object", "description": "Arguments of that tool, as " + searchTool + " lists them"},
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
		"Searches every operation of this connection by words, a domain, or an exact tool name. With no arguments it lists the domains and where to start; with words or a domain it returns one line per match: name, kind, title and arguments (* marks required); with tool it returns the description and argument types of that tool, or of several comma separated tools. Call the tool with "+metaPrefix+"read, "+metaPrefix+"write or "+metaPrefix+"destroy according to its kind.",
		map[string]any{
			"query":   map[string]any{"type": "string", "description": "Words such as \"restart container\" or \"postgres backup\""},
			"queries": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Several searches in one call, one per step of the task, for example [\"set app env\", \"deploy app\"]: " + strconv.Itoa(searchGroupLimit) + " matches each by default"},
			"domain":  map[string]any{"type": "string", "description": "Only this domain, for example sites or postgres; alone it lists the domain"},
			"tool":    map[string]any{"type": "string", "description": "Exact tool name, or several names separated by commas: returns their descriptions and argument types"},
			"type":    map[string]any{"type": "string", "description": "With tool: nested type names from its args, comma separated, to show their fields"},
			offsetArg: map[string]any{"type": "integer", "minimum": 0, "description": "Matches to skip"},
			limitArg:  map[string]any{"type": "integer", "minimum": 1, "maximum": searchMaxLimit, "description": "Most matches to return, " + strconv.Itoa(searchLimit) + " by default"},
		}, nil, v.search)
	out := []metaTool{{def: search.def, run: v.s.handler(search, v.p)}}
	for _, m := range []struct {
		kind, title, desc string
		ann               *mcp.ToolAnnotations
	}{
		{KindRead, "Run a read tool", "Runs a tool of kind read. Reads change nothing.", &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, DestructiveHint: &f, OpenWorldHint: new(v.openWorld(KindRead))}},
		{KindWrite, "Run a write tool", "Runs a tool of kind write: changes that keep data, such as creating, updating, starting or deploying.", &mcp.ToolAnnotations{DestructiveHint: &f, OpenWorldHint: new(v.openWorld(KindWrite))}},
		{KindDestroy, "Run a destructive tool", "Runs a tool of kind destroy: data loss, outage, removed protection or arbitrary code. The first call returns plan_id with a preview, so a separate dry_run is not needed; call again with the same tool and only plan_id inside arguments to apply it.", &mcp.ToolAnnotations{DestructiveHint: &tr, OpenWorldHint: new(v.openWorld(KindDestroy))}},
	} {
		if !v.has(m.kind) {
			continue
		}
		def := &mcp.Tool{Name: metaPrefix + m.kind, Title: m.title, Description: m.title + "\n\n" + m.desc, InputSchema: maps.Clone(metaSchema), Annotations: m.ann}
		out = append(out, metaTool{def: def, run: v.dispatch(m.kind)})
	}
	return out
}
