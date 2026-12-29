package server

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"testing/fstest"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/httpx/httpxtest"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func newGuardServer(t *testing.T) (*Server, *auth.Service) {
	t.Helper()
	s, a, _ := guardStore(t)
	return s, a
}

func guardStore(t *testing.T) (*Server, *auth.Service, *store.Store) {
	t.Helper()
	st := storetest.Open(t)
	box, err := secrets.New(make([]byte, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.EntryPath = "/guard-entry"
	a, err := auth.NewService(cfg, st, box)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(cfg, a, box, audit.NewRecorder(st), fstest.MapFS{"index.html": {Data: []byte("<head>ui")}})
	if err != nil {
		t.Fatal(err)
	}
	api.Register(s.Registry(), api.Op{ID: "guardSudo", Method: http.MethodPost, Path: "/guard", Scope: "sites:write", Sudo: true},
		func(context.Context, *struct{}) (*struct{}, error) { return nil, nil })
	s.MountOpen("/guard-raw", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			w.WriteHeader(http.StatusRequestTimeout)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	s.MountOpen("/guard-entry/mcp", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }))
	return s, a, st
}

func TestGateHidesBearerFailures(t *testing.T) {
	s, _ := newGuardServer(t)
	h := s.Handler()
	do := func(path string, entered bool) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, path, nil)
		r.Header.Set("Authorization", "Bearer igt_bogus")
		if entered {
			r.AddCookie(&http.Cookie{Name: EntryCookie, Value: s.entryToken()})
		}
		w := httptest.NewRecorder()
		if httpxtest.Aborted(h, w, r) {
			w.Code = 0
		}
		return w
	}
	if w := do("/api/v1/guard", false); w.Code != 0 || w.Body.Len() != 0 {
		t.Fatalf("bogus bearer without entry: %d %q", w.Code, w.Body.String())
	}
	if w := do("/api/v1/guard", true); w.Code != http.StatusUnauthorized {
		t.Fatalf("bogus bearer after entry: %d", w.Code)
	}
	if w := do("/guard-entry/mcp", false); w.Code != http.StatusUnauthorized {
		t.Fatalf("bogus bearer on an open path: %d", w.Code)
	}
}

func TestStoreOutageIsNotDenied(t *testing.T) {
	s, _, st := guardStore(t)
	h := s.Handler()
	do := func(mod func(*http.Request)) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/guard", nil)
		r.AddCookie(&http.Cookie{Name: EntryCookie, Value: s.entryToken()})
		mod(r)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	st.Close()
	if w := do(func(r *http.Request) { r.Header.Set("Authorization", "Bearer igt_any") }); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("token with a closed store: %d", w.Code)
	}
	if w := do(func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: SessionCookie, Value: "any"})
		r.Header.Set(api.CSRFHeader, "any")
	}); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("session with a closed store: %d", w.Code)
	}
}

func TestTokenSudoScope(t *testing.T) {
	s, a := newGuardServer(t)
	h := s.Handler()
	call := func(scopes ...string) int {
		raw, _, err := a.CreateToken(context.Background(), auth.TokenSpec{Name: "t", Scopes: scopes})
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/guard", nil)
		r.Header.Set("Authorization", "Bearer "+raw)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if code := call("*"); code != http.StatusForbidden {
		t.Fatalf("wildcard token ran a sudo operation: %d", code)
	}
	if code := call("sites:write", auth.ScopeSudo); code >= 300 {
		t.Fatalf("token with sudo scope: %d", code)
	}
}

func TestProxyDropsRevokedToken(t *testing.T) {
	s, a := newGuardServer(t)
	old := recheckEvery
	recheckEvery = 20 * time.Millisecond
	t.Cleanup(func() { recheckEvery = old })
	started := make(chan struct{})
	s.SetNodeRouter(func(string) (http.Handler, bool) {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(started)
			<-r.Context().Done()
		}), true
	})
	raw, tok, err := a.CreateToken(context.Background(), auth.TokenSpec{Name: "t", Scopes: []string{"*"}})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/sites", nil)
	r.Header.Set("Authorization", "Bearer "+raw)
	r.Header.Set(HeaderNode, "n1")
	done := make(chan struct{})
	go func() {
		s.Handler().ServeHTTP(httptest.NewRecorder(), r)
		close(done)
	}()
	<-started
	if err := a.DeleteToken(context.Background(), tok.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("proxied stream outlived its token")
	}
}

