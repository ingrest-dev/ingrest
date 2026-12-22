package mcpserver

import (
	"context"
	"errors"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func nativeTool(name, summary, desc string, props map[string]any, required []string, run func(ctx context.Context, p *auth.Principal, args map[string]any) (any, error)) *tool {
	closed := false
	t := &tool{op: &api.Op{ID: name, Summary: summary, Description: desc, Tag: "MCP", ReadOnly: true, Idempotent: true}, known: map[string]bool{}, domain: "mcp"}
	for k := range props {
		t.known[k] = true
	}
	t.known[detailArg] = true
	t.props = props
	schema := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		schema["required"] = required
	}
	t.schema = schema
	t.def = &mcp.Tool{
		Name: name, Title: summary, Description: summary + "\n\n" + desc, InputSchema: schema,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, DestructiveHint: &closed, OpenWorldHint: &closed},
	}
	t.native = func(ctx context.Context, p *auth.Principal, args map[string]any) *mcp.CallToolResult {
		out, err := run(ctx, p, args)
		if err != nil {
			return errorResult(err.Error())
		}
		raw, err := marshal(out)
		if err != nil {
			return errorResult(err.Error())
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}}
	}
	return t
}

func (s *Server) nativeTools() []*tool {
	return []*tool{
		nativeTool("mcp_whoami", "Rights of this connection", "Actor, scopes and the MCP switches that decide what the connection may do.",
			map[string]any{}, nil, s.whoami),
		nativeTool(accessTool, "Ask for an access window", "A person opens the window in the Ingrest panel. Until it ends, destructive plans of this connection need no approval and tools that need sudo answer. Ask once at the start of the work, then wait with mcp_get_plan (plan_id and timeout_s).",
			map[string]any{
				"reason":  map[string]any{"type": "string", "minLength": 1, "maxLength": maxReason, "description": "What the access is for; the person who decides reads it"},
				"minutes": map[string]any{"type": "integer", "minimum": minWindow, "maximum": maxWindow, "description": "Length of the window, 60 by default; the person can choose another"},
			},
			[]string{"reason"}, s.requestAccess),
		nativeTool("mcp_get_plan", "State of a destructive plan", "Only plans and access requests made by this connection. Apply an approved plan by calling its tool again with the same arguments and plan_id (in the compact profile: ingrest_destroy with the same tool, and plan_id inside arguments).",
			map[string]any{
				planIDArg:   map[string]any{"type": "string", "description": "From the first call of a destructive tool or from mcp_request_access"},
				"timeout_s": map[string]any{"type": "integer", "minimum": 0, "maximum": maxPlanWait, "description": "Wait up to this many seconds while a person decides"},
			},
			[]string{planIDArg}, s.getPlan),
	}
}

func (s *Server) whoami(ctx context.Context, p *auth.Principal, _ map[string]any) (any, error) {
	set, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	c := connFrom(ctx)
	toolsets := c.Toolsets
	if toolsets == nil {
		toolsets = []string{}
	}
	out := map[string]any{
		"profile":           c.Profile,
		"toolsets":          toolsets,
		"actor":             p.Actor,
		"scopes":            p.Scopes,
		"sudo":              p.Elevated(time.Now()),
		"destructive":       p.Allows(auth.ScopeMCPDestructive),
		"read_only":         set.ReadOnly,
		"approval_required": set.Confirm,
	}
	if set.Window && gains(p) {
		g := s.gate(ctx, set, p)
		window := map[string]any{"open": g.open != nil}
		if g.open != nil {
			window["until"] = g.open.ExpiresAt
		} else {
			window["next"] = accessHint(ctx)
		}
		out["access_window"], out["approval_required"] = window, g.confirm
		out["sudo"] = p.Elevated(time.Now()) && !g.closed()
	}
	return out, nil
}

func (s *Server) getPlan(ctx context.Context, p *auth.Principal, args map[string]any) (any, error) {
	id, _ := args[planIDArg].(string)
	wait, err := wholeArg(args, "timeout_s", 0, 0, maxPlanWait)
	if err != nil {
		return nil, err
	}
	end := time.Now().Add(time.Duration(wait) * time.Second)
	for {
		row, err := s.deps.Store.Q.GetMCPPlan(ctx, id)
		if err != nil || row.Owner != principalKey(p) {
			return nil, errors.New("plan_id is unknown")
		}
		if row.Status == StatusPend && store.Now().Before(row.ExpiresAt) && time.Now().Before(end) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(planPoll):
				continue
			}
		}
		return s.planState(ctx, p, row), nil
	}
}

func (s *Server) planState(ctx context.Context, p *auth.Principal, row db.McpPlan) map[string]any {
	status := row.Status
	if status != statusDone && status != statusNo && !store.Now().Before(row.ExpiresAt) {
		status = "expired"
	}
	out := map[string]any{
		"plan_id": row.ID, "tool": row.Tool, "status": status, "expires_at": row.ExpiresAt, "decided_by": row.DecidedBy,
	}
	if row.Tool != accessTool {
		out["target"], out["result"] = row.Target, row.Result
		return out
	}
	if status == statusDone {
		out["status"] = statusOK
		delete(out, "expires_at")
		if w := s.gate(ctx, s.Settings(ctx), p).open; w != nil {
			out["window_until"] = w.ExpiresAt
		} else {
			out["window"] = "ended"
		}
	}
	return out
}
