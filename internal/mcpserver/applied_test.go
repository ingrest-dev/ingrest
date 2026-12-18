package mcpserver

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/api"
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

func TestPlanPreviewSequence(t *testing.T) {
	s, exec, _ := newTestServer(t)
	p := &auth.Principal{Source: auth.SourceToken, Actor: "token:bot", TokenID: "t1", Scopes: []string{"*", auth.ScopeMCPDestructive}}
	state := strings.Repeat("x", 4000)
	thing := func(updated string, size int) map[string]any {
		return map[string]any{"id": "a1", "name": "web", "updated_at": updated, "password": "x", "size": size, "state": map[string]any{"log": state}}
	}
	reply := func(v map[string]any) string {
		b, _ := json.Marshal(v)
		return string(b)
	}
	diff := "-old\n+new\n"
	preview := func(step string, args map[string]any) (string, map[string]any) {
		t.Helper()
		out := mustCall(t, s, p, args)
		var plan struct {
			PlanID  string         `json:"plan_id"`
			Preview map[string]any `json:"preview"`
		}
		if err := json.Unmarshal([]byte(out), &plan); err != nil || plan.PlanID == "" || plan.Preview == nil {
			t.Fatalf("%s: plan is not an object with a preview object: %v %s", step, err, out)
		}
		if plan.Preview["diff"] != diff || plan.Preview["dry_run"] != true {
			t.Fatalf("%s: preview lost the diff: %s", step, out)
		}
		if strings.Contains(out, state) != (args["detail"] == "full") {
			t.Fatalf("%s: unchanged state shown=%v: %s", step, strings.Contains(out, state), out)
		}
		return plan.PlanID, plan.Preview
	}
	wantThing := func(step string, pv map[string]any, want string) {
		t.Helper()
		if b, _ := json.Marshal(pv["thing"]); string(b) != want {
			t.Fatalf("%s: thing %s, want %s", step, b, want)
		}
		if note, _ := pv["left_out"].(string); !strings.Contains(note, "thing") || !strings.Contains(note, "getThing") || !strings.Contains(note, "detail=full") {
			t.Fatalf("%s: left_out %q", step, note)
		}
	}

	exec.reply = reply(map[string]any{"thing": thing("t0", 3), "dry_run": true, "diff": diff})
	id, pv := preview("dry run", map[string]any{"id": "a1", "password": "x", "size": 3, "dry_run": true})
	wantThing("dry run", pv, `{"id":"a1","name":"web","updated_at":"t0"}`)
	if len(exec.writes()) != 0 {
		t.Fatalf("preview wrote %v", exec.calls)
	}

	id2, pv := preview("server changes a sent value", map[string]any{"id": "a1", "password": "x", "size": 4})
	wantThing("server changes a sent value", pv, `{"id":"a1","name":"web","size":3,"updated_at":"t0"}`)

	_, pv = preview("wrapped body", map[string]any{"id": "a1", "body": map[string]any{"password": "y", "size": 3}})
	wantThing("wrapped body", pv, `{"id":"a1","name":"web","password":"x","updated_at":"t0"}`)

	_, pv = preview("detail full", map[string]any{"id": "a1", "password": "x", "size": 3, "detail": "full"})
	if _, ok := pv["left_out"]; ok || pv["thing"].(map[string]any)["state"] == nil {
		t.Fatalf("detail=full cut the preview: %v", pv)
	}

	exec.reply = reply(map[string]any{"thing": thing("t1", 3), "dry_run": false, "diff": diff, "version": "v2"})
	out := mustCall(t, s, p, map[string]any{"plan_id": id})
	if strings.Contains(out, state) || !strings.Contains(out, `"version":"v2"`) || !strings.Contains(out, `"updated_at":"t1"`) {
		t.Fatalf("apply after a dry run plan: %s", out)
	}
	if w := exec.writes(); len(w) != 1 || exec.bodies[len(exec.bodies)-1] != `{"password":"x","size":3}` {
		t.Fatalf("writes %v bodies %v", w, exec.bodies)
	}
	if out, isErr := call(t, s, p, "wipeThing", map[string]any{"plan_id": id2, "dry_run": true}); !isErr || !strings.Contains(out, "only plan_id") || len(exec.writes()) != 1 {
		t.Fatalf("dry run with plan_id %s", out)
	}
	mustCall(t, s, p, map[string]any{"plan_id": id2})
	if len(exec.writes()) != 2 {
		t.Fatalf("second plan not applied: %v", exec.calls)
	}
}

