package mcpserver

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

type thingIn struct {
	ID     string `path:"id"`
	DryRun bool   `query:"dry_run"`
	Body   struct {
		Password string `json:"password"`
		Size     int64  `json:"size,omitempty"`
	}
}

type thingsOut struct {
	Body struct {
		Items []string `json:"items"`
	}
}

type fakeExec struct {
	mu     sync.Mutex
	calls  []string
	nodes  []string
	keys   []string
	bodies []string
	extra  []map[string]any
	scopes [][]string
	status int
	reply  string
	hook   func()
}

func (f *fakeExec) Execute(ctx context.Context, p *auth.Principal, c api.Call) (int, []byte, error) {
	f.mu.Lock()
	f.scopes = append(f.scopes, p.Scopes)
	f.calls = append(f.calls, c.Method+" "+c.Target)
	f.nodes = append(f.nodes, c.Node)
	f.keys = append(f.keys, c.Key)
	f.bodies = append(f.bodies, string(c.Body))
	f.extra = append(f.extra, audit.Extra(ctx))
	f.mu.Unlock()
	if f.hook != nil {
		f.hook()
	}
	if f.status != 0 && f.reply != "" {
		return f.status, []byte(f.reply), nil
	}
	if f.status != 0 {
		return f.status, []byte(`{"detail":"refused"}`), nil
	}
	if f.reply != "" {
		return http.StatusOK, []byte(f.reply), nil
	}
	return http.StatusOK, []byte(`{"ok":true}`), nil
}

func (f *fakeExec) writes() []string {
	var out []string
	for _, c := range f.calls {
		if !strings.HasPrefix(c, "GET ") && !strings.Contains(c, "dry_run=true") {
			out = append(out, c)
		}
	}
	return out
}

func newTestServer(t *testing.T) (*Server, *fakeExec, chan string) {
	t.Helper()
	st := storetest.Open(t)
	box, err := secrets.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	reg := api.NewRegistry(humachi.New(chi.NewMux(), huma.DefaultConfig("t", "1")), audit.NewRecorder(st))
	api.Register(reg, api.Op{ID: "getThing", Method: http.MethodGet, Path: "/things/{id}", Tag: "T", Scope: "things:read", ReadOnly: true, Summary: "Get"}, func(context.Context, *struct {
		ID string `path:"id"`
	},
	) (*struct{}, error) {
		return nil, nil
	})
	api.Register(reg, api.Op{ID: "listThings", Method: http.MethodGet, Path: "/things", Tag: "T", Scope: "things:read", ReadOnly: true, Summary: "List"}, func(context.Context, *struct{}) (*thingsOut, error) {
		return nil, nil
	})
	api.Register(reg, api.Op{ID: "makeThing", Method: http.MethodPost, Path: "/things", Tag: "T", Scope: "things:write", Summary: "Make"}, func(context.Context, *struct{}) (*struct{}, error) {
		return nil, nil
	})
	api.Register(reg, api.Op{ID: "sudoThing", Method: http.MethodGet, Path: "/things/{id}/secret", Tag: "T", Scope: "things:read", Sudo: true, ReadOnly: true, Summary: "Secret"}, func(context.Context, *struct {
		ID string `path:"id"`
	},
	) (*struct{}, error) {
		return nil, nil
	})
	api.Register(reg, api.Op{ID: "wipeThing", Method: http.MethodPost, Path: "/things/{id}/wipe", Tag: "T", Scope: "things:write", Destructive: true, Summary: "Wipe"}, func(context.Context, *thingIn) (*struct{}, error) {
		return nil, nil
	})
	exec := &fakeExec{}
	notes := make(chan string, 4)
	s := New(reg, exec, Deps{Store: st, Box: box, Audit: audit.NewRecorder(st), NodeLocal: func(p string) bool { return strings.Contains(p, "secret") }, Notify: func(_ context.Context, _, summary, actor string) { notes <- summary + "/" + actor }})
	return s, exec, notes
}

func call(t *testing.T, s *Server, p *auth.Principal, name string, args map[string]any) (string, bool) {
	t.Helper()
	var tl *tool
	for _, x := range s.allTools() {
		if x.def.Name == name {
			tl = x
		}
	}
	if tl == nil {
		t.Fatalf("no tool %s", name)
	}
	raw, _ := json.Marshal(args)
	res, err := s.handler(tl, p)(t.Context(), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Arguments: raw}})
	if err != nil {
		t.Fatal(err)
	}
	return res.Content[0].(*mcp.TextContent).Text, res.IsError
}

