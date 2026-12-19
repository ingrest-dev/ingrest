//go:build vm

package vm

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func mcpJob(t *testing.T, s *mcp.ClientSession, out map[string]any) {
	t.Helper()
	id, _ := out["job_id"].(string)
	if id == "" {
		t.Fatalf("no job_id in %v", out)
	}
	after := float64(0)
	end := time.Now().Add(20 * time.Minute)
	for time.Now().Before(end) {
		w := call(t, s, "jobs_wait", map[string]any{"id": id, "timeout_s": 50, "after": after})
		if n, ok := w["next_after"].(float64); ok {
			after = n
		}
		if done, _ := w["done"].(bool); done {
			job, _ := w["job"].(map[string]any)
			if job["status"] != "succeeded" {
				t.Fatalf("job %s: %v", id, w)
			}
			return
		}
	}
	t.Fatalf("job %s did not finish", id)
}

func items(t *testing.T, out map[string]any) []map[string]any {
	t.Helper()
	raw, ok := out["items"].([]any)
	if !ok {
		t.Fatalf("no items in %v", out)
	}
	list := make([]map[string]any, 0, len(raw))
	for _, x := range raw {
		list = append(list, x.(map[string]any))
	}
	return list
}

func wantRefused(t *testing.T, s *mcp.ClientSession, name string, args map[string]any, text string) {
	t.Helper()
	out, failed := tool(t, s, name, args)
	if !failed {
		t.Fatalf("%s was accepted: %v", name, out)
	}
	if !strings.Contains(strings.ToLower(fmt.Sprint(out)), text) {
		t.Fatalf("%s: unclear refusal, want %q: %v", name, text, out)
	}
}

