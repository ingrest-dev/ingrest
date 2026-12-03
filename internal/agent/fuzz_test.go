package agent

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/textproto"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"
)

type rawNode struct {
	health atomic.Value
	answer atomic.Value
}

func (n *rawNode) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := n.answer.Load().([]byte)
	switch r.URL.Path {
	case "/ok":
		_, _ = io.WriteString(w, "ok")
		return
	case healthPath:
		raw, _ = n.health.Load().([]byte)
		if raw == nil {
			_, _ = io.WriteString(w, `{"version":"fake"}`)
			return
		}
	}
	c, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	_, _ = rw.Write(raw)
	_ = rw.Flush()
	_ = c.Close()
}

func printable(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool { return r != ' ' && !unicode.IsGraphic(r) })
}

const panelCSP = "default-src 'none'"

func FuzzNodeResponse(f *testing.F) {
	for _, s := range []string{
		"HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok",
		"HTTP/1.1 103 Early Hints\r\nLink: </x>; rel=preload\r\nSet-Cookie: a=b\r\n\r\nHTTP/1.1 200 OK\r\nContent-Type: text/html\r\nContent-Length: 4\r\n\r\nbody",
		"HTTP/1.1 100 Continue\r\n\r\nHTTP/1.1 204 No Content\r\nStrict-Transport-Security: max-age=1\r\n\r\n",
		"HTTP/1.1 302 Found\r\nLocation: //evil.example\r\n\r\n",
		"HTTP/1.1 201 Created\r\nLocation: /api/v1/sites/x\r\nset-cookie: a=b\r\nSET-COOKIE2: x\r\nAccess-Control-Allow-Origin: *\r\n\r\n",
		"HTTP/1.1 200 OK\r\nLocation: /ok\r\nLocation: //evil\r\n\r\n",
		"HTTP/1.1 200 OK\r\nCache-Control: public\r\nCache-Control: max-age=9\r\n\r\n",
		"HTTP/1.1 200 OK\r\nTrailer: Set-Cookie\r\nTransfer-Encoding: chunked\r\n\r\n2\r\nok\r\n0\r\nSet-Cookie: a=b\r\n\r\n",
		"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n5\r\nabc",
		"HTTP/1.1 200 OK\r\nContent-Length: 10\r\n\r\nabc",
		"HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n",
		"HTTP/1.1 999 Odd\r\n\r\n",
		"HTTP/1.1 9\x1b[2J\u202e\r\n\r\n",
		"junk\x00\x1b[2J",
		"",
	} {
		f.Add([]byte(s))
	}
	st := openStore(f)
	ctl, _ := startController(f, st)
	node := &rawNode{}
	id := attachFake(f, ctl, st, node)
	proxy, ok := ctl.Proxy(id)
	if !ok {
		f.Fatal("no proxy")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", panelCSP)
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Cache-Control", "no-store")
		proxy.ServeHTTP(w, asAdmin(r))
	}))
	f.Cleanup(srv.Close)
	client := srv.Client()
	client.Timeout = 10 * time.Second
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	f.Fuzz(func(t *testing.T, raw []byte) {
		node.answer.Store(raw)
		var mu sync.Mutex
		var early []http.Header
		trace := &httptrace.ClientTrace{Got1xxResponse: func(_ int, h textproto.MIMEHeader) error {
			mu.Lock()
			defer mu.Unlock()
			early = append(early, http.Header(h))
			return nil
		}}
		req, _ := http.NewRequestWithContext(httptrace.WithClientTrace(t.Context(), trace), http.MethodGet, srv.URL+"/api/v1/sites", nil)
		res, err := client.Do(req)
		if err == nil {
			body, _ := io.ReadAll(res.Body)
			_ = res.Body.Close()
			checkProxied(t, res, body)
		}
		mu.Lock()
		for _, h := range early {
			for k := range h {
				if dropResponseHeader(k) {
					t.Errorf("node header %s reached the browser in an informational response", k)
				}
			}
		}
		mu.Unlock()
		okReq, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/ok", nil)
		next, err := client.Do(okReq)
		if err != nil {
			t.Fatalf("the next request failed: %v", err)
		}
		body, _ := io.ReadAll(next.Body)
		_ = next.Body.Close()
		if next.StatusCode != http.StatusOK || string(body) != "ok" {
			t.Fatalf("the next request: %d %q", next.StatusCode, body)
		}
	})
}

