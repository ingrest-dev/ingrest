package app

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/mcpserver"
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

func TestMCPBodyFieldsTakeNames(t *testing.T) {
	a, srv := newTestApp(t)
	ctx := t.Context()
	raw, _, err := a.Auth.CreateToken(ctx, auth.TokenSpec{Name: "repl", Scopes: []string{"*", "sudo", auth.ScopeMCPDestructive}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.MCP.SetSettings(ctx, mcpserver.MCPSettings{Enabled: true, Confirm: true, AuditArgs: true}); err != nil {
		t.Fatal(err)
	}
	const helID = "01a16e00-0000-7000-8000-0000000000f1"
	if err := a.Store.Q.InsertNode(ctx, db.InsertNodeParams{ID: helID, Name: "hel", Address: "192.0.2.11", Fingerprint: strings.Repeat("ef", 32), CreatedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	mainID := uuid.Must(uuid.NewV7()).String()
	now := time.Now()
	if err := a.Store.Q.InsertPgInstance(ctx, db.InsertPgInstanceParams{
		ID: mainID, NodeID: store.LocalNode, Name: "main", Kind: postgres.KindManaged, Host: "127.0.0.1", Port: 1,
		Username: "u", Password: []byte("x"), Sslmode: "disable", Dbname: "postgres", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	s := mcpSessionAt(t, srv, raw, "/mcp")
	detail, _ := callTool(t, s, "ingrest_search", map[string]any{"tool": "postgres_add_replica"})
	args, _ := detail["args"].(string)
	for _, f := range []string{"primary_instance", "primary_node", "replica_node"} {
		if !strings.Contains(args, f+"*: string - ") || !strings.Contains(args, "Id or name. From ") {
			t.Fatalf("%s takes a name: %s", f, args)
		}
	}
	add := func(body map[string]any) (map[string]any, bool) {
		return callTool(t, s, "ingrest_destroy", map[string]any{"tool": "postgres_add_replica", "arguments": body})
	}
	const secret = "MARK-3f9c-SECRET"
	steps := []struct {
		body map[string]any
		want string
	}{
		{map[string]any{"name": "main-hel", "primary_instance": "mian", "primary_node": "local", "replica_node": "hel"}, `"mian" is no id or name; names: main`},
		{map[string]any{"name": "main-hel", "primary_instance": "main", "primary_node": "local", "replica_node": "hle"}, `"hle" is no id or name`},
		{map[string]any{"name": "main-hel", "primary_instance": "main", "primary_node": "local", "replica_node": "hel", "extra_sources": "192.0.2.1"}, "no plan was made"},
		{map[string]any{"primary_instance": "main", "primary_node": "local", "replica_node": "hel"}, "no plan was made"},
		{map[string]any{"primary_instance": "main", "primary_node": "local", "replica_node": "hel", "extra_sources": []any{secret}}, "no plan was made"},
		{map[string]any{"name": "main-hel", "primary_instance": "main", "primary_node": "local", "replica_node": "hel", "extra_sources": secret}, "no plan was made"},
	}
	for i, st := range steps {
		out, isErr := add(st.body)
		if !isErr || !strings.Contains(fmt.Sprint(out), st.want) || strings.Contains(fmt.Sprint(out), secret) {
			t.Fatalf("step %d: %v", i, out)
		}
	}
	if items, _ := a.MCP.Approvals(ctx, mcpserver.StatusPend, 10); len(items) != 0 {
		t.Fatalf("refused calls made plans: %d", len(items))
	}
	if out, isErr := add(map[string]any{"name": "main-hel", "primary_instance": "main", "primary_node": "local", "replica_node": "hel"}); isErr || out["plan_id"] == nil {
		t.Fatalf("plan by names: %v", out)
	}
	items, err := a.MCP.Approvals(ctx, mcpserver.StatusPend, 10)
	if err != nil || len(items) != 1 {
		t.Fatalf("approvals %v %v", items, err)
	}
	var stored map[string]any
	if err := json.Unmarshal(items[0].Arguments, &stored); err != nil || stored["primary_instance"] != mainID || stored["replica_node"] != helID || stored["primary_node"] != "local" {
		t.Fatalf("plan holds ids: %s", items[0].Arguments)
	}
	out, isErr := callTool(t, s, "ingrest_destroy", map[string]any{"tool": "postgres_remove_replica", "arguments": map[string]any{"replica_instance": "main-hel"}})
	if text, _ := out["text"].(string); !isErr || !strings.Contains(text, "needs replica_node too") {
		t.Fatalf("instance name without its node: %v", out)
	}
}

func TestMCPMissesPointToOtherServers(t *testing.T) {
	a, srv := newTestApp(t)
	ctx := t.Context()
	raw, _, err := a.Auth.CreateToken(ctx, auth.TokenSpec{Name: "far", Scopes: []string{"*", "sudo"}})
	if err != nil {
		t.Fatal(err)
	}
	s := mcpSessionAt(t, srv, raw, "/mcp")
	read := func(tool string, args map[string]any) string {
		out, _ := callTool(t, s, "ingrest_read", map[string]any{"tool": tool, "arguments": args})
		return fmt.Sprint(out)
	}
	jobID := uuid.Must(uuid.NewV7()).String()
	if got := read("postgres_list_databases", map[string]any{"id": "main"}); strings.Contains(got, "another server") {
		t.Fatalf("no remotes, no hint: %s", got)
	}
	if err := a.Store.Q.InsertNode(ctx, db.InsertNodeParams{ID: "01a16e00-0000-7000-8000-0000000000f2", Name: "box", Address: "192.0.2.12", Fingerprint: strings.Repeat("ab", 32), CreatedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := a.Controller.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	s = mcpSessionAt(t, srv, raw, "/mcp")
	steps := []struct {
		tool string
		args map[string]any
		want string
	}{
		{"postgres_list_databases", map[string]any{"id": "main"}, `"main" is no id or name; names: none; postgres_list_instances shows them; this looked on this server only; another server needs node: box`},
		{"stacks_get", map[string]any{"id": "feedback"}, "another server needs node: box"},
		{"jobs_get", map[string]any{"id": jobID}, "not found: this looked on this server only; another server needs node: box"},
		{"jobs_wait", map[string]any{"id": jobID, "timeout_s": 1}, "another server needs node: box"},
	}
	for _, st := range steps {
		if got := read(st.tool, st.args); !strings.Contains(got, st.want) {
			t.Errorf("%s %v: %s", st.tool, st.args, got)
		}
	}
	if got := read("nodes_get", map[string]any{"id": "bxo"}); strings.Contains(got, "another server") {
		t.Errorf("node lookups need no node hint: %s", got)
	}
}

func TestMCPInstanceNamePatternBeforePlan(t *testing.T) {
	a, srv := newTestApp(t)
	ctx := t.Context()
	raw, _, err := a.Auth.CreateToken(ctx, auth.TokenSpec{Name: "pat", Scopes: []string{"*", "sudo", auth.ScopeMCPDestructive}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.MCP.SetSettings(ctx, mcpserver.MCPSettings{Enabled: true, Confirm: true}); err != nil {
		t.Fatal(err)
	}
	mainID := uuid.Must(uuid.NewV7()).String()
	now := time.Now()
	if err := a.Store.Q.InsertPgInstance(ctx, db.InsertPgInstanceParams{
		ID: mainID, NodeID: store.LocalNode, Name: "main", Kind: postgres.KindManaged, Host: "127.0.0.1", Port: 1,
		Username: "u", Password: []byte("x"), Sslmode: "disable", Dbname: "postgres", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	s := mcpSessionAt(t, srv, raw, "/mcp")
	for _, tool := range []string{"postgres_restore_pitr", "postgres_create_instance", "postgres_add_replica"} {
		detail, _ := callTool(t, s, "ingrest_search", map[string]any{"tool": tool})
		if args, _ := detail["args"].(string); !strings.Contains(args, "string /^[a-z][a-z0-9-]*$/") {
			t.Errorf("%s shows the name pattern: %s", tool, args)
		}
	}
	bad, isErr := callTool(t, s, "ingrest_destroy", map[string]any{"tool": "postgres_restore_pitr", "arguments": map[string]any{"id": "main", "mode": "new", "name": "main_restore"}})
	if text := fmt.Sprint(bad); !isErr || !strings.Contains(text, "no plan was made") || !strings.Contains(text, "lowercase letters, digits and dashes") {
		t.Fatalf("main_restore: %v", bad)
	}
	if items, _ := a.MCP.Approvals(ctx, mcpserver.StatusPend, 10); len(items) != 0 {
		t.Fatalf("a refused name made a plan: %d", len(items))
	}
	if out, isErr := callTool(t, s, "ingrest_destroy", map[string]any{"tool": "postgres_restore_pitr", "arguments": map[string]any{"id": "main", "mode": "new", "name": "main-restore"}}); isErr || out["plan_id"] == nil {
		t.Fatalf("main-restore: %v", out)
	}
}

func TestMCPBackupNames(t *testing.T) {
	a, srv := newTestApp(t)
	ctx := t.Context()
	raw, _, err := a.Auth.CreateToken(ctx, auth.TokenSpec{Name: "bk", Scopes: []string{"*", "sudo", auth.ScopeMCPDestructive}})
	if err != nil {
		t.Fatal(err)
	}
	c := &client{t: t, base: srv.URL, http: srv.Client(), bear: raw}
	code, st := c.do("POST", "/api/v1/backups/storages", map[string]any{"name": "local", "kind": "local", "path": t.TempDir()})
	if code != 201 {
		t.Fatalf("storage: %d %v", code, st)
	}
	storageID, _ := st["id"].(string)
	src := t.TempDir()
	code, set := c.do("POST", "/api/v1/backups/sets", map[string]any{"name": "daily", "spec": map[string]any{
		"schedule": "0 3 * * *", "storages": []string{storageID}, "keep": map[string]any{"daily": 7}, "check": false, "notify": false, "test_restore": false,
		"sources": []any{map[string]any{"kind": "path", "path": src}},
	}})
	if code != 201 {
		t.Fatalf("set: %d %v", code, set)
	}
	setID, _ := set["id"].(string)
	mainID := uuid.Must(uuid.NewV7()).String()
	now := time.Now()
	if err := a.Store.Q.InsertPgInstance(ctx, db.InsertPgInstanceParams{
		ID: mainID, NodeID: store.LocalNode, Name: "main", Kind: postgres.KindManaged, Host: "127.0.0.1", Port: 1,
		Username: "u", Password: []byte("x"), Sslmode: "disable", Dbname: "postgres", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.MCP.SetSettings(ctx, mcpserver.MCPSettings{Enabled: true, Confirm: true, AuditArgs: true}); err != nil {
		t.Fatal(err)
	}
	s := mcpSessionAt(t, srv, raw, "/mcp")
	for _, v := range []string{"daily", setID} {
		if out, isErr := callTool(t, s, "ingrest_read", map[string]any{"tool": "backups_get_set", "arguments": map[string]any{"id": v}}); isErr || out["id"] != setID {
			t.Fatalf("backups_get_set %q: %v", v, out)
		}
	}
	if out, isErr := callTool(t, s, "ingrest_read", map[string]any{"tool": "backups_get_set", "arguments": map[string]any{"id": "dialy"}}); !isErr || !strings.Contains(fmt.Sprint(out), `"dialy" is no id or name; names: daily; backups_get shows them`) {
		t.Fatalf("typo set: %v", out)
	}
	if detail, _ := callTool(t, s, "ingrest_search", map[string]any{"tool": "backups_list_snapshots"}); !strings.Contains(fmt.Sprint(detail["args"]), "storage*: string - Id or name. From backups_get") {
		t.Fatalf("snapshots storage takes a name: %v", detail["args"])
	}
	if detail, _ := callTool(t, s, "ingrest_search", map[string]any{"tool": "backups_create_set"}); !strings.Contains(fmt.Sprint(detail["description"]), "Names work in place of ids in spec.sources[].instance, spec.storages[]") {
		t.Fatalf("create set names its name fields: %v", detail["description"])
	}
	snaps, _ := callTool(t, s, "ingrest_read", map[string]any{"tool": "backups_list_snapshots", "arguments": map[string]any{"id": "daily", "storage": "local"}})
	if text := fmt.Sprint(snaps); strings.Contains(text, "RFC 4122") || strings.Contains(text, "no id or name") {
		t.Fatalf("snapshots by names: %s", text)
	}
	spec := map[string]any{
		"schedule": "0 4 * * *", "storages": []any{"local", storageID}, "keep": map[string]any{"daily": 7}, "check": false, "notify": false, "test_restore": false,
		"sources": []any{map[string]any{"kind": "pg", "instance": "main", "database": "shopdb"}, map[string]any{"kind": "path", "path": src}},
	}
	steps := []struct {
		name string
		spec map[string]any
		want string
	}{
		{"typo-storage", map[string]any{"schedule": "@daily", "storages": []any{"locl"}, "keep": map[string]any{"daily": 1}, "check": false, "notify": false, "test_restore": false, "sources": []any{map[string]any{"kind": "path", "path": src}}}, `spec.storages[] "locl" is no id or name; names: local`},
		{"typo-instance", map[string]any{"schedule": "@daily", "storages": []any{"local"}, "keep": map[string]any{"daily": 1}, "check": false, "notify": false, "test_restore": false, "sources": []any{map[string]any{"kind": "pg", "instance": "mian", "database": "x"}}}, `spec.sources[].instance "mian" is no id or name; names: main`},
	}
	for _, st := range steps {
		out, isErr := callTool(t, s, "ingrest_destroy", map[string]any{"tool": "backups_create_set", "arguments": map[string]any{"name": st.name, "spec": st.spec}})
		if !isErr || !strings.Contains(fmt.Sprint(out), st.want) {
			t.Fatalf("%s: %v", st.name, out)
		}
	}
	if out, isErr := callTool(t, s, "ingrest_destroy", map[string]any{"tool": "backups_create_set", "arguments": map[string]any{"name": "dbs", "spec": spec}}); isErr || out["plan_id"] == nil {
		t.Fatalf("plan by names: %v", out)
	}
	items, err := a.MCP.Approvals(ctx, mcpserver.StatusPend, 10)
	if err != nil || len(items) != 1 {
		t.Fatalf("approvals %v %v", items, err)
	}
	var stored struct {
		Spec struct {
			Storages []string         `json:"storages"`
			Sources  []map[string]any `json:"sources"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(items[0].Arguments, &stored); err != nil || len(stored.Spec.Storages) != 2 || stored.Spec.Storages[0] != storageID || stored.Spec.Storages[1] != storageID ||
		stored.Spec.Sources[0]["instance"] != mainID || stored.Spec.Sources[1]["path"] != src {
		t.Fatalf("plan holds ids: %s", items[0].Arguments)
	}
}
