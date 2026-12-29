package app

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/auth"
)

func TestSharedWebServerEditsNeedSudo(t *testing.T) {
	a, srv := newTestApp(t)
	ctx := t.Context()
	base := srv.Client()
	base.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c := (&client{t: t}).fork(srv.URL, base)
	setup, err := a.Auth.IssueSetupToken(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const pw = "a very long password"
	_, first := c.do("POST", "/api/v1/auth/setup", map[string]any{"token": setup, "username": "admin", "password": pw})
	code, sess := c.do("POST", "/api/v1/auth/login/totp", map[string]any{"challenge": first["challenge"], "code": "-"})
	if code != http.StatusOK {
		t.Fatalf("login: %d %v", code, sess)
	}
	c.csrf = sess["csrf_token"].(string)
	token := func(name string, scopes ...string) *client {
		raw, _, err := a.Auth.CreateToken(ctx, auth.TokenSpec{Name: name, Scopes: scopes})
		if err != nil {
			t.Fatal(err)
		}
		return &client{t: t, http: base, base: srv.URL, bear: raw}
	}
	rest := token("rest", "webserver:write", "shield:write")
	restSudo := token("rest-sudo", "webserver:write", "shield:write", auth.ScopeSudo)
	agent := mcpSession(t, srv, token("agent", "webserver:write", "shield:write", auth.ScopeMCPDestructive).bear)

	state := func() string {
		t.Helper()
		res, err := a.Edge.Resolver(ctx)
		if err != nil {
			t.Fatal(err)
		}
		stubs, err := a.Edge.Stubs(ctx)
		if err != nil {
			t.Fatal(err)
		}
		out := "host"
		if res.Custom {
			out = strings.Join(res.Servers, ",")
		}
		for _, s := range stubs {
			for _, lang := range []string{"en", "ru"} {
				if p, ok := s.Custom[lang]; ok {
					out += fmt.Sprintf(" %s/%s:%s", s.Code, lang, p.Mode)
				}
			}
		}
		return out
	}
	cur := state()
	step := func(name string, as *client, method, path string, body any, status int, problem, want string) {
		t.Helper()
		code, out := as.do(method, "/api/v1"+path, body)
		if code != status || problem != "" && out["code"] != problem {
			t.Fatalf("%s: %d %v, want %d %s", name, code, out, status, problem)
		}
		if problem != "" {
			want = cur
		}
		if cur = state(); cur != want {
			t.Fatalf("%s: state %q, want %q", name, cur, want)
		}
	}
	const resolver, page = "/webserver/resolver", "/webserver/stubs/404"
	dns := func(v ...string) map[string]any { return map[string]any{"servers": append([]string{}, v...)} }
	text := map[string]any{"mode": "simple", "lang": "en", "title": "No such page"}
	html := map[string]any{"mode": "html", "lang": "ru", "html": "<!doctype html><p>none</p>"}

	step("resolver", c, "PUT", resolver, dns("192.0.2.53"), 403, "sudo_required", "")
	step("resolver preview", c, "PUT", resolver+"?dry_run=true", dns("192.0.2.53"), 403, "sudo_required", "")
	step("resolver by a token", rest, "PUT", resolver, dns("192.0.2.53"), 403, "scope", "")
	step("own page", c, "PUT", page, html, 403, "sudo_required", "")
	step("own page by a token", rest, "PUT", page, html, 403, "scope", "")
	step("page text by a token", rest, "PUT", page, text, 403, "scope", "")
	step("page text", c, "PUT", page, text, 200, "", "host 404/en:simple")
	step("CRS release", c, "POST", "/shield/waf/crs", map[string]any{}, 403, "sudo_required", "")
	step("page text by a token with sudo", restSudo, "PUT", page, text, 200, "", "host 404/en:simple")
	step("own page by a token with sudo", restSudo, "PUT", page, html, 200, "", "host 404/en:simple 404/ru:html")
	step("reset by a token", rest, "DELETE", page+"?all=true", nil, 403, "scope", "")

	tools, err := agent.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, tl := range tools.Tools {
		listed[tl.Name] = true
	}
	if listed["webserver_update_resolver"] || listed["shield_update_crs"] || !listed["webserver_update_stub"] || !listed["shield_create_rule"] || !listed["shield_update_autoban"] {
		t.Fatalf("tools without sudo: %v", listed)
	}
	if out, isErr := callTool(t, agent, "webserver_update_stub", map[string]any{"code": "404", "mode": "html", "html": "<p>none</p>"}); !isErr || !strings.Contains(fmt.Sprint(out), "second factor") {
		t.Fatalf("own page over MCP without sudo: %v", out)
	}
	plan, isErr := callTool(t, agent, "webserver_update_stub", map[string]any{"code": "404", "mode": "simple", "lang": "en", "title": "Nothing here"})
	if isErr || plan["plan_id"] == nil {
		t.Fatalf("plan of a page text: %v", plan)
	}
	if out, isErr := callTool(t, agent, "webserver_update_stub", map[string]any{"plan_id": plan["plan_id"]}); isErr {
		t.Fatalf("page text over MCP: %v", out)
	}

	if code, body := c.do("POST", "/api/v1/account/sudo/password", map[string]any{"password": pw}); code != http.StatusOK {
		t.Fatalf("sudo: %d %v", code, body)
	}
	step("resolver with sudo", c, "PUT", resolver, dns("192.0.2.53"), 200, "", "192.0.2.53 404/en:simple 404/ru:html")
	step("host resolver", c, "PUT", resolver, dns(), 200, "", "host 404/en:simple 404/ru:html")
	step("reset one language", c, "DELETE", page+"?lang=ru", nil, 204, "", "host 404/en:simple")
	step("own page with sudo", c, "PUT", page, html, 200, "", "host 404/en:simple 404/ru:html")
	step("reset all", c, "DELETE", page+"?all=true", nil, 204, "", "host")
}
