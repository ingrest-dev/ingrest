package mcpserver

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/auth"
)

func TestBriefDepth(t *testing.T) {
	schema := map[string]any{
		"required": []any{"spec"},
		"properties": map[string]any{
			"id":   map[string]any{"type": "string", "description": "From things_list"},
			"spec": map[string]any{"$ref": "#/$defs/Spec"},
			"mode": map[string]any{"$ref": "#/$defs/Mode"},
		},
		"$defs": map[string]any{
			"Mode": map[string]any{"type": "string", "enum": []any{"a", "b"}},
			"Spec": map[string]any{"properties": map[string]any{
				"logs":  map[string]any{"$ref": "#/$defs/Logs", "description": "Access log"},
				"rules": map[string]any{"type": "array", "items": map[string]any{"$ref": "#/$defs/Rule"}},
				"tags":  map[string]any{"type": "object", "properties": map[string]any{"color": map[string]any{"type": "string"}}},
			}},
			"Logs": map[string]any{"properties": map[string]any{"off": map[string]any{"type": "boolean"}, "skip_static": map[string]any{"type": "boolean", "description": "Leave out static files"}}},
			"Rule": map[string]any{"required": []any{"path"}, "properties": map[string]any{"path": map[string]any{"type": "string"}, "deny": map[string]any{"$ref": "#/$defs/Logs"}}},
		},
	}
	args, cut := briefSchema(schema)
	want := `spec*: Spec
id: string - From things_list
mode: "a"|"b"
Spec:
  logs: Logs{off, skip_static} - Access log
  rules: Rule{path*, deny}[]
  tags: {color: string}`
	if args != want || !cut {
		t.Fatalf("brief (cut %v):\n%s\nwant:\n%s", cut, args, want)
	}
	types, unknown := briefTypes(schema, []string{"Rule", "Logs"})
	want = `Rule:
  path*: string
  deny: Logs{off, skip_static}
Logs:
  off: bool
  skip_static: bool - Leave out static files`
	if len(unknown) != 0 || types != want {
		t.Fatalf("types %v:\n%s\nwant:\n%s", unknown, types, want)
	}
	for _, c := range []struct{ asked, want string }{
		{"rule", "Rule:"}, {"rules", "Rule:"}, {"spec", "Spec:"}, {"ThingSpec", "Spec:"}, {"deny", "Logs:"}, {"logs", "Logs:"},
	} {
		if got, unknown := briefTypes(schema, []string{c.asked}); len(unknown) != 0 || !strings.HasPrefix(got, c.want) {
			t.Errorf("%s: got %q, unknown %v", c.asked, got, unknown)
		}
	}
	for _, asked := range []string{"Mode", "nope", "id"} {
		if got, unknown := briefTypes(schema, []string{asked}); got != "" || len(unknown) != 1 {
			t.Errorf("%s resolved to %q", asked, got)
		}
	}
	if names := newBrief(schema).typeNames(); strings.Join(names, ",") != "Logs,Rule,Spec" {
		t.Fatalf("type names %v", names)
	}
	flat := map[string]any{"properties": map[string]any{"name": map[string]any{"type": "string"}}}
	if args, cut := briefSchema(flat); args != "name: string" || cut {
		t.Fatalf("flat: %q %v", args, cut)
	}
}

func TestSearchTypes(t *testing.T) {
	s, _, _ := newTestServer(t)
	p := &auth.Principal{Source: auth.SourceToken, Actor: "token:a", TokenID: "a", Scopes: []string{"*"}}
	sess := session(t, s, p, compact)
	text, isErr := callTool(t, sess, searchTool, map[string]any{"type": "Spec"})
	if !isErr || !strings.Contains(text, "type needs tool") {
		t.Fatalf("type without tool: %s", text)
	}
	text, isErr = callTool(t, sess, searchTool, map[string]any{"tool": "wipeThing", "type": "Nope"})
	if isErr || !strings.Contains(text, `no type Nope in wipeThing; types: none`) || !strings.Contains(text, `"args"`) {
		t.Fatalf("unknown type gives the tool details with a note: %s", text)
	}
	text, _ = callTool(t, sess, searchTool, map[string]any{"query": "wipe thing"})
	var v map[string]any
	if json.Unmarshal([]byte(text), &v) != nil || v["hint"] != nil {
		t.Fatalf("search repeats the hint: %s", text)
	}
}

func TestRepliesKeepMarkup(t *testing.T) {
	s, exec, _ := newTestServer(t)
	p := &auth.Principal{Source: auth.SourceToken, Actor: "token:a", TokenID: "a", Scopes: []string{"*"}}
	exec.reply = `{"items":["GET /a?x=1&y=<2>"]}`
	out, isErr := call(t, s, p, "listThings", map[string]any{})
	if isErr || !strings.Contains(out, `GET /a?x=1&y=<2>`) || strings.Contains(out, `\u00`) {
		t.Fatalf("paged reply escapes markup: %s", out)
	}
	if b, _ := marshal(map[string]any{"a": "<&>"}); string(b) != `{"a":"<&>"}` {
		t.Fatalf("marshal: %s", b)
	}
}

func TestTypeAt(t *testing.T) {
	schema := map[string]any{
		"properties": map[string]any{
			"ups":  map[string]any{"type": "array", "items": map[string]any{"$ref": "#/$defs/Up"}},
			"name": map[string]any{"type": "string"},
		},
		"$defs": map[string]any{
			"Up":  map[string]any{"type": "object", "required": []any{"name"}, "properties": map[string]any{"name": map[string]any{"type": "string"}, "weight": map[string]any{"type": "integer"}, "servers": map[string]any{"type": "array", "items": map[string]any{"$ref": "#/$defs/Srv"}}}},
			"Srv": map[string]any{"type": "object", "required": []any{"address"}, "properties": map[string]any{"address": map[string]any{"type": "string"}}},
		},
	}
	for loc, want := range map[string]string{
		"ups[0]":            "Up{name*: string, servers: Srv{address*}[], weight}",
		"ups[3].servers[1]": "Srv{address*: string}",
		"ups":               "",
		"name":              "",
		"ups[0].nope":       "",
		"ups[0].name":       "",
	} {
		if got := typeAt(schema, loc); got != want {
			t.Fatalf("%s: %q, want %q", loc, got, want)
		}
	}
}

func TestQueryTokensHosts(t *testing.T) {
	for q, want := range map[string]string{
		"guard.test.lan sites":     "site domain",
		"find site by example.com": "find site domain",
		"edit robots.txt":          "update robot txt",
		"app.yaml of shop":         "app yaml shop",
	} {
		if got := strings.Join(queryTokens(q), " "); got != want {
			t.Fatalf("%q: %q, want %q", q, got, want)
		}
	}
}
