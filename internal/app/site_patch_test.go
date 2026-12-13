package app

import (
	"fmt"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/sites"
)

func TestSitePatchSequence(t *testing.T) {
	a, srv := newTestApp(t)
	ctx := t.Context()
	token := func(scopes ...string) *client {
		raw, _, err := a.Auth.CreateToken(ctx, auth.TokenSpec{Name: fmt.Sprint(scopes), Scopes: scopes})
		if err != nil {
			t.Fatal(err)
		}
		return &client{t: t, base: srv.URL, http: srv.Client(), bear: raw}
	}
	c, plain := token("*", "sudo"), token("*")
	code, created := c.do("POST", "/api/v1/sites", map[string]any{"name": "app", "type": "proxy", "spec": map[string]any{
		"domains":     []string{"example.com"},
		"upstreams":   []any{map[string]any{"name": "web", "servers": []any{map[string]any{"address": "127.0.0.1:8080"}}}},
		"proxy":       map[string]any{"upstream": "web"},
		"compression": true,
		"headers":     []any{map[string]any{"name": "X-Team", "value": "ops"}},
	}})
	if code != 201 {
		t.Fatalf("create: %d %v", code, created)
	}
	id := created["site"].(map[string]any)["id"].(string)
	spec := func() map[string]any {
		t.Helper()
		code, site := c.do("GET", "/api/v1/sites/"+id, nil)
		if code != 200 {
			t.Fatalf("get: %d %v", code, site)
		}
		return site["spec"].(map[string]any)
	}
	kept := func(step string, s map[string]any) {
		t.Helper()
		if fmt.Sprint(s["domains"]) != "[example.com]" || fmt.Sprint(s["proxy"]) != "map[upstream:web]" || len(s["upstreams"].([]any)) != 1 {
			t.Fatalf("%s: lost settings: %v", step, s)
		}
	}
	patch := func(cl *client, query string, body map[string]any) (int, map[string]any) {
		t.Helper()
		return cl.do("PATCH", "/api/v1/sites/"+id+query, body)
	}

	if code, out := patch(c, "?dry_run=true", map[string]any{"spec": map[string]any{"maintenance": true}}); code != 200 || out["dry_run"] != true {
		t.Fatalf("dry run: %d %v", code, out)
	}
	if s := spec(); s["maintenance"] == true {
		t.Fatalf("dry run applied: %v", s)
	}
	if code, out := patch(c, "", map[string]any{"spec": map[string]any{"maintenance": true}}); code != 200 {
		t.Fatalf("maintenance: %d %v", code, out)
	}
	s := spec()
	kept("maintenance", s)
	if s["maintenance"] != true || s["compression"] != true || len(s["headers"].([]any)) != 1 {
		t.Fatalf("maintenance: %v", s)
	}
	if code, out := patch(c, "", map[string]any{"spec": map[string]any{"maintenance": nil, "compression": nil, "headers": []any{}}}); code != 200 {
		t.Fatalf("reset: %d %v", code, out)
	}
	s = spec()
	kept("reset", s)
	if h, _ := s["headers"].([]any); s["maintenance"] == true || s["compression"] == true || len(h) > 0 {
		t.Fatalf("reset: %v", s)
	}
	if code, out := patch(c, "", map[string]any{"spec": map[string]any{"proxy": map[string]any{"no_buffering": true}}}); code != 200 {
		t.Fatalf("nested merge: %d %v", code, out)
	}
	if p := spec()["proxy"].(map[string]any); p["upstream"] != "web" || p["no_buffering"] != true {
		t.Fatalf("nested merge: %v", p)
	}
	if code, out := patch(c, "", map[string]any{"enabled": false}); code != 200 || spec()["domains"] == nil {
		t.Fatalf("disable: %d %v", code, out)
	}
	if code, site := c.do("GET", "/api/v1/sites/"+id, nil); code != 200 || site["enabled"] != false {
		t.Fatalf("disabled: %v", site)
	}
	stored, err := a.Sites.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("v", 2000)
	stored.Spec.Headers = append(stored.Spec.Headers, sites.Header{Name: "X-Old", Value: long})
	if _, err := a.Sites.Update(ctx, id, *stored, sites.Options{Sudo: true}); err != nil {
		t.Fatal(err)
	}
	if code, out := patch(c, "", map[string]any{"spec": map[string]any{"compression": true}}); code != 200 {
		t.Fatalf("a stored value over today's limit blocks an unrelated patch: %d %v", code, out)
	}
	if code, out := patch(c, "", map[string]any{"spec": map[string]any{"headers": []any{map[string]any{"name": "X-Old", "value": long}}}}); code != 422 {
		t.Fatalf("an over-limit value sent in the patch: %d %v", code, out)
	}
	ranges := make([]string, 51)
	for i := range ranges {
		ranges[i] = fmt.Sprintf("10.%d.0.0/16", i)
	}
	if stored, err = a.Sites.Get(ctx, id); err != nil {
		t.Fatal(err)
	}
	stored.Spec.RealIP = &sites.RealIP{Source: "custom", Ranges: ranges}
	if _, err := a.Sites.Update(ctx, id, *stored, sites.Options{Sudo: true}); err != nil {
		t.Fatal(err)
	}
	for _, step := range []map[string]any{
		{"real_ip": map[string]any{"header": "X-Real-Ip"}},
		{"real_ip": map[string]any{}},
		{},
	} {
		if code, out := patch(c, "", map[string]any{"spec": step}); code != 200 {
			t.Fatalf("a stored nested value over today's limit blocks %v: %d %v", step, code, out)
		}
		if s := spec(); len(s["real_ip"].(map[string]any)["ranges"].([]any)) != 51 {
			t.Fatalf("%v lost the stored ranges: %v", step, s["real_ip"])
		}
	}
	users := make([]any, 51)
	for i := range users {
		users[i] = map[string]any{"name": fmt.Sprintf("u%d", i), "password": "Plain-Pass-1"}
	}
	for _, bad := range []struct {
		name string
		cl   *client
		body map[string]any
		code int
	}{
		{"unknown spec field", c, map[string]any{"spec": map[string]any{"no_such": 1}}, 422},
		{"invalid value", c, map[string]any{"spec": map[string]any{"domains": []string{"bad domain"}}}, 422},
		{"name", c, map[string]any{"name": "other"}, 422},
		{"too many ranges", c, map[string]any{"spec": map[string]any{"real_ip": map[string]any{"ranges": append(ranges, "10.99.0.0/16")}}}, 422},
		{"other case key", c, map[string]any{"spec": map[string]any{"Headers": []any{map[string]any{"name": "X-Big", "value": strings.Repeat("v", 5000)}}}}, 422},
		{"other case raw", c, map[string]any{"spec": map[string]any{"Raw": strings.Repeat("#", 200000)}}, 422},
		{"too many users", c, map[string]any{"spec": map[string]any{"auth_users": users}}, 422},
		{"long header", c, map[string]any{"spec": map[string]any{"headers": []any{map[string]any{"name": "X-Long", "value": strings.Repeat("v", 5000)}}}}, 422},
		{"raw without sudo", plain, map[string]any{"spec": map[string]any{"raw": "location = /x { return 204; }"}}, 403},
		{"stale base", c, map[string]any{"spec": map[string]any{"compression": true}, "base_updated_at": "2020-01-01T00:00:00Z"}, 409},
	} {
		before := spec()
		if code, out := patch(bad.cl, "", bad.body); code != bad.code {
			t.Fatalf("%s: %d %v", bad.name, code, out)
		}
		if after := spec(); fmt.Sprint(after) != fmt.Sprint(before) {
			t.Fatalf("%s changed the site: %v", bad.name, after)
		}
	}
}
