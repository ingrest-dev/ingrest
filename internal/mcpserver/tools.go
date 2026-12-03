package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
)

const (
	bodyArg   = "body"
	planIDArg = "plan_id"
	dryRunArg = "dry_run"
	nodeArg   = "node"
	keyArg    = "idempotency_key"
	offsetArg = "offset"
	limitArg  = "limit"
)

type param struct {
	name string
	in   string
}

type tool struct {
	op       *api.Op
	def      *mcp.Tool
	schema   map[string]any
	props    map[string]any
	domain   string
	params   []param
	body     bool
	resource bool
	known    map[string]bool
	dryRun   bool
	parent   string
	paged    bool
	keyed    bool
	nodeDef  *mcp.Tool
	native   func(ctx context.Context, p *auth.Principal, args map[string]any) *mcp.CallToolResult
}

func buildTools(reg *api.Registry, nodeLocal func(string) bool) []*tool {
	oapi := reg.API.OpenAPI()
	var out []*tool
	gets := map[string]bool{}
	lists := map[string]string{}
	for _, op := range reg.Ops() {
		if op.Method != http.MethodGet || !op.MCP() {
			continue
		}
		if strings.HasSuffix(op.Path, "}") {
			gets[op.Path] = true
		} else {
			lists[op.Path] = ToolName(op)
		}
	}
	for _, op := range reg.Ops() {
		if !op.MCP() {
			continue
		}
		item := oapi.Paths[op.Path]
		if item == nil {
			continue
		}
		hop := operationFor(item, op.Method)
		if hop == nil {
			continue
		}
		t := newTool(oapi, op, hop, lists)
		t.parent = parentPath(op.Path, gets)
		if nodeLocal != nil && !nodeLocal(api.Prefix+op.Path) {
			t.addNode()
		}
		out = append(out, t)
	}
	return out
}

func operationFor(item *huma.PathItem, method string) *huma.Operation {
	switch method {
	case "GET":
		return item.Get
	case "POST":
		return item.Post
	case "PUT":
		return item.Put
	case "PATCH":
		return item.Patch
	case "DELETE":
		return item.Delete
	}
	return nil
}

func parentPath(path string, gets map[string]bool) string {
	for p := path; strings.Contains(p, "/{"); p = p[:strings.LastIndexByte(p, '/')] {
		if gets[p] {
			return p
		}
	}
	return ""
}

func paramHint(path, name string, lists map[string]string) string {
	i := strings.Index(path, "/{"+name+"}")
	if i < 0 {
		return ""
	}
	if list, ok := lists[path[:i]]; ok {
		return "From " + list
	}
	return ""
}

func describeParam(prop any, hint string) {
	m, ok := prop.(map[string]any)
	if !ok || hint == "" {
		return
	}
	if cur, _ := m["description"].(string); cur != "" {
		m["description"] = strings.TrimSuffix(cur, ".") + ". " + hint
		return
	}
	m["description"] = hint
}

func responseProps(oapi *huma.OpenAPI, hop *huma.Operation) map[string]*huma.Schema {
	for code, r := range hop.Responses {
		if !strings.HasPrefix(code, "2") || r == nil {
			continue
		}
		mt := r.Content["application/json"]
		if mt == nil || mt.Schema == nil {
			continue
		}
		s := mt.Schema
		if s.Ref != "" {
			s = oapi.Components.Schemas.Map()[strings.TrimPrefix(s.Ref, componentPrefix)]
		}
		if s != nil {
			return s.Properties
		}
	}
	return nil
}

func (t *tool) addNode() {
	t.known[nodeArg] = true
	def := *t.def
	schema := maps.Clone(t.schema)
	props := maps.Clone(t.props)
	props[nodeArg] = map[string]any{"type": "string", "description": "Node id from nodes_list; omit for this server"}
	schema["properties"] = props
	def.InputSchema = schema
	t.nodeDef = &def
}