func TestMCPSite(t *testing.T) {
	const url = "http://mcp.test.lan/"
	h := Shared(t)
	s := h.MCP(t)
	spec := func(extra map[string]any) map[string]any {
		out := map[string]any{"domains": []string{"mcp.test.lan"}, "root": "public"}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	create := map[string]any{"body": map[string]any{"name": "mcp", "type": "static", "spec": spec(nil)}}

	wantRefused(t, s, "sites_create", map[string]any{"plan_id": "01a19500-0000-7000-8000-000000000000", "body": create["body"]}, "plan")
	plan := call(t, s, "sites_create", create)
	if _, ok := plan["plan_id"].(string); !ok {
		t.Fatalf("no plan: %v", plan)
	}
	other := map[string]any{"name": "other", "type": "static", "spec": spec(nil)}
	wantRefused(t, s, "sites_create", map[string]any{"plan_id": plan["plan_id"], "body": other}, "plan")

	created := destructive(t, s, "sites_create", create)
	site, _ := created["site"].(map[string]any)
	id, _ := site["id"].(string)
	if id == "" {
		t.Fatalf("no site: %v", created)
	}
	h.dropSiteLater(t, "mcp")
	h.WriteFile(t, "/srv/sites/mcp/public/index.html", "mcp-ok\n")
	if res := h.Outside(t, url); res.Status != http.StatusOK || !strings.Contains(res.Body, "mcp-ok") {
		t.Fatalf("created site: %d %q", res.Status, res.Body)
	}

	destructive(t, s, "sites_update", map[string]any{"id": id, "body": map[string]any{"type": "static", "spec": spec(map[string]any{"maintenance": true})}})
	if res := h.Outside(t, url); res.Status != http.StatusServiceUnavailable {
		t.Fatalf("maintenance: %d", res.Status)
	}

	versions := items(t, call(t, s, "config_list_versions", map[string]any{"limit": 2}))
	if len(versions) < 2 {
		t.Fatalf("versions: %v", versions)
	}
	destructive(t, s, "config_rollback", map[string]any{"id": versions[1]["id"]})
	if res := h.Outside(t, url); res.Status != http.StatusOK {
		t.Fatalf("after rollback: %d", res.Status)
	}

	conf := call(t, s, "sites_get_config", map[string]any{"id": id})
	if !strings.Contains(fmt.Sprint(conf["content"]), "mcp.test.lan") {
		t.Fatalf("config: %v", conf)
	}

	destructive(t, s, "sites_delete", map[string]any{"id": id})
	if res, err := h.TryOutside(url); err == nil && res.Status == http.StatusOK {
		t.Fatalf("deleted site still answers: %d", res.Status)
	}
}

const mcpRaw = `location /gone {
    return 410 "gone-ok";
}
location /old {
    return 301 https://example.org/new;
}
location = /only {
    return 200 "exact-ok";
}
location ~ \.secret$ {
    return 403 "regex-ok";
}
location /raw {
    return 200 "raw-ok";
}
`

func TestMCPLocations(t *testing.T) {
	const url = "http://mcploc.test.lan"
	h := Shared(t)
	s := h.MCP(t)
	created := destructive(t, s, "sites_create", map[string]any{"body": map[string]any{
		"name": "mcploc", "type": "static",
		"spec": map[string]any{"domains": []string{"mcploc.test.lan"}, "root": "public", "compression": true},
	}})
	site, _ := created["site"].(map[string]any)
	id, _ := site["id"].(string)
	if id == "" {
		t.Fatalf("no site: %v", created)
	}
	h.dropSiteLater(t, "mcploc")
	h.WriteFile(t, "/srv/sites/mcploc/public/index.html", "root-ok\n")

	current := call(t, s, "sites_get", map[string]any{"id": id})
	spec, _ := current["spec"].(map[string]any)
	if spec == nil {
		t.Fatalf("no spec: %v", current)
	}
	spec["raw"] = mcpRaw
	body := map[string]any{"type": current["type"], "spec": spec, "base_updated_at": current["updated_at"]}

	preview := call(t, s, "sites_update", map[string]any{"id": id, "body": body, "dry_run": true})
	if !strings.Contains(fmt.Sprint(preview), "/gone") {
		t.Fatalf("dry run shows no change: %v", preview)
	}
	if res := h.Outside(t, url+"/gone"); res.Status == http.StatusGone {
		t.Fatal("dry run was applied")
	}

	destructive(t, s, "sites_update", map[string]any{"id": id, "body": body})
	for path, want := range map[string]struct {
		status int
		body   string
	}{
		"/":         {http.StatusOK, "root-ok"},
		"/gone":     {http.StatusGone, "gone-ok"},
		"/only":     {http.StatusOK, "exact-ok"},
		"/a.secret": {http.StatusForbidden, "regex-ok"},
		"/raw":      {http.StatusOK, "raw-ok"},
		"/old":      {http.StatusMovedPermanently, ""},
	} {
		if res := h.Outside(t, url+path); res.Status != want.status || !strings.Contains(res.Body, want.body) {
			t.Fatalf("%s: %d %q", path, res.Status, res.Body)
		}
	}

	after := call(t, s, "sites_get", map[string]any{"id": id})
	kept, _ := after["spec"].(map[string]any)
	if fmt.Sprint(kept["domains"]) != "[mcploc.test.lan]" || kept["root"] != "public" || kept["compression"] != true {
		t.Fatalf("spec changed: %v", kept)
	}
	if raw, _ := kept["raw"].(string); strings.Count(raw, "location ") != 5 || !strings.Contains(raw, "regex-ok") {
		t.Fatalf("raw: %q", kept["raw"])
	}
	wantRefused(t, s, "sites_update", map[string]any{"id": id, "body": body, "plan_id": "01a19500-0000-7000-8000-000000000000"}, "plan")
	stale, failed := tool(t, s, "sites_update", map[string]any{"id": id, "body": body, "dry_run": true})
	if !failed || !strings.Contains(strings.ToLower(fmt.Sprint(stale)), "stale") {
		t.Fatalf("stale edit: %v", stale)
	}

	spec["raw"] = "location /.ingrest/x {\n    return 200;\n}\n"
	wantRefused(t, s, "sites_update", map[string]any{"id": id, "dry_run": true, "body": map[string]any{"type": current["type"], "spec": spec}}, ".ingrest")
	destructive(t, s, "sites_delete", map[string]any{"id": id})
}

func TestMCPPostgres(t *testing.T) {
	h := Shared(t)
	s := h.MCP(t)
	var id string
	out := call(t, s, "postgres_create_instance", map[string]any{"body": map[string]any{"name": "vm"}})
	mcpJob(t, s, out)
	for _, i := range items(t, call(t, s, "postgres_list_instances", nil)) {
		if i["name"] == "vm" {
			id, _ = i["id"].(string)
		}
	}
	if id == "" {
		t.Fatal("instance is not listed")
	}
	t.Cleanup(func() {
		_, _, _ = h.Request("DELETE", "/postgres/"+id+"?volume=true", nil)
		_, _ = h.Try("docker rm -f ingrest-pg-vm")
	})

	call(t, s, "postgres_create_database", map[string]any{"id": id, "body": map[string]any{"name": "shop"}})
	destructive(t, s, "postgres_execute", map[string]any{"id": id, "database": "shop", "body": map[string]any{
		"sql": "create table items(id int primary key, title text); insert into items values (1,'first'),(2,'second');",
	}})
	read := call(t, s, "postgres_query", map[string]any{"id": id, "database": "shop", "body": map[string]any{"sql": "select title from items order by id"}})
	if !strings.Contains(fmt.Sprint(read), "second") {
		t.Fatalf("query: %v", read)
	}
	wantRefused(t, s, "postgres_query", map[string]any{"id": id, "database": "shop", "body": map[string]any{"sql": "delete from items"}}, "read-only")
	wantRefused(t, s, "postgres_query", map[string]any{"id": id, "database": "shop", "body": map[string]any{"sql": "select * from pg_authid"}}, "permission denied")
	bad := map[string]any{"id": id, "database": "shop", "body": map[string]any{"sql": "select from nowhere"}}
	wantRefused(t, s, "postgres_query", bad, "nowhere")
	plan := call(t, s, "postgres_execute", bad)
	failed := map[string]any{"plan_id": plan["plan_id"]}
	for k, v := range bad {
		failed[k] = v
	}
	wantRefused(t, s, "postgres_execute", failed, "nowhere")
}

func TestMCPSecurity(t *testing.T) {
	const url = "http://audit.test.lan/"
	h := Shared(t)
	s := h.MCP(t)
	id := h.addSite(t, "audit", "audit.test.lan")
	h.WriteFile(t, "/srv/sites/audit/public/index.html", "audit-ok\n")

	destructive(t, s, "shield_set_site_mode", map[string]any{"id": id, "body": map[string]any{"mode": "on"}})
	created := destructive(t, s, "shield_create_rule", map[string]any{"body": map[string]any{
		"name": "agent", "action": "block",
		"conditions": []map[string]any{{"field": "path", "op": "starts", "values": []string{"/zz-agent"}}},
	}})
	rule, _ := created["rule"].(map[string]any)
	ruleID, _ := rule["id"].(string)
	if ruleID == "" {
		t.Fatalf("no rule: %v", created)
	}
	t.Cleanup(func() { h.API(t, "DELETE", "/shield/rules/"+ruleID, nil, nil) })
	if res := h.Outside(t, url+"zz-agent"); res.Status != http.StatusForbidden {
		t.Fatalf("rule from an agent: %d", res.Status)
	}
	destructive(t, s, "shield_set_rule_enabled", map[string]any{"id": ruleID, "body": map[string]any{"enabled": false}})
	if res := h.Outside(t, url+"zz-agent"); res.Status != http.StatusNotFound {
		t.Fatalf("disabled rule: %d", res.Status)
	}

	useTrivy(t, s)
	mcpJob(t, s, call(t, s, "vulns_scan", nil))
	call(t, s, "vulns_get", nil)
}

func TestMCPDiagnostics(t *testing.T) {
	h := Shared(t)
	s := h.MCP(t)
	logs := call(t, s, "logs_search", map[string]any{"range": "1h", "limit": 2000})
	if _, ok := logs["lines"]; !ok {
		t.Fatalf("logs: %v", logs)
	}
	call(t, s, "metrics_get", map[string]any{"range": "1h"})
	doctor := call(t, s, "panel_doctor", nil)
	if strings.Contains(fmt.Sprint(doctor), "status:fail") {
		t.Fatalf("doctor: %v", doctor)
	}
	call(t, s, "jobs_list", nil)
}

func TestMCPGitApp(t *testing.T) {
	const url = "http://agentapp.test.lan/"
	h := Shared(t)
	token := h.Forgejo(t)
	h.NewRepo(t, token, "agentapp", map[string]string{"Dockerfile": appDockerfile, "index.html": "agent-v1\n"})
	s := h.MCP(t)

	key := call(t, s, "apps_create_deploy_key", nil)
	public, _ := key["public_key"].(string)
	keyID, _ := key["key_id"].(string)
	deployKey, err := json.Marshal(map[string]any{"title": "agent", "key": public, "read_only": true})
	if err != nil {
		t.Fatal(err)
	}
	h.gitea(t, token, "POST", "/repos/vm/agentapp/keys", string(deployKey))
	source := map[string]any{"url": forgejoSSH + "agentapp.git", "branch": "main", "provider": "gitea", "auth": "key", "trigger": "manual"}
	check := call(t, s, "apps_check_source", map[string]any{"body": map[string]any{"source": source, "key_id": keyID}})
	if check["ok"] != true {
		t.Fatalf("source check: %v", check)
	}
	created := destructive(t, s, "apps_create", map[string]any{"body": map[string]any{
		"name": "agentapp", "deploy": true, "key_id": keyID, "host_key": check["host_key"],
		"spec": map[string]any{
			"source": source,
			"build":  map[string]any{"builder": "dockerfile"},
			"run":    map[string]any{"port": 8080, "domain": "agentapp.test.lan", "health": "/", "health_timeout": 20, "drain": 1},
		},
	}})
	app, _ := created["app"].(map[string]any)
	id, _ := app["id"].(string)
	if id == "" {
		t.Fatalf("no app: %v", created)
	}
	t.Cleanup(func() { h.API(t, "DELETE", "/apps/"+id, nil, nil) })
	mcpJob(t, s, created)
	h.eventually(t, url, "agent-v1")

	h.Commit(t, "agentapp", map[string]string{"index.html": "agent-v2\n"}, "second")
	mcpJob(t, s, destructive(t, s, "apps_deploy", map[string]any{"id": id, "body": map[string]any{}}))
	h.eventually(t, url, "agent-v2")

	releases := items(t, call(t, s, "apps_list_releases", map[string]any{"id": id}))
	var first string
	for _, r := range releases {
		if r["seq"] == float64(1) {
			first, _ = r["id"].(string)
		}
	}
	if first == "" {
		t.Fatalf("first release not found: %v", releases)
	}
	mcpJob(t, s, destructive(t, s, "apps_rollback", map[string]any{"id": id, "release": first}))
	h.eventually(t, url, "agent-v1")
}

const volumeCompose = `services:
  writer:
    image: ` + testImage + `
    user: "%d"
    init: true
    command: ["sh", "-c", "echo written > /data/out && exec sleep 600"]
    volumes:
      - ./data:/data
`

func TestMCPStackVolumes(t *testing.T) {
	h := Shared(t)
	s := h.MCP(t)
	created := destructive(t, s, "stacks_create", map[string]any{"body": map[string]any{
		"name": "mcpvol", "deploy": true, "compose": fmt.Sprintf(volumeCompose, 1000), "env": "",
	}})
	stack, _ := created["stack"].(map[string]any)
	id, _ := stack["id"].(string)
	if id == "" {
		t.Fatalf("no stack: %v", created)
	}
	t.Cleanup(func() { h.Job(t, "DELETE", "/stacks/"+id+"?purge=true", nil) })
	mcpJob(t, s, created)
	h.waitFile(t, "/srv/stacks/mcpvol/data/out", "written")
	owner := func() string {
		return strings.TrimSpace(h.Run(t, "stat -c %u /srv/stacks/mcpvol/data /srv/stacks/mcpvol/data/out | sort -u"))
	}
	if got := owner(); got != "1000" {
		t.Fatalf("owner %q", got)
	}

	changed := func() string { return h.Run(t, "stat -c %Z /srv/stacks/mcpvol/data") }
	before := changed()
	body := stackApply(fmt.Sprintf(volumeCompose, 1000))
	mcpJob(t, s, destructive(t, s, "stacks_apply", map[string]any{"id": id, "body": body}))
	if changed() != before {
		t.Fatal("apply without changes touched the volume")
	}

	next := stackApply(fmt.Sprintf(volumeCompose, 1001))
	plan := call(t, s, "stacks_preview", map[string]any{"id": id, "body": next})
	owners, _ := plan["owners"].([]any)
	if len(owners) != 1 {
		t.Fatalf("plan owners: %v", plan)
	}
	if o, _ := owners[0].(map[string]any); o["path"] != "data" || o["uid"] != float64(1001) {
		t.Fatalf("plan owner: %v", o)
	}
	mcpJob(t, s, destructive(t, s, "stacks_apply", map[string]any{"id": id, "body": next}))
	if got := owner(); got != "1001" {
		t.Fatalf("owner after the change %q", got)
	}
}

func TestMCPToken(t *testing.T) {
	h := Shared(t)
	var created struct {
		Token string `json:"token"`
		ID    string `json:"id"`
	}
	b := h.adminSession(t)
	b.want(t, http.StatusCreated, "POST", "/api/v1/tokens", map[string]any{"name": "vm-agent", "scopes": []string{"sites:read"}}, &created)
	if !strings.HasPrefix(created.Token, "igt_") {
		t.Fatalf("token: %+v", created)
	}
	panel, err := url.Parse(h.publicBase(t))
	if err != nil {
		t.Fatal(err)
	}
	port := panel.Port()
	client := &http.Client{Transport: bearerTransport{token: created.Token, base: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}}}
	c := mcp.NewClient(&mcp.Implementation{Name: "vmtest", Version: "1"}, nil)
	s, err := c.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: "https://" + net.JoinHostPort(h.IP, port) + "/mcp?profile=full", HTTPClient: client}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	list := call(t, s, "sites_list", nil)
	if _, ok := list["items"]; !ok {
		t.Fatalf("sites_list: %v", list)
	}
	tools, err := s.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range tools.Tools {
		names[tool.Name] = true
	}
	t.Logf("%d tools for sites:read", len(names))
	if names["postgres_execute"] {
		t.Fatal("a sites:read token sees postgres_execute")
	}
	if names["sites_create"] || names["postgres_list_instances"] {
		t.Fatalf("a sites:read token sees write or foreign tools: %v", names)
	}
	if _, err := s.CallTool(t.Context(), &mcp.CallToolParams{
		Name:      "sites_create",
		Arguments: map[string]any{"body": map[string]any{"name": "denied", "type": "static", "spec": map[string]any{"domains": []string{"denied.test.lan"}, "root": "public"}}},
	}); err == nil {
		t.Fatal("sites_create went through with sites:read")
	}
	if status, _, err := h.Request("GET", "/sites", nil); err != nil || status != http.StatusOK {
		t.Fatalf("socket after token calls: %d %v", status, err)
	}
	var sites struct {
		Items []struct {
			Name string `json:"name"`
		} `json:"items"`
	}
	h.API(t, "GET", "/sites", nil, &sites)
	for _, site := range sites.Items {
		if site.Name == "denied" {
			t.Fatal("a refused call created the site")
		}
	}

	var outside bytes.Buffer
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://"+net.JoinHostPort(h.IP, port)+"/mcp", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	anonymous := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	res, err := anonymous.Do(request)
	if err != nil {
		return
	}
	defer res.Body.Close()
	_, _ = outside.ReadFrom(res.Body)
	if res.StatusCode < 400 {
		t.Fatalf("mcp with no token: %d %s", res.StatusCode, outside.String())
	}
}

