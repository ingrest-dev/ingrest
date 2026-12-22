package mcpserver

import (
	"context"
	"errors"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/store"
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
		nativeTool("mcp_get_plan", "State of a destructive plan", "Only plans made by this connection. Apply an approved plan by calling its tool again with the same arguments and plan_id (in the compact profile: ingrest_destroy with the same tool, and plan_id inside arguments).",
			map[string]any{planIDArg: map[string]any{"type": "string", "description": "From the first call of a destructive tool"}},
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
	return map[string]any{
		"profile":           c.Profile,
		"toolsets":          toolsets,
		"actor":             p.Actor,
		"scopes":            p.Scopes,
		"sudo":              p.Elevated(time.Now()),
		"destructive":       p.Allows(auth.ScopeMCPDestructive),
		"read_only":         set.ReadOnly,
		"approval_required": set.Confirm,
	}, nil
}

func (s *Server) getPlan(ctx context.Context, p *auth.Principal, args map[string]any) (any, error) {
	id, _ := args[planIDArg].(string)
	row, err := s.deps.Store.Q.GetMCPPlan(ctx, id)
	if err != nil || row.Owner != principalKey(p) {
		return nil, errors.New("plan_id is unknown")
	}
	status := row.Status
	if status != statusDone && status != statusNo && !store.Now().Before(row.ExpiresAt) {
		status = "expired"
	}
	return map[string]any{
		"plan_id": row.ID, "tool": row.Tool, "target": row.Target, "status": status,
		"expires_at": row.ExpiresAt, "decided_by": row.DecidedBy, "result": row.Result,
	}, nil
}
