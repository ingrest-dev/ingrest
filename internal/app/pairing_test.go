package app

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net/http"
	"net/http/cookiejar"
	"net/netip"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/tlsutil"
)

type pairRig struct {
	t    *testing.T
	a    *App
	ui   *client
	base string
}

func newPairRig(t *testing.T) *pairRig {
	t.Helper()
	crt, key := filepath.Join(t.TempDir(), "panel.crt"), filepath.Join(t.TempDir(), "panel.key")
	if err := tlsutil.GenerateSelfSigned(crt, key, []string{"127.0.0.1"}, time.Hour); err != nil {
		t.Fatal(err)
	}
	a, srv := newTestAppWith(t, func(cfg *config.Config) { cfg.TLS = config.TLS{Cert: crt, Key: key} })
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
	_, step := c.do("POST", "/api/v1/auth/setup", map[string]any{"token": tok, "username": "admin", "password": "a very long password"})
	code, sess := c.do("POST", "/api/v1/auth/login/totp", map[string]any{"challenge": step["challenge"], "code": "-"})
	if code != 200 {
		t.Fatalf("login: %d %v", code, sess)
	}
	c.csrf = sess["csrf_token"].(string)
	return &pairRig{t: t, a: a, ui: c, base: srv.URL}
}

func (r *pairRig) app(bear string) *client {
	hc := *r.ui.http
	hc.Jar = nil
	return &client{t: r.t, base: r.base, http: &hc, bear: bear}
}

func (r *pairRig) sudo() {
	r.t.Helper()
	if code, body := r.ui.do("POST", "/api/v1/account/sudo/password", map[string]any{"password": "a very long password"}); code != 200 {
		r.t.Fatalf("sudo: %d %v", code, body)
	}
}

func (r *pairRig) link(backups bool) (id, raw string, q url.Values) {
	r.t.Helper()
	code, body := r.ui.do("POST", "/api/v1/pair/codes", map[string]any{"backups": backups, "origin": r.base})
	if code != 201 {
		r.t.Fatalf("pairing code: %d %v", code, body)
	}
	u, err := url.Parse(body["link"].(string))
	if err != nil || u.Scheme != "ingrest" || u.Path != "/pair" || "https://"+u.Host != r.base || u.Host != body["address"] {
		r.t.Fatalf("link %v: %v", body, err)
	}
	return body["id"].(string), u.Query().Get("code"), u.Query()
}

func (r *pairRig) status(id string) string {
	r.t.Helper()
	code, body := r.ui.do("GET", "/api/v1/pair/codes/"+id, nil)
	if code != 200 {
		r.t.Fatalf("status: %d %v", code, body)
	}
	return body["status"].(string)
}

var laptop = map[string]any{"name": "laptop", "platform": "linux"}

func TestPairingGivesAnAppItsOwnToken(t *testing.T) {
	r := newPairRig(t)
	if code, body := r.ui.do("POST", "/api/v1/pair/codes", map[string]any{"origin": r.base}); code != 403 || body["code"] != "sudo_required" {
		t.Fatalf("code without sudo: %d %v", code, body)
	}
	r.sudo()
	for _, step := range []struct {
		backups bool
		scopes  []string
	}{
		{false, []string{"nodes:read", "alerts:read", "metrics:read", "events:read"}},
		{true, []string{"nodes:read", "alerts:read", "metrics:read", "events:read", "backups:device"}},
	} {
		id, raw, q := r.link(step.backups)
		if q.Get("v") != "1" || len(q.Get("cert")) != 64 || !strings.HasPrefix(raw, "igp_") {
			t.Fatalf("link query %v", q)
		}
		app := r.app(raw)
		if code, body := app.do("POST", "/api/v1/pair", map[string]any{"name": "laptop", "platform": "beos"}); code != 422 {
			t.Fatalf("bad platform: %d %v", code, body)
		}
		if got := r.status(id); got != "pending" {
			t.Fatalf("a refused form spent the code: %s", got)
		}
		code, body := app.do("POST", "/api/v1/pair", laptop)
		if code != 201 {
			t.Fatalf("exchange: %d %v", code, body)
		}
		p, err := r.a.Auth.TokenPrincipal(t.Context(), body["key"].(string), netip.MustParseAddr("127.0.0.1"))
		if err != nil || p.Grant != "" || p.Allows(auth.ScopeBackupsDevice) != step.backups || p.Allows(auth.ScopeSudo) || p.Allows("sites:read") {
			t.Fatalf("principal %+v: %v", p, err)
		}
		if code, _ := r.app(body["key"].(string)).do("GET", "/api/v1/nodes", nil); code != 200 {
			t.Fatalf("nodes with the app token: %d", code)
		}
		if got := r.status(id); got != "used" {
			t.Fatalf("status after the exchange: %s", got)
		}
		if code, body := app.do("POST", "/api/v1/pair", laptop); code != 410 || body["code"] != "pairing_used" {
			t.Fatalf("second exchange: %d %v", code, body)
		}
		_, list := r.ui.do("GET", "/api/v1/tokens", nil)
		found := false
		for _, x := range list["items"].([]any) {
			item := x.(map[string]any)
			if item["id"] != p.TokenID {
				continue
			}
			found = true
			got := []string{}
			for _, s := range item["scopes"].([]any) {
				got = append(got, s.(string))
			}
			if item["app"] != "linux" || item["name"] != "laptop" || !slices.Equal(got, step.scopes) {
				t.Fatalf("listed token %v", item)
			}
		}
		if !found {
			t.Fatal("the app token is not listed")
		}
	}
	_, log := r.ui.do("GET", "/api/v1/audit?q=pairApp", nil)
	ok := false
	for _, x := range log["items"].([]any) {
		e := x.(map[string]any)
		ok = ok || e["operation"] == "pairApp" && e["actor"] == "admin"
	}
	if !ok {
		t.Fatalf("audit %v", log)
	}
}

