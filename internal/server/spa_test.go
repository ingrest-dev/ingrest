package server

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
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
		"index.html.gz":    {Data: gzipped(t, "<html>")},
		"assets/app.js.gz": {Data: gzipped(t, "code")},
		"assets/font.woff": {Data: []byte("font")},
	}}
	cases := []struct {
		path, accept string
		status       int
		encoding     string
		body         string
	}{
		{"/", "gzip, br", 200, "gzip", ""},
		{"/", "", 200, "", "<html>"},
		{"/sites/x", "", 200, "", "<html>"},
		{"/assets/app.js", "gzip", 200, "gzip", ""},
		{"/assets/app.js", "br", 200, "", "code"},
		{"/assets/app.js", "", 200, "", "code"},
		{"/assets/font.woff", "gzip", 200, "", "font"},
		{"/assets/gone.js", "gzip", 404, "", ""},
		{"/api", "", 404, "", ""},
		{"/api/123", "", 404, "", ""},
		{"/api/v2/sites", "", 404, "", ""},
		{"/apis", "", 200, "", "<html>"},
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
