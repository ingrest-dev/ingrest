package mcpserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	accessTool     = "mcp_request_access"
	approvalCall   = "call"
	approvalAccess = "access"

	minWindow   = 5
	defWindow   = 60
	maxWindow   = 12 * 60
	maxReason   = 300
	maxPlanWait = 55

	windowGuide = "Destructive tools and tools that need sudo work freely only in an access window that a person opens in the panel. If the work needs them, call " + accessTool + " once at the start with a reason, then wait with mcp_get_plan until it is approved."
)

var planPoll = time.Second

type MCPWindow struct {
	ID        string    `json:"id"`
	Actor     string    `json:"actor" doc:"Connection the window belongs to"`
	OpenedBy  string    `json:"opened_by"`
	OpenedAt  time.Time `json:"opened_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

type gate struct {
	confirm bool
	window  bool
	open    *db.McpWindow
}

func (g gate) closed() bool { return g.window && g.open == nil }

func (s *Server) gate(ctx context.Context, set MCPSettings, p *auth.Principal) gate {
	g := gate{confirm: set.Confirm, window: set.Confirm && set.Window}
	if !g.window || s.deps.Store == nil {
		return g
	}
	row, err := s.deps.Store.Q.GetMCPWindow(ctx, db.GetMCPWindowParams{Owner: principalKey(p), ExpiresAt: store.Now()})
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			slog.Warn("mcp window", "err", err)
		}
		return g
	}
	g.confirm, g.open = false, &row
	return g
}

func gains(p *auth.Principal) bool {
	return p.Allows(auth.ScopeSudo) || p.Allows(auth.ScopeMCPDestructive)
}

func needsSudo(t *tool) bool { return t.op.Sudo || t.op.SudoIf != "" }

func previewHeld(t *tool, pl *db.McpPlan, g gate) bool {
	return needsSudo(t) && (g.window || pl.DecidedBy != "")
}

func withoutSudo(scopes []string) []string {
	return slices.DeleteFunc(slices.Clone(scopes), func(s string) bool { return s == auth.ScopeSudo })
}

func accessHint(ctx context.Context) string {
	how := "call " + accessTool + " with a reason"
	if connFrom(ctx).compact() {
		how = fmt.Sprintf("call %s%s with tool=%q and a reason inside arguments", metaPrefix, KindRead, accessTool)
	}
	return "it works only in an access window that a person opens in the panel; " + how + ", then wait with mcp_get_plan"
}

func addHint(out []byte, hint string) []byte {
	var doc map[string]any
	if json.Unmarshal(out, &doc) != nil || doc == nil {
		return out
	}
	doc["hint"] = hint
	raw, err := marshal(doc)
	if err != nil {
		return out
	}
	return raw
}

func wholeArg(args map[string]any, name string, def, low, high int) (int, error) {
	v, ok := args[name]
	if !ok {
		return def, nil
	}
	var f float64
	switch x := v.(type) {
	case json.Number:
		n, err := x.Float64()
		if err != nil {
			return 0, fmt.Errorf("%s must be a whole number", name)
		}
		f = n
	case float64:
		f = x
	default:
		return 0, fmt.Errorf("%s must be a whole number", name)
	}
	if f != math.Trunc(f) || f < float64(low) || f > float64(high) {
		return 0, fmt.Errorf("%s must be a whole number from %d to %d", name, low, high)
	}
	return int(f), nil
}

func (s *Server) nodeLabels(ctx context.Context) map[string]string {
	rows, err := s.deps.Store.Q.ListNodes(ctx)
	if err != nil {
		return nil
	}
	out := make(map[string]string, len(rows))
	for _, r := range rows {
		out[r.ID] = r.Name
	}
	return out
}

func (s *Server) planNode(ctx context.Context, canonical string) string {
	var args map[string]any
	if json.Unmarshal([]byte(canonical), &args) != nil || argNode(args) == "" {
		return ""
	}
	return s.nodeName(ctx, argNode(args))
}

func (s *Server) requestAccess(ctx context.Context, p *auth.Principal, args map[string]any) (any, error) {
	raw, _ := args["reason"].(string)
	reason := strings.Join(strings.Fields(raw), " ")
	if reason == "" || len([]rune(reason)) > maxReason {
		return nil, fmt.Errorf("reason must be a text of 1 to %d characters", maxReason)
	}
	minutes, err := wholeArg(args, "minutes", defWindow, minWindow, maxWindow)
	if err != nil {
		return nil, err
	}
	set, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	if !set.Window || !gains(p) {
		return map[string]any{"status": "not_needed", "next": "This connection has nothing an access window would unlock; mcp_whoami shows its rights."}, nil
	}
	s.planMu.Lock()
	defer s.planMu.Unlock()
	if g := s.gate(ctx, set, p); g.open != nil {
		return map[string]any{"status": "open", "window_until": g.open.ExpiresAt}, nil
	}
	now := store.Now()
	owner := principalKey(p)
	next := "A person decides in the Ingrest panel (API & MCP, approvals). Wait with mcp_get_plan, plan_id and timeout_s up to 55; when its status is approved, go on with the work."
	pending, err := s.deps.Store.Q.GetPendingMCPPlanByTool(ctx, db.GetPendingMCPPlanByToolParams{Owner: owner, Tool: accessTool, ExpiresAt: now})
	if err == nil {
		return map[string]any{"plan_id": pending.ID, "status": StatusPend, "expires_at": pending.ExpiresAt, "next": next}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	waiting, err := s.deps.Store.Q.CountPendingMCPPlans(ctx, db.CountPendingMCPPlansParams{Owner: owner, ExpiresAt: now})
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(map[string]any{"reason": reason, "minutes": minutes})
	if err != nil {
		return nil, err
	}
	sealed, err := s.deps.Box.Seal(body, planContext)
	if err != nil {
		return nil, err
	}
	id := uuid.Must(uuid.NewV7()).String()
	expires := now.Add(approvalTTL)
	if err := s.deps.Store.Q.CreateMCPPlan(ctx, db.CreateMCPPlanParams{
		ID: id, Tool: accessTool, Summary: "Access window", Owner: owner, Actor: p.Actor,
		Args: sealed, ArgsHash: argsHash(string(body)), Status: StatusPend, CreatedAt: now, ExpiresAt: expires,
	}); err != nil {
		return nil, err
	}
	if s.deps.Audit != nil {
		s.deps.Audit.Record(ctx, audit.Entry{
			Source: string(p.Source), Actor: p.Actor, IP: p.IP.String(), Operation: "mcpAccessRequested", Target: id, Status: http.StatusOK,
			Details: map[string]any{"reason": audit.MaskURL(reason), "minutes": minutes},
		})
	}
	s.changed("mcpApprovalRequested", id)
	if s.deps.Notify != nil && waiting == 0 {
		go s.deps.Notify(context.WithoutCancel(ctx), id, fmt.Sprintf("access for %d min: %s", minutes, reason), p.Actor)
	}
	return map[string]any{"plan_id": id, "status": StatusPend, "expires_at": expires, "next": next}, nil
}

func windowView(w db.McpWindow) *MCPWindow {
	return &MCPWindow{ID: w.ID, Actor: w.Actor, OpenedBy: w.OpenedBy, OpenedAt: w.OpenedAt, ExpiresAt: w.ExpiresAt}
}

func (s *Server) Windows(ctx context.Context) ([]MCPWindow, error) {
	rows, err := s.deps.Store.Q.ListMCPWindows(ctx, store.Now())
	if err != nil {
		return nil, err
	}
	out := make([]MCPWindow, 0, len(rows))
	for _, r := range rows {
		out = append(out, *windowView(r))
	}
	return out, nil
}

func (s *Server) OpenWindow(ctx context.Context, approval string, minutes int, actor string) (*MCPWindow, error) {
	s.planMu.Lock()
	defer s.planMu.Unlock()
	now := store.Now()
	win := db.McpWindow{ID: uuid.Must(uuid.NewV7()).String(), OpenedBy: actor, OpenedAt: now, ExpiresAt: now.Add(time.Duration(minutes) * time.Minute)}
	err := s.deps.Store.Tx(ctx, func(q *db.Queries) error {
		set := DefaultSettings()
		if _, err := store.LoadJSON(ctx, q, settingsKey, &set); err != nil {
			return err
		}
		if !set.normalize().Window {
			return api.Conflict("windows_off", "access windows are turned off in the MCP settings")
		}
		row, err := q.GetMCPPlan(ctx, approval)
		if errors.Is(err, sql.ErrNoRows) || err == nil && row.Status == statusPlan {
			return api.NotFound()
		}
		if err != nil {
			return err
		}
		if row.Status != StatusPend || !now.Before(row.ExpiresAt) {
			return api.Conflict("approval_decided", "this request is no longer pending")
		}
		win.Owner, win.Actor = row.Owner, row.Actor
		if err := q.SaveMCPWindow(ctx, db.SaveMCPWindowParams(win)); err != nil {
			return err
		}
		if _, err := q.GrantMCPAccessRequests(ctx, db.GrantMCPAccessRequestsParams{
			DecidedAt: store.NullTime(now), DecidedBy: actor, Owner: row.Owner, Tool: accessTool, Now: now,
		}); err != nil {
			return err
		}
		_, err = q.ReleasePendingMCPPlans(ctx, db.ReleasePendingMCPPlansParams{Until: now.Add(approvedTTL), Owner: row.Owner, Now: now})
		return err
	})
	if err != nil {
		return nil, err
	}
	s.changed("mcpWindowOpened", win.ID)
	return windowView(win), nil
}

func (s *Server) SetWindow(ctx context.Context, id string, minutes int) (*MCPWindow, error) {
	now := store.Now()
	row, err := s.deps.Store.Q.SetMCPWindowEnd(ctx, db.SetMCPWindowEndParams{ExpiresAt: now.Add(time.Duration(minutes) * time.Minute), ID: id, Now: now})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, api.NotFound()
	}
	if err != nil {
		return nil, err
	}
	s.changed("mcpWindowChanged", id)
	return windowView(row), nil
}

func (s *Server) CloseWindow(ctx context.Context, id string) (*MCPWindow, error) {
	row, err := s.deps.Store.Q.DeleteMCPWindow(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, api.NotFound()
	}
	if err != nil {
		return nil, err
	}
	s.changed("mcpWindowClosed", id)
	return windowView(row), nil
}
