package oauth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/httpx"
	"github.com/ingrest-dev/ingrest/internal/randutil"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	requestTTL    = 10 * time.Minute
	codeTTL       = 5 * time.Minute
	AccessTTL     = time.Hour
	RefreshTTL    = 30 * 24 * time.Hour
	RefreshReuse  = 7 * 24 * time.Hour
	refreshKeep   = 16
	clientKeep    = 30 * 24 * time.Hour
	unusedKeep    = 10 * time.Minute
	maxPending    = 200
	maxClients    = 500
	maxPerIP      = 20
	maxRegIPs     = 4096
	maxExempt     = 1000
	scanClient    = "scan-"
	maxRedirects  = 10
	refreshPrefix = "igr_"
	AccessRead    = "read"
	AccessWrite   = "write"
)

var nameRe = regexp.MustCompile(`[^a-z0-9]+`)

type Deps struct {
	Store       *store.Store
	Auth        *auth.Service
	EntryPath   string
	EnterCookie func(w http.ResponseWriter)
	OnChange    func(op, target string)
	Consent     func(r *http.Request, path string) string
	Prefix      func(r *http.Request) string
	OnRefused   func(grant, name string, ip netip.Addr)
}

type authRequest struct {
	ID          string
	ClientID    string
	ClientName  string
	RedirectURI string
	RedirectSet bool
	Challenge   string
	State       string
	Scope       string
	IP          string
	Expires     time.Time
	exempt      bool
}

type authCode struct {
	ClientID    string
	RedirectURI string
	RedirectSet bool
	Challenge   string
	Actor       string
	SessionID   string
	Scopes      []string
	Expires     time.Time
}

type Service struct {
	d        Deps
	now      func() time.Time
	mu       sync.Mutex
	requests map[string]*authRequest
	codes    map[string]*authCode
	regs     map[string][]time.Time
}

func New(d Deps) *Service {
	return &Service{d: d, now: store.Now, requests: map[string]*authRequest{}, codes: map[string]*authCode{}, regs: map[string][]time.Time{}}
}

func hashSecret(s string) string { return textx.SHA256Hex([]byte(s)) }

func (s *Service) changed(op, target string) {
	if s.d.OnChange != nil {
		s.d.OnChange(op, target)
	}
}

func origin(r *http.Request) string {
	return "https://" + r.Host
}

func (s *Service) prefix(r *http.Request) string {
	if s.d.Prefix != nil {
		return s.d.Prefix(r)
	}
	return s.d.EntryPath
}

func (s *Service) issuer(r *http.Request) string   { return origin(r) + s.prefix(r) }
func (s *Service) resource(r *http.Request) string { return s.issuer(r) + "/mcp" }

func (s *Service) MCPPath() string { return s.d.EntryPath + "/mcp" }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func oauthError(w http.ResponseWriter, status int, code, desc string) {
	writeJSON(w, status, map[string]string{"error": code, "error_description": desc})
}

func (s *Service) Routes(e string) map[string]http.Handler {
	as := http.HandlerFunc(s.serverMetadata)
	return map[string]http.Handler{
		"/.well-known/oauth-protected-resource" + e + "/mcp": http.HandlerFunc(s.resourceMetadata),
		"/.well-known/oauth-authorization-server" + e:        as,
		"/.well-known/openid-configuration" + e:              as,
		e + "/.well-known/openid-configuration":              as,
		e + "/oauth/register":                                http.HandlerFunc(s.register),
		e + "/oauth/authorize":                               http.HandlerFunc(s.authorize),
		e + "/oauth/token":                                   http.HandlerFunc(s.token),
	}
}

func (s *Service) ProtectMCP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := auth.PrincipalFrom(r.Context())
		if p == nil || p.IsSession() {
			meta := origin(r) + "/.well-known/oauth-protected-resource" + s.prefix(r) + "/mcp"
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+meta+`"`)
			oauthError(w, http.StatusUnauthorized, "invalid_token", "sign in with OAuth or send an API token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Service) resourceMetadata(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"resource":                 s.resource(r),
		"authorization_servers":    []string{s.issuer(r)},
		"bearer_methods_supported": []string{"header"},
		"resource_name":            "Ingrest",
	})
}

