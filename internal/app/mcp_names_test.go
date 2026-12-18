package app

import (
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/auth"
)

func TestMCPNamesAsIDs(t *testing.T) {
	a, srv := newTestApp(t)
	ctx := t.Context()
	raw, _, err := a.Auth.CreateToken(ctx, auth.TokenSpec{Name: "names", Scopes: []string{"*", "sudo", auth.ScopeMCPDestructive}})
	if err != nil {
		t.Fatal(err)
	}
	c := &client{t: t, base: srv.URL, http: srv.Client(), bear: raw}
	code, created := c.do("POST", "/api/v1/sites", map[string]any{"name": "docs", "type": "proxy", "spec": map[string]any{
		"domains":   []string{"docs.example.com"},
		"upstreams": []any{map[string]any{"name": "web", "servers": []any{map[string]any{"address": "127.0.0.1:8080"}}}},
		"proxy":     map[string]any{"upstream": "web"},
	}})
	if code != 201 {
		t.Fatalf("create: %d %v", code, created)
	}
	id := created["site"].(map[string]any)["id"].(string)
	s := mcpSessionAt(t, srv, raw, "/mcp")
	for _, v := range []string{"docs", "docs.example.com", id} {
		out, isErr := callTool(t, s, "ingrest_read", map[string]any{"tool": "sites_get", "arguments": map[string]any{"id": v}})
		if isErr || out["id"] != id {
			t.Fatalf("sites_get %q: %v", v, out)
		}
	}
	out, isErr := callTool(t, s, "ingrest_read", map[string]any{"tool": "sites_get", "arguments": map[string]any{"id": "doc"}})
	if text, _ := out["text"].(string); !isErr || !strings.Contains(text, `"doc" is no id or name; names: `) || !strings.Contains(text, "docs") {
		t.Fatalf("unknown name: %v", out)
	}
	out, isErr = callTool(t, s, "ingrest_destroy", map[string]any{"tool": "sites_patch", "arguments": map[string]any{"id": "docs", "spec": map[string]any{"maintenance": true}}})
	plan, _ := out["plan_id"].(string)
	if isErr || plan == "" {
		t.Fatalf("plan by name: %v", out)
	}
	if out, isErr = callTool(t, s, "ingrest_destroy", map[string]any{"tool": "sites_patch", "arguments": map[string]any{"plan_id": plan}}); isErr {
		t.Fatalf("apply: %v", out)
	}
	if code, site := c.do("GET", "/api/v1/sites/"+id, nil); code != 200 || site["spec"].(map[string]any)["maintenance"] != true {
		t.Fatalf("patched by name: %v", site)
	}
	search, _ := callTool(t, s, "ingrest_search", map[string]any{"query": "site maintenance mode", "limit": 5})
	if !strings.Contains(strings.Join(anyStrings(search["matches"]), "\n"), "id* (id or name from sites_list)") {
		t.Fatalf("search line: %v", search)
	}
	detail, _ := callTool(t, s, "ingrest_search", map[string]any{"tool": "containers_control"})
	if args, _ := detail["args"].(string); !strings.Contains(args, "Id or name") {
		t.Fatalf("containers take names: %v", detail)
	}
}

func anyStrings(v any) []string {
	list, _ := v.([]any)
	out := make([]string, 0, len(list))
	for _, x := range list {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