func checkProxied(t *testing.T, res *http.Response, body []byte) {
	t.Helper()
	for k := range res.Header {
		if dropResponseHeader(k) && k != "Content-Security-Policy" && k != "X-Frame-Options" {
			t.Errorf("node header %s reached the browser", k)
		}
	}
	for k := range res.Trailer {
		if dropResponseHeader(k) {
			t.Errorf("node trailer %s reached the browser", k)
		}
	}
	if got := res.Header.Values("Content-Security-Policy"); len(got) != 1 || got[0] != panelCSP {
		t.Errorf("status %d: panel CSP %q", res.StatusCode, got)
	}
	if got := res.Header.Values("X-Frame-Options"); len(got) != 1 || got[0] != "DENY" {
		t.Errorf("status %d: panel X-Frame-Options %q", res.StatusCode, got)
	}
	if got := res.Header.Values("Cache-Control"); len(got) == 0 || slices.ContainsFunc(got, func(v string) bool { return v != "no-store" }) {
		t.Errorf("status %d: Cache-Control %q", res.StatusCode, got)
	}
	if loc := res.Header.Values("Location"); len(loc) > 0 && (isRedirect(res.StatusCode) || len(loc) != 1 || !localPath(loc[0])) {
		t.Errorf("status %d: Location %q", res.StatusCode, loc)
	}
	if res.StatusCode == http.StatusBadGateway && strings.Contains(res.Header.Get("Content-Type"), "problem") {
		var p struct {
			Code   string `json:"code"`
			Detail string `json:"detail"`
		}
		if err := json.Unmarshal(body, &p); err != nil || p.Code != "node_unreachable" {
			t.Errorf("502 body %q", body)
		}
		if len(p.Detail) > 400 || !printable(p.Detail) {
			t.Errorf("502 detail not clipped: %d bytes %q", len(p.Detail), p.Detail[:min(len(p.Detail), 80)])
		}
	}
}

func FuzzNodeHealth(f *testing.F) {
	for _, s := range []string{
		`{"version":"0.1.2","node":{"host":{"hostname":"edge"}}}`,
		`{"version":"` + strings.Repeat("v", 5000) + `"}`,
		`{"version":"1\u202e\u0000\u001b[2J"}`,
		`{"version":1}`,
		`{"node":"` + strings.Repeat("n", 70<<10) + `"}`,
		`{"version":"1","node":{"host":{"hostname":"` + strings.Repeat("h", 400) + `\u202e","addrs":[{"iface":"e\u0000"}]},"runtimes":[{"error":"<b>\r\n"}],"n":12345678901234567890}}`,
		`{"version":"1","node":{"\u202eadmin` + strings.Repeat("k", 2000) + `":1}}`,
		`{"detail":"boom\r\n"}`,
		`<html>`,
		``,
	} {
		f.Add(200, []byte(s))
		f.Add(500, []byte(s))
	}
	st := openStore(f)
	ctl, _ := startController(f, st)
	node := &rawNode{}
	id := attachFake(f, ctl, st, node)
	f.Fuzz(func(t *testing.T, status int, body []byte) {
		if status < 200 || status > 599 {
			status = 200
		}
		head := fmt.Sprintf("HTTP/1.1 %d x\r\nContent-Type: application/json\r\nConnection: close\r\nContent-Length: %d\r\n\r\n", status, len(body))
		node.health.Store(append([]byte(head), body...))
		ctl.checkAll(t.Context())
		s, ok := ctl.Status(id)
		if !ok {
			t.Fatal("node gone")
		}
		if len(s.Error) > 310 || !printable(s.Error) {
			t.Errorf("health error not clipped: %d bytes %q", len(s.Error), s.Error[:min(len(s.Error), 80)])
		}
		if s.Online && status >= 300 {
			t.Errorf("status %d counts as online", status)
		}
		if len(s.Version) > maxVersion+len("…") || !printable(s.Version) {
			t.Errorf("node version not clipped: %d bytes %q", len(s.Version), s.Version[:min(len(s.Version), 80)])
		}
		if len(s.Node) > maxNodeInfo {
			t.Errorf("node info kept at %d bytes", len(s.Node))
		}
		if len(s.Node) > 0 {
			var v any
			if err := json.Unmarshal(s.Node, &v); err != nil {
				t.Fatalf("node info is not JSON: %v", err)
			}
			if bad := dirtyString(v); bad != "" {
				t.Errorf("node info keeps %d bytes %q", len(bad), bad[:min(len(bad), 80)])
			}
		}
	})
}

