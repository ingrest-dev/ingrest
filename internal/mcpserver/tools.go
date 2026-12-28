package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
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
	op          *api.Op
	def         *mcp.Tool
	schema      map[string]any
	props       map[string]any
	domain      string
	params      []param
	body        bool
	fields      map[string]bool
	resource    bool
	known       map[string]bool
	dryRun      bool
	parent      string
	getTool     string
	paged       bool
	keyed       bool
	list        bool
	item        string
	nodeDef     *mcp.Tool
	times       map[string]bool
	names       map[string]nameRef
	nestedNames []string
	bodySchema  *huma.Schema
	schemas     huma.Registry
	native      func(ctx context.Context, p *auth.Principal, args map[string]any) *mcp.CallToolResult
}

func buildTools(reg *api.Registry, nodeLocal func(string) bool) []*tool {
	oapi := reg.API.OpenAPI()
	var out []*tool
	gets := map[string]string{}
	lists := map[string]string{}
	for _, op := range reg.Ops() {
		if op.Method != http.MethodGet || !op.MCP() {
			continue
		}
		if strings.HasSuffix(op.Path, "}") {
			gets[op.Path] = ToolName(op)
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
		t.getTool = gets[t.parent]
		if nodeLocal != nil && !nodeLocal(api.Prefix+op.Path) {
			t.addNode()
		}
		out = append(out, t)
	}
	itemTools(out)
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

func parentPath(path string, gets map[string]string) string {
	for p := path; strings.Contains(p, "/{"); p = p[:strings.LastIndexByte(p, '/')] {
		if gets[p] != "" {
			return p
		}
	}
	return ""
}

var idSources = map[string]string{
	"/alerts/rules":     "alerts_get",
	"/alerts/incidents": "alerts_get",
	"/alerts/channels":  "alerts_get",
	"/backups/sets":     "backups_get",
	"/backups/storages": "backups_get",
	"/shield/rules":     "shield_get",
	"/shield/sites":     "sites_list",
	"/shield/waf/sites": "sites_list",
	"/ai/connections":   "ai_get",
}

func listFor(path, name string, lists map[string]string) (string, string) {
	i := strings.Index(path, "/{"+name+"}")
	if i < 0 {
		return "", ""
	}
	if ln := lists[path[:i]]; ln != "" {
		return path[:i], ln
	}
	src := idSources[path[:i]]
	for p, ln := range lists {
		if ln == src {
			return p, ln
		}
	}
	return path[:i], src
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

var metaArgNames = map[string]bool{bodyArg: true, planIDArg: true, dryRunArg: true, nodeArg: true, keyArg: true, offsetArg: true, limitArg: true, detailArg: true}

func bodyFields(oapi *huma.OpenAPI, s *huma.Schema, props map[string]any) *huma.Schema {
	if s.Ref != "" {
		s = oapi.Components.Schemas.Map()[strings.TrimPrefix(s.Ref, componentPrefix)]
	}
	if s == nil || s.Type != "object" || len(s.Properties) == 0 {
		return nil
	}
	if strict, ok := s.AdditionalProperties.(bool); s.AdditionalProperties != nil && (!ok || strict) {
		return nil
	}
	for name, p := range s.Properties {
		if _, taken := props[name]; !p.ReadOnly && (taken || metaArgNames[name]) {
			return nil
		}
	}
	return s
}

func planDef(def *mcp.Tool) *mcp.Tool {
	schema, _ := def.InputSchema.(map[string]any)
	required, _ := schema["required"].([]string)
	if len(required) == 0 {
		return def
	}
	out := *def
	open := maps.Clone(schema)
	delete(open, "required")
	out.InputSchema = open
	out.Description += "\n\nRequired on the first call: " + strings.Join(required, ", ") + "."
	return &out
}

func (t *tool) addNode() {
	t.known[nodeArg] = true
	def := *t.def
	schema := maps.Clone(t.schema)
	props := maps.Clone(t.props)
	props[nodeArg] = map[string]any{"type": "string", "description": "Node id or name from nodes_list; omit for this server"}
	t.nameArg(nodeArg, "nodes_list", "/nodes")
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
			if lp, ln := listFor(op.Path, p.Name, lists); ln != "" {
				hint := "From " + ln
				if _, ok := nameLists[ln]; ok {
					hint = nameHint + ". " + hint
					if m, ok := props[p.Name].(map[string]any); ok {
						delete(m, "format")
					}
				}
				describeParam(props[p.Name], hint)
				sl, shared := sharedLists[op.Path[:strings.Index(op.Path, "/{"+p.Name+"}")]]
				if shared {
					lp = sl.path
				}
				t.nameArg(p.Name, ln, lp)
				if ref, ok := t.names[p.Name]; ok && shared {
					ref.items = sl.items
					t.names[p.Name] = ref
				}
			}
		}
		if p.In == "query" && markTime(props[p.Name]) {
			if t.times == nil {
				t.times = map[string]bool{}
			}
			t.times[p.Name] = true
		}
		if p.Required {
			required = append(required, p.Name)
		}
	}
	if hop.RequestBody != nil {
		if mt := hop.RequestBody.Content["application/json"]; mt != nil && mt.Schema != nil {
			t.body = true
			t.bodySchema, t.schemas = mt.Schema, oapi.Components.Schemas
			if fields := bodyFields(oapi, mt.Schema, props); fields != nil {
				t.fields = map[string]bool{}
				for _, name := range slices.Sorted(maps.Keys(fields.Properties)) {
					if fields.Properties[name].ReadOnly {
						continue
					}
					t.fields[name] = true
					props[name] = schemaJSON(fields.Properties[name], "", refs)
				}
				required = append(required, fields.Required...)
				t.known[bodyArg] = true
			} else {
				props[bodyArg] = schemaJSON(mt.Schema, hop.RequestBody.Description, refs)
				if hop.RequestBody.Required {
					required = append(required, bodyArg)
				}
			}
		}
	}
	t.argNames(props, lists)
	desc := op.Summary
	if op.Description != "" {
		desc += "\n\n" + op.Description
	}
	if len(t.nestedNames) > 0 {
		desc += "\n\nNames work in place of ids in " + strings.Join(t.nestedNames, ", ") + "."
	}
	result := responseProps(oapi, hop)
	if _, ok := result["job_id"]; ok && op.Method != http.MethodGet {
		desc += "\n\nReturns job_id: follow it with jobs_wait id=<job_id> (timeout_s up to 55, after=<next_after> of the last reply) until done is true."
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
		t.list = !strings.HasSuffix(op.Path, "}") || len(result) == 1
		if !ownLimit && !ownOffset {
			t.paged = true
			props[offsetArg] = map[string]any{"type": "integer", "minimum": 0, "description": "Items to skip"}
			props[limitArg] = map[string]any{"type": "integer", "minimum": 1, "description": "Most items to return, 50 by default"}
		}
	}
	if op.Destructive {
		props[planIDArg] = map[string]any{"type": "string", "description": "From the first call of this tool"}
		desc += "\n\nDestructive: the first call returns a plan with a preview of the change; apply it by calling again with only plan_id."
	}
	if op.Method == http.MethodPost && !op.Destructive && !op.Idempotent {
		t.keyed = true
		props[keyArg] = map[string]any{"type": "string", "maxLength": 128, "description": "Unique key that makes a retry safe"}
	}
	for name := range props {
		t.known[name] = true
	}
	t.dryRun = t.known[dryRunArg]
	t.known[detailArg] = true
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
			msg := fmt.Sprintf("unknown argument %q", name)
			if near := t.nearArg(name); near != "" {
				msg += fmt.Sprintf("; did you mean %q?", near)
			}
			allowed := slices.Sorted(maps.Keys(t.known))
			if !t.compacts() && (!t.op.Destructive || !t.dryRun) {
				allowed = slices.DeleteFunc(allowed, func(a string) bool { return a == detailArg })
			}
			return fmt.Errorf("%s; allowed: %s", msg, strings.Join(allowed, ", "))
		}
	}
	return nil
}

