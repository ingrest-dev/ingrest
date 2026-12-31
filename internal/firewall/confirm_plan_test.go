package firewall

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"regexp"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/mcpserver"
	"github.com/ingrest-dev/ingrest/internal/secrets"
)

type handlerExec struct{ h http.Handler }

func (e handlerExec) Execute(ctx context.Context, p *auth.Principal, c api.Call) (int, []byte, error) {
	r := httptest.NewRequestWithContext(auth.WithPrincipal(ctx, p), c.Method, c.Target, bytes.NewReader(c.Body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	return w.Code, w.Body.Bytes(), nil
}

func TestConfirmPlanIsBoundToThePendingChange(t *testing.T) {
	s := newService(t, &fakeNFT{})
	mux := chi.NewMux()
	reg := api.NewRegistry(humachi.New(mux, huma.DefaultConfig("t", "1")), audit.NewRecorder(s.st))
	Register(reg, s)
	box, err := secrets.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	m := mcpserver.New(reg, handlerExec{mux}, mcpserver.Deps{Store: s.st, Box: box, Audit: audit.NewRecorder(s.st)})
	if _, err := m.SetSettings(t.Context(), mcpserver.MCPSettings{Enabled: true, Confirm: true}); err != nil {
		t.Fatal(err)
	}
	p := &auth.Principal{Source: auth.SourceToken, Actor: "token:agent", TokenID: "t", Scopes: []string{"firewall:write", "sudo", "mcp:destructive"}, IP: netip.MustParseAddr("198.51.100.20")}
	tool := func(meta, name string, args map[string]any) string {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": meta, "arguments": map[string]any{"tool": name, "arguments": args}}})
		r := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), p), http.MethodPost, "/mcp", bytes.NewReader(raw))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		w := httptest.NewRecorder()
		m.HTTPHandler().ServeHTTP(w, r)
		return w.Body.String()
	}
	planRe := regexp.MustCompile(`plan_id\\":\\"([0-9a-f-]+)`)
	apply := func(source string) {
		t.Helper()
		out := tool("ingrest_write", "firewall_apply", map[string]any{"enabled": true, "policy": "accept", "allow_ping": true, "ssh_rate": 0, "containers": false, "rules": []map[string]any{{"action": "accept", "protocol": "any", "sources": []string{source}}}})
		if !strings.Contains(out, `\"changed\":true`) {
			t.Fatalf("apply: %s", out)
		}
	}
	approve := func() string {
		t.Helper()
		out := tool("ingrest_destroy", "firewall_confirm", map[string]any{})
		id := planRe.FindStringSubmatch(out)
		if id == nil {
			t.Fatalf("no plan: %s", out)
		}
		if _, err := m.Decide(t.Context(), id[1], true, "admin"); err != nil {
			t.Fatal(err)
		}
		return id[1]
	}
	confirmed := func() []string {
		t.Helper()
		cfg, _, err := s.load(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range cfg.Rules {
			out = append(out, r.Sources...)
		}
		return out
	}

	if out := tool("ingrest_destroy", "firewall_confirm", map[string]any{}); planRe.MatchString(out) || !strings.Contains(out, "no pending change") {
		t.Fatalf("a plan with nothing pending: %s", out)
	}
	apply("203.0.113.10")
	first := approve()
	card, err := m.Approvals(t.Context(), "approved", 5)
	if err != nil || len(card) != 1 || !strings.Contains(card[0].Preview, "203.0.113.10") {
		t.Fatalf("the card does not show the rules: %+v %v", card, err)
	}
	apply("203.0.113.66")
	if out := tool("ingrest_destroy", "firewall_confirm", map[string]any{"plan_id": first}); !strings.Contains(out, "another change is pending") {
		t.Fatalf("confirm of the earlier change: %s", out)
	}
	if got := confirmed(); len(got) != 0 {
		t.Fatalf("confirmed %v", got)
	}
	second := approve()
	if out := tool("ingrest_destroy", "firewall_confirm", map[string]any{"plan_id": second}); strings.Contains(out, `"isError":true`) {
		t.Fatalf("confirm: %s", out)
	}
	if got := confirmed(); len(got) != 1 || got[0] != "203.0.113.66" {
		t.Fatalf("confirmed %v", got)
	}
}
