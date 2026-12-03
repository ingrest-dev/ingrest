//go:build vm

package vm

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const mcpOutputLimit = 48 << 10

type headerTransport struct {
	base http.RoundTripper
}

func (h headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("X-Ingrest-Destructive", "1")
	return h.base.RoundTrip(r)
}

type bearerTransport struct {
	token string
	base  http.RoundTripper
}

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(r)
}

func (h *Host) MCP(t *testing.T) *mcp.ClientSession {
	t.Helper()
	return h.MCPAt(t, "?profile=full")
}

func (h *Host) MCPAt(t *testing.T, query string) *mcp.ClientSession {
	t.Helper()
	client := &http.Client{Transport: headerTransport{base: h.client.Transport}}
	c := mcp.NewClient(&mcp.Implementation{Name: "vmtest", Version: "1"}, nil)
	s, err := c.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: "http://panel/mcp" + query, HTTPClient: client}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func tool(t *testing.T, s *mcp.ClientSession, name string, args map[string]any) (map[string]any, bool) {
	t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	res, err := s.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	text := ""
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			text += tc.Text
		}
	}
	if len(text) > mcpOutputLimit+1024 {
		t.Fatalf("%s: answer of %d bytes is over the limit", name, len(text))
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		out = map[string]any{"text": text}
	}
	return out, res.IsError
}

func call(t *testing.T, s *mcp.ClientSession, name string, args map[string]any) map[string]any {
	t.Helper()
	out, failed := tool(t, s, name, args)
	if failed {
		t.Fatalf("%s: %v", name, out)
	}
	return out
}

func destructive(t *testing.T, s *mcp.ClientSession, name string, args map[string]any) map[string]any {
	t.Helper()
	plan := call(t, s, name, args)
	id, _ := plan["plan_id"].(string)
	if id == "" {
		t.Fatalf("%s: no plan_id in %v", name, plan)
	}
	next := map[string]any{"plan_id": id}
	for k, v := range args {
		next[k] = v
	}
	return call(t, s, name, next)
}

func useTrivy(t *testing.T, s *mcp.ClientSession) {
	t.Helper()
	destructive(t, s, "vulns_update_sources", map[string]any{"body": map[string]any{
		"engine": "trivy", "check_minutes": 60, "full_hours": 24, "host": false, "osv": false, "osv_exclude": []string{},
		"kev": true, "epss": true, "db_repositories": []string{"ghcr.io/aquasecurity/trivy-db:2", "mirror.gcr.io/aquasec/trivy-db:2"},
	}})
}
