package oauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/httpx"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

const entry = "/secret123"

func newTestService(t *testing.T) (*Service, *auth.Service, http.Handler) {
	t.Helper()
	st := storetest.Open(t)
	cfg := config.Default()
	cfg.Origins = nil
	as, err := auth.NewService(cfg, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := New(Deps{Store: st, Auth: as, EntryPath: entry, EnterCookie: func(w http.ResponseWriter) {
		http.SetCookie(w, &http.Cookie{Name: "entry", Value: "x"})
	}})
	mux := http.NewServeMux()
	for p, h := range s.Routes(entry) {
		mux.Handle(p, h)
	}
	return s, as, mux
}

func call(t *testing.T, h http.Handler, method, target, ctype, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), method, "https://panel.test"+target, strings.NewReader(body))
	if ctype != "" {
		r.Header.Set("Content-Type", ctype)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func callFrom(t *testing.T, h http.Handler, ip, method, target, ctype, body string) *httptest.ResponseRecorder {
	t.Helper()
	ctx := httpx.WithClientIP(t.Context(), netip.MustParseAddr(ip))
	r := httptest.NewRequestWithContext(ctx, method, "https://panel.test"+target, strings.NewReader(body))
	if ctype != "" {
		r.Header.Set("Content-Type", ctype)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func decode(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	return m
}

func testSession(t *testing.T, s *Service, ttl time.Duration) string {
	t.Helper()
	id := uuid.Must(uuid.NewV7()).String()
	now := time.Now()
	if err := s.d.Store.Q.CreateSession(t.Context(), db.CreateSessionParams{
		ID: id, TokenHash: []byte(id), CsrfToken: "c", IP: "127.0.0.1", UserAgent: "ua", CreatedAt: now, LastSeenAt: now, ExpiresAt: now.Add(ttl),
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestFlow(t *testing.T) {
	s, as, h := newTestService(t)
	ctx := t.Context()
	sess := testSession(t, s, time.Hour)

	meta := decode(t, call(t, h, http.MethodGet, "/.well-known/oauth-protected-resource"+entry+"/mcp", "", ""))
	if meta["resource"] != "https://panel.test"+entry+"/mcp" {
		t.Fatalf("resource metadata %v", meta)
	}
	asMeta := decode(t, call(t, h, http.MethodGet, "/.well-known/oauth-authorization-server"+entry, "", ""))
	if asMeta["token_endpoint"] != "https://panel.test"+entry+"/oauth/token" {
		t.Fatalf("server metadata %v", asMeta)
	}
	if w := call(t, h, http.MethodGet, "/.well-known/oauth-authorization-server/wrong", "", ""); w.Code != http.StatusNotFound {
		t.Fatalf("wrong entry %d", w.Code)
	}

	if w := call(t, h, http.MethodPost, entry+"/oauth/register", "application/json", `{"client_name":"Evil","redirect_uris":["http://evil.example/cb"]}`); w.Code != http.StatusBadRequest {
		t.Fatalf("http redirect accepted %d", w.Code)
	}
	reg := call(t, h, http.MethodPost, entry+"/oauth/register", "application/json", `{"client_name":"Claude Code","redirect_uris":["http://localhost:33418/callback"]}`)
	client := decode(t, reg)["client_id"].(string)
	if reg.Code != http.StatusCreated || client == "" {
		t.Fatalf("register %d %s", reg.Code, reg.Body)
	}

	verifier := strings.Repeat("v", 50)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	q := url.Values{"response_type": {"code"}, "client_id": {client}, "redirect_uri": {"http://localhost:33418/callback"}, "code_challenge": {challenge}, "code_challenge_method": {"S256"}, "state": {"st1"}, "resource": {"https://panel.test" + entry + "/mcp"}}
	az := call(t, h, http.MethodGet, entry+"/oauth/authorize?"+q.Encode(), "", "")
	loc, _ := url.Parse(az.Header().Get("Location"))
	if az.Code != http.StatusFound || loc.Path != "/oauth/consent" || az.Header().Get("Set-Cookie") == "" {
		t.Fatalf("authorize %d %v", az.Code, az.Header())
	}
	reqID := loc.Query().Get("request")
	if r, err := s.Request(reqID); err != nil || r.ClientName != "Claude Code" {
		t.Fatalf("request %+v %v", r, err)
	}
	for res, ok := range map[string]bool{
		"https://panel.test" + entry + "/mcp?profile=full":               true,
		"https://panel.test" + entry + "/mcp/?toolsets=sites":            true,
		"https://panel.test" + entry + "/mcp#x":                          false,
		"https://panel.test" + entry + "/mcpx?profile=full":              false,
		"https://panel.test" + entry + "/other?x=https://panel.test/mcp": false,
	} {
		rq := url.Values{"response_type": {"code"}, "client_id": {client}, "redirect_uri": {"http://localhost:33418/callback"}, "code_challenge": {challenge}, "code_challenge_method": {"S256"}, "resource": {res}}
		w := call(t, h, http.MethodGet, entry+"/oauth/authorize?"+rq.Encode(), "", "")
		if consent := w.Code == http.StatusFound && strings.Contains(w.Header().Get("Location"), "/oauth/consent"); consent != ok {
			t.Fatalf("resource %s: %d %s", res, w.Code, w.Header().Get("Location"))
		}
	}
	bad := url.Values{"response_type": {"code"}, "client_id": {client}, "redirect_uri": {"http://localhost:9/other"}, "code_challenge": {challenge}, "code_challenge_method": {"S256"}}
	if w := call(t, h, http.MethodGet, entry+"/oauth/authorize?"+bad.Encode(), "", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("unregistered redirect %d", w.Code)
	}
	wrong := url.Values{"response_type": {"token"}, "client_id": {client}, "redirect_uri": {"http://localhost:33418/callback"}}
	if w := call(t, h, http.MethodGet, entry+"/oauth/authorize?"+wrong.Encode(), "", ""); w.Code != http.StatusBadRequest || w.Header().Get("Location") != "" {
		t.Fatalf("invalid request redirected %d %v", w.Code, w.Header())
	}

	redirect, err := s.Decide(reqID, "admin", sess, true, ScopesFor(AccessRead, true, false))
	if err != nil {
		t.Fatal(err)
	}
	cb, _ := url.Parse(redirect)
	code := cb.Query().Get("code")
	if cb.Query().Get("state") != "st1" || code == "" {
		t.Fatalf("callback %s", redirect)
	}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {client}, "redirect_uri": {"http://localhost:33418/callback"}, "code_verifier": {"w" + verifier[1:]}}
	if w := call(t, h, http.MethodPost, entry+"/oauth/token", "application/x-www-form-urlencoded", form.Encode()); w.Code != http.StatusBadRequest {
		t.Fatalf("bad verifier %d", w.Code)
	}
	redirect, _ = s.Decide(mustRequest(t, h, q), "admin", sess, true, ScopesFor(AccessRead, true, false))
	cb, _ = url.Parse(redirect)
	form.Set("code", cb.Query().Get("code"))
	form.Set("code_verifier", verifier)
	tok := decode(t, call(t, h, http.MethodPost, entry+"/oauth/token", "application/x-www-form-urlencoded", form.Encode()))
	access, refresh := tok["access_token"].(string), tok["refresh_token"].(string)
	if access == "" || refresh == "" || tok["scope"] != "*:read" {
		t.Fatalf("token %v", tok)
	}
	if w := call(t, h, http.MethodPost, entry+"/oauth/token", "application/x-www-form-urlencoded", form.Encode()); w.Code != http.StatusBadRequest {
		t.Fatalf("code reuse %d", w.Code)
	}
	p, err := as.TokenPrincipal(ctx, access, netip.MustParseAddr("127.0.0.1"))
	if err != nil || p.Allows("sites:write") || !p.Allows("sites:read") || p.Allows(auth.ScopeMCPDestructive) {
		t.Fatalf("principal %+v %v", p, err)
	}

	rf := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {client}}
	tok2 := decode(t, call(t, h, http.MethodPost, entry+"/oauth/token", "application/x-www-form-urlencoded", rf.Encode()))
	access2 := tok2["access_token"].(string)
	if access2 == "" || access2 == access || tok2["refresh_token"] == refresh {
		t.Fatalf("refresh %v", tok2)
	}
	if _, err := as.TokenPrincipal(ctx, access, netip.MustParseAddr("127.0.0.1")); err != nil {
		t.Fatalf("another process may still hold the old access token until it expires: %v", err)
	}
	grants, err := s.Grants(ctx)
	if err != nil || len(grants) != 1 || grants[0].ClientName != "Claude Code" || grants[0].Actor != "admin" {
		t.Fatalf("grants %+v %v", grants, err)
	}
	if p2, err := as.TokenPrincipal(ctx, access2, netip.MustParseAddr("127.0.0.1")); err != nil || p.Grant == "" || p2.Grant != p.Grant || p2.Grant != grants[0].ID {
		t.Fatalf("tokens must stay bound to the grant: %q %q %v", p.Grant, grants[0].ID, err)
	}
	if w := call(t, h, http.MethodPost, entry+"/oauth/token", "application/x-www-form-urlencoded", rf.Encode()); w.Code != http.StatusOK {
		t.Fatalf("a client that lost the refresh reply must get another pair: %d %s", w.Code, w.Body)
	}
	if grants, _ := s.Grants(ctx); len(grants) != 1 {
		t.Fatal("a reused refresh token must keep the connection")
	}
	if _, err := as.TokenPrincipal(ctx, access2, netip.MustParseAddr("127.0.0.1")); err != nil {
		t.Fatalf("a reused refresh token must not end the other chain: %v", err)
	}
	if err := s.Revoke(ctx, grants[0].ID); err != nil {
		t.Fatal(err)
	}
	for _, old := range []string{access, access2} {
		if _, err := as.TokenPrincipal(ctx, old, netip.MustParseAddr("127.0.0.1")); err == nil {
			t.Fatal("access token of a revoked grant still works")
		}
	}
	if w := call(t, h, http.MethodPost, entry+"/oauth/token", "application/x-www-form-urlencoded", rf.Encode()); w.Code != http.StatusBadRequest {
		t.Fatalf("refresh of a revoked grant %d", w.Code)
	}

	redirect, _ = s.Decide(mustRequest(t, h, q), "admin", sess, true, ScopesFor(AccessRead, false, false))
	cb, _ = url.Parse(redirect)
	form.Set("code", cb.Query().Get("code"))
	access3 := decode(t, call(t, h, http.MethodPost, entry+"/oauth/token", "application/x-www-form-urlencoded", form.Encode()))["access_token"].(string)
	grants, _ = s.Grants(ctx)
	if len(grants) != 1 {
		t.Fatalf("grants %+v", grants)
	}
	if err := s.Revoke(ctx, grants[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := as.TokenPrincipal(ctx, access3, netip.MustParseAddr("127.0.0.1")); err == nil {
		t.Fatal("revoked access token still works")
	}

	other := testSession(t, s, time.Hour)
	stale := testSession(t, s, -time.Minute)
	for _, end := range []struct {
		name    string
		session string
		end     func()
	}{
		{"logged out", other, func() {
			if _, err := s.d.Store.Q.DeleteSession(ctx, other); err != nil {
				t.Fatal(err)
			}
		}},
		{"expired", stale, func() {}},
	} {
		redirect, err := s.Decide(mustRequest(t, h, q), "admin", end.session, true, ScopesFor(AccessWrite, true, true))
		if err != nil {
			t.Fatal(err)
		}
		cb, _ = url.Parse(redirect)
		end.end()
		form.Set("code", cb.Query().Get("code"))
		w := call(t, h, http.MethodPost, entry+"/oauth/token", "application/x-www-form-urlencoded", form.Encode())
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "session that approved the code has ended") {
			t.Fatalf("a code approved by a %s session was exchanged: %d %s", end.name, w.Code, w.Body)
		}
		if grants, _ := s.Grants(ctx); len(grants) != 0 {
			t.Fatalf("grants after a %s session: %+v", end.name, grants)
		}
	}

	denied, _ := s.Decide(mustRequest(t, h, q), "admin", sess, false, nil)
	if !strings.Contains(denied, "error=access_denied") || !strings.Contains(denied, "state=st1") {
		t.Fatalf("deny %s", denied)
	}

	pm := s.ProtectMCP(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	w := call(t, pm, http.MethodPost, entry+"/mcp", "", "")
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Header().Get("WWW-Authenticate"), "/.well-known/oauth-protected-resource"+entry+"/mcp") {
		t.Fatalf("protect %d %v", w.Code, w.Header())
	}
}

func mustRequest(t *testing.T, h http.Handler, q url.Values) string {
	t.Helper()
	w := call(t, h, http.MethodGet, entry+"/oauth/authorize?"+q.Encode(), "", "")
	loc, _ := url.Parse(w.Header().Get("Location"))
	return loc.Query().Get("request")
}

func TestClientCapEvictsUnused(t *testing.T) {
	s, _, h := newTestService(t)
	ctx := t.Context()
	old := s.now().Add(-time.Hour)
	for i := range maxClients {
		err := s.d.Store.Q.CreateOAuthClient(ctx, db.CreateOAuthClientParams{ID: fmt.Sprintf("c%04d", i), Name: "x", RedirectUris: `["https://a.test/cb"]`, CreatedAt: old})
		if err != nil {
			t.Fatal(err)
		}
	}
	w := call(t, h, http.MethodPost, entry+"/oauth/register", "application/json", `{"client_name":"Claude","redirect_uris":["https://claude.test/cb"]}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("register at the cap %d %s", w.Code, w.Body)
	}
	if n, _ := s.d.Store.Q.CountOAuthClients(ctx); n != maxClients {
		t.Fatalf("clients %d", n)
	}
}

func TestRegistrationsPerAddress(t *testing.T) {
	s, _, h := newTestService(t)
	now := s.now
	register := func(step, ip string, want int) {
		t.Helper()
		w := callFrom(t, h, ip, http.MethodPost, entry+"/oauth/register", "application/json", `{"client_name":"x","redirect_uris":["https://claude.test/cb"]}`)
		if w.Code != want {
			t.Fatalf("%s: %d %s, want %d", step, w.Code, w.Body, want)
		}
	}
	for i := range maxPerIP {
		register(fmt.Sprintf("client %d", i), "203.0.113.5", http.StatusCreated)
	}
	register("one address over its share", "203.0.113.5", http.StatusTooManyRequests)
	register("the same /64 shares it", "2001:db8::1", http.StatusCreated)
	for range maxPerIP - 1 {
		register("fill a /64", "2001:db8::2", http.StatusCreated)
	}
	register("another host of the /64", "2001:db8::3", http.StatusTooManyRequests)
	register("another address", "198.51.100.9", http.StatusCreated)
	s.now = func() time.Time { return now().Add(unusedKeep) }
	register("after the window", "203.0.113.5", http.StatusCreated)
	s.mu.Lock()
	left := len(s.regs)
	s.mu.Unlock()
	if left != 1 {
		t.Fatalf("%d addresses kept after the window, want 1", left)
	}
	s.now = now
}

func TestRevokeDropsEveryTokenOfTheGrant(t *testing.T) {
	s, as, _ := newTestService(t)
	ctx := t.Context()
	ip := netip.MustParseAddr("127.0.0.1")
	if err := s.d.Store.Q.CreateOAuthClient(ctx, db.CreateOAuthClientParams{ID: "c1", Name: "Claude", RedirectUris: `["https://a.test/cb"]`, CreatedAt: s.now()}); err != nil {
		t.Fatal(err)
	}
	works := func(raw string) bool {
		_, err := as.TokenPrincipal(ctx, raw, ip)
		return err == nil
	}
	if _, _, err := s.issue(ctx, "missing", "Claude", []string{"*:read"}, nil, nil); err == nil {
		t.Fatal("a token must not exist without its grant")
	}
	for _, how := range []string{"revoke", "prune", "client"} {
		grant := "g-" + how
		now := s.now()
		expires := now.Add(RefreshTTL)
		if how == "prune" {
			expires = now.Add(-time.Minute)
		}
		err := s.d.Store.Q.CreateOAuthGrant(ctx, db.CreateOAuthGrantParams{
			ID: grant, ClientID: "c1", Actor: "admin", Scopes: `["*:read"]`, RefreshHash: hashSecret(grant),
			CreatedAt: now, RefreshedAt: now, ExpiresAt: expires,
		})
		if err != nil {
			t.Fatal(err)
		}
		current, tokenID, err := s.issue(ctx, grant, "Claude", []string{"*:read"}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.d.Store.Q.SetOAuthGrantToken(ctx, db.SetOAuthGrantTokenParams{TokenID: tokenID, ID: grant}); err != nil {
			t.Fatal(err)
		}
		inFlight, _, err := s.issue(ctx, grant, "Claude", []string{"*:read"}, nil, nil)
		if err != nil || !works(current) || !works(inFlight) {
			t.Fatalf("%s: tokens before removal: %v", how, err)
		}
		switch how {
		case "revoke":
			if err := s.Revoke(ctx, grant); err != nil {
				t.Fatal(err)
			}
		case "prune":
			s.prune(ctx)
		case "client":
			if _, err := s.d.Store.DB.ExecContext(ctx, "DELETE FROM oauth_clients WHERE id = 'c1'"); err != nil {
				t.Fatal(err)
			}
		}
		if works(current) || works(inFlight) {
			t.Fatalf("%s: a token of the removed grant still works (current %v, in flight %v)", how, works(current), works(inFlight))
		}
		if err := s.Revoke(ctx, grant); !errors.Is(err, ErrNoGrant) {
			t.Fatalf("%s: revoking a removed grant: %v", how, err)
		}
	}
}

func TestPruneDropsExpiredOAuthTokens(t *testing.T) {
	s, as, _ := newTestService(t)
	ctx := t.Context()
	if err := s.d.Store.Q.CreateOAuthClient(ctx, db.CreateOAuthClientParams{ID: "c1", Name: "Claude", RedirectUris: `["https://a.test/cb"]`, CreatedAt: s.now()}); err != nil {
		t.Fatal(err)
	}
	present := func(id string) bool {
		_, err := as.GetToken(ctx, id)
		return err == nil
	}
	start := s.now()
	if err := s.d.Store.Q.CreateOAuthGrant(ctx, db.CreateOAuthGrantParams{
		ID: "live", ClientID: "c1", Actor: "admin", Scopes: `["*:read"]`, RefreshHash: hashSecret("live"),
		CreatedAt: start, RefreshedAt: start, ExpiresAt: start.Add(RefreshTTL),
	}); err != nil {
		t.Fatal(err)
	}
	_, liveID, err := s.issue(ctx, "live", "Claude", []string{"*:read"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	exp := start.Add(AccessTTL)
	_, user, err := as.CreateToken(ctx, auth.TokenSpec{Name: "ci", Scopes: []string{"*:read"}, ExpiresAt: &exp})
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		after          time.Duration
		live, userLeft bool
	}{
		{0, true, true},
		{2 * AccessTTL, false, true},
	} {
		s.now = func() time.Time { return start.Add(step.after) }
		s.prune(ctx)
		if present(liveID) != step.live || present(user.ID) != step.userLeft {
			t.Fatalf("after %v: grant token %v, user token %v", step.after, present(liveID), present(user.ID))
		}
		if grants, _ := s.Grants(ctx); len(grants) != 1 {
			t.Fatalf("after %v the live grant was pruned: %+v", step.after, grants)
		}
	}
}

func TestRegisterCutsLongNamesOnRuneBoundaries(t *testing.T) {
	_, _, h := newTestService(t)
	for _, name := range []string{strings.Repeat("я", 40), "a" + strings.Repeat("😀", 20), strings.Repeat("x", 70)} {
		body, _ := json.Marshal(map[string]any{"client_name": name, "redirect_uris": []string{"http://localhost:33418/callback"}})
		got, _ := decode(t, call(t, h, http.MethodPost, entry+"/oauth/register", "application/json", string(body)))["client_name"].(string)
		if !utf8.ValidString(got) || len(got) > 64 || !strings.HasPrefix(name, got) || len(got) < 60 {
			t.Fatalf("name %q cut to %q", name, got)
		}
	}
}

func TestPrefixPerRequestKeepsTheEntryPathOff(t *testing.T) {
	s, _, _ := newTestService(t)
	const pub = "/PublicPath12345"
	type onPublic struct{}
	s.d.Prefix = func(r *http.Request) string {
		if r.Context().Value(onPublic{}) != nil {
			return pub
		}
		return entry
	}
	mark := func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), onPublic{}, true)))
		})
	}
	main, public := http.NewServeMux(), http.NewServeMux()
	for p, h := range s.Routes(entry) {
		main.Handle(p, h)
	}
	for p, h := range s.Routes(pub) {
		public.Handle(p, mark(h))
	}
	protected := mark(s.ProtectMCP(http.NotFoundHandler()))
	for _, c := range []struct {
		name   string
		h      http.Handler
		prefix string
	}{{"main", main, entry}, {"public", public, pub}} {
		meta := decode(t, call(t, c.h, http.MethodGet, "/.well-known/oauth-protected-resource"+c.prefix+"/mcp", "", ""))
		as := decode(t, call(t, c.h, http.MethodGet, "/.well-known/oauth-authorization-server"+c.prefix, "", ""))
		if meta["resource"] != "https://panel.test"+c.prefix+"/mcp" || as["issuer"] != "https://panel.test"+c.prefix {
			t.Fatalf("%s: %v %v", c.name, meta, as)
		}
		for _, other := range []string{entry, pub} {
			if other == c.prefix {
				continue
			}
			if w := call(t, c.h, http.MethodGet, "/.well-known/oauth-authorization-server"+other, "", ""); w.Code != http.StatusNotFound {
				t.Fatalf("%s answers under %s: %d", c.name, other, w.Code)
			}
		}
	}
	for _, w := range []*httptest.ResponseRecorder{
		call(t, public, http.MethodGet, "/.well-known/oauth-protected-resource"+pub+"/mcp", "", ""),
		call(t, public, http.MethodGet, "/.well-known/oauth-authorization-server"+pub, "", ""),
		call(t, protected, http.MethodPost, pub+"/mcp", "", ""),
	} {
		if strings.Contains(w.Body.String()+w.Header().Get("WWW-Authenticate"), entry) {
			t.Fatalf("the entry path leaks on the public address: %v %s", w.Header(), w.Body)
		}
	}
}
