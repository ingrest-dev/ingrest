package app

import (
	"fmt"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/auth"
)

func TestSiteEditorSavesAfterLongHandEdits(t *testing.T) {
	a, srv := newTestApp(t)
	raw, _, err := a.Auth.CreateToken(t.Context(), auth.TokenSpec{Name: "editor", Scopes: []string{"*", "sudo"}})
	if err != nil {
		t.Fatal(err)
	}
	c := &client{t: t, base: srv.URL, http: srv.Client(), bear: raw}
	code, created := c.do("POST", "/api/v1/sites", map[string]any{"name": "app", "type": "proxy", "spec": map[string]any{
		"domains":   []string{"example.com"},
		"upstreams": []any{map[string]any{"name": "web", "servers": []any{map[string]any{"address": "127.0.0.1:8080"}}}},
		"proxy":     map[string]any{"upstream": "web"},
	}})
	if code != 201 {
		t.Fatalf("create: %d %v", code, created)
	}
	id := created["site"].(map[string]any)["id"].(string)
	var block, names strings.Builder
	block.WriteString("    location /pad/ {\n")
	for i := range 400 {
		fmt.Fprintf(&block, "        set $pad%03d \"0123456789012345678901234567890123456789\";\n", i)
	}
	block.WriteString("    }\n")
	for i := range 60 {
		fmt.Fprintf(&names, " n%d.example.com", i)
	}
	handEdits := []struct{ from, to string }{
		{"    server_name example.com;\n", "    server_name example.com;\n" + block.String()},
		{"    server_name example.com;\n", "    server_name example.com" + names.String() + ";\n"},
	}
	conf := func() string {
		t.Helper()
		code, out := c.do("GET", "/api/v1/sites/"+id+"/config", nil)
		if code != 200 {
			t.Fatalf("conf: %d %v", code, out)
		}
		return out["content"].(string)
	}
	for i, h := range handEdits {
		text := conf()
		if !strings.Contains(text, h.from) {
			t.Fatalf("hand edit %d: %q not in\n%s", i, h.from, text)
		}
		if code, out := c.do("PUT", "/api/v1/sites/"+id+"/conf", map[string]any{"conf": strings.Replace(text, h.from, h.to, 1)}); code != 200 {
			t.Fatalf("hand edit %d: %d %v", i, code, out)
		}
		for _, compression := range []bool{true, false} {
			code, site := c.do("GET", "/api/v1/sites/"+id, nil)
			if code != 200 {
				t.Fatalf("get: %d %v", code, site)
			}
			spec := site["spec"].(map[string]any)
			spec["compression"] = compression
			body := map[string]any{"type": site["type"], "enabled": site["enabled"], "spec": spec, "base_updated_at": site["updated_at"]}
			if code, out := c.do("PUT", "/api/v1/sites/"+id, body); code != 200 {
				t.Fatalf("hand edit %d, compression %v: the editor cannot save: %d %v", i, compression, code, out)
			}
			text := conf()
			for _, want := range []string{"set $pad399", "location /pad/"} {
				if !strings.Contains(text, want) {
					t.Fatalf("hand edit %d, compression %v: %q lost:\n%s", i, compression, want, text)
				}
			}
			if i == 1 && !strings.Contains(text, "n59.example.com") {
				t.Fatalf("compression %v: the long server_name was lost:\n%s", compression, text)
			}
		}
	}
}
