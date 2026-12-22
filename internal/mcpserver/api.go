package mcpserver

import (
	"context"
	"net/http"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
)

const tag = "MCP"

type mcpToolItem struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Domain      string `json:"domain"`
	Kind        string `json:"kind" enum:"read,write,destroy"`
	Scope       string `json:"scope"`
	ReadOnly    bool   `json:"read_only"`
	Destructive bool   `json:"destructive"`
	Resource    bool   `json:"resource" doc:"Also readable as an MCP resource under ingrest://api"`
}

type mcpToolsOut struct {
	Body struct {
		Path          string        `json:"path" doc:"MCP endpoint path relative to the panel origin"`
		OAuthPath     string        `json:"oauth_path,omitempty" doc:"MCP endpoint for OAuth clients on the address in use: under the public path while the public address is on, else under the secret entry path"`
		ConsentOrigin string        `json:"consent_origin,omitempty" doc:"Panel origin where OAuth sign-in from the public address continues; the browser needs to have opened the panel there"`
		Items         []mcpToolItem `json:"items"`
	}
}

type mcpEmpty struct{}

type mcpSettingsOut struct {
	Body MCPSettings
}

type mcpSettingsIn struct {
	Body MCPSettings
}

type mcpApprovalsIn struct {
	Status string `query:"status" enum:"pending,approved,rejected,executed,expired" doc:"Filter by status"`
	Limit  int    `query:"limit" minimum:"1" maximum:"200" default:"50"`
}

type mcpApprovalsOut struct {
	Body struct {
		Items []MCPApproval `json:"items"`
	}
}

type mcpApprovalIn struct {
	ID string `path:"id" format:"uuid"`
}

type mcpApprovalOut struct {
	Body *MCPApproval
}

func (s *Server) Register(r *api.Registry) {
	s.registerCalls(r)
	api.Register(r, api.Op{
		ID: "listMCPTools", Method: http.MethodGet, Path: "/mcp/tools", Tag: tag, SessionOnly: true, ReadOnly: true,
		Summary: "List tools exposed over MCP",
	}, func(ctx context.Context, _ *mcpEmpty) (*mcpToolsOut, error) {
		out := &mcpToolsOut{}
		if s.consentOrigin != nil {
			out.Body.ConsentOrigin = s.consentOrigin(ctx)
		}
		out.Body.Path = "/mcp"
		if s.oauthPath != nil {
			out.Body.OAuthPath = s.oauthPath()
		}
		out.Body.Items = make([]mcpToolItem, 0, len(s.allTools()))
		for _, t := range s.allTools() {
			out.Body.Items = append(out.Body.Items, mcpToolItem{
				Name: t.def.Name, Title: t.op.Summary, Domain: t.domain, Kind: kindOf(t), Scope: t.op.Scope, ReadOnly: t.op.ReadOnly, Destructive: t.op.Destructive, Resource: t.resource,
			})
		}
		return out, nil
	})
	api.Register(r, api.Op{
		ID: "getMCPSettings", Method: http.MethodGet, Path: "/mcp/settings", Tag: tag, SessionOnly: true, ReadOnly: true,
		Summary: "Get MCP switches",
	}, func(ctx context.Context, _ *mcpEmpty) (*mcpSettingsOut, error) {
		set, err := s.load(ctx)
		if err != nil {
			return nil, err
		}
		return &mcpSettingsOut{Body: set}, nil
	})
	api.Register(r, api.Op{
		ID: "updateMCPSettings", Method: http.MethodPut, Path: "/mcp/settings", Tag: tag, SessionOnly: true, Sudo: true, Idempotent: true,
		Summary: "Change MCP switches",
	}, func(ctx context.Context, in *mcpSettingsIn) (*mcpSettingsOut, error) {
		out, err := s.SetSettings(ctx, in.Body)
		if err != nil {
			return nil, err
		}
		audit.Detail(ctx, "settings", out)
		return &mcpSettingsOut{Body: out}, nil
	})
	api.Register(r, api.Op{
		ID: "listMCPApprovals", Method: http.MethodGet, Path: "/mcp/approvals", Tag: tag, SessionOnly: true, ReadOnly: true,
		Summary: "List MCP approval requests",
	}, func(ctx context.Context, in *mcpApprovalsIn) (*mcpApprovalsOut, error) {
		items, err := s.Approvals(ctx, in.Status, in.Limit)
		if err != nil {
			return nil, err
		}
		out := &mcpApprovalsOut{}
		out.Body.Items = items
		return out, nil
	})
	decide := func(approve bool) func(context.Context, *mcpApprovalIn) (*mcpApprovalOut, error) {
		return func(ctx context.Context, in *mcpApprovalIn) (*mcpApprovalOut, error) {
			audit.SetTarget(ctx, in.ID)
			v, err := s.Decide(ctx, in.ID, approve, auth.PrincipalFrom(ctx).Actor)
			if err != nil {
				return nil, err
			}
			audit.Detail(ctx, "tool", v.Tool)
			audit.Detail(ctx, "requested_by", v.Actor)
			return &mcpApprovalOut{Body: v}, nil
		}
	}
	api.Register(r, api.Op{
		ID: "approveMCPApproval", Method: http.MethodPost, Path: "/mcp/approvals/{id}/approve", Tag: tag, SessionOnly: true, Sudo: true,
		Summary: "Approve a destructive MCP call",
	}, decide(true))
	api.Register(r, api.Op{
		ID: "rejectMCPApproval", Method: http.MethodPost, Path: "/mcp/approvals/{id}/reject", Tag: tag, SessionOnly: true,
		Summary: "Reject a destructive MCP call",
	}, decide(false))
}