func dirtyString(v any) string {
	switch v := v.(type) {
	case string:
		if len(v) > 300+len("…") || !printable(v) {
			return v
		}
	case []any:
		for _, x := range v {
			if bad := dirtyString(x); bad != "" {
				return bad
			}
		}
	case map[string]any:
		for k, x := range v {
			if bad := dirtyString(k); bad != "" {
				return bad
			}
			if bad := dirtyString(x); bad != "" {
				return bad
			}
		}
	}
	return ""
}

func FuzzEnroll(f *testing.F) {
	st := openStore(f)
	ctl, _ := startController(f, st)
	jc, err := ctl.NewJoinCode(f.Context(), "edge-1", "")
	if err != nil {
		f.Fatal(err)
	}
	_, _, secret, err := ParseJoinCode(jc.Code)
	if err != nil {
		f.Fatal(err)
	}
	for _, s := range []string{
		`{"secret":"` + secret + `","name":"edge\u202e\u0000x","version":"1"}`,
		`{"secret":"never issued","name":"x"}`,
		`{"secret":"` + secret + `"}{"secret":"x"}`,
		`{"secret":"` + strings.Repeat("s", 5<<10) + `"}`,
		`{"secret":["x"]}`,
		`{not json`,
		``,
	} {
		f.Add([]byte(s), "127.0.0.9:4000")
	}
	cert := &x509.Certificate{Raw: []byte("fuzz agent")}
	fp := Fingerprint(cert.Raw)
	f.Fuzz(func(t *testing.T, body []byte, remote string) {
		ctx := t.Context()
		before := nodeCount(t, ctl)
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, enrollPath, bytes.NewReader(body))
		req.RemoteAddr = remote
		req.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{cert}}
		rec := httptest.NewRecorder()
		ctl.serveEnroll(rec, req)
		after := nodeCount(t, ctl)
		switch rec.Code {
		case http.StatusOK:
			var out enrollResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Node != "edge-1" || out.Controller != "main" {
				t.Fatalf("enroll answer %q", rec.Body.String())
			}
			if after != before+1 {
				t.Fatalf("enrolled, nodes %d -> %d", before, after)
			}
			n, err := st.Q.GetNodeByFingerprint(ctx, fp)
			if err != nil || n.Name != "edge-1" {
				t.Fatalf("enrolled node %+v %v", n, err)
			}
		case http.StatusBadRequest, http.StatusForbidden, http.StatusConflict:
			if after != before {
				t.Fatalf("refused with %d, nodes %d -> %d", rec.Code, before, after)
			}
			var p struct {
				Code string `json:"code"`
			}
			if json.Unmarshal(rec.Body.Bytes(), &p) != nil || p.Code == "" {
				t.Fatalf("refusal body %q", rec.Body.String())
			}
		default:
			t.Fatalf("enroll answered %d %s", rec.Code, rec.Body.String())
		}
		rows, err := st.DB.QueryContext(ctx, "SELECT actor FROM audit_log WHERE operation = 'nodeEnroll'")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var actor string
			if err := rows.Scan(&actor); err != nil {
				t.Fatal(err)
			}
			if !cleanNameRe.MatchString(actor) {
				t.Fatalf("audit actor %q", actor)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	})
}

