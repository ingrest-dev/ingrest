package app

import (
	"encoding/base64"
	"net/http"
	"net/http/cookiejar"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/auth/authtest"
)

func (c *client) fork(srv string, base *http.Client) *client {
	jar, _ := cookiejar.New(nil)
	hc := *base
	hc.Jar = jar
	n := &client{t: c.t, base: srv, http: &hc}
	if code, _ := n.do("GET", "/secret-entry-path", nil); code != http.StatusFound {
		c.t.Fatalf("entry: %d", code)
	}
	return n
}

func challengeOf(t *testing.T, body map[string]any) []byte {
	t.Helper()
	pk, _ := body["options"].(map[string]any)["publicKey"].(map[string]any)
	raw, err := base64.RawURLEncoding.DecodeString(pk["challenge"].(string))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestAccountPageSequence(t *testing.T) {
	a, srv := newTestApp(t)
	ctx := t.Context()
	base := srv.Client()
	base.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c := (&client{t: t}).fork(srv.URL, base)
	tok, err := a.Auth.IssueSetupToken(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const pw = "a very long password"
	code, step := c.do("POST", "/api/v1/auth/setup", map[string]any{"token": tok, "username": "admin", "password": pw})
	if code != 200 {
		t.Fatalf("setup: %d %v", code, step)
	}
	code, sess := c.do("POST", "/api/v1/auth/login/totp", map[string]any{"challenge": step["challenge"], "code": "-"})
	if code != 200 {
		t.Fatalf("login: %d %v", code, sess)
	}
	c.csrf = sess["csrf_token"].(string)

	expect := func(name string, wantCode int, wantProblem string, method, path string, body any) map[string]any {
		t.Helper()
		got, out := c.do(method, path, body)
		if got != wantCode || wantProblem != "" && out["code"] != wantProblem {
			t.Fatalf("%s: %s %s answered %d %v, want %d %q", name, method, path, got, out, wantCode, wantProblem)
		}
		return out
	}
	account := func() map[string]any {
		t.Helper()
		return expect("account", 200, "", "GET", "/api/v1/account", nil)
	}
	passkeys := func() []any {
		t.Helper()
		return expect("passkeys", 200, "", "GET", "/api/v1/account/passkeys", nil)["items"].([]any)
	}
	sessions := func(cl *client) []any {
		t.Helper()
		code, out := cl.do("GET", "/api/v1/account/sessions", nil)
		if code != 200 {
			return nil
		}
		return out["items"].([]any)
	}

	expect("username without sudo", 403, "sudo_required", "PUT", "/api/v1/account/username", map[string]any{"username": "ops"})
	expect("passkey begin without sudo", 403, "sudo_required", "POST", "/api/v1/account/passkeys/begin", nil)
	expect("sudo", 200, "", "POST", "/api/v1/account/sudo/password", map[string]any{"password": pw})
	expect("passkeys before a domain", 409, "passkeys_disabled", "POST", "/api/v1/account/passkeys/begin", nil)

	expect("username with a space", 400, "invalid_username", "PUT", "/api/v1/account/username", map[string]any{"username": "ad min"})
	expect("username with a zero width space", 400, "invalid_username", "PUT", "/api/v1/account/username", map[string]any{"username": "ad\u200bmin"})
	expect("username", 204, "", "PUT", "/api/v1/account/username", map[string]any{"username": "ops"})
	if acc := account(); acc["username"] != "ops" {
		t.Fatalf("account after rename: %v", acc)
	}
	other := c.fork(srv.URL, base)
	if code, _ := other.do("POST", "/api/v1/auth/login", map[string]any{"username": "admin", "password": pw}); code != 401 {
		t.Fatalf("old username signed in: %d", code)
	}

	a.Config.Origins = []string{authtest.Origin}
	if acc := account(); acc["passkeys_enabled"] != true || acc["passkey_domain"] != "panel.example.com" {
		t.Fatalf("account with a passkey domain: %v", acc)
	}
	begin := expect("passkey begin", 200, "", "POST", "/api/v1/account/passkeys/begin", nil)
	user := begin["options"].(map[string]any)["publicKey"].(map[string]any)["user"].(map[string]any)
	if user["name"] != "ops" {
		t.Fatalf("registration offers user %v", user)
	}
	handle, err := base64.RawURLEncoding.DecodeString(user["id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	key := authtest.NewKey(t, handle)
	created := expect("passkey finish", 200, "", "POST", "/api/v1/account/passkeys/finish",
		map[string]any{"challenge": begin["challenge"], "name": "Laptop", "credential": key.CreateJSON(challengeOf(t, begin))})
	id := created["id"].(string)
	if list := passkeys(); len(list) != 1 || list[0].(map[string]any)["name"] != "Laptop" {
		t.Fatalf("passkeys after register: %v", list)
	}
	expect("rename", 204, "", "PATCH", "/api/v1/account/passkeys/"+id, map[string]any{"name": "Work laptop"})
	expect("rename blank", 400, "invalid_name", "PATCH", "/api/v1/account/passkeys/"+id, map[string]any{"name": "   "})
	expect("rename unknown", 404, "", "PATCH", "/api/v1/account/passkeys/01a16e00-0000-7000-8000-000000000001", map[string]any{"name": "x"})
	if list := passkeys(); list[0].(map[string]any)["name"] != "Work laptop" {
		t.Fatalf("passkeys after rename: %v", list)
	}
	if acc := account(); acc["passkeys"] != float64(1) {
		t.Fatalf("account passkey count: %v", acc)
	}
	expect("sudo by password with a passkey", 409, "", "POST", "/api/v1/account/sudo/password", map[string]any{"password": pw})
	sudo := expect("passkey sudo begin", 200, "", "POST", "/api/v1/account/sudo/passkey/begin", nil)
	expect("passkey sudo", 200, "", "POST", "/api/v1/account/sudo/passkey/finish",
		map[string]any{"challenge": sudo["challenge"], "credential": key.GetJSON(challengeOf(t, sudo))})

	code, st := other.do("POST", "/api/v1/auth/login", map[string]any{"username": "ops", "password": pw})
	if code != 200 || st["next"] != "passkey" {
		t.Fatalf("login with a passkey registered: %d %v", code, st)
	}
	code, pb := other.do("POST", "/api/v1/auth/passkey/begin", nil)
	if code != 200 {
		t.Fatalf("passkey login begin: %d %v", code, pb)
	}
	code, ps := other.do("POST", "/api/v1/auth/passkey/finish", map[string]any{"challenge": pb["challenge"], "credential": key.GetJSON(challengeOf(t, pb))})
	if code != 200 {
		t.Fatalf("passkey login: %d %v", code, ps)
	}
	other.csrf = ps["csrf_token"].(string)

	list := sessions(c)
	if len(list) != 2 {
		t.Fatalf("sessions: %v", list)
	}
	current := 0
	for _, s := range list {
		if s.(map[string]any)["current"] == true {
			current++
		}
	}
	if current != 1 {
		t.Fatalf("%d sessions marked current", current)
	}
	expect("revoke unknown session", 404, "", "DELETE", "/api/v1/account/sessions/01a16e00-0000-7000-8000-000000000002", nil)
	if n := len(sessions(other)); n != 2 {
		t.Fatalf("second browser sees %d sessions", n)
	}
	expect("revoke others", 204, "", "POST", "/api/v1/account/sessions/revoke-others", nil)
	if code, _ := other.do("GET", "/api/v1/account", nil); code != 401 {
		t.Fatalf("revoked browser still reads the account: %d", code)
	}
	if n := len(sessions(c)); n != 1 {
		t.Fatalf("%d sessions after revoke-others", n)
	}

	expect("forget all devices", 204, "", "POST", "/api/v1/account/devices/forget-all", nil)
	if items := expect("devices", 200, "", "GET", "/api/v1/account/devices", nil)["items"].([]any); len(items) != 0 {
		t.Fatalf("devices after forget-all: %v", items)
	}

	expect("delete passkey", 204, "", "DELETE", "/api/v1/account/passkeys/"+id, nil)
	expect("delete passkey twice", 404, "", "DELETE", "/api/v1/account/passkeys/"+id, nil)
	if list := passkeys(); len(list) != 0 {
		t.Fatalf("passkeys after delete: %v", list)
	}
	expect("passkey sudo without keys", 404, "", "POST", "/api/v1/account/sudo/passkey/begin", nil)
	expect("sudo by password again", 200, "", "POST", "/api/v1/account/sudo/password", map[string]any{"password": pw})
	a.Config.Origins = nil
	expect("passkeys after the domain is gone", 409, "passkeys_disabled", "POST", "/api/v1/account/passkeys/begin", nil)
}