func compactCall(t *testing.T, s *mcp.ClientSession, kind, name string, args map[string]any) (map[string]any, bool) {
	t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	return tool(t, s, "ingrest_"+kind, map[string]any{"tool": name, "arguments": args})
}

func TestMCPCompact(t *testing.T) {
	h := Shared(t)
	s := h.MCPAt(t, "")
	list, err := s.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, x := range list.Tools {
		names = append(names, x.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"ingrest_destroy", "ingrest_read", "ingrest_search", "ingrest_write"}) {
		t.Fatalf("default profile tools %v", names)
	}
	found := call(t, s, "ingrest_search", map[string]any{"query": "create site", "limit": 5})
	if raw, _ := json.Marshal(found["matches"]); !strings.Contains(string(raw), `"sites_create (destroy)`) {
		t.Fatalf("search: %s", raw)
	}
	detail := call(t, s, "ingrest_search", map[string]any{"tool": "sites_create"})
	if detail["kind"] != "destroy" || detail["args"] == nil {
		t.Fatalf("detail: %v", detail)
	}
	if out, failed := compactCall(t, s, "read", "sites_list", nil); failed || out["items"] == nil {
		t.Fatalf("sites_list: %v", out)
	}
	if out, failed := compactCall(t, s, "write", "sites_create", map[string]any{"plan_id": "x"}); !failed || !strings.Contains(fmt.Sprint(out), "ingrest_destroy") {
		t.Fatalf("wrong kind: %v", out)
	}

	body := map[string]any{"name": "mcpc", "type": "static", "spec": map[string]any{"domains": []string{"mcpc.test.lan"}, "root": "public"}}
	plan, failed := compactCall(t, s, "destroy", "sites_create", map[string]any{"body": body})
	id, _ := plan["plan_id"].(string)
	if failed || id == "" || !strings.Contains(fmt.Sprint(plan["next"]), "ingrest_destroy") {
		t.Fatalf("plan: %v", plan)
	}
	created, failed := compactCall(t, s, "destroy", "sites_create", map[string]any{"body": body, "plan_id": id})
	if failed {
		t.Fatalf("apply: %v", created)
	}
	h.dropSiteLater(t, "mcpc")
	if again, failed := compactCall(t, s, "destroy", "sites_create", map[string]any{"body": body, "plan_id": id}); !failed {
		t.Fatalf("replayed plan: %v", again)
	}
	state, _ := compactCall(t, s, "read", "mcp_get_plan", map[string]any{"plan_id": id})
	if state["status"] != "executed" && state["status"] != "done" {
		t.Fatalf("plan state: %v", state)
	}

	if scan, failed := compactCall(t, s, "write", "panel_doctor", nil); failed {
		t.Fatalf("read tool through write: %v", scan)
	}
	if out, failed := compactCall(t, s, "read", "sites_create", nil); !failed || !strings.Contains(fmt.Sprint(out), "ingrest_destroy") {
		t.Fatalf("destroy tool through read: %v", out)
	}
	jobs, failed := compactCall(t, s, "read", "jobs_list", map[string]any{"limit": 1})
	if failed {
		t.Fatalf("jobs_list: %v", jobs)
	}
	if list := items(t, jobs); len(list) > 0 {
		if w, failed := compactCall(t, s, "read", "jobs_wait", map[string]any{"id": list[0]["id"], "timeout_s": 1}); failed {
			t.Fatalf("jobs_wait: %v", w)
		}
	}

	sites := h.MCPAt(t, "?toolsets=sites")
	if out, failed := compactCall(t, sites, "read", "postgres_list_instances", nil); !failed || !strings.Contains(fmt.Sprint(out), "toolsets") {
		t.Fatalf("outside toolsets: %v", out)
	}
	who, failed := compactCall(t, sites, "read", "mcp_whoami", nil)
	if failed || fmt.Sprint(who["toolsets"]) != "[sites]" || who["profile"] != "compact" {
		t.Fatalf("whoami: %v", who)
	}
	big, _ := compactCall(t, sites, "read", "sites_list", nil)
	if raw, _ := json.Marshal(big); len(raw) > mcpOutputLimit+1024 {
		t.Fatalf("sites_list is %d bytes", len(raw))
	}

	stdio := h.Run(t, `printf '%s\n%s\n%s\n' '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"vm","version":"1"}}}' '{"jsonrpc":"2.0","method":"notifications/initialized"}' '{"jsonrpc":"2.0","id":2,"method":"tools/list"}' | ingrest mcp --toolsets=sites`)
	if !strings.Contains(stdio, `"ingrest_search"`) || strings.Contains(stdio, `"sites_list"`) {
		t.Fatalf("stdio bridge: %s", stdio)
	}
	if out := h.Run(t, `ingrest mcp --profile=bogus </dev/null 2>&1 || true`); !strings.Contains(out, "compact or full") {
		t.Fatalf("bad profile: %s", out)
	}
}