func nodeCount(t *testing.T, ctl *Controller) int {
	t.Helper()
	var n int
	if err := ctl.deps.Store.DB.QueryRowContext(t.Context(), "SELECT count(*) FROM nodes WHERE id != 'local'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

var cleanNameRe = regexp.MustCompile(`^[A-Za-z0-9_]([A-Za-z0-9._-]{0,62}[A-Za-z0-9_])?$`)

func FuzzCleanName(f *testing.F) {
	for _, s := range []string{"main", " a.b-c_d ", "-.-", "ünïcode", strings.Repeat("a", 65), "a\u202eb", ""} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got := cleanName(s)
		if !cleanNameRe.MatchString(got) {
			t.Fatalf("cleanName(%q) = %q", s, got)
		}
	})
}

func FuzzClip(f *testing.F) {
	for _, s := range []string{"boom", "a\r\nb\x1b[2J", "\u202eevil", strings.Repeat("é", 400), "\xff\xfe", strings.Repeat("x", 299) + "é"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got := clip(s)
		if !printable(got) || len(got) > 300+len("…") {
			t.Fatalf("clip(%q) = %q", s, got)
		}
		if len(s) <= 300 && utf8.ValidString(s) && printable(s) && got != s {
			t.Fatalf("clip changed a short printable %q to %q", s, got)
		}
	})
}

func FuzzParseJoinCode(f *testing.F) {
	fp := strings.Repeat("ab", 32)
	for _, a := range []string{"203.0.113.5:7443", "[2001:db8::1]:7443", "panel.example.com:443", "a.-b:1", "x:0", "x:65536", ":1"} {
		f.Add(joinCodeFor(f, a, fp, "s3cret"))
	}
	f.Add(codePrefix + "%%%")
	f.Add("garbage")
	f.Fuzz(func(t *testing.T, code string) {
		addr, gotFP, secret, err := ParseJoinCode(code)
		if err != nil {
			if addr != "" || gotFP != "" || secret != "" {
				t.Fatalf("a refused code returned %q %q %q", addr, gotFP, secret)
			}
			return
		}
		if validAddr(addr) != nil || len(gotFP) != 64 || secret == "" {
			t.Fatalf("accepted %q -> %q %q %q", code, addr, gotFP, secret)
		}
		if !printable(addr) || strings.ContainsAny(addr, " /?#@") {
			t.Fatalf("accepted address %q", addr)
		}
	})
}

func FuzzDecodePrincipal(f *testing.F) {
	f.Add(base64.RawURLEncoding.EncodeToString([]byte(`{"s":"ui","a":"admin","si":"s1","sc":["*"],"su":1,"ip":"192.0.2.1"}`)), "main")
	f.Add(base64.RawURLEncoding.EncodeToString([]byte(`{"s":"token","a":"token:x","ti":"t1","ip":"bad"}`)), "main")
	f.Add(base64.RawURLEncoding.EncodeToString([]byte(`{"s":"","a":"x"}`)), "main")
	f.Add("!!", "main")
	f.Fuzz(func(t *testing.T, raw, via string) {
		p, err := decodePrincipal(raw, via, "")
		if err != nil {
			return
		}
		if !p.Remote || !strings.HasSuffix(p.Actor, "@"+via) || !p.IP.IsValid() || p.Source == "" {
			t.Fatalf("decoded %+v", p)
		}
		for _, id := range []string{p.SessionID, p.TokenID} {
			if id != "" && !strings.HasPrefix(id, "remote:"+via+":") {
				t.Fatalf("id %q not scoped to the controller", id)
			}
		}
	})
}
