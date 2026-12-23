package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func agentPrincipal(id string) *auth.Principal {
	return &auth.Principal{Source: auth.SourceToken, Actor: "token:" + id, TokenID: id, Scopes: []string{"*", auth.ScopeMCPDestructive, auth.ScopeSudo}}
}

func windowServer(t *testing.T) (*Server, *fakeExec, chan string) {
	t.Helper()
	s, exec, notes := newTestServer(t)
	api.Register(s.reg, api.Op{ID: "sudoIfThing", Method: http.MethodGet, Path: "/things/{id}/env", Tag: "T", Scope: "things:read", SudoIf: "raw is true", ReadOnly: true, Summary: "Env"}, func(context.Context, *struct {
		ID string `path:"id"`
	},
	) (*struct{}, error) {
		return nil, nil
	})
	api.Register(s.reg, api.Op{ID: "dropThing", Method: http.MethodDelete, Path: "/things/{id}", Tag: "T", Scope: "things:write", Sudo: true, Destructive: true, Summary: "Drop"}, func(context.Context, *struct {
		ID     string `path:"id"`
		DryRun bool   `query:"dry_run"`
	},
	) (*struct{}, error) {
		return nil, nil
	})
	setWindowMode(t, s)
	return s, exec, notes
}

func setWindowMode(t *testing.T, s *Server) {
	t.Helper()
	if _, err := s.SetSettings(t.Context(), MCPSettings{Enabled: true, Confirm: true, Window: true, AuditArgs: true}); err != nil {
		t.Fatal(err)
	}
}

func reply(t *testing.T, s *Server, p *auth.Principal, name string, args map[string]any) map[string]any {
	t.Helper()
	out, isErr := call(t, s, p, name, args)
	var v map[string]any
	if isErr || json.Unmarshal([]byte(out), &v) != nil {
		t.Fatalf("%s: %s", name, out)
	}
	return v
}

func refused(t *testing.T, s *Server, p *auth.Principal, name string, args map[string]any, want string) {
	t.Helper()
	if out, isErr := call(t, s, p, name, args); !isErr || !strings.Contains(out, want) {
		t.Fatalf("%s: want %q, got %s", name, want, out)
	}
}

