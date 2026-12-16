package mcpserver

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/auth"
)

func TestAppliedPlanLeavesOutThePreview(t *testing.T) {
	s, exec, _ := newTestServer(t)
	p := &auth.Principal{Source: auth.SourceToken, Actor: "token:bot", TokenID: "t1", Scopes: []string{"*", auth.ScopeMCPDestructive}}
	raw := strings.Repeat("location /x { return 404; }\n", 200)
	site := func(updated string) map[string]any {
		return map[string]any{
			"id": "s1", "name": "landing", "updated_at": updated,
			"spec": map[string]any{"domains": []any{"a.example"}, "raw": raw, "logs": map[string]any{"skip_static": true}},
		}
	}
	reply := func(v map[string]any) string {
		b, _ := json.Marshal(v)
		return string(b)
	}
	diff := "--- a/site.conf\n+++ b/site.conf\n+access_log x if=$y;\n"

	exec.reply = reply(map[string]any{"site": site("t0"), "dry_run": true, "changed": true, "diff": diff})
	id := planID(t, mustCall(t, s, p, map[string]any{"id": "a1"}))
	exec.reply = reply(map[string]any{"site": site("t1"), "dry_run": false, "changed": true, "diff": diff, "version": "v9"})
	out := mustCall(t, s, p, map[string]any{"plan_id": id})

	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	want := map[string]any{
		"site":      map[string]any{"id": "s1", "name": "landing", "updated_at": "t1"},
		"dry_run":   false,
		"version":   "v9",
		samePreview: "fields equal to the plan preview are left out",
	}
	if b, _ := json.Marshal(got); string(b) != reply(want) {
		t.Fatalf("applied reply\n got %s\nwant %s", b, reply(want))
	}
	if len(out) > 300 {
		t.Fatalf("applied reply is %d bytes", len(out))
	}
}

func mustCall(t *testing.T, s *Server, p *auth.Principal, args map[string]any) string {
	t.Helper()
	out, isErr := call(t, s, p, "wipeThing", args)
	if isErr {
		t.Fatalf("wipeThing: %s", out)
	}
	return out
}

func TestSincePreview(t *testing.T) {
	cases := []struct {
		name, preview, out, want string
	}{
		{"no preview json", `no preview: the node is older`, `{"a":1}`, `{"a":1}`},
		{"cut preview", `{"a":1,"b":` + "\n[preview cut]", `{"a":1}`, `{"a":1}`},
		{"not an object", `[1]`, `[1]`, `[1]`},
		{"nothing equal", `{"a":1}`, `{"a":2,"job_id":"j"}`, `{"a":2,"job_id":"j"}`},
		{"secret only after apply", `{"user":{"name":"u","password":""}}`, `{"user":{"name":"u","password":"p4ss"}}`, `{"user":{"name":"u","password":"p4ss"}}`},
		{"equal nested object goes whole", `{"tls":{"id":"c","hsts":true},"v":1}`, `{"tls":{"id":"c","hsts":true},"v":2}`, `{"same_as_preview":"fields equal to the plan preview are left out","v":2}`},
		{"big numbers keep precision", `{"a":1,"n":9007199254740993}`, `{"a":1,"n":9007199254740995}`, `{"n":9007199254740995,"same_as_preview":"fields equal to the plan preview are left out"}`},
		{"reply already has the marker", `{"a":1,"same_as_preview":"x"}`, `{"a":1,"same_as_preview":"x"}`, `{"a":1,"same_as_preview":"x"}`},
	}
	for _, c := range cases {
		if got := string(sincePreview([]byte(c.preview), []byte(c.out))); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}