func TestPreviewView(t *testing.T) {
	post := &tool{op: &api.Op{Method: http.MethodPost}}
	put := &tool{op: &api.Op{Method: http.MethodPut}, getTool: "sites_get"}
	big := strings.Repeat("y", maxPreview)
	cases := []struct {
		name    string
		tl      *tool
		preview string
		args    map[string]any
		want    string
	}{
		{"no preview", post, "", nil, "null"},
		{"plain text", post, "no preview: the node is older", nil, `"no preview: the node is older"`},
		{"no resource stays whole", post, `{"diff":"-a","changed":true}`, nil, `{"changed":true,"diff":"-a"}`},
		{"list stays whole", post, `[{"id":"a"}]`, nil, `[{"id":"a"}]`},
		{"object without id stays", post, `{"plan":{"steps":["build"]}}`, nil, `{"plan":{"steps":["build"]}}`},
		{
			"patch keeps only what differs", post, `{"site":{"id":"s","name":"n","type":"static","spec":{"logs":{"skip_static":true,"enabled":true},"raw":"r"}},"diff":""}`,
			map[string]any{"id": "s", "spec": map[string]any{"logs": map[string]any{"skip_static": true}}},
			`{"diff":"","left_out":"site: only fields that differ from this call are shown; call again with detail=full","site":{"id":"s","name":"n"}}`,
		},
		{
			"normalized value kept", post, `{"site":{"id":"s","spec":{"domains":["a.example"]}}}`,
			map[string]any{"spec": map[string]any{"domains": []any{"A.example"}}},
			`{"left_out":"site: only fields that differ from this call are shown; call again with detail=full","site":{"id":"s","spec":{"domains":["a.example"]}}}`,
		},
		{
			"replace shows reset fields", put, `{"site":{"id":"s","status":"ok","spec":{"domains":["a.example"],"logs":{"enabled":true},"root":"","gzip":false}}}`,
			map[string]any{"spec": map[string]any{"domains": []any{"a.example"}}},
			`{"left_out":"site: only fields that differ from this call are shown; sites_get shows the rest, or call again with detail=full","site":{"id":"s","spec":{"logs":{"enabled":true}}}}`,
		},
		{
			"big numbers keep precision", post, `{"rule":{"id":"r","limit":9007199254740993}}`,
			map[string]any{"limit": json.Number("9007199254740993")},
			`{"left_out":"rule: only fields that differ from this call are shown; call again with detail=full","rule":{"id":"r"}}`,
		},
		{"too big is cut as text", post, `{"diff":"` + big + `"}`, nil, ""},
	}
	for _, c := range cases {
		var preview []byte
		if c.preview != "" {
			preview = []byte(c.preview)
		}
		args := c.args
		if args == nil {
			args = map[string]any{}
		}
		got, _ := json.Marshal(c.tl.previewView(preview, args))
		if c.want == "" {
			var text string
			if json.Unmarshal(got, &text) != nil || !strings.HasSuffix(text, "[preview cut]") || len(text) > maxPreview+20 {
				t.Errorf("%s: got %.80s", c.name, got)
			}
			continue
		}
		if string(got) != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
}

func TestDryRunWithoutPlanIsShort(t *testing.T) {
	s, exec, _ := newTestServer(t)
	exec.reply = `{"thing":{"id":"a1","name":"x","updated_at":"2026-12-17T10:00:00Z","size":3,"raw":"` + strings.Repeat("r", 4000) + `"},"dry_run":true,"changed":true,"diff":"--- a\n+++ b"}`
	out, isErr := call(t, s, fullPrincipal(), "wipeThing", map[string]any{"id": "a1", "size": 3, "dry_run": true})
	if isErr || strings.Contains(out, "rrrr") || !strings.Contains(out, `"left_out"`) || !strings.Contains(out, `"diff":"--- a\n+++ b"`) || strings.Contains(out, "plan_id") {
		t.Fatalf("dry run reply without a plan: %s", out)
	}
	out, _ = call(t, s, fullPrincipal(), "wipeThing", map[string]any{"id": "a1", "size": 3, "dry_run": true, "detail": "full"})
	if !strings.Contains(out, "rrrr") {
		t.Fatalf("detail=full keeps the whole preview: %.200s", out)
	}
	if len(exec.writes()) != 0 {
		t.Fatalf("dry run wrote: %v", exec.writes())
	}
}
