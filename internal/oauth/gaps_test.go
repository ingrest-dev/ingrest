package oauth

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/danielgtaylor/huma/v2/humatest"
	"github.com/go-chi/chi/v5"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
)

const cb = "http://localhost:33418/callback"

type flow struct {
	t         *testing.T
	s         *Service
	as        *auth.Service
	h         http.Handler
	client    string
	sess      string
	verifier  string
	challenge string
}

func newFlow(t *testing.T, uris ...string) *flow {
	t.Helper()
	s, as, h := newTestService(t)
	if len(uris) == 0 {
		uris = []string{cb}
	}
	body, _ := json.Marshal(map[string]any{"client_name": "Claude Code", "redirect_uris": uris})
	reg := call(t, h, http.MethodPost, entry+"/oauth/register", "application/json", string(body))
	if reg.Code != http.StatusCreated {
		t.Fatalf("register %d %s", reg.Code, reg.Body)
	}
	f := &flow{t: t, s: s, as: as, h: h, client: decode(t, reg)["client_id"].(string), sess: testSession(t, s, time.Hour), verifier: strings.Repeat("v", 50)}
	sum := sha256.Sum256([]byte(f.verifier))
	f.challenge = base64.RawURLEncoding.EncodeToString(sum[:])
	return f
}

func (f *flow) query(edit func(url.Values)) url.Values {
	q := url.Values{"response_type": {"code"}, "client_id": {f.client}, "redirect_uri": {cb}, "code_challenge": {f.challenge}, "code_challenge_method": {"S256"}, "state": {"st"}}
	if edit != nil {
		edit(q)
	}
	return q
}

func (f *flow) code(edit func(url.Values), scopes []string) string {
	f.t.Helper()
	w := call(f.t, f.h, http.MethodGet, entry+"/oauth/authorize?"+f.query(edit).Encode(), "", "")
	loc, _ := url.Parse(w.Header().Get("Location"))
	id := loc.Query().Get("request")
	if w.Code != http.StatusFound || id == "" {
		f.t.Fatalf("authorize %d %s", w.Code, w.Body)
	}
	redirect, err := f.s.Decide(id, "admin", f.sess, true, scopes)
	if err != nil {
		f.t.Fatal(err)
	}
	u, _ := url.Parse(redirect)
	return u.Query().Get("code")
}

