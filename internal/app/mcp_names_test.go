package app

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/postgres"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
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

func TestMCPPostgresInstanceByName(t *testing.T) {
	a, srv := newTestApp(t)
	ctx := t.Context()
	raw, _, err := a.Auth.CreateToken(ctx, auth.TokenSpec{Name: "pg", Scopes: []string{"*"}})
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for _, inst := range []struct{ key, name string }{{"main", "main"}, {"replica", "replica"}} {
		id := uuid.Must(uuid.NewV7()).String()
		ids[inst.key] = id
		now := time.Now()
		if err := a.Store.Q.InsertPgInstance(ctx, db.InsertPgInstanceParams{
			ID: id, NodeID: store.LocalNode, Name: inst.name, Kind: postgres.KindManaged, Host: "127.0.0.1", Port: 1,
			Username: "u", Password: []byte("x"), Sslmode: "disable", Dbname: "postgres", CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	s := mcpSessionAt(t, srv, raw, "/mcp")
	get := func(v string) (map[string]any, bool) {
		return callTool(t, s, "ingrest_read", map[string]any{"tool": "postgres_get_instance", "arguments": map[string]any{"id": v}})
	}
	for _, v := range []string{"main", ids["main"], "main"} {
		if out, isErr := get(v); isErr || out["id"] != ids["main"] {
			t.Fatalf("postgres_get_instance %q: %v", v, out)
		}
	}
	if out, isErr := get("mian"); !isErr || !strings.Contains(out["text"].(string), `"mian" is no id or name; names: `) {
		t.Fatalf("unknown name: %v", out)
	}
	if out, isErr := get("replica"); isErr || out["id"] != ids["replica"] {
		t.Fatalf("second instance: %v", out)
	}
	detail, _ := callTool(t, s, "ingrest_search", map[string]any{"tool": "postgres_list_databases"})
	if args, _ := detail["args"].(string); !strings.Contains(args, "Id or name") {
		t.Fatalf("postgres_list_databases takes a name: %v", detail)
	}
}

func TestMCPIDSourcesAndNames(t *testing.T) {
	a, srv := newTestApp(t)
	raw, _, err := a.Auth.CreateToken(t.Context(), auth.TokenSpec{Name: "src", Scopes: []string{"*", "sudo", auth.ScopeMCPDestructive}})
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
		t.Fatalf("site: %d %v", code, created)
	}
	code, job := c.do("POST", "/api/v1/cron", map[string]any{"name": "nightly", "enabled": false, "spec": map[string]any{"kind": "http", "schedule": "@daily", "url": "http://127.0.0.1:9/"}})
	if code != 201 {
		t.Fatalf("cron: %d %v", code, job)
	}
	jobID, _ := job["id"].(string)
	s := mcpSessionAt(t, srv, raw, "/mcp")
	for tool, want := range map[string]string{
		"backups_run_set":          "From backups_get",
		"backups_delete_set":       "From backups_get",
		"shield_update_rule":       "From shield_get",
		"ai_update_connection":     "From ai_get",
		"shield_set_site_mode":     "Id or name. From sites_list",
		"shield_set_site_waf":      "Id or name. From sites_list",
		"stacks_get":               "Id or name. From stacks_list",
		"cron_get":                 "Id or name. From cron_list",
		"certs_get":                "Id or name. From certs_list",
		"processes_get":            "Id or name. From processes_list",
		"library_get_install":      "Id or name. From library_list_installs",
		"registries_get":           "Id or name. From registries_list",
		"dns_update_credential":    "Id or name. From dns_list_credentials",
		"terminal_disconnect_user": "Id or name. From terminal_list_users",
	} {
		detail, _ := callTool(t, s, "ingrest_search", map[string]any{"tool": tool})
		args, _ := detail["args"].(string)
		if !strings.Contains(args, want) {
			t.Fatalf("%s: want %q in %v", tool, want, detail)
		}
		if strings.Contains(want, "Id or name") && strings.Contains(args, "id*: uuid") {
			t.Fatalf("%s: a name arg typed uuid: %s", tool, args)
		}
	}
	for _, v := range []string{"nightly", jobID, "nightly"} {
		if out, isErr := callTool(t, s, "ingrest_read", map[string]any{"tool": "cron_get", "arguments": map[string]any{"id": v}}); isErr || out["id"] != jobID {
			t.Fatalf("cron_get %q: %v", v, out)
		}
	}
	if out, isErr := callTool(t, s, "ingrest_read", map[string]any{"tool": "cron_get", "arguments": map[string]any{"id": "nightyl"}}); !isErr || !strings.Contains(out["text"].(string), "names: nightly") {
		t.Fatalf("unknown cron name: %v", out)
	}
	for _, v := range []string{"docs", "docs.example.com"} {
		out, isErr := callTool(t, s, "ingrest_destroy", map[string]any{"tool": "shield_set_site_mode", "arguments": map[string]any{"id": v, "mode": "log"}})
		if plan, _ := out["plan_id"].(string); isErr || plan == "" {
			t.Fatalf("shield site mode by %q: %v", v, out)
		}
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