var argSynonyms = map[string][]string{
	"q":     {"query", "search", "filter", "text", "term"},
	"id":    {"uuid", "name"},
	"limit": {"count", "max", "size", "n"},
}

func (t *tool) nearArg(name string) string {
	low := strings.ToLower(name)
	for _, k := range slices.Sorted(maps.Keys(t.known)) {
		if slices.Contains(argSynonyms[k], low) {
			return k
		}
	}
	stem, isID := strings.CutSuffix(low, "_id")
	if isID && t.known[stem] {
		return stem
	}
	best, dist := "", 3
	for _, k := range slices.Sorted(maps.Keys(t.known)) {
		if d := editDistance(low, k); d < dist {
			best, dist = k, d
		}
	}
	if best == "" && isID && t.known["id"] && !metaArgNames[low] {
		return "id"
	}
	return best
}

func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}

func (t *tool) invalidBody(body []byte) []byte {
	if t.bodySchema == nil || len(body) == 0 {
		return nil
	}
	var v any
	if json.Unmarshal(body, &v) != nil {
		return nil
	}
	res := &huma.ValidateResult{}
	pb := huma.NewPathBuffer(make([]byte, 0, 64), 0)
	pb.Push("body")
	huma.Validate(t.schemas, t.bodySchema, pb, huma.ModeWriteToServer, v, res)
	if len(res.Errors) == 0 {
		return nil
	}
	errs := make([]any, 0, len(res.Errors))
	for _, e := range res.Errors {
		var d *huma.ErrorDetail
		if errors.As(e, &d) {
			errs = append(errs, map[string]any{"location": d.Location, "message": d.Message})
		}
	}
	out := mustJSON(map[string]any{"status": http.StatusUnprocessableEntity, "title": "Unprocessable Entity", "detail": "validation failed; no plan was made", "errors": errs})
	return t.invalidHint(out)
}