func (f *flow) exchange(code string, edit func(url.Values)) (int, map[string]any) {
	f.t.Helper()
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {f.client}, "redirect_uri": {cb}, "code_verifier": {f.verifier}}
	if edit != nil {
		edit(form)
	}
	w := call(f.t, f.h, http.MethodPost, entry+"/oauth/token", "application/x-www-form-urlencoded", form.Encode())
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func (f *flow) grants() int {
	f.t.Helper()
	g, err := f.s.Grants(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	return len(g)
}

func TestAuthorizeRefusals(t *testing.T) {
	f := newFlow(t, cb, "https://app.example/cb")
	for name, edit := range map[string]func(url.Values){
		"no pkce method":           func(q url.Values) { q.Del("code_challenge_method") },
		"plain pkce":               func(q url.Values) { q.Set("code_challenge_method", "plain") },
		"short challenge":          func(q url.Values) { q.Set("code_challenge", strings.Repeat("a", 42)) },
		"long challenge":           func(q url.Values) { q.Set("code_challenge", strings.Repeat("a", 129)) },
		"no challenge":             func(q url.Values) { q.Del("code_challenge") },
		"unknown client":           func(q url.Values) { q.Set("client_id", "nope") },
		"no redirect, two choices": func(q url.Values) { q.Del("redirect_uri") },
		"redirect with a suffix":   func(q url.Values) { q.Set("redirect_uri", cb+"/x") },
		"redirect with a query":    func(q url.Values) { q.Set("redirect_uri", cb+"?next=https://evil.example") },
		"implicit flow":            func(q url.Values) { q.Set("response_type", "token") },
	} {
		w := call(t, f.h, http.MethodGet, entry+"/oauth/authorize?"+f.query(edit).Encode(), "", "")
		if w.Code != http.StatusBadRequest || w.Header().Get("Location") != "" {
			t.Errorf("%s: %d Location %q", name, w.Code, w.Header().Get("Location"))
		}
	}
	if len(f.s.requests) != 0 {
		t.Fatalf("refused sign-ins left %d pending requests", len(f.s.requests))
	}
}

func TestRegisterRefusals(t *testing.T) {
	_, _, h := newTestService(t)
	for name, c := range map[string]struct {
		method, body string
		want         int
	}{
		"get":           {http.MethodGet, "", http.StatusMethodNotAllowed},
		"not json":      {http.MethodPost, "{", http.StatusBadRequest},
		"no uris":       {http.MethodPost, `{"client_name":"x","redirect_uris":[]}`, http.StatusBadRequest},
		"eleven uris":   {http.MethodPost, `{"client_name":"x","redirect_uris":[` + strings.TrimSuffix(strings.Repeat(`"https://a.example/cb",`, 11), ",") + `]}`, http.StatusBadRequest},
		"fragment":      {http.MethodPost, `{"client_name":"x","redirect_uris":["https://a.example/cb#x"]}`, http.StatusBadRequest},
		"userinfo":      {http.MethodPost, `{"client_name":"x","redirect_uris":["https://user@a.example/cb"]}`, http.StatusBadRequest},
		"plain http":    {http.MethodPost, `{"client_name":"x","redirect_uris":["http://a.example/cb"]}`, http.StatusBadRequest},
		"secret auth":   {http.MethodPost, `{"client_name":"x","redirect_uris":["https://a.example/cb"],"token_endpoint_auth_method":"client_secret_basic"}`, http.StatusBadRequest},
		"https":         {http.MethodPost, `{"client_name":"x","redirect_uris":["https://a.example/cb"]}`, http.StatusCreated},
		"loopback ipv4": {http.MethodPost, `{"client_name":"x","redirect_uris":["http://127.0.0.1:9/cb"]}`, http.StatusCreated},
		"loopback ipv6": {http.MethodPost, `{"client_name":"x","redirect_uris":["http://[::1]:9/cb"]}`, http.StatusCreated},
	} {
		if w := call(t, h, c.method, entry+"/oauth/register", "application/json", c.body); w.Code != c.want {
			t.Errorf("%s: %d %s, want %d", name, w.Code, w.Body, c.want)
		}
	}
}

func TestTokenExchangeRefusals(t *testing.T) {
	f := newFlow(t)
	read := ScopesFor(AccessRead, false, false)
	for name, c := range map[string]struct {
		authorize func(url.Values)
		exchange  func(url.Values)
		keeps     bool
	}{
		"another client":        {nil, func(v url.Values) { v.Set("client_id", "other") }, false},
		"another redirect":      {nil, func(v url.Values) { v.Set("redirect_uri", "http://localhost:33418/other") }, false},
		"redirect left out":     {nil, func(v url.Values) { v.Del("redirect_uri") }, false},
		"no verifier":           {nil, func(v url.Values) { v.Del("code_verifier") }, false},
		"short verifier":        {nil, func(v url.Values) { v.Set("code_verifier", strings.Repeat("v", 42)) }, false},
		"long verifier":         {nil, func(v url.Values) { v.Set("code_verifier", strings.Repeat("v", 129)) }, false},
		"verifier of another":   {nil, func(v url.Values) { v.Set("code_verifier", strings.Repeat("w", 50)) }, false},
		"redirect added later":  {func(q url.Values) { q.Del("redirect_uri") }, func(v url.Values) { v.Set("redirect_uri", "http://localhost:33418/other") }, false},
		"unsupported grant":     {nil, func(v url.Values) { v.Set("grant_type", "password") }, true},
		"client credentials":    {nil, func(v url.Values) { v.Set("grant_type", "client_credentials") }, true},
		"empty grant type":      {nil, func(v url.Values) { v.Del("grant_type") }, true},
		"code as refresh token": {nil, func(v url.Values) { v.Set("grant_type", "refresh_token"); v.Set("refresh_token", v.Get("code")) }, true},
	} {
		code := f.code(c.authorize, read)
		if c.keeps {
			code = "unused-" + code
		}
		if status, out := f.exchange(code, c.exchange); status != http.StatusBadRequest || out["access_token"] != nil {
			t.Errorf("%s: %d %v", name, status, out)
		}
		if status, _ := f.exchange(code, nil); !c.keeps && status != http.StatusBadRequest {
			t.Errorf("%s: the code worked after a failed exchange: %d", name, status)
		}
		if n := f.grants(); n != 0 {
			t.Fatalf("%s: %d grants after refusals", name, n)
		}
	}

	if status, _ := f.exchange("nope", nil); status != http.StatusBadRequest {
		t.Fatalf("unknown code: %d", status)
	}
	if status, out := f.exchange(f.code(func(q url.Values) { q.Del("redirect_uri") }, read), func(v url.Values) { v.Del("redirect_uri") }); status != http.StatusOK {
		t.Fatalf("default redirect, left out at the exchange: %d %v", status, out)
	}

	code := f.code(nil, read)
	now := f.s.now
	f.s.now = func() time.Time { return now().Add(codeTTL + time.Second) }
	if status, _ := f.exchange(code, nil); status != http.StatusBadRequest {
		t.Fatalf("expired code: %d", status)
	}
	f.s.now = now

	code = f.code(nil, read)
	if n := f.grants(); n != 1 {
		t.Fatalf("%d grants, want only the one from the good exchange", n)
	}
	if _, err := f.s.d.Store.DB.ExecContext(t.Context(), "DELETE FROM oauth_clients WHERE id = ?", f.client); err != nil {
		t.Fatal(err)
	}
	if status, out := f.exchange(code, nil); status != http.StatusBadRequest || out["error"] != "invalid_client" {
		t.Fatalf("deleted client: %d %v", status, out)
	}
	if n := f.grants(); n != 0 {
		t.Fatalf("%d grants survived their client", n)
	}
	if w := call(t, f.h, http.MethodGet, entry+"/oauth/token?grant_type=authorization_code", "", ""); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("token by GET: %d", w.Code)
	}
}

