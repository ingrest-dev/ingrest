package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
)

const resourcePrefix = "ingrest://api"

func (s *Server) addResources(srv *mcp.Server, p *auth.Principal, c Conn) {
	for _, t := range s.allTools() {
		if !t.resource || !c.allows(t) || !p.Allows(t.op.Scope) || t.op.Sudo && !p.Elevated(time.Now()) {
			continue
		}
		uri := resourcePrefix + t.op.Path
		h := s.readResource(t, p)
		desc := t.op.Description
		if desc == "" {
			desc = t.op.Summary
		}
		if strings.Contains(t.op.Path, "{") {
			srv.AddResourceTemplate(&mcp.ResourceTemplate{URITemplate: uri, Name: t.def.Name, Title: t.op.Summary, Description: desc, MIMEType: "application/json"}, h)
			continue
		}
		srv.AddResource(&mcp.Resource{URI: uri, Name: t.def.Name, Title: t.op.Summary, Description: desc, MIMEType: "application/json"}, h)
	}
}

func (s *Server) readResource(t *tool, p *auth.Principal) mcp.ResourceHandler {
	return func(ctx context.Context, req *mcp.ReadResourceRequest) (res *mcp.ReadResourceResult, err error) {
		defer func() {
			if r := recover(); r != nil {
				logPanic(t, r)
				res, err = nil, errors.New("the panel failed on this call")
			}
		}()
		uri := req.Params.URI
		target, ok := strings.CutPrefix(uri, resourcePrefix)
		if !ok || !strings.HasPrefix(target, "/") || strings.Contains(target, "..") || strings.Contains(target, "#") {
			return nil, mcp.ResourceNotFoundError(uri)
		}
		set := s.Settings(ctx)
		if !set.Enabled {
			return nil, fmt.Errorf("MCP is turned off in the panel")
		}
		caller := *p
		caller.Source = auth.SourceMCP
		if s.gate(ctx, set, &caller).closed() {
			if t.op.Sudo {
				return nil, errors.New(t.def.Name + " needs sudo: " + accessHint(ctx))
			}
			caller.Scopes = withoutSudo(caller.Scopes)
		}
		if set.AuditArgs {
			ctx = audit.WithExtra(ctx, map[string]any{"resource": uri})
		}
		status, out, err := s.exec.Execute(ctx, &caller, api.Call{Method: http.MethodGet, Target: target})
		if err != nil {
			return nil, err
		}
		if status == http.StatusNotFound {
			return nil, mcp.ResourceNotFoundError(uri)
		}
		if status >= 400 {
			return nil, fmt.Errorf("%d: %s", status, strings.TrimSpace(string(out)))
		}
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: uri, MIMEType: "application/json", Text: shape(t, out, 0)}}}, nil
	}
}