func (s *Service) serverMetadata(w http.ResponseWriter, r *http.Request) {
	iss := s.issuer(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                iss,
		"authorization_endpoint":                iss + "/oauth/authorize",
		"token_endpoint":                        iss + "/oauth/token",
		"registration_endpoint":                 iss + "/oauth/register",
		"response_types_supported":              []string{"code"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":      []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"none"},
		"scopes_supported":                      []string{"mcp", "offline_access"},
	})
}

func validRedirect(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Fragment != "" || u.Host == "" || u.User != nil {
		return false
	}
	switch u.Scheme {
	case "https":
		return true
	case "http":
		h := u.Hostname()
		return h == "localhost" || h == "127.0.0.1" || h == "::1"
	}
	return false
}

func (s *Service) register(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		oauthError(w, http.StatusMethodNotAllowed, "invalid_request", "use POST")
		return
	}
	var in struct {
		ClientName   string   `json:"client_name"`
		RedirectURIs []string `json:"redirect_uris"`
		AuthMethod   string   `json:"token_endpoint_auth_method"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_client_metadata", "body must be JSON client metadata")
		return
	}
	if in.AuthMethod != "" && in.AuthMethod != "none" {
		oauthError(w, http.StatusBadRequest, "invalid_client_metadata", "only public clients (token_endpoint_auth_method none) are supported")
		return
	}
	if len(in.RedirectURIs) == 0 || len(in.RedirectURIs) > maxRedirects {
		oauthError(w, http.StatusBadRequest, "invalid_redirect_uri", "give 1 to 10 redirect_uris")
		return
	}
	for _, u := range in.RedirectURIs {
		if !validRedirect(u) {
			oauthError(w, http.StatusBadRequest, "invalid_redirect_uri", "redirect URIs must use https, or http on a loopback address: "+u)
			return
		}
	}
	name := strings.TrimSpace(in.ClientName)
	if name == "" {
		name = "MCP client"
	}
	name = textx.Cut(name, 64)
	ctx := r.Context()
	ip := clientKey(r)
	exempt := s.d.Auth.RateExempt(httpx.ClientIP(ctx))
	s.mu.Lock()
	s.sweep(s.now())
	var busy bool
	if !exempt {
		_, known := s.regs[ip]
		if busy = len(s.regs[ip]) >= maxPerIP || !known && len(s.regs) >= maxRegIPs; !busy {
			s.regs[ip] = append(s.regs[ip], s.now())
		}
	}
	s.mu.Unlock()
	if busy {
		oauthError(w, http.StatusTooManyRequests, "temporarily_unavailable", "too many clients registered from this address, try again later")
		return
	}
	_ = s.d.Store.Q.PruneOAuthClients(ctx, s.now().Add(-clientKeep))
	if !exempt {
		n, err := s.d.Store.Q.CountOAuthClients(ctx)
		if err == nil && n >= maxClients {
			_ = s.d.Store.Q.PruneUnusedOAuthClients(ctx, db.PruneUnusedOAuthClientsParams{Before: s.now().Add(-unusedKeep), N: n - maxClients + 1})
			n, err = s.d.Store.Q.CountOAuthClients(ctx)
		}
		if err != nil || n >= maxClients {
			oauthError(w, http.StatusServiceUnavailable, "temporarily_unavailable", "too many registered clients")
			return
		}
	}
	id := uuid.Must(uuid.NewV7()).String()
	if exempt {
		id = scanClient + id
	}
	uris, _ := json.Marshal(in.RedirectURIs)
	now := s.now()
	if err := s.d.Store.Q.CreateOAuthClient(ctx, db.CreateOAuthClientParams{ID: id, Name: name, RedirectUris: string(uris), CreatedAt: now}); err != nil {
		slog.Error("oauth register", "err", err)
		oauthError(w, http.StatusInternalServerError, "server_error", "cannot register the client")
		return
	}
	if exempt {
		if err := s.d.Store.Q.TrimScanOAuthClients(ctx, maxExempt); err != nil {
			slog.Warn("oauth: trim scanner clients", "err", err)
		}
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"client_id":                  id,
		"client_id_issued_at":        now.Unix(),
		"client_name":                name,
		"redirect_uris":              in.RedirectURIs,
		"token_endpoint_auth_method": "none",
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
	})
}

func (s *Service) client(ctx context.Context, id string) (db.OauthClient, []string, error) {
	c, err := s.d.Store.Q.GetOAuthClient(ctx, id)
	if err != nil {
		return c, nil, err
	}
	var uris []string
	err = json.Unmarshal([]byte(c.RedirectUris), &uris)
	return c, uris, err
}

func redirectWith(raw string, params map[string]string) string {
	u, _ := url.Parse(raw)
	q := u.Query()
	for k, v := range params {
		if v != "" {
			q.Set(k, v)
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func (s *Service) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	c, uris, err := s.client(r.Context(), q.Get("client_id"))
	if err != nil {
		http.Error(w, "unknown client_id", http.StatusBadRequest)
		return
	}
	redirect := q.Get("redirect_uri")
	if redirect == "" && len(uris) == 1 {
		redirect = uris[0]
	}
	ok := false
	for _, u := range uris {
		ok = ok || u == redirect
	}
	if !ok {
		http.Error(w, "redirect_uri is not registered for this client", http.StatusBadRequest)
		return
	}
	fail := func(code, desc string) {
		http.Error(w, code+": "+desc, http.StatusBadRequest)
	}
	if q.Get("response_type") != "code" {
		fail("unsupported_response_type", "only response_type=code is supported")
		return
	}
	if q.Get("code_challenge_method") != "S256" || len(q.Get("code_challenge")) < 43 || len(q.Get("code_challenge")) > 128 {
		fail("invalid_request", "PKCE with code_challenge_method=S256 is required")
		return
	}
	if res := q.Get("resource"); res != "" && resourceBase(res) != s.resource(r) {
		fail("invalid_target", "unknown resource")
		return
	}
	now := s.now()
	req := &authRequest{
		ID: randutil.Token(16), ClientID: c.ID, ClientName: c.Name, RedirectURI: redirect, RedirectSet: q.Get("redirect_uri") != "",
		Challenge: q.Get("code_challenge"), State: q.Get("state"), Scope: q.Get("scope"), IP: clientKey(r), Expires: now.Add(requestTTL),
		exempt: s.d.Auth.RateExempt(httpx.ClientIP(r.Context())),
	}
	if req.exempt {
		req.IP = httpx.ClientIP(r.Context()).Unmap().String()
	}
	s.mu.Lock()
	s.sweep(now)
	total, mine, held := 0, 0, 0
	var oldest *authRequest
	for _, p := range s.requests {
		if p.exempt {
			if p.IP != req.IP {
				continue
			}
			held++
			if oldest == nil || p.Expires.Before(oldest.Expires) {
				oldest = p
			}
			continue
		}
		total++
		if p.IP == req.IP {
			mine++
		}
	}
	if req.exempt && held >= maxExempt {
		delete(s.requests, oldest.ID)
	}
	if !req.exempt && (total >= maxPending || mine >= maxPerIP) {
		s.mu.Unlock()
		fail("temporarily_unavailable", "too many pending sign-ins")
		return
	}
	s.requests[req.ID] = req
	s.mu.Unlock()
	target := "/oauth/consent?request=" + url.QueryEscape(req.ID)
	if s.d.Consent != nil {
		target = s.d.Consent(r, target)
	}
	if s.d.EnterCookie != nil && strings.HasPrefix(target, "/") {
		s.d.EnterCookie(w)
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, target, http.StatusFound)
}

func (s *Service) sweep(now time.Time) {
	for id, r := range s.requests {
		if now.After(r.Expires) {
			delete(s.requests, id)
		}
	}
	for id, c := range s.codes {
		if now.After(c.Expires) {
			delete(s.codes, id)
		}
	}
	for ip, times := range s.regs {
		if times = slices.DeleteFunc(times, func(t time.Time) bool { return now.Sub(t) >= unusedKeep }); len(times) == 0 {
			delete(s.regs, ip)
		} else {
			s.regs[ip] = times
		}
	}
}

func clientKey(r *http.Request) string {
	return httpx.LimitAddr(httpx.ClientIP(r.Context())).String()
}

type Request struct {
	ID          string    `json:"id"`
	ClientName  string    `json:"client_name"`
	RedirectURI string    `json:"redirect_uri"`
	ExpiresAt   time.Time `json:"expires_at"`
}

var ErrNoRequest = errors.New("sign-in request is unknown or expired")

func (s *Service) Request(id string) (*Request, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.requests[id]
	if !ok || s.now().After(r.Expires) {
		return nil, ErrNoRequest
	}
	return &Request{ID: r.ID, ClientName: r.ClientName, RedirectURI: r.RedirectURI, ExpiresAt: r.Expires}, nil
}

func ScopesFor(access string, destructive, sudo bool) []string {
	if access != AccessWrite {
		return []string{"*:read"}
	}
	scopes := []string{"*"}
	if destructive {
		scopes = append(scopes, auth.ScopeMCPDestructive)
	}
	if sudo {
		scopes = append(scopes, auth.ScopeSudo)
	}
	return scopes
}

func (s *Service) Decide(id, actor, sessionID string, approve bool, scopes []string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.requests[id]
	if !ok || s.now().After(r.Expires) {
		return "", ErrNoRequest
	}
	delete(s.requests, id)
	if !approve {
		return redirectWith(r.RedirectURI, map[string]string{"error": "access_denied", "error_description": "the user denied access", "state": r.State}), nil
	}
	code := randutil.Token(32)
	s.codes[hashSecret(code)] = &authCode{ClientID: r.ClientID, RedirectURI: r.RedirectURI, RedirectSet: r.RedirectSet, Challenge: r.Challenge, Actor: actor, SessionID: sessionID, Scopes: scopes, Expires: s.now().Add(codeTTL)}
	return redirectWith(r.RedirectURI, map[string]string{"code": code, "state": r.State}), nil
}

func redirectMatches(c *authCode, got string) bool {
	if got == "" {
		return !c.RedirectSet
	}
	return got == c.RedirectURI
}

func pkceOK(verifier, challenge string) bool {
	if len(verifier) < 43 || len(verifier) > 128 {
		return false
	}
	h := sha256.Sum256([]byte(verifier))
	got := base64.RawURLEncoding.EncodeToString(h[:])
	return subtle.ConstantTimeCompare([]byte(got), []byte(challenge)) == 1
}

func tokenName(client string) string {
	n := strings.Trim(nameRe.ReplaceAllString(strings.ToLower(client), "-"), "-")
	if len(n) > 40 {
		n = n[:40]
	}
	if n == "" {
		n = "client"
	}
	return "oauth-" + n
}

func (s *Service) issue(ctx context.Context, grant, clientName string, scopes, sources, blocked []string) (string, string, error) {
	exp := s.now().Add(AccessTTL)
	raw, t, err := s.d.Auth.CreateToken(ctx, auth.TokenSpec{Name: tokenName(clientName), Scopes: scopes, Sources: sources, Blocked: blocked, ExpiresAt: &exp, Grant: grant})
	if err != nil {
		return "", "", err
	}
	return raw, t.ID, nil
}

func tokenResponse(w http.ResponseWriter, access, refresh string, scopes []string) {
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token":  access,
		"token_type":    "Bearer",
		"expires_in":    int(AccessTTL.Seconds()),
		"refresh_token": refresh,
		"scope":         strings.Join(scopes, " "),
	})
}

func (s *Service) token(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		oauthError(w, http.StatusMethodNotAllowed, "invalid_request", "use POST")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "body must be form-encoded")
		return
	}
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		s.exchangeCode(w, r)
	case "refresh_token":
		s.refresh(w, r)
	default:
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type", "use authorization_code or refresh_token")
	}
}

func (s *Service) exchangeCode(w http.ResponseWriter, r *http.Request) {
	f := r.PostForm
	key := hashSecret(f.Get("code"))
	s.mu.Lock()
	c, ok := s.codes[key]
	delete(s.codes, key)
	s.mu.Unlock()
	if !ok || s.now().After(c.Expires) || c.ClientID != f.Get("client_id") || !redirectMatches(c, f.Get("redirect_uri")) {
		oauthError(w, http.StatusBadRequest, "invalid_grant", "the code is unknown, expired or issued to another client")
		return
	}
	if !pkceOK(f.Get("code_verifier"), c.Challenge) {
		oauthError(w, http.StatusBadRequest, "invalid_grant", "code_verifier does not match")
		return
	}
	ctx := r.Context()
	if !s.d.Auth.SessionActive(ctx, c.SessionID) {
		oauthError(w, http.StatusBadRequest, "invalid_grant", "the session that approved the code has ended")
		return
	}
	cl, err := s.d.Store.Q.GetOAuthClient(ctx, c.ClientID)
	if err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_client", "unknown client")
		return
	}
	id := uuid.Must(uuid.NewV7()).String()
	refresh := refreshPrefix + randutil.Token(32)
	scopes, _ := json.Marshal(c.Scopes)
	now := s.now()
	err = s.d.Store.Q.CreateOAuthGrant(ctx, db.CreateOAuthGrantParams{
		ID: id, ClientID: cl.ID, Actor: c.Actor, Scopes: string(scopes), RefreshHash: hashSecret(refresh),
		CreatedAt: now, RefreshedAt: now, ExpiresAt: now.Add(RefreshTTL),
	})
	if err != nil {
		slog.Error("oauth grant", "err", err)
		oauthError(w, http.StatusInternalServerError, "server_error", "cannot issue a token")
		return
	}
	access, tokenID, err := s.issue(ctx, id, cl.Name, c.Scopes, nil, nil)
	if err == nil {
		err = s.d.Store.Q.SetOAuthGrantToken(ctx, db.SetOAuthGrantTokenParams{TokenID: tokenID, ID: id})
	}
	if err == nil {
		err = s.d.Store.Q.InsertOAuthRefresh(ctx, db.InsertOAuthRefreshParams{Hash: hashSecret(refresh), GrantID: id, CreatedAt: now})
	}
	if err != nil {
		_, _ = s.d.Store.Q.DeleteOAuthGrant(ctx, id)
		slog.Error("oauth issue", "err", err)
		oauthError(w, http.StatusInternalServerError, "server_error", "cannot issue a token")
		return
	}
	s.changed("oauthGrantCreated", id)
	tokenResponse(w, access, refresh, c.Scopes)
}

var errStaleRefresh = errors.New("stale refresh token")

func (s *Service) refresh(w http.ResponseWriter, r *http.Request) {
	f := r.PostForm
	ctx := r.Context()
	presented := hashSecret(f.Get("refresh_token"))
	now := s.now()
	rt, err := s.d.Store.Q.GetOAuthRefresh(ctx, presented)
	var g db.OauthGrant
	if err == nil {
		g, err = s.d.Store.Q.GetOAuthGrant(ctx, rt.GrantID)
	}
	if err != nil || g.ClientID != f.Get("client_id") || now.After(g.ExpiresAt) || rt.UsedAt.Valid && now.Sub(rt.UsedAt.Time) >= RefreshReuse {
		oauthError(w, http.StatusBadRequest, "invalid_grant", "the refresh token is unknown, expired or revoked")
		return
	}
	var sources, blocked []string
	_ = json.Unmarshal([]byte(g.Sources), &sources)
	_ = json.Unmarshal([]byte(g.BlockedSources), &blocked)
	cl, err := s.d.Store.Q.GetOAuthClient(ctx, g.ClientID)
	if err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_client", "unknown client")
		return
	}
	if ip := httpx.ClientIP(ctx); !s.d.Auth.AddrAllowed(sources, blocked, ip) {
		if s.d.OnRefused != nil {
			s.d.OnRefused(g.ID, tokenName(cl.Name), ip)
		}
		oauthError(w, http.StatusBadRequest, "invalid_grant", "this connection is not allowed from this address")
		return
	}
	var scopes []string
	_ = json.Unmarshal([]byte(g.Scopes), &scopes)
	access, tokenID, err := s.issue(ctx, g.ID, cl.Name, scopes, sources, blocked)
	if err != nil {
		slog.Error("oauth issue", "err", err)
		oauthError(w, http.StatusInternalServerError, "server_error", "cannot issue a token")
		return
	}
	refresh := refreshPrefix + randutil.Token(32)
	err = s.d.Store.Tx(ctx, func(q *db.Queries) error {
		if _, err := q.GetOAuthRefresh(ctx, presented); err != nil {
			return errStaleRefresh
		}
		if err := q.UseOAuthRefresh(ctx, db.UseOAuthRefreshParams{UsedAt: store.NullTime(now), Hash: presented}); err != nil {
			return err
		}
		if err := q.InsertOAuthRefresh(ctx, db.InsertOAuthRefreshParams{Hash: hashSecret(refresh), GrantID: g.ID, CreatedAt: now}); err != nil {
			return err
		}
		n, err := q.RefreshOAuthGrant(ctx, db.RefreshOAuthGrantParams{RefreshHash: hashSecret(refresh), TokenID: tokenID, RefreshedAt: now, ExpiresAt: now.Add(RefreshTTL), ID: g.ID})
		if err != nil {
			return err
		}
		if n == 0 {
			return errStaleRefresh
		}
		if err := q.SyncGrantTokenSources(ctx, tokenID); err != nil {
			return err
		}
		return q.TrimOAuthRefresh(ctx, db.TrimOAuthRefreshParams{GrantID: g.ID, Keep: refreshKeep})
	})
	if err != nil {
		_ = s.d.Auth.DeleteToken(ctx, tokenID)
		if errors.Is(err, errStaleRefresh) || errors.Is(err, sql.ErrNoRows) {
			oauthError(w, http.StatusBadRequest, "invalid_grant", "the refresh token is unknown, expired or revoked")
			return
		}
		slog.Error("oauth refresh", "err", err)
		oauthError(w, http.StatusInternalServerError, "server_error", "cannot issue a token")
		return
	}
	s.changed("oauthGrantRefreshed", g.ID)
	tokenResponse(w, access, refresh, scopes)
}

type Grant struct {
	ID          string    `json:"id"`
	ClientName  string    `json:"client_name"`
	Actor       string    `json:"actor"`
	Scopes      []string  `json:"scopes"`
	CreatedAt   time.Time `json:"created_at"`
	RefreshedAt time.Time `json:"refreshed_at"`
	ExpiresAt   time.Time `json:"expires_at"`
	Sources     []string  `json:"sources" doc:"The connection works only from these sources; empty allows any"`
	Blocked     []string  `json:"blocked_sources" doc:"The connection never works from these sources"`
}

func (s *Service) Grants(ctx context.Context) ([]Grant, error) {
	rows, err := s.d.Store.Q.ListOAuthGrants(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Grant, 0, len(rows))
	for _, g := range rows {
		v := Grant{ID: g.ID, ClientName: g.ClientName, Actor: g.Actor, CreatedAt: g.CreatedAt, RefreshedAt: g.RefreshedAt, ExpiresAt: g.ExpiresAt, Scopes: []string{}, Sources: []string{}, Blocked: []string{}}
		_ = json.Unmarshal([]byte(g.Scopes), &v.Scopes)
		_ = json.Unmarshal([]byte(g.Sources), &v.Sources)
		_ = json.Unmarshal([]byte(g.BlockedSources), &v.Blocked)
		out = append(out, v)
	}
	return out, nil
}

var (
	ErrNoGrant        = errors.New("connection not found")
	ErrInvalidSources = errors.New("invalid sources")
)

func (s *Service) SetSources(ctx context.Context, id string, sources, blocked []string) (*Grant, error) {
	var err error
	if sources, err = auth.NormalizeSources(sources); err != nil {
		return nil, fmt.Errorf("%w: sources: %w", ErrInvalidSources, err)
	}
	if blocked, err = auth.NormalizeSources(blocked); err != nil {
		return nil, fmt.Errorf("%w: blocked_sources: %w", ErrInvalidSources, err)
	}
	a, _ := json.Marshal(sources)
	b, _ := json.Marshal(blocked)
	err = s.d.Store.Tx(ctx, func(q *db.Queries) error {
		n, err := q.UpdateOAuthGrantSources(ctx, db.UpdateOAuthGrantSourcesParams{Sources: string(a), BlockedSources: string(b), ID: id})
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNoGrant
		}
		return q.SetGrantTokenSources(ctx, db.SetGrantTokenSourcesParams{AllowedCidrs: string(a), BlockedSources: string(b), GrantID: sql.NullString{String: id, Valid: true}})
	})
	if err != nil {
		return nil, err
	}
	s.changed("oauthGrantUpdated", id)
	list, err := s.Grants(ctx)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].ID == id {
			return &list[i], nil
		}
	}
	return nil, ErrNoGrant
}

func (s *Service) Revoke(ctx context.Context, id string) error {
	n, err := s.d.Store.Q.DeleteOAuthGrant(ctx, id)
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNoGrant
	}
	s.changed("oauthGrantRevoked", id)
	return nil
}

func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		s.prune(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *Service) prune(ctx context.Context) {
	now := s.now()
	_, _ = s.d.Store.Q.PruneOAuthGrants(ctx, now)
	_ = s.d.Store.Q.PruneOAuthRefresh(ctx, store.NullTime(now.Add(-RefreshReuse)))
	_ = s.d.Store.Q.PruneOAuthTokens(ctx, store.NullTime(now))
	_ = s.d.Store.Q.PruneOAuthClients(ctx, now.Add(-clientKeep))
	s.mu.Lock()
	s.sweep(now)
	s.mu.Unlock()
}

func resourceBase(res string) string {
	if strings.Contains(res, "#") {
		return ""
	}
	if i := strings.IndexByte(res, '?'); i >= 0 {
		res = res[:i]
	}
	return strings.TrimSuffix(res, "/")
}