func TestRefreshRefusals(t *testing.T) {
	f := newFlow(t)
	_, out := f.exchange(f.code(nil, ScopesFor(AccessWrite, false, false)), nil)
	refresh := out["refresh_token"].(string)
	access := out["access_token"].(string)
	form := func(client string) string {
		return url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {client}}.Encode()
	}
	if w := call(t, f.h, http.MethodPost, entry+"/oauth/token", "application/x-www-form-urlencoded", form("other")); w.Code != http.StatusBadRequest {
		t.Fatalf("refresh by another client: %d", w.Code)
	}
	if _, err := f.as.TokenPrincipal(t.Context(), access, netip.MustParseAddr("127.0.0.1")); err != nil {
		t.Fatalf("a refused refresh killed the live token: %v", err)
	}
	now := f.s.now
	f.s.now = func() time.Time { return now().Add(RefreshTTL + time.Hour) }
	if w := call(t, f.h, http.MethodPost, entry+"/oauth/token", "application/x-www-form-urlencoded", form(f.client)); w.Code != http.StatusBadRequest {
		t.Fatalf("expired grant refreshed: %d", w.Code)
	}
	f.s.now = now
	w := call(t, f.h, http.MethodPost, entry+"/oauth/token", "application/x-www-form-urlencoded", form(f.client))
	if w.Code != http.StatusOK || decode(t, w)["scope"] != "*" {
		t.Fatalf("refresh: %d %s", w.Code, w.Body)
	}
}

func TestPendingRequests(t *testing.T) {
	f := newFlow(t)
	w := call(t, f.h, http.MethodGet, entry+"/oauth/authorize?"+f.query(nil).Encode(), "", "")
	loc, _ := url.Parse(w.Header().Get("Location"))
	id := loc.Query().Get("request")
	now := f.s.now
	f.s.now = func() time.Time { return now().Add(requestTTL + time.Second) }
	if _, err := f.s.Request(id); err == nil {
		t.Fatal("an expired request still shows")
	}
	if _, err := f.s.Decide(id, "admin", f.sess, true, ScopesFor(AccessRead, false, false)); err == nil {
		t.Fatal("an expired request was approved")
	}
	f.s.now = now
	base := len(f.s.requests)
	for i := range maxPending + 1 {
		ip := "198.51.100." + strconv.Itoa(1+i/10)
		w := callFrom(t, f.h, ip, http.MethodGet, entry+"/oauth/authorize?"+f.query(func(q url.Values) { q.Set("state", strconv.Itoa(i)) }).Encode(), "", "")
		if want := i < maxPending-base; (w.Code == http.StatusFound) != want {
			t.Fatalf("request %d: %d %s", i, w.Code, w.Body)
		}
	}
	f.s.now = func() time.Time { return now().Add(requestTTL + time.Second) }
	for i := range maxPerIP + 1 {
		w := callFrom(t, f.h, "203.0.113.5", http.MethodGet, entry+"/oauth/authorize?"+f.query(nil).Encode(), "", "")
		if want := i < maxPerIP; (w.Code == http.StatusFound) != want {
			t.Fatalf("request %d from one address: %d %s", i, w.Code, w.Body)
		}
	}
	if w := callFrom(t, f.h, "203.0.113.6", http.MethodGet, entry+"/oauth/authorize?"+f.query(nil).Encode(), "", ""); w.Code != http.StatusFound {
		t.Fatalf("one address filled the share of another: %d", w.Code)
	}
	f.s.now = func() time.Time { return now().Add(2 * (requestTTL + time.Second)) }
	if w := call(t, f.h, http.MethodGet, entry+"/oauth/authorize?"+f.query(nil).Encode(), "", ""); w.Code != http.StatusFound {
		t.Fatalf("expired requests still fill the cap: %d", w.Code)
	}
	f.s.now = now
}

