package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/httpx/httpxtest"
	"github.com/ingrest-dev/ingrest/internal/store"
)

func TestTokenSeenReportsNewAddressesAndRefusals(t *testing.T) {
	s, a, st := guardStore(t)
	api.Register(s.Registry(), api.Op{ID: "guardRead", Method: http.MethodGet, Path: "/guard-read", Scope: "sites:read"},
		func(context.Context, *struct{}) (*struct{}, error) { return nil, nil })
	s.Mount("/mcp", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	var mu sync.Mutex
	var got []TokenUse
	s.SetTokenSeen(func(u TokenUse) {
		mu.Lock()
		got = append(got, u)
		mu.Unlock()
	})
	raw, tok, err := a.CreateToken(t.Context(), auth.TokenSpec{Name: "ci", Scopes: []string{"*"}, Blocked: []string{"203.0.113.0/24"}})
	if err != nil {
		t.Fatal(err)
	}
	now := store.Now()
	if _, err := st.DB.ExecContext(t.Context(), "INSERT INTO oauth_clients (id, name, redirect_uris, created_at) VALUES ('c1', 'Codex', '[]', ?)", now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.ExecContext(t.Context(), "INSERT INTO oauth_grants (id, client_id, actor, scopes, refresh_hash, created_at, refreshed_at, expires_at) VALUES ('g1', 'c1', 'admin', 'mcp', 'r', ?, ?, ?)", now, now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	grantRaw, grantTok, err := a.CreateToken(t.Context(), auth.TokenSpec{Name: "oauth-codex", Scopes: []string{"*"}, Grant: "g1"})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	steps := []struct {
		name, path, from string
		code             int
		want             *TokenUse
		grant            bool
	}{
		{"first use", "/api/v1/guard-read", "198.51.100.1", http.StatusNoContent, &TokenUse{TokenID: tok.ID, Name: "ci", MCP: false}, false},
		{"same address", "/api/v1/guard-read", "198.51.100.1", http.StatusNoContent, nil, false},
		{"MCP from a new address", "/mcp", "198.51.100.2", http.StatusOK, &TokenUse{TokenID: tok.ID, Name: "ci", MCP: true}, false},
		{"blocked address", "/mcp", "203.0.113.5", http.StatusUnauthorized, &TokenUse{TokenID: tok.ID, Name: "ci", MCP: true, Refused: true}, false},
		{"back home", "/api/v1/guard-read", "198.51.100.2", http.StatusNoContent, nil, false},
		{"a connection token off MCP from a new address", "/api/v1/guard-read", "198.51.100.3", http.StatusForbidden, &TokenUse{TokenID: grantTok.ID, Name: "oauth-codex", Grant: "g1"}, true},
		{"then MCP from there", "/mcp", "198.51.100.3", http.StatusOK, nil, true},
	}
	for _, st := range steps {
		mu.Lock()
		before := len(got)
		mu.Unlock()
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, st.path, nil)
		r.RemoteAddr = st.from + ":40000"
		if st.grant {
			r.Header.Set("Authorization", "Bearer "+grantRaw)
		} else {
			r.Header.Set("Authorization", "Bearer "+raw)
		}
		r.AddCookie(&http.Cookie{Name: EntryCookie, Value: s.entryToken()})
		w := httptest.NewRecorder()
		if httpxtest.Aborted(h, w, r) || w.Code != st.code {
			t.Fatalf("%s: status %d", st.name, w.Code)
		}
		mu.Lock()
		added := slices.Clone(got[before:])
		mu.Unlock()
		switch {
		case st.want == nil && len(added) != 0:
			t.Fatalf("%s: reported %+v", st.name, added)
		case st.want != nil:
			if len(added) != 1 {
				t.Fatalf("%s: reported %+v", st.name, added)
			}
			u := added[0]
			if u.TokenID != st.want.TokenID || u.Name != st.want.Name || u.MCP != st.want.MCP || u.Refused != st.want.Refused || u.Grant != st.want.Grant || u.IP.String() != st.from {
				t.Fatalf("%s: reported %+v", st.name, u)
			}
		}
	}
}