func TestPairingCodeStopsWorking(t *testing.T) {
	r := newPairRig(t)
	r.sudo()
	gone := func(name, raw, id string) {
		t.Helper()
		if code, body := r.app(raw).do("POST", "/api/v1/pair", laptop); code != 410 || body["code"] != "pairing_expired" {
			t.Fatalf("%s: %d %v", name, code, body)
		}
		if id != "" {
			if got := r.status(id); got != "expired" {
				t.Fatalf("%s: status %s", name, got)
			}
		}
	}
	id1, raw1, _ := r.link(true)
	id2, raw2, _ := r.link(false)
	gone("replaced by a newer link", raw1, id1)
	if got := r.status(id2); got != "pending" {
		t.Fatalf("the newer link is %s", got)
	}
	if code, _ := r.ui.do("DELETE", "/api/v1/pair/codes/"+id2, nil); code != 204 {
		t.Fatalf("cancel: %d", code)
	}
	gone("cancelled", raw2, id2)
	_, raw3, _ := r.link(true)
	if code, _ := r.ui.do("POST", "/api/v1/auth/logout", nil); code >= 300 {
		t.Fatalf("logout: %d", code)
	}
	gone("signed out", raw3, "")
	items, err := r.a.Auth.ListTokens(context.Background())
	if err != nil || len(items) != 0 {
		t.Fatalf("tokens %v: %v", items, err)
	}
}

func TestPairingCodeIsExchangedOnce(t *testing.T) {
	r := newPairRig(t)
	r.sudo()
	_, raw, _ := r.link(true)
	var wg sync.WaitGroup
	codes := make([]int, 8)
	for i := range codes {
		app := r.app(raw)
		wg.Go(func() { codes[i], _ = app.do("POST", "/api/v1/pair", laptop) })
	}
	wg.Wait()
	slices.Sort(codes)
	if codes[0] != 201 || slices.ContainsFunc(codes[1:], func(c int) bool { return c != 410 }) {
		t.Fatalf("codes %v", codes)
	}
}

func TestPairingCodeOpensNothingElse(t *testing.T) {
	r := newPairRig(t)
	r.sudo()
	id, raw, _ := r.link(true)
	for _, path := range []string{"/api/v1/nodes", "/api/v1/pair", "/api/v1/pair/codes/" + id, "/mcp"} {
		if code := r.app(raw).reach(path); code != 0 {
			t.Fatalf("the code reached %s: %d", path, code)
		}
	}
	if got := r.status(id); got != "pending" {
		t.Fatalf("status %s", got)
	}
}

func TestPairingGuessesAreLimited(t *testing.T) {
	r := newPairRig(t)
	blocked := false
	for range 40 {
		code, _ := r.ui.withBearer("igp_guess").do("POST", "/api/v1/pair", laptop)
		if code == 429 {
			blocked = true
			break
		}
		if code != 401 {
			t.Fatalf("guess: %d", code)
		}
	}
	if !blocked {
		t.Fatal("guesses are never blocked")
	}
}