func TestConsentAPISequence(t *testing.T) {
	f := newFlow(t)
	sudo := time.Now().Add(time.Hour)
	mux := chi.NewMux()
	mux.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := &auth.Principal{Source: auth.SourceUI, Actor: "admin", SessionID: f.sess, CSRFToken: "c", SudoUntil: sudo}
			next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
		})
	})
	tapi := humatest.Wrap(t, humachi.New(mux, huma.DefaultConfig("t", "1")))
	f.s.Register(api.NewRegistry(tapi, audit.NewRecorder(f.s.d.Store)))
	do := func(name string, want int, method, path string, body any) map[string]any {
		t.Helper()
		args := []any{"X-CSRF-Token: c"}
		if body != nil {
			args = append(args, body)
		}
		resp := tapi.Do(method, path, args...)
		var out map[string]any
		_ = json.Unmarshal(resp.Body.Bytes(), &out)
		if resp.Code != want {
			t.Fatalf("%s: %s %s answered %d %s, want %d", name, method, path, resp.Code, resp.Body.String(), want)
		}
		return out
	}
	request := func() string {
		t.Helper()
		w := call(t, f.h, http.MethodGet, entry+"/oauth/authorize?"+f.query(nil).Encode(), "", "")
		loc, _ := url.Parse(w.Header().Get("Location"))
		return loc.Query().Get("request")
	}

	do("unknown request", 404, "GET", "/oauth/requests/nope", nil)
	id := request()
	if r := do("request", 200, "GET", "/oauth/requests/"+id, nil); r["client_name"] != "Claude Code" || r["redirect_uri"] != cb {
		t.Fatalf("request: %v", r)
	}
	sudo = time.Time{}
	do("approve without sudo", 403, "POST", "/oauth/requests/"+id+"/approve", map[string]any{"access": "write"})
	sudo = time.Now().Add(time.Hour)
	do("approve with a bad access", 422, "POST", "/oauth/requests/"+id+"/approve", map[string]any{"access": "admin"})

	for _, c := range []struct {
		access              string
		destructive, sudo   bool
		scope               string
		destructiveAllowed  bool
		sudoAllowed, writes bool
	}{
		{"read", true, true, "*:read", false, false, false},
		{"write", false, false, "*", false, false, true},
		{"write", true, false, "* mcp:destructive", true, false, true},
		{"write", true, true, "* mcp:destructive sudo", true, true, true},
	} {
		id := request()
		out := do("approve "+c.scope, 200, "POST", "/oauth/requests/"+id+"/approve", map[string]any{"access": c.access, "destructive": c.destructive, "sudo": c.sudo})
		do("approve twice", 404, "POST", "/oauth/requests/"+id+"/approve", map[string]any{"access": c.access})
		u, _ := url.Parse(out["redirect"].(string))
		status, tok := f.exchange(u.Query().Get("code"), nil)
		if status != 200 || tok["scope"] != c.scope {
			t.Fatalf("approve %s: %d %v", c.scope, status, tok)
		}
		p, err := f.as.TokenPrincipal(t.Context(), tok["access_token"].(string), netip.MustParseAddr("127.0.0.1"))
		if err != nil || p.Allows("sites:write") != c.writes || p.Allows(auth.ScopeMCPDestructive) != c.destructiveAllowed || p.Allows(auth.ScopeSudo) != c.sudoAllowed {
			t.Fatalf("approve %s: principal %+v %v", c.scope, p, err)
		}
	}

	id = request()
	out := do("deny", 200, "POST", "/oauth/requests/"+id+"/deny", nil)
	if u, _ := url.Parse(out["redirect"].(string)); u.Query().Get("error") != "access_denied" || u.Query().Get("code") != "" {
		t.Fatalf("deny redirect %v", out)
	}
	do("request after deny", 404, "GET", "/oauth/requests/"+id, nil)

	items := do("grants", 200, "GET", "/oauth/grants", nil)["items"].([]any)
	if len(items) != 4 {
		t.Fatalf("grants %v", items)
	}
	do("revoke unknown", 404, "DELETE", "/oauth/grants/01a16e00-0000-7000-8000-0000000000d1", nil)
	sudo = time.Time{}
	do("revoke without sudo", 403, "DELETE", "/oauth/grants/"+items[0].(map[string]any)["id"].(string), nil)
	sudo = time.Now().Add(time.Hour)
	for i, it := range items {
		do("revoke", 204, "DELETE", "/oauth/grants/"+it.(map[string]any)["id"].(string), nil)
		if left := do("grants after revoke", 200, "GET", "/oauth/grants", nil)["items"].([]any); len(left) != len(items)-i-1 {
			t.Fatalf("grants after %d revokes: %v", i+1, left)
		}
	}
}
