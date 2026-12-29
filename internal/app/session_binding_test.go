package app

import (
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/coder/websocket"
)

func signedInClient(t *testing.T, a *App, srv *httptest.Server) *client {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	hc := *srv.Client()
	hc.Jar = jar
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c := &client{t: t, base: srv.URL, http: &hc}
	c.do("GET", "/secret-entry-path", nil)
	tok, err := a.Auth.IssueSetupToken(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	const pw = "a very long password"
	_, step := c.do("POST", "/api/v1/auth/setup", map[string]any{"token": tok, "username": "admin", "password": pw})
	code, sess := c.do("POST", "/api/v1/auth/login/totp", map[string]any{"challenge": step["challenge"], "code": "-"})
	if code != http.StatusOK {
		t.Fatalf("sign-in: %d %v", code, sess)
	}
	c.csrf = sess["csrf_token"].(string)
	if code, body := c.do("POST", "/api/v1/account/sudo/password", map[string]any{"password": pw}); code != http.StatusOK {
		t.Fatalf("sudo: %d %v", code, body)
	}
	return c
}

func TestSessionCookieNeedsItsSecret(t *testing.T) {
	a, srv := newTestApp(t)
	c := signedInClient(t, a, srv)
	bare := &client{t: t, base: srv.URL, http: c.http}

	code, st := bare.do("GET", "/api/v1/auth/status", nil)
	if code != http.StatusOK || st["authenticated"] != false || st["csrf_token"] != nil {
		t.Fatalf("status by the cookie alone: %d %v", code, st)
	}
	if _, st := c.do("GET", "/api/v1/auth/status", nil); st["authenticated"] != true || st["sudo_until"] == nil {
		t.Fatalf("status of the session: %v", st)
	}
	for _, path := range []string{"/api/v1/account", "/api/v1/audit", "/api/openapi.json", "/api/v1/audit/export?format=csv"} {
		if code, body := bare.do("GET", path, nil); code != http.StatusUnauthorized {
			t.Errorf("GET %s by the cookie alone: %d %v", path, code, body)
		}
		if code, body := c.do("GET", path, nil); code != http.StatusOK {
			t.Errorf("GET %s: %d %v", path, code, body)
		}
	}
	if code, _ := bare.do("POST", "/api/v1/tokens", map[string]any{"name": "x", "scopes": []string{"*"}}); code != http.StatusUnauthorized {
		t.Errorf("POST by the cookie alone: %d", code)
	}
	wrong := &client{t: t, base: srv.URL, http: c.http, csrf: "wrong"}
	if code, _ := wrong.do("GET", "/api/v1/account", nil); code != http.StatusUnauthorized {
		t.Errorf("GET with a wrong secret: %d", code)
	}
}

func TestDownloadLinkCarriesTheSession(t *testing.T) {
	a, srv := newTestApp(t)
	c := signedInClient(t, a, srv)
	bare := &client{t: t, base: srv.URL, http: c.http}
	link := func(path string) string {
		t.Helper()
		code, out := c.do("POST", "/api/v1/account/download-link", map[string]any{"path": path})
		if code != http.StatusOK {
			t.Fatalf("link for %s: %d %v", path, code, out)
		}
		return out["url"].(string)
	}
	csv := link("/api/v1/audit/export?format=csv")
	for _, u := range []string{csv, csv, link("/api/openapi.json"), link("/api/v1/audit?operation=caf%C3%A9%20x")} {
		if code, _ := bare.do("GET", u, nil); code != http.StatusOK {
			t.Errorf("signed %s: %d", u, code)
		}
	}
	stranger := &client{t: t, base: srv.URL, http: srv.Client()}
	entry, _ := url.Parse(srv.URL)
	for _, ck := range c.http.Jar.Cookies(entry) {
		if ck.Name == "__Host-ingrest_entry" {
			jar, _ := cookiejar.New(nil)
			ck.Secure, ck.Path = true, "/"
			jar.SetCookies(entry, []*http.Cookie{ck})
			stranger.http = &http.Client{Transport: srv.Client().Transport, Jar: jar}
		}
	}
	if code, _ := stranger.do("GET", csv, nil); code != http.StatusUnauthorized {
		t.Errorf("signed address without the session cookie: %d", code)
	}
	for name, u := range map[string]string{
		"another query":   strings.Replace(csv, "format=csv", "format=jsonl", 1),
		"another address": strings.Replace(csv, "/audit/export?format=csv", "/account?x=1", 1),
		"more after it":   csv + "&format=jsonl",
		"a later end":     strings.Replace(csv, "link_ticket=", "link_ticket=9", 1),
	} {
		if code, _ := bare.do("GET", u, nil); code != http.StatusUnauthorized {
			t.Errorf("%s: %d", name, code)
		}
	}
	if code, _ := bare.do("POST", link("/api/v1/auth/logout"), nil); code != http.StatusUnauthorized {
		t.Errorf("signed address used for a change: %d", code)
	}
	if code, _ := c.do("POST", "/api/v1/account/download-link", map[string]any{"path": "//other.example/api/"}); code != http.StatusUnprocessableEntity {
		t.Errorf("link to another host: %d", code)
	}
}

func TestWebSocketCarriesTheSecret(t *testing.T) {
	a, srv := newTestApp(t)
	c := signedInClient(t, a, srv)
	dial := func(protocols ...string) (*websocket.Conn, error) {
		conn, res, err := websocket.Dial(t.Context(), srv.URL+"/api/v1/ws", &websocket.DialOptions{HTTPClient: c.http, Subprotocols: protocols})
		if res != nil && res.Body != nil {
			_ = res.Body.Close()
		}
		return conn, err
	}
	for _, protocols := range [][]string{nil, {"ingrest"}, {"ingrest", "csrf.wrong"}} {
		if conn, err := dial(protocols...); err == nil {
			_ = conn.CloseNow()
			t.Errorf("opened with %v", protocols)
		}
	}
	conn, err := dial("ingrest", "csrf."+c.csrf)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.CloseNow() }()
	if got := conn.Subprotocol(); got != "ingrest" {
		t.Fatalf("subprotocol %q", got)
	}
}
