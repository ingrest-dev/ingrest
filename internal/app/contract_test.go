package app

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/mcpserver"
	"github.com/ingrest-dev/ingrest/internal/server"
)

var deviceOps = []string{"createBackupDevice", "updateBackupDevice", "runBackupDevice", "deleteBackupDevice", "createBackupOffer", "deleteBackupOffer"}

var publicOps = []string{"beginPasskeyLogin", "finishPasskeyLogin", "getAuthStatus", "login", "loginRecovery", "loginTOTP", "pairApp", "setup"}

var denialCodes = []string{"unauthorized", "scope", "sudo_required", "session_required"}

type contract struct {
	t       *testing.T
	a       *App
	handler http.Handler
	entry   *http.Cookie
	session *http.Cookie
	tokens  map[string]string
	next    int
}

func newContract(t *testing.T) *contract {
	t.Helper()
	t.Setenv("INVOCATION_ID", "")
	a, srv := newTestApp(t)
	jar, _ := cookiejar.New(nil)
	hc := srv.Client()
	hc.Jar = jar
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c := &client{t: t, base: srv.URL, http: hc}
	if code, _ := c.do("GET", "/secret-entry-path", nil); code != http.StatusFound {
		t.Fatalf("entry: %d", code)
	}
	setup, err := a.Auth.IssueSetupToken(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	code, step := c.do("POST", "/api/v1/auth/setup", map[string]any{"token": setup, "username": "admin", "password": "a very long password"})
	if code != http.StatusOK {
		t.Fatalf("setup: %d %v", code, step)
	}
	if code, body := c.do("POST", "/api/v1/auth/login/totp", map[string]any{"challenge": step["challenge"], "code": "-"}); code != http.StatusOK {
		t.Fatalf("login: %d %v", code, body)
	}
	k := &contract{t: t, a: a, handler: a.Server.Handler(), tokens: map[string]string{}}
	u, _ := url.Parse(srv.URL)
	for _, ck := range jar.Cookies(u) {
		switch ck.Name {
		case server.EntryCookie:
			k.entry = ck
		case server.SessionCookie:
			k.session = ck
		}
	}
	if k.entry == nil || k.session == nil {
		t.Fatalf("cookies %v", jar.Cookies(u))
	}
	return k
}

func (k *contract) token(scopes ...string) string {
	k.t.Helper()
	key := strings.Join(scopes, " ")
	if raw, ok := k.tokens[key]; ok {
		return raw
	}
	spec := auth.TokenSpec{Name: fmt.Sprintf("contract %d", len(k.tokens)), Scopes: scopes}
	if slices.Contains(scopes, auth.ScopeBackupsDevice) {
		spec.App = "linux"
	}
	raw, _, err := k.a.Auth.CreateToken(k.t.Context(), spec)
	if err != nil {
		k.t.Fatalf("token %v: %v", scopes, err)
	}
	k.tokens[key] = raw
	return raw
}

var pathParam = regexp.MustCompile(`\{[^}]+\}`)

type answer struct {
	status int
	code   string
}

func (k *contract) call(ctx context.Context, op *api.Op, bearer string, session bool) answer {
	k.next++
	path := pathParam.ReplaceAllString(op.Path, "x")
	req := httptest.NewRequestWithContext(ctx, op.Method, api.Prefix+path, nil)
	req.TLS = &tls.ConnectionState{}
	req.RemoteAddr = fmt.Sprintf("10.%d.%d.%d:40000", k.next>>16&255, k.next>>8&255, k.next&255)
	req.AddCookie(k.entry)
	if session {
		req.AddCookie(k.session)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	k.handler.ServeHTTP(rec, req)
	var body struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	return answer{rec.Code, body.Code}
}

func area(scope string) string {
	a, _, _ := strings.Cut(scope, ":")
	return a
}

func needsSudo(op *api.Op) bool { return op.Sudo || op.Destructive }

func exactScopes(op *api.Op) []string {
	s := []string{op.Scope}
	if needsSudo(op) {
		s = append(s, auth.ScopeSudo)
	}
	return s
}

func TestEveryOperationKeepsItsAuthContract(t *testing.T) {
	k := newContract(t)
	ops := k.a.Server.Registry().Ops()
	if len(ops) < 500 {
		t.Fatalf("only %d operations registered", len(ops))
	}
	var public []string
	for _, op := range ops {
		if op.Public {
			public = append(public, op.ID)
			continue
		}
		if op.Destructive && op.ReadOnly {
			t.Errorf("%s: destructive and read-only", op.ID)
		}
		if !op.ReadOnly && !op.SessionOnly && !strings.HasSuffix(op.Scope, ":write") && !slices.Contains(deviceOps, op.ID) {
			t.Errorf("%s: changes state with scope %q", op.ID, op.Scope)
		}
	}
	slices.Sort(public)
	if !slices.Equal(public, publicOps) {
		t.Errorf("public operations %v, want %v: a new public operation needs a security review", public, publicOps)
	}

	unrelated := k.token("zzz:write", auth.ScopeSudo, auth.ScopeMCPDestructive)
	for _, op := range ops {
		if op.Public {
			continue
		}
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		check := func(name string, got answer, status int, code string) {
			t.Helper()
			if got.status != status || got.code != code {
				t.Errorf("%s %s %s: %s answered %d %q, want %d %q", op.ID, op.Method, op.Path, name, got.status, got.code, status, code)
			}
		}
		check("no credentials", k.call(ctx, op, "", false), http.StatusUnauthorized, "unauthorized")
		if op.Scope == auth.ScopeBackupsDevice {
			if err := op.Permit(&auth.Principal{Source: auth.SourceUI, SessionID: "s", SudoUntil: time.Now().Add(time.Hour)}); err == nil {
				t.Errorf("%s: open to a browser session, it is only for a paired app", op.ID)
			}
		}
		if op.SessionOnly {
			check("a token", k.call(ctx, op, unrelated, false), http.StatusForbidden, "session_required")
		} else {
			check("an unrelated scope", k.call(ctx, op, unrelated, false), http.StatusForbidden, "scope")
			if strings.HasSuffix(op.Scope, ":write") {
				check("the read scope", k.call(ctx, op, k.token(area(op.Scope)+":read", auth.ScopeSudo), false), http.StatusForbidden, "scope")
			}
			if needsSudo(op) {
				check("no sudo", k.call(ctx, op, k.token(op.Scope), false), http.StatusForbidden, "scope")
			}
			raw := k.token(exactScopes(op)...)
			p, err := k.a.Auth.TokenPrincipal(ctx, raw, netip.MustParseAddr("10.255.0.1"))
			if err != nil {
				t.Fatalf("%s: token lookup: %v", op.ID, err)
			}
			if err := op.Permit(p); err != nil {
				t.Errorf("%s: exact scopes %v refused: %v", op.ID, exactScopes(op), err)
			}
			if op.ReadOnly {
				if got := k.call(ctx, op, raw, false); got.status == http.StatusUnauthorized || slices.Contains(denialCodes, got.code) {
					t.Errorf("%s: exact scopes %v answered %d %q", op.ID, exactScopes(op), got.status, got.code)
				}
			}
		}
		check("a session cookie without its secret", k.call(ctx, op, "", true), http.StatusUnauthorized, "unauthorized")
		cancel()
	}
}

func TestEveryMCPToolNeedsTheRightsOfItsOperation(t *testing.T) {
	t.Setenv("INVOCATION_ID", "")
	a, _ := newTestApp(t)
	m := mcpserver.New(a.Server.Registry(), refuseExec{t}, mcpserver.Deps{Store: a.Store})
	listed := func(scopes ...string) map[string]*mcp.Tool {
		t.Helper()
		ctx := t.Context()
		p := &auth.Principal{Source: auth.SourceToken, Actor: "token:contract", TokenID: "contract", Scopes: scopes}
		cs, ss := mcp.NewInMemoryTransports()
		if _, err := m.ForPrincipal(ctx, p, mcpserver.Conn{Profile: "full"}).Connect(ctx, ss, nil); err != nil {
			t.Fatal(err)
		}
		s, err := mcp.NewClient(&mcp.Implementation{Name: "contract"}, nil).Connect(ctx, cs, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.Close() }()
		out := map[string]*mcp.Tool{}
		for tl, err := range s.Tools(ctx, nil) {
			if err != nil {
				t.Fatal(err)
			}
			out[tl.Name] = tl
		}
		return out
	}
	var mcpOps []*api.Op
	for _, op := range a.Server.Registry().Ops() {
		if op.MCP() {
			mcpOps = append(mcpOps, op)
		}
	}
	all := listed("*", auth.ScopeSudo, auth.ScopeMCPDestructive)
	withoutDestructive := listed("*", auth.ScopeSudo)
	exact := map[string]map[string]*mcp.Tool{}
	readOf := map[string]map[string]*mcp.Tool{}
	none := listed("zzz:write", auth.ScopeSudo, auth.ScopeMCPDestructive)
	noSudo := listed("*", auth.ScopeMCPDestructive)
	for _, op := range mcpOps {
		name := mcpserver.ToolName(op)
		scopes := []string{op.Scope}
		if op.Sudo {
			scopes = append(scopes, auth.ScopeSudo)
		}
		if op.Destructive {
			scopes = append(scopes, auth.ScopeMCPDestructive)
		}
		key := strings.Join(scopes, " ")
		if exact[key] == nil {
			exact[key] = listed(scopes...)
		}
		if exact[key][name] == nil {
			t.Errorf("%s (%s): not listed for exact rights %v", name, op.ID, scopes)
		}
		if none[name] != nil {
			t.Errorf("%s (%s): listed for an unrelated scope", name, op.ID)
		}
		if op.Sudo && noSudo[name] != nil {
			t.Errorf("%s (%s): sudo tool listed without sudo", name, op.ID)
		}
		if strings.HasSuffix(op.Scope, ":write") {
			ar := area(op.Scope)
			if readOf[ar] == nil {
				readOf[ar] = listed(ar+":read", auth.ScopeSudo, auth.ScopeMCPDestructive)
			}
			if readOf[ar][name] != nil {
				t.Errorf("%s (%s): listed for %s:read", name, op.ID, ar)
			}
		}
		if op.Destructive && (withoutDestructive[name] != nil) != hasDryRun(all[name]) {
			t.Errorf("%s (%s): without mcp:destructive listed=%v, dry_run=%v", name, op.ID, withoutDestructive[name] != nil, hasDryRun(all[name]))
		}
	}
}

func hasDryRun(tl *mcp.Tool) bool {
	if tl == nil {
		return false
	}
	raw, _ := json.Marshal(tl.InputSchema)
	return strings.Contains(string(raw), `"dry_run"`)
}

type refuseExec struct{ t *testing.T }

func (r refuseExec) Execute(_ context.Context, _ *auth.Principal, c api.Call) (int, []byte, error) {
	r.t.Errorf("tool listing ran %s %s", c.Method, c.Target)
	return http.StatusForbidden, []byte(`{"detail":"contract test"}`), nil
}

func TestSecretAndRawConfigOperationsNeedSudo(t *testing.T) {
	k := newContract(t)
	secret := map[string]bool{
		"getStackFiles": true, "getStackVersion": true, "planStack": true, "getStackSeparation": true, "getContainerEnv": true,
		"rollbackConfigVersion": true, "updateSiteConf": true, "updateWebServerConf": true,
		"planLibraryChange": true, "planLibraryConfigure": true,
	}
	for _, op := range k.a.Server.Registry().Ops() {
		if secret[op.ID] {
			if !op.Sudo {
				t.Errorf("%s shows stored secrets or writes raw config and must need sudo", op.ID)
			}
			delete(secret, op.ID)
		}
	}
	for id := range secret {
		t.Errorf("%s is gone: update the list", id)
	}
}
