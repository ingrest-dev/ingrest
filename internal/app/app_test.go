package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/server"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/pquerna/otp/totp"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/mcpserver"
	"github.com/ingrest-dev/ingrest/internal/panel"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
	"github.com/ingrest-dev/ingrest/internal/systasks"
)

type client struct {
	t    *testing.T
	base string
	http *http.Client
	csrf string
	bear string
}

func (c *client) do(method, path string, body any) (int, map[string]any) {
	c.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequestWithContext(context.Background(), method, c.base+path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.csrf != "" {
		req.Header.Set("X-CSRF-Token", c.csrf)
	}
	if c.bear != "" {
		req.Header.Set("Authorization", "Bearer "+c.bear)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func newTestApp(t *testing.T) (*App, *httptest.Server) {
	t.Helper()
	return newTestAppWith(t, nil)
}

func newTestAppWith(t *testing.T, edit func(*config.Config)) (*App, *httptest.Server) {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Default()
	cfg.EntryPath = "/secret-entry-path"
	cfg.TLS = config.TLS{Cert: "x", Key: "y"}
	cfg.Paths.Data = dir
	cfg.Paths.Run = dir
	cfg.Paths.Edge = filepath.Join(dir, "edge")
	cfg.Paths.Sites = filepath.Join(dir, "sites")
	cfg.RuntimeSockets = []string{filepath.Join(dir, "docker.sock")}
	if edit != nil {
		edit(cfg)
	}
	if err := cfg.Save(filepath.Join(dir, "config.yaml")); err != nil {
		t.Fatal(err)
	}
	if err := secrets.GenerateKey(cfg.MasterKeyPath()); err != nil {
		t.Fatal(err)
	}
	storetest.Seed(t, cfg.DatabasePath())
	a, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	srv := httptest.NewTLSServer(a.Server.Handler())
	t.Cleanup(srv.Close)
	return a, srv
}

func TestPanelFlow(t *testing.T) {
	a, srv := newTestApp(t)
	ctx := context.Background()
	jar, _ := cookiejar.New(nil)
	hc := srv.Client()
	hc.Jar = jar
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c := &client{t: t, base: srv.URL, http: hc}

	bare, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/v1/auth/status", nil)
	if resp, err := hc.Do(bare); err == nil {
		resp.Body.Close()
		t.Fatalf("status without entry cookie answered %d", resp.StatusCode)
	}
	if code, _ := c.do("GET", "/secret-entry-path", nil); code != 302 {
		t.Fatalf("entry: %d", code)
	}
	code, st := c.do("GET", "/api/v1/auth/status", nil)
	if code != 200 || st["setup_required"] != true {
		t.Fatalf("status: %d %v", code, st)
	}
	if id, _ := st["instance"].(string); len(id) < 16 {
		t.Fatalf("status without the panel instance: %v", st)
	} else if _, again := c.do("GET", "/api/v1/auth/status", nil); again["instance"] != id {
		t.Fatalf("instance changed within one run: %v %v", id, again["instance"])
	}

	tok, err := a.Auth.IssueSetupToken(ctx)
	if err != nil {
		t.Fatal(err)
	}
	code, step := c.do("POST", "/api/v1/auth/setup", map[string]any{"token": tok, "username": "admin", "password": "a very long password"})
	if code != 200 || step["next"] != "none" {
		t.Fatalf("setup: %d %v", code, step)
	}
	code, sess := c.do("POST", "/api/v1/auth/login/totp", map[string]any{"challenge": step["challenge"], "code": "-"})
	if code != 200 || sess["recovery_codes"] != nil {
		t.Fatalf("password-only login: %d %v", code, sess)
	}

	if code, _ := c.do("GET", "/api/v1/account", nil); code != 200 {
		t.Fatalf("account: %d", code)
	}
	if code, body := c.do("POST", "/api/v1/tokens", map[string]any{"name": "ci", "scopes": []string{"audit:read"}}); code != 403 || body["code"] != "csrf" {
		t.Fatalf("token create without csrf: %d %v", code, body)
	}
	c.csrf = sess["csrf_token"].(string)
	if code, body := c.do("POST", "/api/v1/tokens", map[string]any{"name": "ci", "scopes": []string{"audit:read"}}); code != 403 || body["code"] != "sudo_required" {
		t.Fatalf("token create without sudo: %d %v", code, body)
	}
	if code, body := c.do("POST", "/api/v1/account/password", map[string]any{"current": "a very long password", "new": "another long password", "revoke_api": true}); code != 403 || body["code"] != "sudo_required" {
		t.Fatalf("password change without sudo: %d %v", code, body)
	}
	if code, body := c.do("POST", "/api/v1/vulns/ignores", map[string]any{"vuln_id": "CVE-2021-44228", "reason": "test"}); code != 403 || body["code"] != "sudo_required" {
		t.Fatalf("vuln ignore without sudo: %d %v", code, body)
	}
	for _, op := range []string{"cancel", "postpone", "restore"} {
		if code, body := c.do("POST", "/api/v1/vulns/responses/01a16e00-0000-7000-8000-000000000009/"+op, nil); code != 403 || body["code"] != "sudo_required" {
			t.Fatalf("vuln response %s without sudo: %d %v", op, code, body)
		}
	}
	rebootJob := "01a16e00-0000-7000-8000-00000000000a"
	if err := a.Store.Q.InsertCronJob(ctx, db.InsertCronJobParams{ID: rebootJob, NodeID: store.LocalNode, Name: "reboot", Spec: `{"kind":"reboot","schedule":"30 4 * * 0","lead":15,"timeout":1800,"overlap":"skip"}`, Enabled: 0, CreatedAt: store.Now(), UpdatedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	if code, body := c.do("POST", "/api/v1/cron/"+rebootJob+"/run", nil); code != 403 || body["code"] != "sudo_required" {
		t.Fatalf("reboot run without sudo: %d %v", code, body)
	}
	if code, body := c.do("PUT", "/api/v1/cron/"+rebootJob+"/enabled", map[string]any{"enabled": true}); code != 403 || body["code"] != "sudo_required" {
		t.Fatalf("reboot enable without sudo: %d %v", code, body)
	}
	if code, body := c.do("PUT", "/api/v1/cron/"+rebootJob+"/enabled", map[string]any{"enabled": false}); code != 200 {
		t.Fatalf("reboot pause without sudo: %d %v", code, body)
	}
	for kind, want := range map[string]int{"panel.update": 403, "runtimes.install": 403, "components.update": 403, "edge.image.update": 403, "postgres.upgrade": 403, "fail2ban.install": 403, "edge.deploy": 403, "updates.policy": 403, "certs.issue": 409} {
		id := "01a16e00-0000-7000-8000-" + fmt.Sprintf("%012x", len(kind)*1000+int(kind[0]))
		if err := a.Store.Q.CreateJob(ctx, db.CreateJobParams{ID: id, NodeID: store.LocalNode, Kind: kind, Status: "succeeded", Params: "{}", Actor: "system", CreatedAt: store.Now()}); err != nil {
			t.Fatal(err)
		}
		if code, body := c.do("POST", "/api/v1/jobs/"+id+"/cancel", nil); code != want || (want == 403 && body["code"] != "sudo_required") {
			t.Fatalf("cancel %s without sudo: %d %v", kind, code, body)
		}
	}
	loops, stopLoops := context.WithCancel(ctx)
	defer stopLoops()
	go a.Sys.Loop(loops, a.Updates.WindowTask())
	go a.Sys.Loop(loops, a.Components.Task())
	go a.Sys.Loop(loops, a.Panel.UpdateTask())
	go a.Sys.Loop(loops, a.Edge.ImageTask(a.Jobs))
	go a.Sys.Loop(loops, systasks.Task{Key: "test.check", Every: time.Hour, First: time.Hour, Pausable: true, Run: func(context.Context, bool) error { return nil }})
	for len(a.Sys.List(ctx)) < 5 {
		time.Sleep(5 * time.Millisecond)
	}
	for _, key := range []string{"updates.window", "components.check", "panel.updates", "edge.image"} {
		if code, body := c.do("PUT", "/api/v1/cron/system/"+key, map[string]any{"paused": false}); code != 403 || body["code"] != "sudo_required" {
			t.Fatalf("resume %s without sudo: %d %v", key, code, body)
		}
		checkOnly := key == "panel.updates" || key == "edge.image"
		if code, body := c.do("POST", "/api/v1/cron/system/"+key+"/run", nil); (code == 403) == checkOnly {
			t.Fatalf("run %s without sudo: %d %v", key, code, body)
		}
	}
	if code, body := c.do("PUT", "/api/v1/cron/system/test.check", map[string]any{"paused": false}); code != 200 {
		t.Fatalf("resume a check-only task without sudo: %d %v", code, body)
	}
	_, tuning := c.do("GET", "/api/v1/webserver/tuning", nil)
	tuning["quic_bpf"] = true
	for name, x := range map[string]struct {
		body map[string]any
		want int
	}{
		"hidden files off": {map[string]any{"hidden": map[string]any{"off": true}, "symlinks": "owner"}, 403},
		"links followed":   {map[string]any{"hidden": map[string]any{}, "symlinks": "off"}, 403},
		"more hidden":      {map[string]any{"hidden": map[string]any{"extra": []string{"*.map"}}, "symlinks": "strict"}, 200},
	} {
		if code, body := c.do("PUT", "/api/v1/webserver/files", x.body); code != x.want || code == 403 && body["code"] != "sudo_required" {
			t.Fatalf("%s without sudo: %d %v", name, code, body)
		}
	}
	if code, body := c.do("PUT", "/api/v1/webserver/tuning", tuning); code != 403 || body["code"] != "sudo_required" {
		t.Fatalf("quic_bpf without sudo: %d %v", code, body)
	}
	if code, body := c.do("POST", "/api/v1/vulns/responses/01a16e00-0000-7000-8000-000000000009/dismiss", nil); code != 404 {
		t.Fatalf("vuln response dismiss: %d %v", code, body)
	}
	if code, body := c.do("POST", "/api/v1/account/sudo/password", map[string]any{"password": "wrong password here"}); code != 401 {
		t.Fatalf("sudo with a wrong password: %d %v", code, body)
	}
	if code, body := c.do("POST", "/api/v1/account/sudo/password", map[string]any{"password": "a very long password"}); code != 200 {
		t.Fatalf("sudo: %d %v", code, body)
	}
	for i, step := range []struct {
		root bool
		open int
	}{{false, 409}, {true, 200}, {false, 409}} {
		if i > 0 {
			if code, body := c.do("PUT", "/api/v1/terminal/settings", map[string]any{"root_shell": step.root}); code != 200 || body["root_shell"] != step.root {
				t.Fatalf("step %d: terminal settings: %d %v", i, code, body)
			}
		}
		if code, body := c.do("GET", "/api/v1/terminal/settings", nil); code != 200 || body["root_shell"] != step.root {
			t.Fatalf("step %d: read terminal settings: %d %v", i, code, body)
		}
		code, body := c.do("POST", "/api/v1/terminal", map[string]any{})
		if code != step.open || (code == 409 && body["code"] != "root_shell_disabled") || (code == 200 && body["ticket"] == "") {
			t.Fatalf("step %d: root shell with root_shell=%v: %d %v", i, step.root, code, body)
		}
	}
	if code, body := c.do("POST", "/api/v1/terminal", map[string]any{"user": "01a16e00-0000-7000-8000-00000000000d"}); code != 404 {
		t.Fatalf("unknown terminal user: %d %v", code, body)
	}
	code, begin := c.do("POST", "/api/v1/account/totp/begin", nil)
	if code != 200 {
		t.Fatalf("totp begin: %d %v", code, begin)
	}
	otp, _ := totp.GenerateCode(begin["totp_secret"].(string), time.Now())
	if code, body := c.do("POST", "/api/v1/account/totp/finish", map[string]any{"challenge": begin["challenge"], "code": otp}); code != 200 || len(body["recovery_codes"].([]any)) != 10 {
		t.Fatalf("totp on: %d %v", code, body)
	}
	if code, body := c.do("POST", "/api/v1/account/sudo/password", map[string]any{"password": "a very long password"}); code != 409 || body["code"] != "totp_enabled" {
		t.Fatalf("sudo by password with TOTP on: %d %v", code, body)
	}
	if code, body := c.do("POST", "/api/v1/auth/login", map[string]any{"username": "admin", "password": "a very long password"}); code != 200 || body["next"] != "totp" {
		t.Fatalf("login with TOTP on: %d %v", code, body)
	}
	if code, body := c.do("POST", "/api/v1/tokens", map[string]any{"name": "ci", "scopes": []string{"bogus:read"}}); code != 400 {
		t.Fatalf("bogus scope: %d %v", code, body)
	}
	code, created := c.do("POST", "/api/v1/tokens", map[string]any{"name": "ci", "scopes": []string{"audit:read"}})
	if code != 201 {
		t.Fatalf("token create: %d %v", code, created)
	}
	testGrant(t, a, "g1")
	oauthRaw, oauthTok, err := a.Auth.CreateToken(ctx, auth.TokenSpec{Name: "oauth-claude", Scopes: []string{"*:read"}, Grant: "g1"})
	if err != nil {
		t.Fatal(err)
	}
	oauthPath := "/api/v1/tokens/" + oauthTok.ID
	oauthSteps := []struct {
		method string
		body   any
	}{
		{"GET", nil},
		{"PUT", map[string]any{"name": "oauth-claude", "scopes": []string{"*", "sudo"}}},
		{"DELETE", nil},
	}
	for _, step := range oauthSteps {
		if code, _ := c.do(step.method, oauthPath, step.body); code != 404 {
			t.Fatalf("%s on an OAuth token: %d", step.method, code)
		}
		_, tokens := c.do("GET", "/api/v1/tokens", nil)
		for _, item := range tokens["items"].([]any) {
			if item.(map[string]any)["id"] == oauthTok.ID {
				t.Fatalf("after %s the OAuth token is listed with API tokens", step.method)
			}
		}
		p, err := a.Auth.TokenPrincipal(ctx, oauthRaw, netip.MustParseAddr("127.0.0.1"))
		if err != nil || p.Allows("sites:write") || p.Allows(auth.ScopeSudo) || p.Grant != "g1" {
			t.Fatalf("after %s the OAuth token changed: %+v %v", step.method, p, err)
		}
	}

	tc := &client{t: t, base: srv.URL, http: srv.Client(), bear: created["token"].(string)}
	code, list := tc.do("GET", "/api/v1/audit", nil)
	if code != 200 || len(list["items"].([]any)) == 0 {
		t.Fatalf("audit via token: %d %v", code, list)
	}
	for _, item := range list["items"].([]any) {
		e := item.(map[string]any)
		if e["operation"] == "loginTOTP" && e["actor"] != "admin" {
			t.Fatalf("login audited as %v", e["actor"])
		}
	}
	code, filtered := tc.do("GET", "/api/v1/audit?q=TOTP&actor=admin&source=ui", nil)
	if code != 200 || len(filtered["items"].([]any)) == 0 {
		t.Fatalf("filtered audit: %d %v", code, filtered)
	}
	for _, item := range filtered["items"].([]any) {
		if e := item.(map[string]any); !strings.Contains(e["operation"].(string), "TOTP") {
			t.Fatalf("filter returned %v", e["operation"])
		}
	}
	if code, none := tc.do("GET", "/api/v1/audit?target=missing", nil); code != 200 || len(none["items"].([]any)) != 0 {
		t.Fatalf("target filter: %d %v", code, none)
	}
	code, ops := c.do("POST", "/api/v1/tokens", map[string]any{"name": "ops", "scopes": []string{"*"}})
	if code != 201 {
		t.Fatalf("ops token: %d %v", code, ops)
	}
	opsPath := "/api/v1/tokens/" + ops["item"].(map[string]any)["id"].(string)
	for _, step := range []struct {
		scopes []string
		added  string
	}{
		{[]string{"*"}, `[]`},
		{[]string{"*", "sudo", "sites:read"}, `["sudo","sites:read"]`},
		{[]string{"sites:read"}, `[]`},
		{[]string{"sites:read", "*"}, `["*"]`},
	} {
		before, err := a.Store.Q.LastAuditID(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if code, body := c.do("PUT", opsPath, map[string]any{"name": "ops2", "scopes": step.scopes}); code != 200 {
			t.Fatalf("update to %v: %d %v", step.scopes, code, body)
		}
		rows, err := a.Store.Q.ListAccountChanges(ctx, before)
		if err != nil || len(rows) != 1 {
			t.Fatalf("update to %v audited %d rows: %v", step.scopes, len(rows), err)
		}
		last := rows[0]
		var d struct {
			Added json.RawMessage `json:"added"`
		}
		if err := json.Unmarshal([]byte(last.Details), &d); err != nil || last.Operation != "updateToken" || string(d.Added) != step.added {
			t.Fatalf("update to %v audited as %s %s", step.scopes, last.Operation, last.Details)
		}
	}
	many := make([]string, 64)
	for i := range many {
		many[i] = fmt.Sprintf("192.0.2.%d", i+1)
	}
	roundTrip := func(item map[string]any) map[string]any {
		return map[string]any{"name": item["name"], "scopes": item["scopes"], "allowed_cidrs": item["allowed_cidrs"], "sources": item["sources"], "blocked_sources": item["blocked_sources"]}
	}
	var opsItem map[string]any
	for _, step := range []struct {
		name    string
		body    func() map[string]any
		sources string
		blocked string
	}{
		{"set both lists", func() map[string]any {
			return map[string]any{"name": "ops", "scopes": []string{"*"}, "sources": []string{"192.0.2.0/24", "198.51.100.1"}, "blocked_sources": []string{"203.0.113.0/24"}}
		}, `["192.0.2.0/24","198.51.100.1"]`, `["203.0.113.0/24"]`},
		{"a read item sent back without one source", func() map[string]any {
			b := roundTrip(opsItem)
			b["sources"] = []string{"192.0.2.0/24"}
			return b
		}, `["192.0.2.0/24"]`, `["203.0.113.0/24"]`},
		{"an older client sends only allowed_cidrs", func() map[string]any {
			return map[string]any{"name": "ops", "scopes": []string{"*"}, "allowed_cidrs": []string{"10.0.0.0/8"}}
		}, `["10.0.0.0/8"]`, `["203.0.113.0/24"]`},
		{"a rename keeps both lists", func() map[string]any {
			return map[string]any{"name": "ops", "scopes": []string{"*"}}
		}, `["10.0.0.0/8"]`, `["203.0.113.0/24"]`},
		{"64 sources", func() map[string]any {
			return map[string]any{"name": "ops", "scopes": []string{"*"}, "sources": many, "blocked_sources": []string{}}
		}, `["` + strings.Join(many, `","`) + `"]`, `[]`},
		{"64 sources sent back as read", func() map[string]any { return roundTrip(opsItem) }, `["` + strings.Join(many, `","`) + `"]`, `[]`},
		{"clear", func() map[string]any {
			return map[string]any{"name": "ops", "scopes": []string{"*"}, "sources": []string{}, "blocked_sources": []string{}}
		}, `[]`, `[]`},
	} {
		code, body := c.do("PUT", opsPath, step.body())
		if code != 200 {
			t.Fatalf("%s: %d %v", step.name, code, body)
		}
		_, opsItem = c.do("GET", opsPath, nil)
		got, _ := json.Marshal(opsItem["sources"])
		blocked, _ := json.Marshal(opsItem["blocked_sources"])
		if string(got) != step.sources || string(blocked) != step.blocked {
			t.Fatalf("%s: sources %s, blocked %s", step.name, got, blocked)
		}
	}
	if code, _ := tc.do("GET", "/api/v1/tokens", nil); code != 403 {
		t.Fatalf("session-only op via token: %d", code)
	}
	if code, _ := tc.do("GET", "/api/openapi.json", nil); code != 200 {
		t.Fatalf("openapi via token: %d", code)
	}
	code, nodes := c.do("GET", "/api/v1/nodes", nil)
	if code != 200 {
		t.Fatalf("nodes: %d %v", code, nodes)
	}
	local := nodes["items"].([]any)[0].(map[string]any)
	if local["id"] != "local" || local["host"].(map[string]any)["cpus"].(float64) < 1 || len(local["runtimes"].([]any)) != 0 {
		t.Fatalf("local node: %v", local)
	}
	if code, _ := c.do("GET", "/api/v1/nodes/missing", nil); code != 404 {
		t.Fatalf("missing node: %d", code)
	}
	if code, _ := tc.do("GET", "/api/v1/nodes", nil); code != 403 {
		t.Fatalf("nodes via audit token: %d", code)
	}

	site := map[string]any{"name": "app", "type": "proxy", "spec": map[string]any{
		"domains":   []string{"example.com"},
		"upstreams": []any{map[string]any{"name": "web", "servers": []any{map[string]any{"address": "127.0.0.1:8080"}}}},
		"proxy":     map[string]any{"upstream": "web"},
	}}
	code, dry := c.do("POST", "/api/v1/sites?dry_run=true", site)
	if code != 201 || dry["dry_run"] != true || !strings.Contains(dry["diff"].(string), "server_name example.com;") {
		t.Fatalf("site dry run: %d %v", code, dry)
	}
	site["spec"].(map[string]any)["domains"] = []string{"bad domain"}
	code, body := c.do("POST", "/api/v1/sites", site)
	if code != 422 || body["code"] != "invalid_site" || body["errors"].([]any)[0].(map[string]any)["location"] != "body.spec.domains[0]" {
		t.Fatalf("invalid site: %d %v", code, body)
	}
	site["spec"].(map[string]any)["domains"] = []string{"example.com"}
	code, created = c.do("POST", "/api/v1/sites", site)
	if code != 201 || created["version"] == "" || created["site"].(map[string]any)["enabled"] != true {
		t.Fatalf("site create: %d %v", code, created)
	}
	code, versions := c.do("GET", "/api/v1/config/versions", nil)
	if code != 200 || len(versions["items"].([]any)) != 1 || versions["items"].([]any)[0].(map[string]any)["current"] != true {
		t.Fatalf("versions: %d %v", code, versions)
	}
	if code, _ := tc.do("GET", "/api/v1/sites", nil); code != 403 {
		t.Fatalf("sites via audit token: %d", code)
	}

	bad := &client{t: t, base: srv.URL, http: srv.Client(), bear: "igt_wrong"}
	if code, _ := bad.do("GET", "/api/v1/audit", nil); code != 401 {
		t.Fatalf("bad token: %d", code)
	}

	if code, _ := c.do("POST", "/api/v1/auth/logout", nil); code != 204 {
		t.Fatalf("logout: %d", code)
	}
	c.csrf = ""
	if code, _ := c.do("GET", "/api/v1/account", nil); code != 401 {
		t.Fatalf("account after logout: %d", code)
	}
	u, _ := url.Parse(srv.URL)
	for _, ck := range jar.Cookies(u) {
		if ck.Name == "__Host-ingrest" && ck.Value != "" {
			t.Fatalf("session cookie not cleared")
		}
	}
}

func TestJobEventsStream(t *testing.T) {
	a, srv := newTestApp(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a.Jobs.Register(jobs.Kind{Name: "test.echo", Handler: func(_ context.Context, run *jobs.Run) (any, error) {
		run.Log("hello")
		run.Log("world")
		return nil, nil
	}})
	if err := a.Jobs.Start(ctx); err != nil {
		t.Fatal(err)
	}
	raw, _, err := a.Auth.CreateToken(ctx, auth.TokenSpec{Name: "t", Scopes: []string{"jobs:read"}})
	if err != nil {
		t.Fatal(err)
	}
	j, err := a.Jobs.Submit(ctx, jobs.Spec{Kind: "test.echo", Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/v1/jobs/"+j.ID+"/events", nil)
	req.Header.Set("Authorization", "Bearer "+raw)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("stream: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	s := string(body)
	for _, want := range []string{`"line":"hello"`, `"line":"world"`, `"status":"succeeded"`, "event: log", "event: status"} {
		if !strings.Contains(s, want) {
			t.Fatalf("stream missing %q:\n%s", want, s)
		}
	}
}

type bearerTransport struct {
	token string
	base  http.RoundTripper
}

func (b *bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(r)
}

func mcpSession(t *testing.T, srv *httptest.Server, token string) *mcp.ClientSession {
	t.Helper()
	return mcpSessionAt(t, srv, token, "/mcp?profile=full")
}

func mcpSessionAt(t *testing.T, srv *httptest.Server, token, path string) *mcp.ClientSession {
	t.Helper()
	hc := &http.Client{Transport: &bearerTransport{token: token, base: srv.Client().Transport}}
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	s, err := c.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: srv.URL + path, HTTPClient: hc}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func callTool(t *testing.T, s *mcp.ClientSession, name string, args map[string]any) (map[string]any, bool) {
	t.Helper()
	res, err := s.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	var out map[string]any
	_ = json.Unmarshal([]byte(text), &out)
	if out == nil {
		out = map[string]any{"text": text}
	}
	return out, res.IsError
}

func TestMCP(t *testing.T) {
	a, srv := newTestApp(t)
	ctx := t.Context()
	full, _, err := a.Auth.CreateToken(ctx, auth.TokenSpec{Name: "agent", Scopes: []string{"registries:write", "mcp:destructive"}})
	if err != nil {
		t.Fatal(err)
	}
	ro, _, err := a.Auth.CreateToken(ctx, auth.TokenSpec{Name: "ro", Scopes: []string{"registries:read"}})
	if err != nil {
		t.Fatal(err)
	}

	s := mcpSession(t, srv, full)
	tools, err := s.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]*mcp.Tool{}
	for _, tl := range tools.Tools {
		names[tl.Name] = tl
	}
	if names["registries_create"] == nil || names["listTokens"] != nil || names["audit_list"] != nil {
		t.Fatalf("unexpected tool set: %v", names)
	}
	if !names["registries_list"].Annotations.ReadOnlyHint || !*names["registries_delete"].Annotations.DestructiveHint {
		t.Fatal("annotations not set")
	}

	created, isErr := callTool(t, s, "registries_create", map[string]any{"body": map[string]any{"name": "ghcr", "host": "ghcr.io", "username": "u", "password": "p"}})
	if isErr || created["has_password"] != true {
		t.Fatalf("create: %v", created)
	}
	id := created["id"].(string)
	if out, isErr := callTool(t, s, "registries_create", map[string]any{"body": map[string]any{"name": "ghcr", "host": "ghcr.io"}}); !isErr || out["code"] != "name_taken" {
		t.Fatalf("duplicate: %v", out)
	}
	if out, isErr := callTool(t, s, "registries_get", map[string]any{"id": id}); isErr || out["name"] != "ghcr" {
		t.Fatalf("get: %v", out)
	}

	plan, isErr := callTool(t, s, "registries_delete", map[string]any{"id": id})
	if isErr || plan["plan_id"] == nil {
		t.Fatalf("plan: %v", plan)
	}
	if out, isErr := callTool(t, s, "registries_get", map[string]any{"id": id}); isErr {
		t.Fatalf("plan must not delete: %v", out)
	}
	if out, isErr := callTool(t, s, "registries_delete", map[string]any{"id": "019a0000-0000-7000-8000-000000000000", "plan_id": plan["plan_id"]}); !isErr {
		t.Fatalf("plan with changed args accepted: %v", out)
	}
	plan, _ = callTool(t, s, "registries_delete", map[string]any{"id": id})
	if out, isErr := callTool(t, s, "registries_delete", map[string]any{"id": id, "plan_id": plan["plan_id"]}); isErr {
		t.Fatalf("apply: %v", out)
	}
	if out, isErr := callTool(t, s, "registries_get", map[string]any{"id": id}); !isErr || out["code"] != "not_found" {
		t.Fatalf("after delete: %v", out)
	}

	rs := mcpSession(t, srv, ro)
	tools, err = rs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tl := range tools.Tools {
		if tl.Name != "registries_list" && tl.Name != "registries_get" && !strings.HasPrefix(tl.Name, "mcp_") {
			t.Fatalf("read-only token sees %s", tl.Name)
		}
	}

	entries, err := a.Store.Q.ListAuditEntries(ctx, db.ListAuditEntriesParams{Before: "~", MaxRows: 50})
	if err != nil {
		t.Fatal(err)
	}
	var sawMCP bool
	for _, e := range entries {
		if e.Operation == "deleteRegistry" && e.Source == "mcp" && e.Status == http.StatusNoContent {
			sawMCP = true
		}
	}
	if !sawMCP {
		t.Fatal("mcp delete not audited")
	}
}

func TestLocalSocket(t *testing.T) {
	a, _ := newTestApp(t)
	stop, err := a.Server.ServeLocal(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	var d net.Dialer
	hc := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return d.DialContext(ctx, "unix", a.Server.SocketPath())
	}}}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://ingrest/api/v1/registries", strings.NewReader(`{"name":"r","host":"quay.io"}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create over socket: %d", resp.StatusCode)
	}
	st, err := os.Stat(a.Server.SocketPath())
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode: %v %v", st, err)
	}
}

func testGrant(t *testing.T, a *App, id string) {
	t.Helper()
	ctx := t.Context()
	now := time.Now()
	if err := a.Store.Q.CreateOAuthClient(ctx, db.CreateOAuthClientParams{ID: "client-" + id, Name: "Claude", RedirectUris: `["https://a.test/cb"]`, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := a.Store.Q.CreateOAuthGrant(ctx, db.CreateOAuthGrantParams{
		ID: id, ClientID: "client-" + id, Actor: "admin", Scopes: `["*"]`, RefreshHash: "r-" + id, CreatedAt: now, RefreshedAt: now, ExpiresAt: now.Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRESTTokenRules(t *testing.T) {
	a, srv := newTestApp(t)
	ctx := t.Context()
	token := func(spec auth.TokenSpec) string {
		raw, _, err := a.Auth.CreateToken(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	callBody := func(raw, method, path string, body any) (int, string) {
		var r io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			r = bytes.NewReader(b)
		}
		req, _ := http.NewRequestWithContext(ctx, method, srv.URL+path, r)
		req.Header.Set("Authorization", "Bearer "+raw)
		req.Header.Set("Content-Type", "application/json")
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var p struct {
			Code string `json:"code"`
		}
		_ = json.NewDecoder(res.Body).Decode(&p)
		return res.StatusCode, p.Code
	}
	call := func(raw, method, path string) (int, string) { return callBody(raw, method, path, nil) }
	const missing = "/api/v1/registries/019a0000-0000-7000-8000-000000000000"

	plain := token(auth.TokenSpec{Name: "plain", Scopes: []string{"registries:write"}})
	if status, _ := call(plain, http.MethodGet, "/api/v1/registries"); status != http.StatusOK {
		t.Fatalf("read with a plain token: %d", status)
	}
	if status, code := call(plain, http.MethodDelete, missing); status != http.StatusForbidden || code != "scope" {
		t.Fatalf("destructive REST call without sudo: %d %s", status, code)
	}
	elevated := token(auth.TokenSpec{Name: "elevated", Scopes: []string{"registries:write", "sudo"}})
	if status, _ := call(elevated, http.MethodDelete, missing); status != http.StatusNotFound {
		t.Fatalf("destructive REST call with sudo must reach the handler: %d", status)
	}

	restore := "/api/v1/postgres/019a0000-0000-7000-8000-000000000000/restore"
	body := map[string]any{"path": "/etc/shadow", "database": "app", "mode": "new"}
	pg := token(auth.TokenSpec{Name: "pg", Scopes: []string{"postgres:write", "sudo"}})
	if status, code := callBody(pg, http.MethodPost, restore, body); status != http.StatusForbidden || code != "scope" {
		t.Fatalf("restore from a host file without files:read: %d %s", status, code)
	}
	pgFiles := token(auth.TokenSpec{Name: "pg-files", Scopes: []string{"postgres:write", "files:read", "sudo"}})
	if status, _ := callBody(pgFiles, http.MethodPost, restore, body); status != http.StatusNotFound {
		t.Fatalf("restore from a file with files:read must reach the instance lookup: %d", status)
	}
	if status, code := callBody(pg, http.MethodPost, restore, map[string]any{"dump": "019a0000-0000-7000-8000-000000000001", "database": "app", "mode": "new"}); status != http.StatusNotFound {
		t.Fatalf("restore from a dump id without files:read: %d %s", status, code)
	}

	testGrant(t, a, "g1")
	grant := token(auth.TokenSpec{Name: "oauth-x", Scopes: []string{"registries:write", "sudo"}, Grant: "g1"})
	if status, code := call(grant, http.MethodGet, "/api/v1/registries"); status != http.StatusForbidden || code != "mcp_only" {
		t.Fatalf("OAuth token on REST: %d %s", status, code)
	}
	if status, code := call(grant, http.MethodGet, "/api/openapi.json"); status != http.StatusForbidden || code != "mcp_only" {
		t.Fatalf("OAuth token on the schema: %d %s", status, code)
	}
	s := mcpSession(t, srv, grant)
	if _, err := s.ListTools(ctx, nil); err != nil {
		t.Fatalf("OAuth token on MCP: %v", err)
	}
}

var scopeAreas = map[string][]string{
	"AI":                 {"ai"},
	"Alerts":             {"alerts"},
	"Apps":               {"deploy"},
	"Audit":              {"audit"},
	"Backups":            {"backups"},
	"Certificates":       {"certificates"},
	"Configuration":      {"sites"},
	"Container runtimes": {"system"},
	"Containers":         {"containers"},
	"Cron":               {"cron"},
	"Disk":               {"disk"},
	"DNS credentials":    {"certificates"},
	"Events":             {"events"},
	"fail2ban":           {"firewall"},
	"Files":              {"files"},
	"Firewall":           {"firewall"},
	"GeoIP":              {"geoip"},
	"Host":               {"system"},
	"Images":             {"containers"},
	"Jobs":               {"jobs"},
	"Library":            {"library"},
	"Logs":               {"logs"},
	"Metrics":            {"metrics"},
	"Networks":           {"containers"},
	"Nodes":              {"nodes"},
	"OS updates":         {"system"},
	"Outbound":           {"egress", "dns"},
	"Panel":              {"panel"},
	"PostgreSQL":         {"postgres"},
	"Private network":    {"mesh"},
	"Runtime":            {"runtime"},
	"Processes":          {"processes"},
	"Registries":         {"registries"},
	"Report":             {"report"},
	"Rootless":           {"containers"},
	"Shield":             {"shield"},
	"Sites":              {"sites"},
	"SSH":                {"ssh"},
	"Stacks":             {"containers"},
	"Terminal":           {"terminal"},
	"Volumes":            {"containers"},
	"Updates":            {"updates"},
	"Vulnerabilities":    {"vulns"},
	"Web server":         {"webserver"},
}

func TestOperationScopesFollowTheirArea(t *testing.T) {
	a, _ := newTestApp(t)
	for _, op := range a.Server.Registry().Ops() {
		if op.Scope == "" {
			continue
		}
		area, _, _ := strings.Cut(op.Scope, ":")
		if !slices.Contains(scopeAreas[op.Tag], area) {
			t.Errorf("%s (%s) uses scope %s, want one of %v", op.ID, op.Tag, op.Scope, scopeAreas[op.Tag])
		}
	}
}

func TestSchemaNamesAreUnique(t *testing.T) {
	a, _ := newTestApp(t)
	for name := range a.Server.Registry().API.OpenAPI().Components.Schemas.Map() {
		if last := name[len(name)-1]; last >= '0' && last <= '9' {
			t.Errorf("schema %s ends in a digit: two Go types share its name, prefix one with its area", name)
		}
	}
}

func TestFieldErrorsAre422(t *testing.T) {
	a, srv := newTestApp(t)
	ctx := t.Context()
	raw, _, err := a.Auth.CreateToken(ctx, auth.TokenSpec{Name: "fields", Scopes: []string{"disk:write", "alerts:write", "sudo"}})
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, path string, body any) (int, map[string]any) {
		t.Helper()
		var r io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			r = bytes.NewReader(b)
		}
		req, _ := http.NewRequestWithContext(ctx, method, srv.URL+"/api/v1"+path, r)
		req.Header.Set("Authorization", "Bearer "+raw)
		req.Header.Set("Content-Type", "application/json")
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		return res.StatusCode, out
	}
	location := func(body map[string]any) string {
		errs, _ := body["errors"].([]any)
		if len(errs) != 1 {
			return ""
		}
		e, _ := errs[0].(map[string]any)
		loc, _ := e["location"].(string)
		return loc
	}
	code, maint := call(http.MethodGet, "/maintenance/settings", nil)
	if code != http.StatusOK {
		t.Fatalf("maintenance settings: %d %v", code, maint)
	}
	web, _ := maint["web"].(map[string]any)
	web["max_size_mb"] = 0
	delete(maint, "$schema")
	code, ai := call(http.MethodGet, "/alerts/ai", nil)
	if code != http.StatusOK {
		t.Fatalf("alert AI settings: %d %v", code, ai)
	}
	aiSet, _ := ai["settings"].(map[string]any)
	aiSet["explain"] = true
	for _, c := range []struct {
		path string
		body any
		loc  string
	}{
		{"/maintenance/settings", maint, "body.web.max_size_mb"},
		{"/alerts/ai", aiSet, "body.explain"},
	} {
		code, out := call(http.MethodPut, c.path, c.body)
		if code != http.StatusUnprocessableEntity || location(out) != c.loc {
			t.Errorf("%s: %d %v, want 422 at %s", c.path, code, out, c.loc)
		}
	}
}

func TestPublishedChangesFollowTheirArea(t *testing.T) {
	re := regexp.MustCompile(`api\.Change\{[^}]*Tag: "([^"]+)"[^}]*Scope: "([a-z]+):`)
	for _, name := range []string{"app.go", "drift.go"} {
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllStringSubmatch(string(src), -1) {
			if !slices.Contains(scopeAreas[m[1]], m[2]) {
				t.Errorf("%s: change tagged %s goes to area %s, want one of %v", name, m[1], m[2], scopeAreas[m[1]])
			}
		}
	}
}

func TestScopeOfOneAreaOpensNoOther(t *testing.T) {
	a, srv := newTestApp(t)
	cases := []struct {
		path, scope string
		open        bool
	}{
		{"/api/v1/nodes", "nodes:read", true},
		{"/api/v1/panel/access", "nodes:read", false},
		{"/api/v1/panel/access", "nodes:write", false},
		{"/api/v1/panel/access", "panel:read", true},
		{"/api/v1/system/updates", "nodes:read", false},
		{"/api/v1/system/updates", "system:read", true},
		{"/api/v1/system/runtimes", "nodes:read", false},
		{"/api/v1/system/runtimes", "system:read", true},
		{"/api/v1/ai", "nodes:read", false},
		{"/api/v1/ai", "ai:read", true},
		{"/api/v1/geoip", "shield:read", false},
		{"/api/v1/geoip", "geoip:read", true},
		{"/api/v1/vulns", "geoip:read", false},
		{"/api/v1/vulns", "vulns:read", true},
	}
	for _, tc := range cases {
		raw, _, err := a.Auth.CreateToken(t.Context(), auth.TokenSpec{Name: tc.scope + tc.path, Scopes: []string{tc.scope}})
		if err != nil {
			t.Fatal(err)
		}
		c := &client{t: t, http: srv.Client(), base: srv.URL, bear: raw}
		code, _ := c.do(http.MethodGet, tc.path, nil)
		if tc.open != (code != http.StatusForbidden) {
			t.Errorf("%s with %s: status %d, open %v", tc.path, tc.scope, code, tc.open)
		}
	}
}

var nestedRe = regexp.MustCompile(`([A-Z][A-Za-z0-9]*)\{`)

func TestMCPRealRegistry(t *testing.T) {
	a, srv := newTestApp(t)
	ctx := t.Context()
	full, _, err := a.Auth.CreateToken(ctx, auth.TokenSpec{Name: "full", Scopes: []string{"*", "sudo", "mcp:destructive"}})
	if err != nil {
		t.Fatal(err)
	}
	s := mcpSession(t, srv, full)
	list, err := s.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]*mcp.Tool{}
	nameRe := regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
	for _, tl := range list.Tools {
		if !nameRe.MatchString(tl.Name) {
			t.Errorf("bad tool name %q", tl.Name)
		}
		if byName[tl.Name] != nil {
			t.Errorf("duplicate tool %s", tl.Name)
		}
		byName[tl.Name] = tl
	}
	opIDs := map[string]bool{}
	for _, op := range a.Server.Registry().Ops() {
		opIDs[op.ID] = true
	}
	wordRe := regexp.MustCompile(`\b[a-z]+[A-Z][A-Za-z0-9]*\b`)
	fromRe := regexp.MustCompile(`From ([a-z]+_[a-z0-9_]+)`)
	for _, name := range []string{"alerts_update_rule", "alerts_set_rule_enabled", "alerts_ack_incident", "alerts_update_channel"} {
		if raw, _ := json.Marshal(byName[name].InputSchema); !strings.Contains(string(raw), "From alerts_get") {
			t.Errorf("%s does not say its id comes from alerts_get: %s", name, raw)
		}
	}
	for _, tl := range list.Tools {
		raw, _ := json.Marshal(map[string]any{"d": tl.Description, "s": tl.InputSchema})
		for _, w := range wordRe.FindAllString(string(raw), -1) {
			if opIDs[w] {
				t.Errorf("%s names operation %s instead of its tool", tl.Name, w)
			}
		}
		for _, m := range fromRe.FindAllStringSubmatch(string(raw), -1) {
			if byName[m[1]] == nil {
				t.Errorf("%s takes ids from %s, which is no tool", tl.Name, m[1])
			}
		}
		if tl.Annotations != nil && tl.Annotations.ReadOnlyHint && strings.Contains(tl.Description, "Returns job_id") {
			t.Errorf("read tool %s claims to return a job to follow", tl.Name)
		}
	}
	count := 2
	seen := map[string]string{}
	for _, op := range a.Server.Registry().Ops() {
		if op.Destructive && op.ReadOnly {
			t.Errorf("%s is both read-only and destructive", op.ID)
		}
		if op.SudoIf != "" && op.Sudo {
			t.Errorf("%s has Sudo and SudoIf", op.ID)
		}
		if !op.MCP() {
			continue
		}
		count++
		name := mcpserver.ToolName(op)
		if name == op.ID {
			t.Errorf("%s has no tool name", op.ID)
		}
		if prev := seen[name]; prev != "" {
			t.Errorf("%s and %s share the name %s", prev, op.ID, name)
		}
		seen[name] = op.ID
		tl := byName[name]
		if tl == nil {
			t.Errorf("%s is not listed", name)
			continue
		}
		ann := tl.Annotations
		if ann.ReadOnlyHint != op.ReadOnly || *ann.DestructiveHint != op.Destructive || ann.IdempotentHint != op.Idempotent || *ann.OpenWorldHint != op.External {
			t.Errorf("%s annotations do not match the operation", name)
		}
		schema, _ := json.Marshal(tl.InputSchema)
		if op.Destructive != strings.Contains(string(schema), `"plan_id"`) {
			t.Errorf("%s plan_id does not match Destructive", name)
		}
		if strings.Contains(string(schema), `"additionalProperties":false`) == false {
			t.Errorf("%s accepts unknown arguments", name)
		}
	}
	for _, name := range []string{"sites_check_upstreams", "shield_preview_rule"} {
		if tl := byName[name]; tl == nil || !tl.Annotations.ReadOnlyHint {
			t.Errorf("%s changes nothing and must be a read tool", name)
		}
	}
	for _, tl := range list.Tools {
		if schema, _ := json.Marshal(tl.InputSchema); strings.Contains(string(schema), `"detail"`) {
			t.Errorf("%s lists detail: agents pass it before they need it", tl.Name)
		}
	}
	for _, name := range []string{
		"stacks_get", "sites_get", "vulns_get_advisory", "jobs_list", "audit_list", "apps_create", "cron_create",
		"vulns_list_advisories", "logs_search", "containers_list", "backups_get_snapshot_contents", "sites_update", "sites_create",
	} {
		if out, _ := callTool(t, s, name, map[string]any{"detail": "full"}); strings.Contains(fmt.Sprint(out), `unknown argument "detail"`) {
			t.Errorf("%s refuses detail: %v", name, out)
		}
	}
	if len(list.Tools) != count {
		t.Errorf("listed %d tools, want %d", len(list.Tools), count)
	}
	for _, want := range []string{"jobs_wait", "mcp_whoami", "mcp_get_plan", "containers_exec", "files_fetch_url", "panel_doctor", "cron_test", "panel_restart", "host_reboot", "runtimes_control"} {
		if byName[want] == nil {
			t.Errorf("missing %s", want)
		}
	}
	for _, name := range []string{"cron_test", "containers_exec", "files_fetch_url", "files_write", "sites_update_conf", "sites_update_route_text", "stacks_apply", "panel_restart", "host_reboot", "runtimes_control", "nodes_update_endpoint", "guard_update_settings", "postgres_unregister_replica", "postgres_signal_backend"} {
		if tl := byName[name]; tl == nil || !*tl.Annotations.DestructiveHint {
			t.Errorf("%s must be a destructive tool", name)
		}
	}
	for _, op := range a.Server.Registry().Ops() {
		if op.ID == "stopPanel" && op.MCP() {
			t.Error("stopPanel would cut the agent off")
		}
	}
	if d := a.Server.Registry().ProxyTimeout(http.MethodPost, api.Prefix+"/cron/test"); d < 90*time.Second {
		t.Errorf("cron_test on a node is cut by the proxy after %s", d)
	}
	if out, isErr := callTool(t, s, "cron_list", map[string]any{"bogus": 1}); !isErr || !strings.Contains(out["text"].(string), "unknown argument") {
		t.Fatalf("unknown argument: %v", out)
	}
	if out, isErr := callTool(t, s, "panel_doctor", nil); isErr || out["items"] == nil {
		t.Fatalf("doctor: %v", out)
	}
	raw, _ := json.Marshal(list)
	t.Logf("tools/list: %d tools, %d bytes", len(list.Tools), len(raw))
}

func TestMCPCompactRealRegistry(t *testing.T) {
	a, srv := newTestApp(t)
	ctx := t.Context()
	token, _, err := a.Auth.CreateToken(ctx, auth.TokenSpec{Name: "full", Scopes: []string{"*", "sudo", "mcp:destructive"}})
	if err != nil {
		t.Fatal(err)
	}
	fullList, err := mcpSession(t, srv, token).ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := mcpSessionAt(t, srv, token, "/mcp")
	list, err := s.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range list.Tools {
		names = append(names, tl.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"ingrest_destroy", "ingrest_read", "ingrest_search", "ingrest_write"}) {
		t.Fatalf("compact tools %v", names)
	}
	raw, _ := json.Marshal(list)
	if len(raw) > 6<<10 {
		t.Errorf("compact tools/list is %d bytes", len(raw))
	}
	t.Logf("compact tools/list: %d bytes", len(raw))
	cs, ss := mcp.NewInMemoryTransports()
	p := &auth.Principal{Source: auth.SourceToken, Actor: "token:mem", TokenID: "mem", Scopes: []string{"*", "sudo", "mcp:destructive"}}
	if _, err := a.MCP.ForPrincipal(ctx, p, mcpserver.Conn{}).Connect(ctx, ss, nil); err != nil {
		t.Fatal(err)
	}
	mem, err := mcp.NewClient(&mcp.Implementation{Name: "t"}, nil).Connect(ctx, cs, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mem.Close() }()
	var all []string
	for _, tl := range fullList.Tools {
		all = append(all, tl.Name)
	}
	seen := map[string]int{}
	ask, rounds := strings.Join(all, ","), 0
	for ask != "" {
		if rounds++; rounds > 20 {
			t.Fatal("tool=a,b,c never ends")
		}
		res, err := mem.CallTool(ctx, &mcp.CallToolParams{Name: "ingrest_search", Arguments: map[string]any{"tool": ask}})
		if err != nil || res.IsError {
			t.Fatalf("tool= with %d names: %v %v", strings.Count(ask, ",")+1, err, res)
		}
		text := res.Content[0].(*mcp.TextContent).Text
		var page struct {
			Tools   []map[string]any `json:"tools"`
			LeftOut string           `json:"left_out"`
		}
		if json.Unmarshal([]byte(text), &page) != nil || len(page.Tools) == 0 || len(text) > 48<<10 || strings.Contains(text, "[truncated") {
			t.Fatalf("round %d: %d bytes, %.300s", rounds, len(text), text)
		}
		for _, d := range page.Tools {
			seen[d["name"].(string)]++
		}
		ask = ""
		if page.LeftOut != "" {
			_, ask, _ = strings.Cut(page.LeftOut, "tool=")
		}
	}
	for _, n := range all {
		if seen[n] != 1 {
			t.Errorf("%s shown %d times over %d rounds", n, seen[n], rounds)
		}
	}
	if rounds < 2 {
		t.Errorf("all %d tools fit in one reply: the size budget is not tested", len(all))
	}
	t.Logf("tool= with all %d tools: %d rounds", len(all), rounds)
	queries := make([]any, 0, 40)
	for _, q := range []string{"site", "postgres", "backup", "firewall", "container", "stack", "cron", "cert", "node", "app"} {
		for _, w := range []string{"list", "create", "delete", "update"} {
			queries = append(queries, q+" "+w)
		}
	}
	many, isErr := callTool(t, mem, "ingrest_search", map[string]any{"queries": queries})
	if groups, _ := many["results"].([]any); isErr || len(groups) != len(queries) || many["left_out"] != nil {
		t.Fatalf("40 queries: %v", many)
	}
	for i := range 3000 {
		queries = append(queries, fmt.Sprintf("restart thing %d", i))
	}
	res, err := mem.CallTool(ctx, &mcp.CallToolParams{Name: "ingrest_search", Arguments: map[string]any{"queries": queries}})
	if err != nil || res.IsError {
		t.Fatalf("3040 queries: %v %v", err, res)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	var paged struct {
		Results []any `json:"results"`
		LeftOut struct {
			From  string `json:"from"`
			Count int    `json:"count"`
		} `json:"left_out"`
	}
	if json.Unmarshal([]byte(text), &paged) != nil || len(text) > 48<<10 || len(paged.Results)+paged.LeftOut.Count != len(queries) || paged.LeftOut.From != queries[len(paged.Results)] {
		t.Fatalf("3040 queries: %d bytes, %d groups, left_out %+v", len(text), len(paged.Results), paged.LeftOut)
	}
	typos := make([]string, 0, len(all))
	for _, n := range all {
		typos = append(typos, n+"x")
	}
	res, err = mem.CallTool(ctx, &mcp.CallToolParams{Name: "ingrest_search", Arguments: map[string]any{"tool": strings.Join(typos, ",")}})
	if err != nil || !res.IsError {
		t.Fatalf("misspelled names: %v %v", err, res)
	}
	if text := res.Content[0].(*mcp.TextContent).Text; len(text) > 48<<10 || !strings.Contains(text, "did not fit in this reply") {
		t.Fatalf("misspelled names: %d bytes, %.300s", len(text), text)
	}
	res, err = mem.CallTool(ctx, &mcp.CallToolParams{Name: "ingrest_search", Arguments: map[string]any{"tool": strings.Join(append(typos, "onemore"), ",")}})
	if err != nil || !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "ask for fewer") {
		t.Fatalf("more names than tools: %v %v", err, res)
	}
	domains := map[string]int{}
	largest, largestName, deploy := 0, "", ""
	for _, tl := range fullList.Tools {
		out, isErr := callTool(t, mem, "ingrest_search", map[string]any{"tool": tl.Name})
		if isErr {
			t.Errorf("%s: %v", tl.Name, out)
			continue
		}
		args, _ := out["args"].(string)
		schema, _ := tl.InputSchema.(map[string]any)
		props, _ := schema["properties"].(map[string]any)
		for name := range props {
			if name != "plan_id" && !strings.Contains("\n"+args, "\n"+name+":") && !strings.Contains("\n"+args, "\n"+name+"*:") {
				t.Errorf("%s: args miss %s: %s", tl.Name, name, args)
			}
		}
		if desc, _, _ := strings.Cut(tl.Description, "\n\nRequired on the first call: "); out["description"] != desc {
			t.Errorf("%s: description differs", tl.Name)
		}
		if tl.Name == "apps_deploy" {
			deploy = tl.Description
		}
		if tl.Name == "sites_patch" && (!strings.Contains(args, "spec: Spec - Changes to the spec as a JSON merge patch") || !strings.Contains(args, "skip_static")) {
			t.Errorf("sites_patch does not show the spec fields: %s", args)
		}
		if names := nestedRe.FindAllStringSubmatch(args, -1); len(names) > 0 {
			var list []string
			for _, m := range names {
				list = append(list, m[1])
			}
			types, isErr := callTool(t, mem, "ingrest_search", map[string]any{"tool": tl.Name, "type": strings.Join(list, ",")})
			text, _ := types["types"].(string)
			for _, n := range list {
				if isErr || !strings.Contains("\n"+text, "\n"+n+":\n") {
					t.Errorf("%s: type %s is not shown: %v", tl.Name, n, types)
				}
			}
			if out["types"] == nil {
				t.Errorf("%s: nested types without the type= hint", tl.Name)
			}
		}
		detail, _ := json.Marshal(out)
		if len(detail) > largest {
			largest, largestName = len(detail), tl.Name
		}
		domains[out["domain"].(string)]++
	}
	for _, c := range []struct{ tool, asked, want string }{
		{"sites_update", "spec", "Spec:"},
		{"sites_create", "SiteSpec", "Spec:"},
		{"firewall_apply", "rules", "Rule:"},
		{"shield_set_site_waf", "exclusions", "WAFExclusion:"},
		{"sites_update", "locations", "Location:"},
	} {
		out, isErr := callTool(t, mem, "ingrest_search", map[string]any{"tool": c.tool, "type": c.asked})
		if text, _ := out["types"].(string); isErr || !strings.HasPrefix(text, c.want) || out["type_note"] != nil {
			t.Errorf("%s type=%s: %v", c.tool, c.asked, out)
		}
	}
	if !strings.Contains(deploy, "jobs_wait id=<job_id>") || !strings.Contains(deploy, "after=<next_after>") {
		t.Errorf("apps_deploy does not say how to follow its job: %q", deploy)
	}
	t.Logf("largest tool detail: %s, %d bytes", largestName, largest)
	if largest > 8<<10 {
		t.Errorf("%s detail is %d bytes: keep tool details under 8 KiB", largestName, largest)
	}
	total := 0
	for d, n := range domains {
		out, _ := callTool(t, mem, "ingrest_search", map[string]any{"domain": d, "limit": 50})
		if int(out["total"].(float64)) != n {
			t.Errorf("domain %s: search total %v, want %d", d, out["total"], n)
		}
		total += n
		if strings.Contains(d, "_") && d != "private_network" {
			t.Errorf("unexpected multi-word domain %s", d)
		}
	}
	if total != len(fullList.Tools) || domains["private_network"] == 0 || domains["private"] != 0 {
		t.Errorf("domains %v cover %d of %d tools", domains, total, len(fullList.Tools))
	}
	for _, c := range []struct{ query, want string }{
		{"restart container", "containers_control"},
		{"create site", "sites_create"},
		{"wait for job", "jobs_wait"},
		{"postgres backup dump", "postgres_"},
		{"site maintenance mode", "sites_patch"},
		{"site maintenance mode", "id* (id or name from sites_list)"},
	} {
		out, _ := callTool(t, mem, "ingrest_search", map[string]any{"query": c.query, "limit": 5})
		raw, _ := json.Marshal(out["matches"])
		if !strings.Contains(string(raw), c.want) {
			t.Errorf("search %q: %s", c.query, raw)
		}
	}
	out, _ := callTool(t, mem, "ingrest_search", map[string]any{"query": "site redirect rule", "limit": 5})
	if raw, _ := json.Marshal(out); !strings.Contains(string(raw), `"ids_from":["sites_list (read)`) {
		t.Errorf("search adds sites_list for the id: %s", raw)
	}
	for _, c := range []struct {
		tool string
		args map[string]any
		want []string
	}{
		{"sites_check_upstreams", map[string]any{"upstreams": []any{"127.0.0.1:1"}}, []string{"upstreams[0] is Upstream{name*: string", "servers: Server{address*, backup, weight}[]"}},
		{"sites_check_upstreams", map[string]any{"upstreams": []any{map[string]any{"name": "a", "servers": []any{"127.0.0.1:1"}}}}, []string{"upstreams[0].servers[0] is Server{address*: string"}},
		{"sites_check_upstreams", map[string]any{"upstreams": []any{map[string]any{"address": "127.0.0.1:1"}}}, []string{"upstreams[0] is Upstream{"}},
	} {
		out, isErr := callTool(t, s, "ingrest_read", map[string]any{"tool": c.tool, "arguments": c.args})
		raw, _ := json.Marshal(out)
		for _, w := range c.want {
			if !isErr || !strings.Contains(string(raw), w) {
				t.Errorf("%s %v: hint lacks %q: %s", c.tool, c.args, w, raw)
			}
		}
	}
	if out, isErr := callTool(t, s, "ingrest_read", map[string]any{"tool": "panel_doctor"}); isErr || out["items"] == nil {
		t.Fatalf("doctor through ingrest_read: %v", out)
	}
	sites := mcpSessionAt(t, srv, token, "/mcp?toolsets=sites")
	if out, isErr := callTool(t, sites, "ingrest_read", map[string]any{"tool": "postgres_list_instances"}); !isErr || !strings.Contains(out["text"].(string), "toolsets") {
		t.Fatalf("postgres outside toolsets: %v", out)
	}
	if _, isErr := callTool(t, sites, "ingrest_read", map[string]any{"tool": "mcp_whoami"}); isErr {
		t.Fatal("mcp_whoami outside toolsets")
	}
	if out, isErr := callTool(t, sites, "ingrest_read", map[string]any{"tool": "sites_list"}); isErr {
		t.Fatalf("sites_list: %v", out)
	}
}

func TestJobsWait(t *testing.T) {
	a, srv := newTestApp(t)
	ctx := t.Context()
	release := make(chan struct{})
	a.Jobs.Register(jobs.Kind{Name: "test.wait", Handler: func(_ context.Context, run *jobs.Run) (any, error) {
		run.Log("one")
		<-release
		run.Log("two")
		return nil, nil
	}})
	if err := a.Jobs.Start(ctx); err != nil {
		t.Fatal(err)
	}
	raw, _, err := a.Auth.CreateToken(ctx, auth.TokenSpec{Name: "t", Scopes: []string{"jobs:read"}})
	if err != nil {
		t.Fatal(err)
	}
	j, err := a.Jobs.Submit(ctx, jobs.Spec{Kind: "test.wait", Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	s := mcpSession(t, srv, raw)
	out, isErr := callTool(t, s, "jobs_wait", map[string]any{"id": j.ID, "timeout_s": 1})
	if isErr || out["done"] != false {
		t.Fatalf("running job: %v", out)
	}
	close(release)
	after := out["next_after"]
	out, isErr = callTool(t, s, "jobs_wait", map[string]any{"id": j.ID, "timeout_s": 10, "after": after})
	if isErr || out["done"] != true {
		t.Fatalf("finished job: %v", out)
	}
	lines := out["lines"].([]any)
	if len(lines) == 0 || !strings.Contains(fmt.Sprint(lines[len(lines)-1]), "two") || strings.Contains(fmt.Sprint(lines), "one") {
		t.Fatalf("lines: %v", lines)
	}
	out, isErr = callTool(t, s, "jobs_wait", map[string]any{"id": j.ID})
	if isErr || out["done"] != true {
		t.Fatalf("wait without timeout_s: %v", out)
	}
	compact := mcpSessionAt(t, srv, raw, "/mcp")
	out, isErr = callTool(t, compact, "ingrest_read", map[string]any{"tool": "jobs_wait", "arguments": map[string]any{"id": j.ID}})
	if isErr || out["done"] != true {
		t.Fatalf("compact wait without timeout_s: %v", out)
	}
}

func TestRealtimeTopicsAreTyped(t *testing.T) {
	a, _ := newTestApp(t)
	var served []string
	for _, topic := range a.hub.Topics() {
		if !strings.HasSuffix(topic, ":") {
			served = append(served, topic)
		}
	}
	typed := slices.Sorted(maps.Keys(topicPayloads()))
	if !slices.Equal(served, typed) {
		t.Fatalf("served %v, typed %v", served, typed)
	}
}

func TestConsentGoesToTheMainPort(t *testing.T) {
	a, _ := newTestApp(t)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "https://hooks.example.com:41000/secret-entry-path/oauth/authorize", nil)
	if got := a.consentURL(req, "/oauth/consent?request=r1"); got != "/oauth/consent?request=r1" {
		t.Fatalf("main port: %q", got)
	}
	pub := req.WithContext(server.MarkPublic(req.Context()))
	want := "https://hooks.example.com:" + strconv.Itoa(listenPort(a.Config.Listen)) + "/oauth/consent?request=r1"
	if got := a.consentURL(pub, "/oauth/consent?request=r1"); got != want || strings.Contains(got, a.Config.EntryPath) {
		t.Fatalf("public port: %q, want %q without the entry path", got, want)
	}
	if got := a.oauthPrefix(pub); got == a.Config.EntryPath || got != a.Server.PublicPrefix() || !config.ValidEntryPath(got) {
		t.Fatalf("public oauth prefix %q", got)
	}
	if got := a.oauthPrefix(req); got != a.Config.EntryPath {
		t.Fatalf("main oauth prefix %q", got)
	}
	if _, err := a.Panel.Update(t.Context(), panel.PanelAccess{Port: listenPort(a.Config.Listen), Domain: "panel.example.com"}, netip.Addr{}, true, "test"); err != nil {
		t.Fatal(err)
	}
	if got := a.consentURL(pub, "/oauth/consent?request=r1"); got != want {
		t.Fatalf("a panel domain without a certificate must not take the consent hop to plain HTTP: %q", got)
	}
}

func TestConsentAddressFollowsTheClient(t *testing.T) {
	t.Parallel()
	const out, lan, v6 = "https://9.9.9.9:8443/e", "https://192.168.0.130:8443/e", "https://[2a01:4f8::1]:8443/e"
	for _, c := range []struct {
		client string
		urls   []string
		want   string
	}{
		{"192.168.0.20", []string{out, lan, v6}, lan},
		{"::ffff:10.0.0.5", []string{out, lan, v6}, lan},
		{"100.64.0.8", []string{out, lan}, lan},
		{"203.0.114.9", []string{out, lan, v6}, out},
		{"2a01:4f8::9", []string{out, lan, v6}, out},
		{"", []string{out, lan}, out},
		{"192.168.0.20", []string{v6}, v6},
		{"203.0.114.9", []string{lan}, lan},
	} {
		client, _ := netip.ParseAddr(c.client)
		if got := urlFor(client, c.urls); got != c.want {
			t.Fatalf("%q of %v: %s, want %s", c.client, c.urls, got, c.want)
		}
	}
}

func TestConsentOriginMatchesTheHop(t *testing.T) {
	a, _ := newTestApp(t)
	if a.Server.PublicOn() {
		if _, err := a.Panel.Update(t.Context(), panel.PanelAccess{Port: listenPort(a.Config.Listen), Public: &panel.PanelPublic{}}, netip.Addr{}, true, "test"); err != nil {
			t.Fatal(err)
		}
	}
	if got := a.consentOrigin(t.Context()); got != "" {
		t.Fatalf("public off: %q", got)
	}
	v, err := a.Panel.Update(t.Context(), panel.PanelAccess{Port: listenPort(a.Config.Listen), Public: &panel.PanelPublic{Enabled: true}}, netip.Addr{}, true, "test")
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(v.PublicURL)
	req := httptest.NewRequestWithContext(server.MarkPublic(t.Context()), http.MethodGet, v.PublicURL+"/x/oauth/authorize", nil)
	req.Host = u.Host
	hop := a.consentURL(req, "/oauth/consent?request=r1")
	got := a.consentOrigin(t.Context())
	if got == "" || hop != got+"/oauth/consent?request=r1" || strings.Contains(got, a.Config.EntryPath) {
		t.Fatalf("origin %q, hop %q", got, hop)
	}
}

func TestJobKindsHaveLabels(t *testing.T) {
	a, _ := newTestApp(t)
	for _, lang := range []string{"en", "ru"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "web", "src", "locales", lang+".ts"))
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		start := strings.Index(text, "\n  jobs: {")
		start += strings.Index(text[start:], "\n    kinds: {")
		block := text[start : start+strings.Index(text[start:], "\n    },")]
		for _, kind := range a.Jobs.KindNames() {
			if strings.HasPrefix(kind, "test.") {
				continue
			}
			key := strings.ReplaceAll(kind, ".", "_")
			if !strings.Contains(block, "\n      "+key+":") && !strings.Contains(block, "\n      \""+key+"\":") {
				t.Errorf("%s: job kind %s has no label under jobs.kinds.%s", lang, kind, key)
			}
		}
	}
}