func apiCode(err error) string {
	var e *api.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

func endWindow(t *testing.T, s *Server, id string) {
	t.Helper()
	if _, err := s.deps.Store.DB.ExecContext(t.Context(), "UPDATE mcp_windows SET expires_at = ? WHERE id = ?", store.Now().Add(-time.Second), id); err != nil {
		t.Fatal(err)
	}
}

func TestWindowOpensAccessForOneConnection(t *testing.T) {
	s, exec, notes := windowServer(t)
	ctx := t.Context()
	p, other := agentPrincipal("t1"), agentPrincipal("t2")

	refused(t, s, p, "sudoThing", map[string]any{"id": "a"}, accessTool)
	if who := reply(t, s, p, "mcp_whoami", nil); who["sudo"] != false || who["approval_required"] != true {
		t.Fatalf("rights outside a window %v", who)
	}
	if len(exec.calls) != 0 {
		t.Fatalf("a sudo read ran outside a window: %v", exec.calls)
	}
	reply(t, s, p, "getThing", map[string]any{"id": "a"})
	if slices.Contains(exec.scopes[0], auth.ScopeSudo) {
		t.Fatalf("a read outside a window keeps sudo: %v", exec.scopes[0])
	}

	plan := reply(t, s, p, "wipeThing", map[string]any{"id": "a1", "password": "x"})
	if plan["approval"] != StatusPend {
		t.Fatalf("plan %v", plan)
	}
	apply := map[string]any{"plan_id": plan["plan_id"]}
	refused(t, s, p, "wipeThing", apply, "waiting for approval")

	req := reply(t, s, p, accessTool, map[string]any{"reason": "move  the\nsite", "minutes": 30})
	again := reply(t, s, p, accessTool, map[string]any{"reason": "again"})
	if req["plan_id"] == nil || req["plan_id"] != again["plan_id"] {
		t.Fatalf("requests %v %v", req, again)
	}
	reqID, _ := req["plan_id"].(string)
	items, err := s.Approvals(ctx, StatusPend, 10)
	if err != nil || len(items) != 2 {
		t.Fatalf("approvals %+v %v", items, err)
	}
	i := slices.IndexFunc(items, func(a MCPApproval) bool { return a.Kind == approvalAccess })
	if i < 0 || items[i].Reason != "move the site" || items[i].Minutes != 30 || !items[i].Readable {
		t.Fatalf("access request %+v", items)
	}
	if _, err := s.Decide(ctx, reqID, true, "admin"); apiCode(err) != "access_request" {
		t.Fatalf("an access request was approved as a call: %v", err)
	}
	if n := len(notes); n > 1 {
		t.Fatalf("%d notices for one waiting connection", n)
	}

	win, err := s.OpenWindow(ctx, reqID, 60, "admin")
	if err != nil || win.Actor != p.Actor || win.OpenedBy != "admin" || win.ExpiresAt.Sub(win.OpenedAt) != time.Hour {
		t.Fatalf("window %+v %v", win, err)
	}
	if _, err := s.OpenWindow(ctx, reqID, 60, "admin"); apiCode(err) != "approval_decided" {
		t.Fatalf("one request opened two windows: %v", err)
	}
	if st := reply(t, s, p, "mcp_get_plan", map[string]any{"plan_id": reqID}); st["status"] != statusOK || st["window_until"] == nil {
		t.Fatalf("request state %v", st)
	}
	granted, err := s.Approvals(ctx, "", 10)
	if err != nil || !slices.ContainsFunc(granted, func(a MCPApproval) bool {
		return a.ID == reqID && a.Status == statusOK && a.DecidedBy == "admin"
	}) {
		t.Fatalf("granted request %+v %v", granted, err)
	}
	reply(t, s, p, "wipeThing", apply)
	last := exec.extra[len(exec.extra)-1]
	if last["access_window"] != win.ID || last["window_opened_by"] != "admin" {
		t.Fatalf("audit %v", last)
	}
	reply(t, s, p, "sudoThing", map[string]any{"id": "a"})
	if !slices.Contains(exec.scopes[len(exec.scopes)-1], auth.ScopeSudo) {
		t.Fatal("a window does not give sudo back")
	}
	if who := reply(t, s, p, "mcp_whoami", nil); who["sudo"] != true || who["approval_required"] != false {
		t.Fatalf("rights inside a window %v", who)
	}
	if fresh := reply(t, s, p, "wipeThing", map[string]any{"id": "a2"}); fresh["approval"] != nil {
		t.Fatalf("a plan inside the window waits: %v", fresh)
	}
	if st := reply(t, s, p, accessTool, map[string]any{"reason": "more"}); st["status"] != "open" {
		t.Fatalf("second request %v", st)
	}

	refused(t, s, other, "sudoThing", map[string]any{"id": "a"}, accessTool)
	if o := reply(t, s, other, "wipeThing", map[string]any{"id": "a3"}); o["approval"] != StatusPend {
		t.Fatalf("a window opened for another connection: %v", o)
	}
}

func TestWindowEnds(t *testing.T) {
	for _, how := range []string{"expired", "closed", "mode off and on"} {
		t.Run(how, func(t *testing.T) {
			s, exec, _ := windowServer(t)
			ctx := t.Context()
			p := agentPrincipal("t1")
			waiting := reply(t, s, p, "wipeThing", map[string]any{"id": "a0"})
			req := reply(t, s, p, accessTool, map[string]any{"reason": "work"})
			reqID, _ := req["plan_id"].(string)
			win, err := s.OpenWindow(ctx, reqID, 5, "admin")
			if err != nil {
				t.Fatal(err)
			}
			made := reply(t, s, p, "wipeThing", map[string]any{"id": "a1"})
			switch how {
			case "expired":
				endWindow(t, s, win.ID)
			case "closed":
				if _, err := s.CloseWindow(ctx, win.ID); err != nil {
					t.Fatal(err)
				}
			default:
				if _, err := s.SetSettings(ctx, MCPSettings{Enabled: true}); err != nil {
					t.Fatal(err)
				}
				setWindowMode(t, s)
			}
			before := len(exec.writes())
			refused(t, s, p, "sudoThing", map[string]any{"id": "a"}, accessTool)
			for _, plan := range []map[string]any{waiting, made} {
				refused(t, s, p, "wipeThing", map[string]any{"plan_id": plan["plan_id"]}, "now required")
			}
			if len(exec.writes()) != before {
				t.Fatalf("a plan ran after the window: %v", exec.writes())
			}
			if again := reply(t, s, p, "wipeThing", map[string]any{"id": "a1"}); again["approval"] != StatusPend {
				t.Fatalf("plan after the window %v", again)
			}
			if _, err := s.SetWindow(ctx, win.ID, 60); err == nil {
				t.Fatal("an ended window came back")
			}
			if list, err := s.Windows(ctx); err != nil || len(list) != 0 {
				t.Fatalf("windows %v %v", list, err)
			}
			if st := reply(t, s, p, "mcp_get_plan", map[string]any{"plan_id": reqID}); st["window"] != "ended" {
				t.Fatalf("request state %v", st)
			}
		})
	}
}

func TestWindowSingleApprovalStaysSingle(t *testing.T) {
	s, exec, _ := windowServer(t)
	p := agentPrincipal("t1")
	exec.reply = `{"current":{"password":"hunter2"}}`
	plan := reply(t, s, p, "dropThing", map[string]any{"id": "a1"})
	if raw, _ := json.Marshal(plan); strings.Contains(string(raw), "hunter2") {
		t.Fatalf("the preview of a sudo call reached the agent: %s", raw)
	}
	id, _ := plan["plan_id"].(string)
	items, err := s.Approvals(t.Context(), StatusPend, 10)
	if err != nil || len(items) != 1 || items[0].Preview == "" || items[0].Kind != approvalCall {
		t.Fatalf("approvals %+v %v", items, err)
	}
	if _, err := s.Decide(t.Context(), id, true, "admin"); err != nil {
		t.Fatal(err)
	}
	reply(t, s, p, "dropThing", map[string]any{"plan_id": id})
	if !slices.Contains(exec.scopes[len(exec.scopes)-1], auth.ScopeSudo) || len(exec.writes()) != 1 {
		t.Fatalf("approved call ran without its rights: %v", exec.calls)
	}
	refused(t, s, p, "sudoThing", map[string]any{"id": "a"}, accessTool)
	if next := reply(t, s, p, "dropThing", map[string]any{"id": "a2"}); next["approval"] != StatusPend {
		t.Fatalf("one approval opened more: %v", next)
	}
	refused(t, s, p, "dropThing", map[string]any{"id": "a1", "dry_run": true}, accessTool)
}

func TestWindowHintOnConditionalSudo(t *testing.T) {
	s, exec, _ := windowServer(t)
	p := agentPrincipal("t1")
	exec.status, exec.reply = http.StatusForbidden, `{"status":403,"detail":"needs sudo"}`
	refused(t, s, p, "sudoIfThing", map[string]any{"id": "a"}, accessTool)
	p.Scopes = []string{"*", auth.ScopeMCPDestructive}
	if out, _ := call(t, s, p, "sudoIfThing", map[string]any{"id": "a"}); strings.Contains(out, accessTool) {
		t.Fatalf("a window is offered for a right the token lacks: %s", out)
	}
}

func TestWindowRequestInput(t *testing.T) {
	s, _, _ := windowServer(t)
	p := agentPrincipal("t1")
	for _, args := range []map[string]any{
		{"reason": " \n"},
		{"reason": strings.Repeat("x", maxReason+1)},
		{"reason": "ok", "minutes": 0},
		{"reason": "ok", "minutes": maxWindow + 1},
		{"reason": "ok", "minutes": 10.5},
		{"reason": "ok", "minutes": "60"},
	} {
		if out, isErr := call(t, s, p, accessTool, args); !isErr {
			t.Errorf("%v: %s", args, out)
		}
	}
	narrow := &auth.Principal{Source: auth.SourceToken, Actor: "token:ro", TokenID: "ro", Scopes: []string{"*:read"}}
	if st := reply(t, s, narrow, accessTool, map[string]any{"reason": "x"}); st["status"] != "not_needed" {
		t.Fatalf("narrow token %v", st)
	}
}

func TestWindowToolListing(t *testing.T) {
	s, _, _ := windowServer(t)
	p := agentPrincipal("t1")
	set := s.Settings(t.Context())
	if !s.serves(accessTool, p, set, Conn{}) || !s.serves("sudoThing", p, set, Conn{}) {
		t.Fatal("tools that need a window are hidden")
	}
	narrow := &auth.Principal{Source: auth.SourceToken, Actor: "token:ro", TokenID: "ro", Scopes: []string{"*:read"}}
	if s.serves(accessTool, narrow, set, Conn{}) {
		t.Fatal("offered to a connection it cannot help")
	}
	for _, off := range []MCPSettings{{Enabled: true}, {Enabled: true, Confirm: true}} {
		if s.serves(accessTool, p, off, Conn{}) {
			t.Fatalf("offered with %+v", off)
		}
	}
	if got := (MCPSettings{Window: true}).normalize(); got.Window {
		t.Fatal("a window without confirm")
	}
}

func TestWindowResource(t *testing.T) {
	s, exec, _ := windowServer(t)
	ctx := t.Context()
	p := agentPrincipal("t1")
	read := func(name string) error {
		i := slices.IndexFunc(s.allTools(), func(x *tool) bool { return x.def.Name == name })
		tl := s.allTools()[i]
		_, err := s.readResource(tl, p)(ctx, &mcp.ReadResourceRequest{Params: &mcp.ReadResourceParams{URI: resourcePrefix + strings.ReplaceAll(tl.op.Path, "{id}", "a")}})
		return err
	}
	if err := read("sudoThing"); err == nil || !strings.Contains(err.Error(), accessTool) || len(exec.calls) != 0 {
		t.Fatalf("resource outside a window: %v %v", err, exec.calls)
	}
	if err := read("getThing"); err != nil || slices.Contains(exec.scopes[0], auth.ScopeSudo) {
		t.Fatalf("resource scopes %v %v", exec.scopes, err)
	}
	if err := s.deps.Store.Q.SaveMCPWindow(ctx, db.SaveMCPWindowParams{ID: "w", Owner: principalKey(p), Actor: p.Actor, OpenedBy: "admin", OpenedAt: store.Now(), ExpiresAt: store.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := read("sudoThing"); err != nil {
		t.Fatal(err)
	}
}

func TestGetPlanWaits(t *testing.T) {
	s, _, _ := windowServer(t)
	planPoll = 5 * time.Millisecond
	t.Cleanup(func() { planPoll = time.Second })
	p := agentPrincipal("t1")
	id, _ := reply(t, s, p, accessTool, map[string]any{"reason": "work"})["plan_id"].(string)
	opened := make(chan error, 1)
	go func() {
		time.Sleep(50 * time.Millisecond)
		_, err := s.OpenWindow(context.WithoutCancel(t.Context()), id, 60, "admin")
		opened <- err
	}()
	st := reply(t, s, p, "mcp_get_plan", map[string]any{"plan_id": id, "timeout_s": 30})
	if err := <-opened; err != nil || st["status"] != statusOK {
		t.Fatalf("state %v %v", st, err)
	}
}

func TestWindowUnreadableSettingsKeepSudoClosed(t *testing.T) {
	s, exec, _ := windowServer(t)
	p := agentPrincipal("t1")
	if err := s.deps.Store.Q.SetSetting(t.Context(), db.SetSettingParams{Key: settingsKey, Value: "{", UpdatedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	s.settings = nil
	refused(t, s, p, "sudoThing", map[string]any{"id": "a"}, "sudo are refused")
	if len(exec.calls) != 0 {
		t.Fatalf("a sudo read ran without readable settings: %v", exec.calls)
	}
	reply(t, s, p, "sudoIfThing", map[string]any{"id": "a"})
	if slices.Contains(exec.scopes[0], auth.ScopeSudo) {
		t.Fatalf("a call without readable settings keeps sudo: %v", exec.scopes[0])
	}
}

func TestWindowReplyKeepsWhatThePreviewHeldBack(t *testing.T) {
	for _, how := range []string{"approved once", "window"} {
		t.Run(how, func(t *testing.T) {
			s, exec, _ := windowServer(t)
			p := agentPrincipal("t1")
			exec.reply = `{"backup":"b-7","removed":3}`
			plan := reply(t, s, p, "dropThing", map[string]any{"id": "a1"})
			id, _ := plan["plan_id"].(string)
			var err error
			if how == "window" {
				_, err = s.OpenWindow(t.Context(), id, 60, "admin")
			} else {
				_, err = s.Decide(t.Context(), id, true, "admin")
			}
			if err != nil {
				t.Fatal(err)
			}
			if out := reply(t, s, p, "dropThing", map[string]any{"plan_id": id}); out["backup"] != "b-7" || out[samePreview] != nil {
				t.Fatalf("the reply lost fields the agent never saw: %v", out)
			}
		})
	}
}

func TestWindowOpenedDuringTheDryRun(t *testing.T) {
	s, exec, _ := windowServer(t)
	p := agentPrincipal("t1")
	req := reply(t, s, p, accessTool, map[string]any{"reason": "work"})
	reqID, _ := req["plan_id"].(string)
	exec.hook = func() {
		exec.hook = nil
		if _, err := s.OpenWindow(t.Context(), reqID, 60, "admin"); err != nil {
			t.Error(err)
		}
	}
	plan := reply(t, s, p, "wipeThing", map[string]any{"id": "a1"})
	if plan["approval"] != nil {
		t.Fatalf("the plan waits although the window is open: %v", plan)
	}
	reply(t, s, p, "wipeThing", map[string]any{"plan_id": plan["plan_id"]})
	if len(exec.writes()) != 1 {
		t.Fatalf("calls %v", exec.calls)
	}
}

func TestWindowIsNotSavedOnceTheModeIsOff(t *testing.T) {
	s, _, _ := windowServer(t)
	ctx := t.Context()
	p := agentPrincipal("t1")
	req := reply(t, s, p, accessTool, map[string]any{"reason": "work"})
	reqID, _ := req["plan_id"].(string)
	stale, err := s.load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetSettings(ctx, MCPSettings{Enabled: true, Confirm: true}); err != nil {
		t.Fatal(err)
	}
	s.settings = &stale
	if _, err := s.OpenWindow(ctx, reqID, 60, "admin"); apiCode(err) != "windows_off" {
		t.Fatalf("a window opened after the mode was turned off: %v", err)
	}
	setWindowMode(t, s)
	if list, err := s.Windows(ctx); err != nil || len(list) != 0 {
		t.Fatalf("windows %v %v", list, err)
	}
}

func TestPendingApprovalsComeFirst(t *testing.T) {
	s, _, _ := windowServer(t)
	ctx := t.Context()
	waiting := reply(t, s, agentPrincipal("t2"), accessTool, map[string]any{"reason": "wait"})
	if _, err := s.deps.Store.DB.ExecContext(ctx, "UPDATE mcp_plans SET created_at = ?", store.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	p := agentPrincipal("t1")
	req := reply(t, s, p, accessTool, map[string]any{"reason": "work"})
	reqID, _ := req["plan_id"].(string)
	if _, err := s.OpenWindow(ctx, reqID, 60, "admin"); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		plan := reply(t, s, p, "wipeThing", map[string]any{"id": "a1"})
		reply(t, s, p, "wipeThing", map[string]any{"plan_id": plan["plan_id"]})
	}
	items, err := s.Approvals(ctx, "", 2)
	if err != nil || len(items) != 2 || items[0].ID != waiting["plan_id"] {
		t.Fatalf("a waiting request fell out of the list: %+v %v", items, err)
	}
}

func TestSettingsChangeIsNotOverwrittenByASlowRead(t *testing.T) {
	s, _, _ := newTestServer(t)
	ctx := t.Context()
	for i := range 300 {
		want := i%2 == 0
		s.mu.Lock()
		s.settings = nil
		s.mu.Unlock()
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() { _, _ = s.load(ctx) })
		}
		_, err := s.SetSettings(ctx, MCPSettings{Enabled: true, Confirm: want, ReadOnly: want})
		wg.Wait()
		if err != nil {
			t.Fatal(err)
		}
		if got, err := s.load(ctx); err != nil || got.Confirm != want || got.ReadOnly != want {
			t.Fatalf("round %d: saved confirm=%v, calls see %+v %v", i, want, got, err)
		}
	}
}