func TestApprovalFlow(t *testing.T) {
	s, exec, notes := newTestServer(t)
	ctx := t.Context()
	p := &auth.Principal{Source: auth.SourceToken, Actor: "token:bot", TokenID: "t1", Scopes: []string{"*", auth.ScopeMCPDestructive}}
	args := map[string]any{"id": "a1", "body": map[string]any{"password": "hunter2"}}

	out, isErr := call(t, s, p, "wipeThing", args)
	var plan struct {
		PlanID   string `json:"plan_id"`
		Approval string `json:"approval"`
	}
	if isErr || json.Unmarshal([]byte(out), &plan) != nil || plan.PlanID == "" || plan.Approval != "" {
		t.Fatalf("plan %s", out)
	}
	args["plan_id"] = plan.PlanID
	if out, isErr := call(t, s, p, "wipeThing", args); isErr || len(exec.writes()) != 1 || exec.writes()[0] != "POST /things/a1/wipe" {
		t.Fatalf("apply %s %v", out, exec.calls)
	}
	if out, isErr := call(t, s, p, "wipeThing", args); !isErr || !strings.Contains(out, "already applied") {
		t.Fatalf("replay %s", out)
	}

	if _, err := s.SetSettings(ctx, MCPSettings{Enabled: true, Confirm: true, AuditArgs: true}); err != nil {
		t.Fatal(err)
	}
	delete(args, "plan_id")
	out, _ = call(t, s, p, "wipeThing", args)
	if json.Unmarshal([]byte(out), &plan) != nil || plan.Approval != StatusPend {
		t.Fatalf("pending plan %s", out)
	}
	args["plan_id"] = plan.PlanID
	if out, isErr := call(t, s, p, "wipeThing", args); !isErr || !strings.Contains(out, "waiting for approval") {
		t.Fatalf("pending apply %s", out)
	}
	items, err := s.Approvals(ctx, StatusPend, 10)
	if err != nil || len(items) != 1 || !strings.Contains(string(items[0].Arguments), `"***"`) || strings.Contains(string(items[0].Arguments), "hunter2") {
		t.Fatalf("approvals %+v %v", items, err)
	}
	other := &auth.Principal{Source: auth.SourceToken, Actor: "token:other", TokenID: "t2", Scopes: []string{"*", auth.ScopeMCPDestructive}}
	if out, isErr := call(t, s, other, "wipeThing", args); !isErr || !strings.Contains(out, "unknown") {
		t.Fatalf("foreign plan %s", out)
	}
	if _, err := s.Decide(ctx, plan.PlanID, true, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Decide(ctx, plan.PlanID, false, "admin"); err == nil {
		t.Fatal("decided twice")
	}
	args["id"] = "a2"
	if out, isErr := call(t, s, p, "wipeThing", args); !isErr || !strings.Contains(out, "arguments changed") {
		t.Fatalf("changed args %s", out)
	}
	args["id"] = "a1"
	if out, isErr := call(t, s, p, "wipeThing", args); isErr || len(exec.writes()) != 2 {
		t.Fatalf("approved apply %s", out)
	}
	last := exec.extra[len(exec.extra)-1]
	if last["approved_by"] != "admin" || last["plan_id"] != plan.PlanID {
		t.Fatalf("audit extra %v", last)
	}
	select {
	case n := <-notes:
		if n != "Wipe/token:bot" {
			t.Fatalf("note %s", n)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no approval notice")
	}
	if _, isErr := call(t, s, p, "getThing", map[string]any{"id": "x"}); isErr || exec.extra[len(exec.extra)-1]["arguments"] == nil {
		t.Fatalf("read audit %v", exec.extra)
	}

	if _, err := s.SetSettings(ctx, MCPSettings{Enabled: true, ReadOnly: true}); err != nil {
		t.Fatal(err)
	}
	if out, isErr := call(t, s, p, "wipeThing", map[string]any{"id": "a1"}); !isErr || !strings.Contains(out, "read-only") {
		t.Fatalf("read-only %s", out)
	}
	srv := s.ForPrincipal(ctx, p, Conn{Profile: ProfileFull})
	cs, ss := mcp.NewInMemoryTransports()
	go func() { _ = srv.Run(ctx, ss) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "t"}, nil)
	sess, err := client.Connect(ctx, cs, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Close() }()
	list, err := sess.ListTools(ctx, nil)
	if err != nil || !hasTool(list.Tools, "getThing") || hasTool(list.Tools, "wipeThing") {
		t.Fatalf("tools %+v %v", list, err)
	}
	tmpl, err := sess.ListResourceTemplates(ctx, nil)
	if err != nil || len(tmpl.ResourceTemplates) != 1 || tmpl.ResourceTemplates[0].URITemplate != "ingrest://api/things/{id}" {
		t.Fatalf("templates %+v %v", tmpl, err)
	}
	res, err := sess.ReadResource(ctx, &mcp.ReadResourceParams{URI: "ingrest://api/things/r1"})
	if err != nil || len(res.Contents) != 1 || res.Contents[0].Text != `{"ok":true}` || exec.calls[len(exec.calls)-1] != "GET /things/r1" {
		t.Fatalf("read %+v %v %v", res, err, exec.calls)
	}
	if _, err := sess.ReadResource(ctx, &mcp.ReadResourceParams{URI: "ingrest://api/things/../x"}); err == nil {
		t.Fatal("read outside templates")
	}
}

func TestPlanRules(t *testing.T) {
	s, exec, _ := newTestServer(t)
	ctx := t.Context()
	p := &auth.Principal{Source: auth.SourceToken, Actor: "token:bot", TokenID: "t1", Scopes: []string{"*", auth.ScopeMCPDestructive}}
	args := map[string]any{"id": "a1", "body": map[string]any{"size": json.Number("9007199254740993")}}
	out, _ := call(t, s, p, "wipeThing", args)
	var plan struct {
		PlanID string `json:"plan_id"`
	}
	if json.Unmarshal([]byte(out), &plan) != nil || plan.PlanID == "" {
		t.Fatalf("plan %s", out)
	}

	stdio := New(s.reg, exec, s.deps)
	if !stdio.Settings(ctx).Enabled {
		t.Fatal("default settings")
	}
	if _, err := s.SetSettings(ctx, MCPSettings{Enabled: true, Confirm: true}); err != nil {
		t.Fatal(err)
	}
	old := settingsTTL
	settingsTTL = 0
	t.Cleanup(func() { settingsTTL = old })
	if !stdio.Settings(ctx).Confirm {
		t.Fatal("another process keeps stale MCP settings")
	}

	args["plan_id"] = plan.PlanID
	if out, isErr := call(t, s, p, "wipeThing", args); !isErr || !strings.Contains(out, "approval in the panel") || len(exec.writes()) != 0 {
		t.Fatalf("unapproved plan applied under confirm: %s", out)
	}

	if _, err := s.SetSettings(ctx, MCPSettings{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	delete(args, "plan_id")
	out, _ = call(t, s, p, "wipeThing", args)
	_ = json.Unmarshal([]byte(out), &plan)
	args["plan_id"] = plan.PlanID
	if out, isErr := call(t, s, p, "wipeThing", args); isErr || len(exec.writes()) != 1 || !strings.Contains(exec.bodies[len(exec.bodies)-1], "9007199254740993") {
		t.Fatalf("apply %s %v", out, exec.bodies)
	}
}

func planID(t *testing.T, out string) string {
	t.Helper()
	var plan struct {
		PlanID string `json:"plan_id"`
	}
	if json.Unmarshal([]byte(out), &plan) != nil || plan.PlanID == "" {
		t.Fatalf("no plan in %s", out)
	}
	return plan.PlanID
}

func planStatus(t *testing.T, s *Server, id string) string {
	t.Helper()
	row, err := s.deps.Store.Q.GetMCPPlan(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return row.Status
}

func TestPlanSequence(t *testing.T) {
	s, exec, _ := newTestServer(t)
	ctx := t.Context()
	p := &auth.Principal{Source: auth.SourceToken, Actor: "token:bot", TokenID: "t1", Scopes: []string{"*", auth.ScopeMCPDestructive}}
	if _, err := s.SetSettings(ctx, MCPSettings{Enabled: true, Confirm: true}); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"id": "a1"}
	out, _ := call(t, s, p, "wipeThing", args)
	id := planID(t, out)
	if planStatus(t, s, id) != StatusPend || len(exec.writes()) != 0 {
		t.Fatalf("after plan: %s %v", planStatus(t, s, id), exec.calls)
	}
	apply := map[string]any{"id": "a1", "plan_id": id}
	if out, isErr := call(t, s, p, "wipeThing", apply); !isErr || !strings.Contains(out, "waiting") || planStatus(t, s, id) != StatusPend {
		t.Fatalf("early apply: %s", out)
	}
	if _, err := s.Decide(ctx, id, true, "admin"); err != nil {
		t.Fatal(err)
	}
	if planStatus(t, s, id) != statusOK {
		t.Fatalf("after approve: %s", planStatus(t, s, id))
	}
	exec.status = http.StatusForbidden
	if _, isErr := call(t, s, p, "wipeThing", apply); !isErr || planStatus(t, s, id) != statusOK {
		t.Fatalf("refused apply must keep the approval: %s", planStatus(t, s, id))
	}
	exec.status = http.StatusConflict
	if _, isErr := call(t, s, p, "wipeThing", apply); !isErr || planStatus(t, s, id) != statusDone {
		t.Fatalf("conflict must spend the plan: %s", planStatus(t, s, id))
	}
	exec.status = 0
	n := len(exec.writes())
	if out, isErr := call(t, s, p, "wipeThing", apply); !isErr || !strings.Contains(out, "already applied") || len(exec.writes()) != n {
		t.Fatalf("replay: %s", out)
	}
	if out, isErr := call(t, s, p, "wipeThing", map[string]any{"id": "..", "plan_id": id}); !isErr || !strings.Contains(out, `"id"`) || planStatus(t, s, id) != statusDone {
		t.Fatalf("bad apply: %s", out)
	}
}

func TestDryRunNeedsNoPlan(t *testing.T) {
	s, exec, _ := newTestServer(t)
	p := &auth.Principal{Source: auth.SourceToken, Actor: "token:bot", TokenID: "t1", Scopes: []string{"*"}}
	if _, err := s.SetSettings(t.Context(), MCPSettings{Enabled: true, Confirm: true}); err != nil {
		t.Fatal(err)
	}
	out, isErr := call(t, s, p, "wipeThing", map[string]any{"id": "a1", "dry_run": true})
	if isErr || out != `{"ok":true}` || exec.calls[0] != "POST /things/a1/wipe?dry_run=true" {
		t.Fatalf("dry run: %s %v", out, exec.calls)
	}
	if out, isErr := call(t, s, p, "wipeThing", map[string]any{"id": "a1", "dry_run": false}); !isErr || !strings.Contains(out, "mcp:destructive") {
		t.Fatalf("real call without the scope: %s", out)
	}
}

func TestPlanCarriesPreview(t *testing.T) {
	s, exec, _ := newTestServer(t)
	p := &auth.Principal{Source: auth.SourceToken, Actor: "token:bot", TokenID: "t1", Scopes: []string{"*", auth.ScopeMCPDestructive}}
	if _, err := s.SetSettings(t.Context(), MCPSettings{Enabled: true, Confirm: true}); err != nil {
		t.Fatal(err)
	}
	exec.reply = `{"name":"web","diff":"-old"}`
	out, _ := call(t, s, p, "wipeThing", map[string]any{"id": "a1"})
	id := planID(t, out)
	if !strings.Contains(out, `"target":"web"`) || !strings.Contains(out, "-old") {
		t.Fatalf("plan %s", out)
	}
	if len(exec.writes()) != 0 {
		t.Fatalf("plan changed something: %v", exec.calls)
	}
	items, err := s.Approvals(t.Context(), StatusPend, 10)
	if err != nil || len(items) != 1 || items[0].ID != id || items[0].Target != "web" || !strings.Contains(items[0].Preview, "-old") {
		t.Fatalf("approvals %+v %v", items, err)
	}
	exec.status, exec.reply = http.StatusUnprocessableEntity, ""
	if out, isErr := call(t, s, p, "wipeThing", map[string]any{"id": "a2"}); !isErr || !strings.Contains(out, "refused") || !strings.Contains(out, "hint") {
		t.Fatalf("failed preview made a plan: %s", out)
	}
	if items, _ := s.Approvals(t.Context(), StatusPend, 10); len(items) != 1 {
		t.Fatalf("plans %d", len(items))
	}
	exec.status, exec.reply = http.StatusBadRequest, `{"status":400,"code":"unknown_parameter","detail":"this node does not know the query parameter \"dry_run\" of wipeThing: update it to the controller's version"}`
	if out, isErr := call(t, s, p, "wipeThing", map[string]any{"id": "a3"}); isErr || !strings.Contains(out, "plan_id") || !strings.Contains(out, "no preview: the node is older") {
		t.Fatalf("older node: %s", out)
	}
	exec.reply = `{"status":400,"code":"unknown_parameter","detail":"this node does not know the query parameter \"force\" of wipeThing"}`
	if out, isErr := call(t, s, p, "wipeThing", map[string]any{"id": "a4"}); !isErr || strings.Contains(out, "plan_id") {
		t.Fatalf("other unknown parameter made a plan: %s", out)
	}
	exec.reply = `{"status":400,"code":"bad_request","detail":"dry_run"}`
	if out, isErr := call(t, s, p, "wipeThing", map[string]any{"id": "a5"}); !isErr || strings.Contains(out, "plan_id") {
		t.Fatalf("other 400 made a plan: %s", out)
	}
	if items, _ := s.Approvals(t.Context(), StatusPend, 10); len(items) != 2 || len(exec.writes()) != 0 {
		t.Fatalf("plans %d, writes %v", len(items), exec.writes())
	}
}

func TestPlanNeedsRightsFirst(t *testing.T) {
	s, _, _ := newTestServer(t)
	p := &auth.Principal{Source: auth.SourceToken, Actor: "token:bot", TokenID: "t1", Scopes: []string{"things:read", auth.ScopeMCPDestructive}}
	if out, isErr := call(t, s, p, "wipeThing", map[string]any{"id": "a1"}); !isErr || !strings.Contains(out, "things:write") {
		t.Fatalf("plan without rights: %s", out)
	}
	if items, _ := s.Approvals(t.Context(), "", 10); len(items) != 0 {
		t.Fatalf("plans %+v", items)
	}
}

func TestPlanSurvivesTokenRotation(t *testing.T) {
	s, _, _ := newTestServer(t)
	a := &auth.Principal{Source: auth.SourceToken, Actor: "token:oauth-x", TokenID: "t1", Grant: "g1", Scopes: []string{"*", auth.ScopeMCPDestructive}}
	b := *a
	b.TokenID = "t2"
	out, _ := call(t, s, a, "wipeThing", map[string]any{"id": "a1"})
	if out, isErr := call(t, s, &b, "wipeThing", map[string]any{"id": "a1", "plan_id": planID(t, out)}); isErr {
		t.Fatalf("rotated token: %s", out)
	}
}

func TestUnreadablePlanCannotBeApproved(t *testing.T) {
	s, _, _ := newTestServer(t)
	p := &auth.Principal{Source: auth.SourceToken, Actor: "token:bot", TokenID: "t1", Scopes: []string{"*", auth.ScopeMCPDestructive}}
	if _, err := s.SetSettings(t.Context(), MCPSettings{Enabled: true, Confirm: true}); err != nil {
		t.Fatal(err)
	}
	out, _ := call(t, s, p, "wipeThing", map[string]any{"id": "a1"})
	id := planID(t, out)
	if _, err := s.deps.Store.DB.ExecContext(t.Context(), "UPDATE mcp_plans SET args = x'00' WHERE id = ?", id); err != nil {
		t.Fatal(err)
	}
	items, err := s.Approvals(t.Context(), StatusPend, 10)
	if err != nil || len(items) != 1 || items[0].Readable {
		t.Fatalf("approvals %+v %v", items, err)
	}
	if _, err := s.Decide(t.Context(), id, true, "admin"); err == nil || planStatus(t, s, id) != StatusPend {
		t.Fatalf("approved %v", err)
	}
	if _, err := s.Decide(t.Context(), id, false, "admin"); err != nil {
		t.Fatal(err)
	}
}

func TestUnknownArgumentRefused(t *testing.T) {
	s, exec, _ := newTestServer(t)
	p := &auth.Principal{Source: auth.SourceToken, Actor: "token:bot", TokenID: "t1", Scopes: []string{"*", auth.ScopeMCPDestructive}}
	out, isErr := call(t, s, p, "getThing", map[string]any{"id": "a", "dryRun": true})
	if !isErr || !strings.Contains(out, `"dryRun"`) || !strings.Contains(out, "allowed: id") || len(exec.calls) != 0 {
		t.Fatalf("unknown argument: %s %v", out, exec.calls)
	}
	out, isErr = call(t, s, p, "wipeThing", map[string]any{"id": "a", "planId": "x"})
	if !isErr || !strings.Contains(out, "plan_id") || len(exec.calls) != 0 {
		t.Fatalf("destructive unknown argument: %s %v", out, exec.calls)
	}
	plain, isErr := call(t, s, p, "getThing", map[string]any{"id": "a"})
	if isErr {
		t.Fatalf("get: %s", plain)
	}
	out, isErr = call(t, s, p, "getThing", map[string]any{"id": "a", "detail": "full"})
	if isErr || out != plain || strings.Contains(exec.calls[len(exec.calls)-1], "detail") {
		t.Fatalf("detail on a tool without a short form must be ignored, not sent: %s %v", out, exec.calls[len(exec.calls)-1])
	}
}

func TestPathArguments(t *testing.T) {
	s, exec, _ := newTestServer(t)
	p := &auth.Principal{Source: auth.SourceToken, Actor: "token:bot", TokenID: "t1", Scopes: []string{"*"}}
	for _, bad := range []any{"", ".", "..", map[string]any{"a": 1}} {
		if out, isErr := call(t, s, p, "getThing", map[string]any{"id": bad}); !isErr || !strings.Contains(out, `"id"`) {
			t.Fatalf("%v accepted: %s", bad, out)
		}
	}
	if len(exec.calls) != 0 {
		t.Fatalf("calls %v", exec.calls)
	}
	if _, isErr := call(t, s, p, "getThing", map[string]any{"id": "a/b"}); isErr || exec.calls[0] != "GET /things/a%2Fb" {
		t.Fatalf("escaped %v", exec.calls)
	}
}

func TestSettingsFailClosed(t *testing.T) {
	s, exec, _ := newTestServer(t)
	p := &auth.Principal{Source: auth.SourceToken, Actor: "token:bot", TokenID: "t1", Scopes: []string{"*", auth.ScopeMCPDestructive}}
	old := settingsTTL
	settingsTTL = 0
	t.Cleanup(func() { settingsTTL = old })
	if err := s.deps.Store.Q.SetSetting(t.Context(), db.SetSettingParams{Key: settingsKey, Value: "{broken", UpdatedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	set := s.Settings(t.Context())
	if !set.ReadOnly || !set.Confirm || !set.Enabled {
		t.Fatalf("settings %+v", set)
	}
	if out, isErr := call(t, s, p, "wipeThing", map[string]any{"id": "a"}); !isErr || !strings.Contains(out, "refused") {
		t.Fatalf("mutating call: %s", out)
	}
	if out, isErr := call(t, s, p, "getThing", map[string]any{"id": "a"}); isErr || len(exec.calls) != 1 {
		t.Fatalf("read call: %s", out)
	}
	if _, err := s.SetSettings(t.Context(), MCPSettings{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if s.Settings(t.Context()).ReadOnly {
		t.Fatal("still closed after repair")
	}
}

func TestApproverSeesPayload(t *testing.T) {
	v := mask(map[string]any{"compose": "services:\n  db:\n    environment:\n      DB_PASSWORD: s1\n    image: bad:1"}, maskLines, nil)
	raw, _ := json.Marshal(v)
	if strings.Contains(string(raw), "s1") || !strings.Contains(string(raw), "bad:1") {
		t.Fatalf("approval view %s", raw)
	}
}

func TestRedactFreeText(t *testing.T) {
	in := map[string]any{
		"env":     "POSTGRES_PASSWORD=s1\nMODE=prod",
		"oneline": "API_TOKEN=s2",
		"list":    []any{"DB_PWD=s3", "MODE=prod"},
		"cron":    []any{map[string]any{"key": "NEUTRAL", "value": "s4", "secret": true}},
		"repo":    "https://s5@github.com/o/r.git",
		"content": strings.Repeat("s6", 400),
		"conf":    "x\nssl_certificate_key s7;",
	}
	raw, _ := json.Marshal(redact(in))
	for _, secret := range []string{"s1", "s2", "s3", "s4", "s5", "s6", "s7"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("%s leaked: %s", secret, raw)
		}
	}
	for _, keep := range []string{"github.com/o/r.git", "MODE=prod", "NEUTRAL"} {
		if !strings.Contains(string(raw), keep) {
			t.Fatalf("%s lost: %s", keep, raw)
		}
	}
}

func TestRedact(t *testing.T) {
	in := map[string]any{
		"env":            []any{map[string]any{"key": "DB_PASSWORD", "value": "s1"}, map[string]any{"key": "MODE", "value": "prod"}},
		"headers":        map[string]any{"Authorization": "Bearer s2", "Accept": "json"},
		"url":            "https://user:s3@example.com/hook",
		"labels":         []any{map[string]any{"name": "api_key", "value": "s4"}},
		"secret_options": map[string]any{"key": "s5", "sas_url": "https://acct.blob.core.windows.net/?sig=s6", "nested": []any{"s7"}},
		"options":        map[string]any{"account": "acct", "user": "keepme"},
	}
	raw, _ := json.Marshal(redact(in))
	for _, secret := range []string{"s1", "s2", "s3", "s4", "s5", "s6", "s7"} {
		if strings.Contains(string(raw), `"`+secret) || strings.Contains(string(raw), ":"+secret) {
			t.Fatalf("%s leaked: %s", secret, raw)
		}
	}
	for _, keep := range []string{"prod", "json", "example.com/hook", "user:***@", "acct", "keepme"} {
		if !strings.Contains(string(raw), keep) {
			t.Fatalf("%s lost: %s", keep, raw)
		}
	}
}

func hasTool(list []*mcp.Tool, name string) bool {
	return slices.ContainsFunc(list, func(x *mcp.Tool) bool { return x.Name == name })
}

func listTools(t *testing.T, s *Server, p *auth.Principal) *mcp.ListToolsResult {
	t.Helper()
	cs, ss := mcp.NewInMemoryTransports()
	if _, err := s.ForPrincipal(t.Context(), p, Conn{Profile: ProfileFull}).Connect(t.Context(), ss, nil); err != nil {
		t.Fatal(err)
	}
	sess, err := mcp.NewClient(&mcp.Implementation{Name: "t"}, nil).Connect(t.Context(), cs, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Close() }()
	list, err := sess.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func TestToolsHideWhatCannotRun(t *testing.T) {
	s, _, _ := newTestServer(t)
	plain := &auth.Principal{Source: auth.SourceToken, Actor: "token:a", TokenID: "a", Scopes: []string{"*"}}
	list := listTools(t, s, plain).Tools
	if hasTool(list, "sudoThing") {
		t.Fatal("a token without sudo sees a sudo tool")
	}
	if !hasTool(list, "wipeThing") {
		t.Fatal("wipeThing has dry_run, so a plain token can still preview it")
	}
	full := &auth.Principal{Source: auth.SourceToken, Actor: "token:b", TokenID: "b", Scopes: []string{"*", auth.ScopeSudo, auth.ScopeMCPDestructive}}
	if list := listTools(t, s, full).Tools; !hasTool(list, "sudoThing") || !hasTool(list, "wipeThing") {
		t.Fatal("a full token misses tools")
	}
}

func TestPlanStateSequence(t *testing.T) {
	s, _, _ := newTestServer(t)
	p := &auth.Principal{Source: auth.SourceToken, Actor: "token:bot", TokenID: "t1", Scopes: []string{"*", auth.ScopeMCPDestructive}}
	other := &auth.Principal{Source: auth.SourceToken, Actor: "token:other", TokenID: "t2", Scopes: []string{"*"}}
	if _, err := s.SetSettings(t.Context(), MCPSettings{Enabled: true, Confirm: true, AuditArgs: true}); err != nil {
		t.Fatal(err)
	}
	state := func(id string) string {
		text, isErr := call(t, s, p, "mcp_get_plan", map[string]any{"plan_id": id})
		if isErr {
			t.Fatalf("get plan: %s", text)
		}
		var v struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal([]byte(text), &v); err != nil {
			t.Fatal(err)
		}
		return v.Status
	}
	args := map[string]any{"id": "x", "body": map[string]any{"password": "p"}}
	text, _ := call(t, s, p, "wipeThing", args)
	id := planID(t, text)
	if got := state(id); got != StatusPend {
		t.Fatalf("after plan: %s", got)
	}
	if text, isErr := call(t, s, other, "mcp_get_plan", map[string]any{"plan_id": id}); !isErr {
		t.Fatalf("a foreign plan is readable: %s", text)
	}
	if _, err := s.Decide(t.Context(), id, true, "admin"); err != nil {
		t.Fatal(err)
	}
	if got := state(id); got != statusOK {
		t.Fatalf("after approval: %s", got)
	}
	args["plan_id"] = id
	if text, isErr := call(t, s, p, "wipeThing", args); isErr {
		t.Fatalf("apply: %s", text)
	}
	if got := state(id); got != statusDone {
		t.Fatalf("after apply: %s", got)
	}
	if text, isErr := call(t, s, p, "wipeThing", args); !isErr {
		t.Fatalf("second apply: %s", text)
	}
	if got := state(id); got != statusDone {
		t.Fatalf("after second apply: %s", got)
	}
}

func TestFailedRunBurnsThePlan(t *testing.T) {
	s, exec, _ := newTestServer(t)
	p := &auth.Principal{Source: auth.SourceToken, Actor: "token:bot", TokenID: "t1", Scopes: []string{"*", auth.ScopeMCPDestructive}}
	if _, err := s.SetSettings(t.Context(), MCPSettings{Enabled: true, Confirm: true, AuditArgs: true}); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"id": "x", "body": map[string]any{"password": "p"}}
	text, _ := call(t, s, p, "wipeThing", args)
	id := planID(t, text)
	if _, err := s.Decide(t.Context(), id, true, "admin"); err != nil {
		t.Fatal(err)
	}
	args["plan_id"] = id
	exec.status = http.StatusBadRequest
	if _, isErr := call(t, s, p, "wipeThing", args); !isErr {
		t.Fatal("a refused call must fail")
	}
	calls := len(exec.calls)
	exec.status = http.StatusConflict
	if _, isErr := call(t, s, p, "wipeThing", args); !isErr || len(exec.calls) != calls+1 {
		t.Fatal("a call refused before it ran must keep the plan")
	}
	exec.status = 0
	if text, isErr := call(t, s, p, "wipeThing", args); !isErr || len(exec.calls) != calls+1 {
		t.Fatalf("a failed run must not replay: %s", text)
	}
}

func TestRedactSQL(t *testing.T) {
	in := map[string]any{"body": map[string]any{"sql": "ALTER ROLE app PASSWORD 'hunter2'"}, "note": "plain"}
	raw, _ := json.Marshal(redact(in))
	if strings.Contains(string(raw), "hunter2") || !strings.Contains(string(raw), "ALTER ROLE app") {
		t.Fatalf("got %s", raw)
	}
	raw, _ = json.Marshal(redact(map[string]any{"sql": "ALTER ROLE app PASSWORD $$hunter2$$"}))
	if strings.Contains(string(raw), "hunter2") {
		t.Fatalf("got %s", raw)
	}
	kept, _ := json.Marshal(mask(in, maskLines, nil))
	if !strings.Contains(string(kept), "hunter2") {
		t.Fatalf("an approval shows the statement it approves: %s", kept)
	}
}

func TestWhoami(t *testing.T) {
	s, _, _ := newTestServer(t)
	p := &auth.Principal{Source: auth.SourceToken, Actor: "token:bot", TokenID: "t1", Scopes: []string{"things:read"}}
	text, isErr := call(t, s, p, "mcp_whoami", nil)
	if isErr || !strings.Contains(text, `"actor":"token:bot"`) || !strings.Contains(text, `"sudo":false`) {
		t.Fatalf("whoami: %s", text)
	}
	for _, confirm := range []bool{false, true} {
		if _, err := s.SetSettings(t.Context(), MCPSettings{Enabled: true, Confirm: confirm}); err != nil {
			t.Fatal(err)
		}
		text, isErr := call(t, s, p, "mcp_whoami", nil)
		if isErr || !strings.Contains(text, fmt.Sprintf(`"approval_required":%t`, confirm)) {
			t.Fatalf("whoami with confirm %t: %s", confirm, text)
		}
	}
}

func TestNodeArgument(t *testing.T) {
	s, exec, _ := newTestServer(t)
	p := &auth.Principal{Source: auth.SourceToken, Actor: "token:bot", TokenID: "t1", Scopes: []string{"*", auth.ScopeMCPDestructive}}
	if _, err := s.SetSettings(t.Context(), MCPSettings{Enabled: true, AuditArgs: true}); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"n1", "n2"} {
		if err := s.deps.Store.Q.InsertNode(t.Context(), db.InsertNodeParams{ID: n, Name: "node-" + n, CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	if text, isErr := call(t, s, p, "getThing", map[string]any{"id": "x", "node": "n1"}); isErr {
		t.Fatalf("read on a node: %s", text)
	}
	if got := exec.nodes[len(exec.nodes)-1]; got != "n1" {
		t.Fatalf("node %q", got)
	}
	args := map[string]any{"id": "x", "node": "n1", "body": map[string]any{"password": "p"}}
	text, _ := call(t, s, p, "wipeThing", args)
	id := planID(t, text)
	for _, n := range exec.nodes {
		if n != "n1" {
			t.Fatalf("plan lookups must go to the node: %v", exec.nodes)
		}
	}
	moved := map[string]any{"id": "x", "node": "n2", "plan_id": id, "body": map[string]any{"password": "p"}}
	if text, isErr := call(t, s, p, "wipeThing", moved); !isErr || !strings.Contains(text, "arguments changed") {
		t.Fatalf("plan moved to another node: %s", text)
	}
	if got := len(exec.writes()); got != 0 {
		t.Fatalf("writes %d", got)
	}
	args["plan_id"] = id
	if text, isErr := call(t, s, p, "wipeThing", args); isErr {
		t.Fatalf("apply: %s", text)
	}
	if got := exec.nodes[len(exec.nodes)-1]; got != "n1" {
		t.Fatalf("apply went to %q", got)
	}
	if text, isErr := call(t, s, p, "sudoThing", map[string]any{"id": "x", "node": "n1"}); !isErr || !strings.Contains(text, "unknown argument") {
		t.Fatalf("a controller-only tool takes node: %s", text)
	}
}

func TestRemotesAdvertiseNode(t *testing.T) {
	s, _, _ := newTestServer(t)
	p := &auth.Principal{Source: auth.SourceToken, Actor: "token:bot", TokenID: "t1", Scopes: []string{"*"}}
	node := func() bool {
		for _, x := range listTools(t, s, p).Tools {
			if x.Name == "getThing" {
				return strings.Contains(string(mustJSON(x.InputSchema)), `"node"`)
			}
		}
		t.Fatal("no getThing")
		return false
	}
	if node() {
		t.Fatal("a single server must not advertise node")
	}
	s.deps.Remotes = func(context.Context) bool { return true }
	if !node() {
		t.Fatal("node is not advertised")
	}
}

func TestIdempotencyKey(t *testing.T) {
	s, exec, _ := newTestServer(t)
	p := &auth.Principal{Source: auth.SourceToken, Actor: "token:bot", TokenID: "t1", Scopes: []string{"*"}}
	if text, isErr := call(t, s, p, "makeThing", map[string]any{"idempotency_key": "k1"}); isErr {
		t.Fatal(text)
	}
	if exec.keys[0] != "k1" {
		t.Fatalf("key %q", exec.keys[0])
	}
	if text, isErr := call(t, s, p, "wipeThing", map[string]any{"id": "x", "idempotency_key": "k1"}); !isErr || !strings.Contains(text, "unknown argument") {
		t.Fatalf("plans are already single use: %s", text)
	}
}

func TestOutputIsCutOpenly(t *testing.T) {
	s, exec, _ := newTestServer(t)
	p := &auth.Principal{Source: auth.SourceToken, Actor: "token:bot", TokenID: "t1", Scopes: []string{"*"}}
	var all []string
	for i := range 3000 {
		all = append(all, strings.Repeat("x", 40)+"-"+strconv.Itoa(i))
	}
	exec.reply = string(mustJSON(map[string]any{"items": all}))
	var seen []string
	offset := 0
	for range 100 {
		text, isErr := call(t, s, p, "listThings", map[string]any{"offset": offset})
		if isErr || len(text) > maxOutput {
			t.Fatalf("page at %d: %d bytes", offset, len(text))
		}
		var v struct {
			Items     []string `json:"items"`
			Truncated *struct {
				Total      int    `json:"total"`
				NextOffset int    `json:"next_offset"`
				Hint       string `json:"hint"`
			} `json:"truncated"`
		}
		if err := json.Unmarshal([]byte(text), &v); err != nil {
			t.Fatalf("page at %d is not JSON: %v", offset, err)
		}
		seen = append(seen, v.Items...)
		if v.Truncated == nil {
			break
		}
		if v.Truncated.Total != len(all) || !strings.Contains(v.Truncated.Hint, "offset=") {
			t.Fatalf("marker %+v", v.Truncated)
		}
		offset = v.Truncated.NextOffset
	}
	if !slices.Equal(seen, all) {
		t.Fatalf("paged %d of %d items", len(seen), len(all))
	}

	exec.reply = strings.Repeat("line\n", 40000) + "last"
	text, isErr := call(t, s, p, "listThings", nil)
	if isErr || len(text) > maxOutput+256 || !strings.HasPrefix(text, "[truncated") || !strings.HasSuffix(text, "last") {
		t.Fatalf("text cut: %d %q", len(text), text[:40])
	}

	exec.reply = string(mustJSON(map[string]any{"output": strings.Repeat("y", 90000) + "end", "exit_code": 0}))
	text, _ = call(t, s, p, "listThings", nil)
	var v map[string]any
	if err := json.Unmarshal([]byte(text), &v); err != nil || v["truncated"] == nil || !strings.HasSuffix(v["output"].(string), "end") {
		t.Fatalf("string cut: %d %v", len(text), err)
	}
}

func TestForeignOrigin(t *testing.T) {
	s, _, _ := newTestServer(t)
	h := s.HTTPHandler()
	send := func(origin string) int {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "https://panel.test/mcp", strings.NewReader(`{}`))
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if got := send("https://evil.test"); got != http.StatusForbidden {
		t.Fatalf("foreign origin: %d", got)
	}
	if got := send("https://panel.test"); got != http.StatusUnauthorized {
		t.Fatalf("same origin: %d", got)
	}
}

func TestPlanShortcutSequence(t *testing.T) {
	s, exec, _ := newTestServer(t)
	p := &auth.Principal{Source: auth.SourceToken, Actor: "token:bot", TokenID: "t1", Scopes: []string{"*", auth.ScopeMCPDestructive}}
	planOf := func(step string, args map[string]any) string {
		t.Helper()
		out, isErr := call(t, s, p, "wipeThing", args)
		var plan map[string]any
		if isErr || json.Unmarshal([]byte(out), &plan) != nil || plan["plan_id"] == nil || plan["preview"] == nil {
			t.Fatalf("%s: plan %s", step, out)
		}
		for _, k := range []string{"arguments", "method", "path"} {
			if _, ok := plan[k]; ok {
				t.Fatalf("%s: plan echoes %s: %s", step, k, out)
			}
		}
		if !strings.Contains(plan["next"].(string), plan["plan_id"].(string)) {
			t.Fatalf("%s: next %v", step, plan["next"])
		}
		return plan["plan_id"].(string)
	}
	wantWrites := func(step string, n int, body string) {
		t.Helper()
		w, last := exec.writes(), ""
		for i, c := range exec.calls {
			if !strings.HasPrefix(c, "GET ") && !strings.Contains(c, "dry_run=true") {
				last = exec.bodies[i]
			}
		}
		if len(w) != n || w[n-1] != "POST /things/a1/wipe" || last != body {
			t.Fatalf("%s: writes %v bodies %v", step, w, exec.bodies)
		}
	}

	dryID := planOf("dry run makes the plan", map[string]any{"id": "a1", "password": "x", "size": 3, "dry_run": true})
	if len(exec.writes()) != 0 {
		t.Fatalf("dry run wrote %v", exec.calls)
	}
	id := planOf("plan", map[string]any{"id": "a1", "password": "x", "size": 3})
	for _, pid := range []string{dryID, id} {
		if out, isErr := call(t, s, p, "wipeThing", map[string]any{"id": "a1", "password": "x", "size": 3, "dry_run": true, "plan_id": pid}); !isErr || !strings.Contains(out, "only plan_id") || len(exec.writes()) != 0 {
			t.Fatalf("dry run with plan_id %s %v", out, exec.calls)
		}
	}
	other := &auth.Principal{Source: auth.SourceToken, Actor: "token:other", TokenID: "t2", Scopes: []string{"*", auth.ScopeMCPDestructive}}
	if out, isErr := call(t, s, other, "wipeThing", map[string]any{"plan_id": id}); !isErr || !strings.Contains(out, "unknown") || len(exec.writes()) != 0 {
		t.Fatalf("foreign plan %s", out)
	}
	if out, isErr := call(t, s, p, "wipeThing", map[string]any{"plan_id": id}); isErr {
		t.Fatalf("apply by plan_id %s", out)
	}
	wantWrites("apply by plan_id", 1, `{"password":"x","size":3}`)
	if out, isErr := call(t, s, p, "wipeThing", map[string]any{"plan_id": id}); !isErr || !strings.Contains(out, "already applied") {
		t.Fatalf("replay %s", out)
	}

	id = planOf("wrapped body", map[string]any{"id": "a1", "body": map[string]any{"password": "y"}})
	if out, isErr := call(t, s, p, "wipeThing", map[string]any{"id": "a1", "body": map[string]any{"password": "y"}, "plan_id": id}); isErr {
		t.Fatalf("apply with identical arguments %s", out)
	}
	wantWrites("wrapped body", 2, `{"password":"y"}`)

	id = planOf("flat fields", map[string]any{"id": "a1", "password": "z"})
	if out, isErr := call(t, s, p, "wipeThing", map[string]any{"id": "a1", "password": "z", "dry_run": false, "plan_id": id}); isErr {
		t.Fatalf("apply with flat fields %s", out)
	}
	wantWrites("flat fields", 3, `{"password":"z"}`)

	id = planOf("changed", map[string]any{"id": "a1", "password": "w"})
	if out, isErr := call(t, s, p, "wipeThing", map[string]any{"id": "a1", "password": "v", "plan_id": id}); !isErr || !strings.Contains(out, "arguments changed") {
		t.Fatalf("changed arguments %s", out)
	}
	wantWrites("changed", 3, `{"password":"z"}`)

	reader := &auth.Principal{Source: auth.SourceToken, Actor: "token:ro", TokenID: "t3", Scopes: []string{"*"}}
	out, isErr := call(t, s, reader, "wipeThing", map[string]any{"id": "a1", "password": "q", "dry_run": true})
	if isErr || strings.Contains(out, "plan_id") || !strings.Contains(exec.calls[len(exec.calls)-1], "dry_run=true") {
		t.Fatalf("dry run without the destructive scope %s %v", out, exec.calls)
	}
	if out, isErr := call(t, s, reader, "wipeThing", map[string]any{"id": "a1", "password": "q"}); !isErr || !strings.Contains(out, "mcp:destructive") {
		t.Fatalf("apply without the destructive scope %s", out)
	}
	wantWrites("no scope", 3, `{"password":"z"}`)
}

func TestArgHints(t *testing.T) {
	s, exec, _ := newTestServer(t)
	p := fullPrincipal()
	for _, c := range []struct{ arg, want string }{
		{"uuid", `did you mean "id"?`},
		{"idd", `did you mean "id"?`},
		{"job_id", `did you mean "id"?`},
		{"zzzzzz", "allowed: id"},
	} {
		out, isErr := call(t, s, p, "getThing", map[string]any{c.arg: "a"})
		if !isErr || !strings.Contains(out, c.want) {
			t.Fatalf("%s: %s", c.arg, out)
		}
	}
	for _, arg := range []string{"zzzzzz", "plan_id"} {
		if out, _ := call(t, s, p, "getThing", map[string]any{arg: "a"}); strings.Contains(out, "did you mean") {
			t.Fatalf("%s got a suggestion: %s", arg, out)
		}
	}
	if out, _ := call(t, s, p, "wipeThing", map[string]any{"id": "a1", "size_id": 3}); !strings.Contains(out, `did you mean "size"?`) {
		t.Fatalf("size_id: %s", out)
	}
	exec.status = http.StatusUnprocessableEntity
	exec.reply = `{"status":422,"errors":[{"message":"expected uuid","location":"path.id","value":"x"}]}`
	out, isErr := call(t, s, p, "getThing", map[string]any{"id": "x"})
	if !isErr || !strings.Contains(out, `"hint":"id takes the id that listThings returns"`) {
		t.Fatalf("path hint: %s", out)
	}
	exec.reply = `{"status":422,"errors":[{"message":"expected object","location":"body.size","value":"x"}]}`
	out, _ = call(t, s, p, "getThing", map[string]any{"id": "x"})
	if !strings.Contains(out, "check the argument types with ingrest_search tool=getThing") {
		t.Fatalf("body hint: %s", out)
	}
}

func TestOlderNodeErrorsLoseSentValues(t *testing.T) {
	s, exec, _ := newTestServer(t)
	p := &auth.Principal{Source: auth.SourceToken, Actor: "token:bot", TokenID: "t1", Scopes: []string{"*", auth.ScopeMCPDestructive}}
	const secret = "MARK-3f9c-SECRET"
	body := map[string]any{"password": secret}
	sent := `{"title":"Unprocessable Entity","status":%d,"detail":"validation failed","errors":[{"message":"expected required property name to be present","location":"body","value":{"private_key":"` + secret + `"}},{"message":"expected length <= 3","location":"body.password","value":"` + secret + `"}]}`
	for _, c := range []struct {
		step   string
		status int
		reply  string
		want   []string
	}{
		{"validation", 422, fmt.Sprintf(sent, 422), []string{"expected length <= 3", "body.password", `"hint"`}},
		{"bad request", 400, fmt.Sprintf(sent, 400), []string{"expected length <= 3", "body.password"}},
		{"cut reply", 422, fmt.Sprintf(sent, 422)[:260], []string{"validation failed"}},
		{"nginx error", 422, `{"status":422,"code":"config_test_failed","detail":"rejected","errors":[{"message":"unknown directive","location":"body.text","value":"site.conf:12"}]}`, []string{"site.conf:12", "unknown directive"}},
	} {
		exec.status, exec.reply = c.status, c.reply
		for _, tool := range []string{"wipeThing", "getThing"} {
			args := map[string]any{"id": "a1"}
			if tool == "wipeThing" {
				args["body"] = body
			}
			out, isErr := call(t, s, p, tool, args)
			if !isErr || strings.Contains(out, secret) {
				t.Fatalf("%s %s: %s", c.step, tool, out)
			}
			for _, w := range c.want {
				if !strings.Contains(out, w) {
					t.Fatalf("%s %s lost %q: %s", c.step, tool, w, out)
				}
			}
		}
	}
}

func TestListsPageByDefault(t *testing.T) {
	s, exec, _ := newTestServer(t)
	p := fullPrincipal()
	for _, c := range []struct {
		n, size, offset, limit, want, next int
	}{
		{30, 0, 0, 0, 30, 0},
		{50, 0, 0, 0, 50, 0},
		{120, 0, 0, 0, 50, 50},
		{120, 0, 100, 0, 20, 0},
		{120, 0, 500, 0, 0, 0},
		{120, 0, 0, 70, 70, 70},
		{200, 2000, 0, 0, -1, -1},
		{200, 3000, 180, 0, -1, -1},
	} {
		items := make([]string, c.n)
		for i := range items {
			items[i] = strings.Repeat("x", c.size)
		}
		exec.reply = string(mustJSON(map[string]any{"items": items}))
		args := map[string]any{}
		if c.offset > 0 {
			args["offset"] = c.offset
		}
		if c.limit > 0 {
			args["limit"] = c.limit
		}
		text, _ := call(t, s, p, "listThings", args)
		type mark struct {
			Total      int `json:"total"`
			NextOffset int `json:"next_offset"`
		}
		var v struct {
			Items     []string `json:"items"`
			Truncated *mark    `json:"truncated"`
			Page      *mark    `json:"page"`
		}
		if json.Unmarshal([]byte(text), &v) != nil {
			t.Fatalf("%+v: %s", c, text)
		}
		if c.want >= 0 && (len(v.Items) != c.want || (c.next == 0) != (v.Truncated == nil) || v.Truncated != nil && v.Truncated.NextOffset != c.next) {
			t.Fatalf("%+v: %s", c, text)
		}
		if c.want < 0 && (v.Truncated == nil || v.Truncated.NextOffset != c.offset+len(v.Items) || len(v.Items) == 0) {
			t.Fatalf("%+v: %s", c, text)
		}
		paged := c.offset > 0 || c.n > max(c.limit, 50)
		if m := cmp.Or(v.Truncated, v.Page); paged && (m == nil || m.Total != c.n) || v.Truncated != nil && v.Page != nil {
			t.Fatalf("%+v: total lost: %s", c, text)
		}
	}
}

func TestPlanApplyFitsSchema(t *testing.T) {
	s, _, _ := newTestServer(t)
	for _, tl := range listTools(t, s, fullPrincipal()).Tools {
		schema := tl.InputSchema.(map[string]any)
		req, _ := schema["required"].([]any)
		switch {
		case tl.Name == "wipeThing" && (len(req) > 0 || !strings.Contains(tl.Description, "Required on the first call: id")):
			t.Fatalf("plan_id alone does not fit %v: %s", schema, tl.Description)
		case tl.Name == "getThing" && len(req) == 0:
			t.Fatalf("getThing lost its required args: %v", schema)
		}
	}
}

func TestDetailStaysOutOfPlans(t *testing.T) {
	s, _, _ := newTestServer(t)
	p := &auth.Principal{Source: auth.SourceToken, Actor: "token:bot", TokenID: "t1", Scopes: []string{"*", auth.ScopeMCPDestructive}}
	steps := []struct{ plan, apply map[string]any }{
		{map[string]any{"id": "a1", "detail": "full"}, map[string]any{"id": "a1"}},
		{map[string]any{"id": "a1", "detail": "full"}, map[string]any{}},
		{map[string]any{"id": "a1"}, map[string]any{"detail": "full"}},
		{map[string]any{"id": "a1"}, map[string]any{"id": "a1", "detail": "full"}},
	}
	for i, st := range steps {
		out, isErr := call(t, s, p, "wipeThing", st.plan)
		if isErr {
			t.Fatalf("step %d plan: %s", i, out)
		}
		st.apply["plan_id"] = planID(t, out)
		if out, isErr := call(t, s, p, "wipeThing", st.apply); isErr {
			t.Fatalf("step %d: a plan made with %v applied with %v: %s", i, st.plan, st.apply, out)
		}
	}
	if text, isErr := call(t, s, p, "mcp_whoami", map[string]any{"detail": "full"}); isErr {
		t.Fatalf("native tools take detail too: %s", text)
	}
}

func TestJobRepliesNameTheirNode(t *testing.T) {
	s, exec, _ := newTestServer(t)
	p := &auth.Principal{Source: auth.SourceToken, Actor: "token:bot", TokenID: "t1", Scopes: []string{"*", auth.ScopeMCPDestructive}}
	if err := s.deps.Store.Q.InsertNode(t.Context(), db.InsertNodeParams{ID: "n1", Name: "box", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	node := func(text string) any {
		t.Helper()
		var m map[string]any
		if json.Unmarshal([]byte(text), &m) != nil {
			t.Fatalf("not an object: %s", text)
		}
		return m["node"]
	}
	text, _ := call(t, s, p, "wipeThing", map[string]any{"id": "x", "node": "n1", "body": map[string]any{"password": "p"}})
	id := planID(t, text)
	exec.reply = `{"job_id":"j1","status":"queued"}`
	text, isErr := call(t, s, p, "wipeThing", map[string]any{"plan_id": id})
	if isErr || node(text) != "box" || !strings.Contains(text, `"job_id":"j1"`) {
		t.Fatalf("apply by plan_id on a node: %s", text)
	}
	steps := []struct {
		args  map[string]any
		reply string
		want  any
	}{
		{map[string]any{"node": "n1"}, `{"run_id":"r1"}`, "box"},
		{map[string]any{"node": "box"}, `{"job_id":"j2"}`, "box"},
		{map[string]any{}, `{"job_id":"j3"}`, nil},
		{map[string]any{"node": "n1"}, `{"job_id":"j4","node":"n9"}`, "n9"},
		{map[string]any{"node": "n1"}, `{"id":"t1"}`, nil},
	}
	for i, st := range steps {
		exec.reply = st.reply
		text, isErr := call(t, s, p, "makeThing", st.args)
		if isErr || node(text) != st.want {
			t.Fatalf("step %d: %s", i, text)
		}
	}
	narrow := &auth.Principal{Source: auth.SourceToken, Actor: "token:narrow", TokenID: "t2", Scopes: []string{"things:read", "things:write"}}
	exec.reply = `{"job_id":"j6"}`
	if text, isErr := call(t, s, narrow, "makeThing", map[string]any{"node": "n1"}); isErr || node(text) != "n1" {
		t.Fatalf("no nodes:read keeps the id: %s", text)
	}
	exec.reply = `[{"job_id":"j5"}]`
	if text, _ := call(t, s, p, "listThings", map[string]any{"node": "n1"}); strings.Contains(text, `"node"`) {
		t.Fatalf("list changed: %s", text)
	}
}