func TestLocalStreamOutlivesTokenRotationNotItsGrant(t *testing.T) {
	ctx := context.Background()
	s, a, st := guardStore(t)
	old := recheckEvery
	recheckEvery = 20 * time.Millisecond
	t.Cleanup(func() { recheckEvery = old })
	now := store.Now()
	if err := st.Q.CreateOAuthClient(ctx, db.CreateOAuthClientParams{ID: "c1", Name: "c", RedirectUris: "[]", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := st.Q.CreateOAuthGrant(ctx, db.CreateOAuthGrantParams{
		ID: "g1", ClientID: "c1", Actor: "admin", Scopes: `["*"]`, RefreshHash: "h1", CreatedAt: now, RefreshedAt: now, ExpiresAt: now.Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	s.Mount("/mcp", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	raw, tok, err := a.CreateToken(ctx, auth.TokenSpec{Name: "mcp", Scopes: []string{"*"}, Grant: "g1"})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/mcp", nil)
	r.Header.Set("Authorization", "Bearer "+raw)
	done := make(chan struct{})
	go func() {
		s.Handler().ServeHTTP(httptest.NewRecorder(), r)
		close(done)
	}()
	<-started
	if err := a.DeleteToken(ctx, tok.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
		t.Fatal("a refresh of the access token cut the stream")
	case <-time.After(10 * recheckEvery):
	}
	if _, err := st.Q.DeleteOAuthGrant(ctx, "g1"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the stream outlived its revoked MCP connection")
	}
}

func TestEnterRedirectsToLocalPathsOnly(t *testing.T) {
	s, _ := newGuardServer(t)
	h := s.Handler()
	for to, want := range map[string]string{
		"":                "/",
		"/settings#panel": "/settings#panel",
		"/sites?x=1":      "/sites?x=1",
		"//evil.example":  "/",
		"/\\evil.example": "/",
		"https://evil":    "/",
		"settings":        "/",
	} {
		r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/guard-entry?to="+url.QueryEscape(to), nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusFound || w.Header().Get("Location") != want {
			t.Fatalf("to %q: %d %q", to, w.Code, w.Header().Get("Location"))
		}
	}
}

func TestPublicMCPCallEndsWithItsAccess(t *testing.T) {
	ctx := context.Background()
	s, a, st := guardStore(t)
	old := recheckEvery
	recheckEvery = 20 * time.Millisecond
	t.Cleanup(func() { recheckEvery = old })
	now := store.Now()
	if err := st.Q.CreateOAuthClient(ctx, db.CreateOAuthClientParams{ID: "c1", Name: "c", RedirectUris: "[]", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := st.Q.CreateOAuthGrant(ctx, db.CreateOAuthGrantParams{
		ID: "g1", ClientID: "c1", Actor: "admin", Scopes: `["*"]`, RefreshHash: "h1", CreatedAt: now, RefreshedAt: now, ExpiresAt: now.Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{}, 1)
	s.MountOpen("/guard-entry/mcp", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		<-r.Context().Done()
	}))
	s.pub.on.Store(true)
	h := s.PublicHandler()
	open := func(raw string) chan struct{} {
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/guard-entry/mcp", nil)
		r.Header.Set("Authorization", "Bearer "+raw)
		done := make(chan struct{})
		go func() {
			h.ServeHTTP(httptest.NewRecorder(), r)
			close(done)
		}()
		select {
		case <-started:
		case <-done:
			t.Fatal("the public MCP call did not reach the handler")
		}
		return done
	}
	ended := func(step string, done chan struct{}) {
		t.Helper()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: the public MCP call outlived its access", step)
		}
	}
	raw, tok, err := a.CreateToken(ctx, auth.TokenSpec{Name: "t", Scopes: []string{"*"}})
	if err != nil {
		t.Fatal(err)
	}
	done := open(raw)
	if err := a.DeleteToken(ctx, tok.ID); err != nil {
		t.Fatal(err)
	}
	ended("token deleted", done)
	raw, _, err = a.CreateToken(ctx, auth.TokenSpec{Name: "mcp", Scopes: []string{"*"}, Grant: "g1"})
	if err != nil {
		t.Fatal(err)
	}
	done = open(raw)
	if _, err := st.Q.DeleteOAuthGrant(ctx, "g1"); err != nil {
		t.Fatal(err)
	}
	ended("grant revoked", done)
}

func TestGrantStreamEndsAfterItsTokenExpires(t *testing.T) {
	ctx := context.Background()
	s, a, st := guardStore(t)
	oldEvery, oldGrace := recheckEvery, grantStreamGrace
	recheckEvery, grantStreamGrace = 20*time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() { recheckEvery, grantStreamGrace = oldEvery, oldGrace })
	now := store.Now()
	if err := st.Q.CreateOAuthClient(ctx, db.CreateOAuthClientParams{ID: "c1", Name: "c", RedirectUris: "[]", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := st.Q.CreateOAuthGrant(ctx, db.CreateOAuthGrantParams{
		ID: "g1", ClientID: "c1", Actor: "admin", Scopes: `["*"]`, RefreshHash: "h1", CreatedAt: now, RefreshedAt: now, ExpiresAt: now.Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	s.Mount("/mcp", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	ends := time.Now().Add(1500 * time.Millisecond)
	raw, _, err := a.CreateToken(ctx, auth.TokenSpec{Name: "mcp", Scopes: []string{"*"}, Grant: "g1", ExpiresAt: &ends})
	ends = ends.UTC().Truncate(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/mcp", nil)
	r.Header.Set("Authorization", "Bearer "+raw)
	done := make(chan time.Time)
	go func() {
		s.Handler().ServeHTTP(httptest.NewRecorder(), r)
		done <- time.Now()
	}()
	<-started
	select {
	case at := <-done:
		if at.Before(ends.Add(grantStreamGrace)) {
			t.Fatalf("the stream ended %v before its token and grace ran out", ends.Add(grantStreamGrace).Sub(at))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a stream of an expired grant token outlived the grace period")
	}
}

func TestGateTakesTheRestoredPanelEntry(t *testing.T) {
	s, _ := newGuardServer(t)
	h := s.Handler()
	other, err := secrets.New([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	box, err := secrets.New(make([]byte, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	do := func(cookies ...http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/auth/status", nil)
		for _, c := range cookies {
			r.AddCookie(&c)
		}
		w := httptest.NewRecorder()
		if httpxtest.Aborted(h, w, r) {
			w.Code = 0
		}
		return w
	}
	entry := func(w *httptest.ResponseRecorder) string {
		for _, c := range w.Result().Cookies() {
			if c.Name == EntryCookie {
				return c.Value
			}
		}
		return ""
	}
	stale := http.Cookie{Name: EntryCookie, Value: entryToken(other.Derive("entry-cookie", 32), "/guard-entry")}
	if w := do(stale); w.Code != 0 {
		t.Fatalf("entry of another key: %d", w.Code)
	}
	if w := do(stale, NextEntryCookie(other, "/guard-entry")); w.Code != 0 {
		t.Fatalf("next entry of another key: %d", w.Code)
	}
	if w := do(stale, NextEntryCookie(box, "/other-entry")); w.Code != 0 {
		t.Fatalf("next entry of another path: %d", w.Code)
	}
	w := do(stale, NextEntryCookie(box, "/guard-entry"))
	if w.Code == 0 || entry(w) != s.entryToken() {
		t.Fatalf("next entry of this panel: %d, entry cookie %q", w.Code, entry(w))
	}
	w = do(http.Cookie{Name: EntryCookie, Value: s.entryToken()}, NextEntryCookie(other, "/guard-entry"))
	if w.Code == 0 || entry(w) != "" {
		t.Fatalf("own entry with a stale next one: %d, entry cookie %q", w.Code, entry(w))
	}
}
