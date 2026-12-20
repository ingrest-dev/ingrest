package server

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
)

func gzipped(t *testing.T, text string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	if _, err := io.WriteString(z, text); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestSPAServesCompressedAssets(t *testing.T) {
	s := &Server{ui: fstest.MapFS{
		"index.html.gz":    {Data: gzipped(t, "<html><head></head>")},
		"assets/app.js.gz": {Data: gzipped(t, "code")},
		"assets/font.woff": {Data: []byte("font")},
	}}
	cases := []struct {
		path, accept string
		status       int
		encoding     string
		body         string
	}{
		{"/", "gzip, br", 200, "", ""},
		{"/", "", 200, "", ""},
		{"/sites/x", "", 200, "", ""},
		{"/assets/app.js", "gzip", 200, "gzip", ""},
		{"/assets/app.js", "br", 200, "", "code"},
		{"/assets/app.js", "", 200, "", "code"},
		{"/assets/font.woff", "gzip", 200, "", "font"},
		{"/assets/gone.js", "gzip", 404, "", ""},
		{"/api", "", 404, "", ""},
		{"/api/123", "", 404, "", ""},
		{"/api/v2/sites", "", 404, "", ""},
		{"/apis", "", 200, "", ""},
	}
	for _, c := range cases {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, c.path, nil)
		if c.accept != "" {
			req.Header.Set("Accept-Encoding", c.accept)
		}
		rec := httptest.NewRecorder()
		s.spa(rec, req)
		if rec.Code != c.status || rec.Header().Get("Content-Encoding") != c.encoding {
			t.Fatalf("%s %q: %d %q", c.path, c.accept, rec.Code, rec.Header().Get("Content-Encoding"))
		}
		if c.body != "" && rec.Body.String() != c.body {
			t.Fatalf("%s %q: body %q", c.path, c.accept, rec.Body.String())
		}
		if c.encoding == "gzip" {
			if z, err := gzip.NewReader(rec.Body); err != nil {
				t.Fatalf("%s: not gzip: %v", c.path, err)
			} else {
				_ = z.Close()
			}
		}
	}
}

func TestSPAWithoutBuild(t *testing.T) {
	s := &Server{ui: fstest.MapFS{}}
	rec := httptest.NewRecorder()
	s.spa(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("%d", rec.Code)
	}
}

func TestSPAPageNonce(t *testing.T) {
	s := &Server{ui: fstest.MapFS{"index.html.gz": {Data: gzipped(t, "<html><head><title>x</title></head></html>")}}}
	meta := regexp.MustCompile(`^<html><head><meta property="csp-nonce" nonce="([A-Z2-7]{26})"><title>`)
	seen := map[string]bool{}
	for range 3 {
		rec := httptest.NewRecorder()
		s.spa(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/sites", nil))
		m := meta.FindStringSubmatch(rec.Body.String())
		if rec.Code != http.StatusOK || m == nil || seen[m[1]] {
			t.Fatalf("%d %q", rec.Code, rec.Body.String())
		}
		seen[m[1]] = true
		csp := rec.Header().Get("Content-Security-Policy")
		for _, want := range []string{"style-src 'self' 'nonce-" + m[1] + "';", "style-src-elem 'self' 'nonce-" + m[1] + "';", "script-src 'self';"} {
			if !strings.Contains(csp, want) {
				t.Fatalf("CSP %q lacks %q", csp, want)
			}
		}
		if strings.Count(csp, "'unsafe-inline'") != 1 || !strings.Contains(csp, "style-src-attr 'unsafe-inline';") {
			t.Fatalf("CSP %q: unsafe-inline outside style-src-attr", csp)
		}
	}
	rec := httptest.NewRecorder()
	s.spa(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/assets/gone.js", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing asset: %d", rec.Code)
	}
}

func TestSPAPageNonceHead(t *testing.T) {
	real, err := os.ReadFile("../../web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		page, before string
	}{
		{string(real), "<head>"},
		{"<!doctype html><html><head><title>x</title></head></html>", "<!doctype html><html><head>"},
		{"<!doctype html><html><HEAD lang=\"en\"><title>x</title></head></html>", "<!doctype html><html><HEAD lang=\"en\">"},
		{"<!doctype html><html><head\n><title>x</title></head></html>", "<!doctype html><html><head\n>"},
		{"<!doctype html><html><header><title>x</title></header></html>", ""},
	} {
		s := &Server{ui: fstest.MapFS{"index.html": {Data: []byte(c.page)}}}
		rec := httptest.NewRecorder()
		s.spa(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
		body := rec.Body.String()
		if c.before == "" {
			if rec.Code != http.StatusInternalServerError || strings.Contains(body, "csp-nonce") {
				t.Errorf("no head: %d %q", rec.Code, body)
			}
			continue
		}
		i := strings.Index(body, `<meta property="csp-nonce" nonce="`)
		if rec.Code != http.StatusOK || i < 0 || !strings.HasSuffix(body[:i], c.before) || strings.Count(body, `property="csp-nonce"`) != 1 {
			t.Errorf("%d: nonce not right after %q in %q", rec.Code, c.before, body[:min(len(body), 200)])
		}
	}
}

func TestSPAPageScriptHashes(t *testing.T) {
	hash := func(script string) string {
		sum := sha256.Sum256([]byte(script))
		return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	}
	real, err := os.ReadFile("../../web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	boot := regexp.MustCompile(`(?s)<script>(.*?)</script>`).FindAllStringSubmatch(string(real), -1)
	if len(boot) != 1 || !strings.Contains(boot[0][1], `classList.add("dark")`) {
		t.Fatalf("web/index.html: want one inline theme script, got %q", boot)
	}
	for _, c := range []struct {
		page, scriptSrc string
	}{
		{string(real), "script-src 'self' " + hash(boot[0][1]) + ";"},
		{"<html><head><title>x</title></head></html>", "script-src 'self';"},
		{`<html><head><script type="module" src="/a.js"></script></head></html>`, "script-src 'self';"},
		{"<html><head><script>a()</script><SCRIPT>\nb()\n</SCRIPT></head></html>", "script-src 'self' " + hash("a()") + " " + hash("\nb()\n") + ";"},
	} {
		s := &Server{ui: fstest.MapFS{"index.html": {Data: []byte(c.page)}}}
		rec := httptest.NewRecorder()
		s.spa(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/sites", nil))
		csp := rec.Header().Get("Content-Security-Policy")
		if rec.Code != http.StatusOK || !strings.Contains(csp, c.scriptSrc) || strings.Count(csp, "sha256-") != strings.Count(c.scriptSrc, "sha256-") {
			t.Errorf("%d: CSP %q, want %q", rec.Code, csp, c.scriptSrc)
		}
	}
	rec := httptest.NewRecorder()
	s := &Server{ui: fstest.MapFS{"index.html": {Data: real}, "favicon.svg": {Data: []byte("<svg/>")}}}
	s.spa(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/favicon.svg", nil))
	if csp := rec.Header().Get("Content-Security-Policy"); csp != spaCSP {
		t.Fatalf("asset CSP %q", csp)
	}
}