func newTool(oapi *huma.OpenAPI, op *api.Op, hop *huma.Operation, lists map[string]string) *tool {
	t := &tool{op: op, known: map[string]bool{}, domain: toolDomain(ToolName(op), op.Tag)}
	props := map[string]any{}
	var required []string
	refs := map[string]bool{}
	t.resource = op.Method == http.MethodGet
	for _, p := range hop.Parameters {
		if p.In != "path" && p.In != "query" {
			continue
		}
		if p.In == "query" && p.Required {
			t.resource = false
		}
		t.params = append(t.params, param{name: p.Name, in: p.In})
		props[p.Name] = schemaJSON(p.Schema, p.Description, refs)
		if p.In == "path" {
			describeParam(props[p.Name], paramHint(op.Path, p.Name, lists))
		}
		if p.Required {
			required = append(required, p.Name)
		}
	}
	if hop.RequestBody != nil {
		if mt := hop.RequestBody.Content["application/json"]; mt != nil && mt.Schema != nil {
			t.body = true
			props[bodyArg] = schemaJSON(mt.Schema, hop.RequestBody.Description, refs)
			if hop.RequestBody.Required {
				required = append(required, bodyArg)
			}
		}
	}
	desc := op.Summary
	if op.Description != "" {
		desc += "\n\n" + op.Description
	}
	result := responseProps(oapi, hop)
	if _, ok := result["job_id"]; ok && op.Method != http.MethodGet {
		desc += "\n\nReturns job_id: follow it with jobs_wait."
	}
	if _, ok := result["run_id"]; ok && op.Method != http.MethodGet {
		desc += "\n\nReturns run_id: read it with cron_get_run."
	}
	if op.SudoIf != "" {
		desc += "\n\nNeeds sudo when " + op.SudoIf + "."
	}
	if items := result["items"]; items != nil && items.Type == "array" && op.Method == http.MethodGet {
		_, ownLimit := props[limitArg]
		_, ownOffset := props[offsetArg]
		if !ownLimit && !ownOffset {
			t.paged = true
			props[offsetArg] = map[string]any{"type": "integer", "minimum": 0, "description": "Items to skip"}
			props[limitArg] = map[string]any{"type": "integer", "minimum": 1, "description": "Most items to return"}
		}
	}
	if op.Destructive {
		props[planIDArg] = map[string]any{"type": "string", "description": "From the first call of this tool"}
		desc += "\n\nDestructive: the first call returns a plan, the second with the same arguments and plan_id applies it."
	}
	if op.Method == http.MethodPost && !op.Destructive && !op.Idempotent {
		t.keyed = true
		props[keyArg] = map[string]any{"type": "string", "maxLength": 128, "description": "Unique key that makes a retry safe"}
	}
	for name := range props {
		t.known[name] = true
	}
	t.dryRun = t.known[dryRunArg]
	t.props = props
	schema := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		schema["required"] = required
	}
	if defs := collectDefs(oapi, refs); len(defs) > 0 {
		schema["$defs"] = defs
	}
	desc = toolRefs(desc)
	rewriteDescriptions(schema)
	t.schema = schema
	destructive := op.Destructive
	openWorld := op.External
	t.def = &mcp.Tool{
		Name:        ToolName(op),
		Title:       op.Summary,
		Description: desc,
		InputSchema: schema,
		Annotations: &mcp.ToolAnnotations{
			ReadOnlyHint:    op.ReadOnly,
			DestructiveHint: &destructive,
			IdempotentHint:  op.Idempotent,
			OpenWorldHint:   &openWorld,
		},
	}
	return t
}

func (t *tool) checkArgs(args map[string]any) error {
	for name := range args {
		if !t.known[name] {
			return fmt.Errorf("unknown argument %q; allowed: %s", name, strings.Join(slices.Sorted(maps.Keys(t.known)), ", "))
		}
	}
	return nil
}

func schemaJSON(s *huma.Schema, description string, refs map[string]bool) any {
	if s == nil {
		return map[string]any{}
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return map[string]any{}
	}
	var m map[string]any
	if err := json.Unmarshal(rewriteRefs(raw, refs), &m); err != nil {
		return map[string]any{}
	}
	if description != "" {
		if _, ok := m["description"]; !ok {
			m["description"] = description
		}
	}
	return m
}

const componentPrefix = "#/components/schemas/"

func rewriteRefs(raw []byte, refs map[string]bool) []byte {
	s := string(raw)
	for _, part := range strings.Split(s, componentPrefix)[1:] {
		if i := strings.IndexByte(part, '"'); i > 0 {
			refs[part[:i]] = true
		}
	}
	return []byte(strings.ReplaceAll(s, componentPrefix, "#/$defs/"))
}

func collectDefs(oapi *huma.OpenAPI, refs map[string]bool) map[string]any {
	defs := map[string]any{}
	all := oapi.Components.Schemas.Map()
	for len(refs) > 0 {
		var name string
		for n := range refs {
			name = n
			break
		}
		delete(refs, name)
		if _, done := defs[name]; done {
			continue
		}
		s, ok := all[name]
		if !ok {
			continue
		}
		next := map[string]bool{}
		defs[name] = schemaJSON(s, "", next)
		for n := range next {
			if _, done := defs[n]; !done {
				refs[n] = true
			}
		}
	}
	return defs
}

var opRef = regexp.MustCompile(`\b[a-z]+[A-Z][A-Za-z0-9]*\b`)

func toolRefs(text string) string {
	return opRef.ReplaceAllStringFunc(text, func(w string) string {
		if name, ok := toolNames[w]; ok {
			return name
		}
		return w
	})
}

func rewriteDescriptions(v any) {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if s, ok := val.(string); ok && k == "description" {
				x[k] = toolRefs(s)
				continue
			}
			rewriteDescriptions(val)
		}
	case []any:
		for _, val := range x {
			rewriteDescriptions(val)
		}
	}
}