func withoutSent(status int, out []byte) []byte {
	if status < http.StatusBadRequest {
		return out
	}
	var doc map[string]any
	if json.Unmarshal(out, &doc) != nil {
		if status == http.StatusUnprocessableEntity {
			return mustJSON(map[string]any{"status": status, "title": http.StatusText(status), "detail": "validation failed"})
		}
		return out
	}
	errs, _ := doc["errors"].([]any)
	if len(errs) == 0 || doc["code"] == "config_test_failed" {
		return out
	}
	for _, e := range errs {
		if em, ok := e.(map[string]any); ok {
			delete(em, "value")
		}
	}
	return mustJSON(doc)
}

func (t *tool) invalidHint(out []byte) []byte {
	var doc map[string]any
	if json.Unmarshal(out, &doc) != nil {
		return out
	}
	errs, _ := doc["errors"].([]any)
	var hints []string
	shapes := map[string]bool{}
	for _, e := range errs {
		em, _ := e.(map[string]any)
		loc, _ := em["location"].(string)
		if msg, _ := em["message"].(string); shapeErr.MatchString(msg) {
			if hint := t.shapeHint(loc); hint != "" && !shapes[hint] {
				shapes[hint] = true
				hints = append(hints, hint)
			}
		}
		name, ok := strings.CutPrefix(loc, "path.")
		if !ok {
			continue
		}
		prop, _ := t.props[name].(map[string]any)
		desc, _ := prop["description"].(string)
		if i := strings.LastIndex(desc, "From "); i >= 0 {
			hints = append(hints, fmt.Sprintf("%s takes the id that %s returns", name, strings.TrimSpace(strings.TrimPrefix(desc[i:], "From "))))
		}
	}
	if len(hints) == 0 {
		hints = append(hints, "check the argument types with "+searchTool+" tool="+t.def.Name)
	}
	doc["hint"] = strings.Join(hints, "; ")
	return mustJSON(doc)
}

var shapeErr = regexp.MustCompile(`^(expected object|expected required property|unexpected property)`)

func (t *tool) shapeHint(loc string) string {
	path, ok := strings.CutPrefix(loc, "body.")
	if !ok {
		return ""
	}
	if t.props[bodyArg] != nil {
		path = bodyArg + "." + path
	}
	for p := path; p != ""; {
		if typ := typeAt(t.schema, p); typ != "" {
			return fmt.Sprintf("%s is %s; %s tool=%s type=%s shows the field types", strings.TrimPrefix(p, bodyArg+"."), typ, searchTool, t.def.Name, typ[:strings.IndexByte(typ, '{')])
		}
		i := max(strings.LastIndexByte(p, '.'), strings.LastIndexByte(p, '['))
		if i <= 0 {
			break
		}
		p = p[:i]
	}
	return ""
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