func TestBackupsDeviceScopeStaysWithApps(t *testing.T) {
	r := newPairRig(t)
	r.sudo()
	if code, body := r.ui.do("POST", "/api/v1/tokens", map[string]any{"name": "ci", "scopes": []string{"*", "backups:device"}}); code < 400 {
		t.Fatalf("an ordinary token took the scope: %d %v", code, body)
	}
	_, scopes := r.ui.do("GET", "/api/v1/tokens/scopes", nil)
	for _, s := range scopes["scopes"].([]any) {
		if s == "backups:device" {
			t.Fatal("the scope is offered to ordinary tokens")
		}
	}
	_, raw, _ := r.link(false)
	_, body := r.app(raw).do("POST", "/api/v1/pair", laptop)
	p, err := r.a.Auth.TokenPrincipal(t.Context(), body["key"].(string), netip.MustParseAddr("127.0.0.1"))
	if err != nil {
		t.Fatal(err)
	}
	for i, scopes := range [][]string{{"nodes:read", "backups:device"}, {"nodes:read"}, {"*", "sudo"}, {"nodes:read", "backups:device"}} {
		if code, body := r.ui.do("PUT", "/api/v1/tokens/"+p.TokenID, map[string]any{"name": "laptop", "scopes": scopes}); code != 200 || body["app"] != "linux" {
			t.Fatalf("step %d: %d %v", i, code, body)
		}
		q, err := r.a.Auth.TokenPrincipal(t.Context(), body["key"].(string), netip.MustParseAddr("127.0.0.1"))
		if err != nil || q.Allows(auth.ScopeBackupsDevice) != slices.Contains(scopes, auth.ScopeBackupsDevice) {
			t.Fatalf("step %d: %+v %v", i, q, err)
		}
	}
}

func (c *client) withBearer(raw string) *client {
	hc := *c.http
	return &client{t: c.t, base: c.base, http: &hc, bear: raw}
}

func (c *client) reach(path string) int {
	c.t.Helper()
	req, err := http.NewRequestWithContext(c.t.Context(), http.MethodGet, c.base+path, nil)
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+c.bear)
	resp, err := c.http.Do(req)
	if err != nil {
		return 0
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestSummaryForAPairedApp(t *testing.T) {
	r := newPairRig(t)
	r.sudo()
	_, raw, _ := r.link(false)
	_, body := r.app(raw).do("POST", "/api/v1/pair", laptop)
	app := r.app(body["key"].(string))
	code, sum := app.do("GET", "/api/v1/summary", nil)
	if code != 200 || sum["approvals"] != 0.0 {
		t.Fatalf("summary: %d %v", code, sum)
	}
	servers := sum["servers"].([]any)
	if len(servers) != 1 {
		t.Fatalf("servers %v", servers)
	}
	local := servers[0].(map[string]any)
	if local["id"] != "local" || local["state"] != "online" || local["fingerprint"] != r.a.Controller.Fingerprint() || local["incidents"] == nil || local["devices"] != nil {
		t.Fatalf("local %v", local)
	}
	if code, top := app.do("GET", "/api/v1/metrics/processes?limit=1", nil); code != 200 || len(top["by_cpu"].([]any)) != 1 || len(top["by_memory"].([]any)) != 1 {
		t.Fatalf("processes: %d %v", code, top)
	}
	if code, _ := app.do("GET", "/api/v1/metrics/processes?limit=51", nil); code != 422 {
		t.Fatalf("limit 51: %d", code)
	}
}

func TestPinnedCertificate(t *testing.T) {
	issue := func(name string, parent *x509.Certificate, signer *ecdsa.PrivateKey) (*x509.Certificate, *ecdsa.PrivateKey) {
		t.Helper()
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		c := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, DNSNames: []string{"panel.test"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: parent == nil, BasicConstraintsValid: true}
		if parent == nil {
			parent, signer = c, key
		}
		der, err := x509.CreateCertificate(rand.Reader, c, parent, &key.PublicKey, signer)
		if err != nil {
			t.Fatal(err)
		}
		out, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		return out, key
	}
	own, key := issue("own", nil, nil)
	leaf, _ := issue("panel", own, key)
	if got := pinnedCert([]*x509.Certificate{own}, "panel.test"); len(got) != 64 {
		t.Fatalf("a self-signed certificate is not pinned: %q", got)
	}
	if got := pinnedCert([]*x509.Certificate{leaf, own}, "panel.test"); got != "" {
		t.Fatalf("a certificate of a private authority is pinned: %q", got)
	}
}
