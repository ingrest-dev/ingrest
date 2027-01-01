package server

import (
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/api"
)

const maxAsset = 64 << 20

var (
	headTag      = regexp.MustCompile(`(?i)<head(?:\s[^>]*)?>`)
	inlineScript = regexp.MustCompile(`(?is)<script>(.*?)</script>`)
)

const spaCSPRest = "img-src 'self' data: blob:; font-src 'self'; connect-src 'self'; worker-src 'self' blob:; " +
	"frame-ancestors 'none'; base-uri 'none'; form-action 'self' https://github.com; object-src 'none'"

const spaCSP = "default-src 'self'; script-src 'self'; style-src 'self'; " + spaCSPRest

func pageCSP(nonce, scripts string) string {
	n := "'nonce-" + nonce + "'"
	return "default-src 'self'; script-src 'self'" + scripts + "; style-src 'self' " + n + "; style-src-elem 'self' " + n +
		"; style-src-attr 'unsafe-inline'; " + spaCSPRest
}

func scriptHashes(html []byte) string {
	var b strings.Builder
	for _, m := range inlineScript.FindAllSubmatch(html, -1) {
		sum := sha256.Sum256(m[1])
		b.WriteString(" 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'")
	}
	return b.String()
}

func (s *Server) spa(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if name == "api" || strings.HasPrefix(name, "api/") {
		api.WriteProblem(w, api.NotFound())
		return
	}
	if name == "" || !strings.Contains(path.Base(name), ".") {
		name = "index.html"
	}
	if !s.hasAsset(name) {
		if name == "index.html" || !strings.HasPrefix(name, "assets/") {
			name = "index.html"
		} else {
			http.NotFound(w, r)
			return
		}
	}
	if name == "index.html" {
		s.page(w)
		return
	}
	h := w.Header()
	h.Set("Content-Security-Policy", spaCSP)
	if strings.HasPrefix(name, "assets/") {
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
	}
	ctype := mime.TypeByExtension(path.Ext(name))
	if path.Ext(name) == ".webmanifest" {
		ctype = "application/manifest+json"
	}
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	h.Set("Content-Type", ctype)
	h.Add("Vary", "Accept-Encoding")
	if f, err := s.ui.Open(name + ".gz"); err == nil {
		defer f.Close()
		if acceptsGzip(r) {
			h.Set("Content-Encoding", "gzip")
			_, _ = io.Copy(w, f)
			return
		}
		if z, err := gzip.NewReader(f); err == nil {
			defer func() { _ = z.Close() }()
			_, _ = io.Copy(w, io.LimitReader(z, maxAsset))
			return
		}
	}
	f, err := s.ui.Open(name)
	if err != nil {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Del("Cache-Control")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, "UI is not built")
		return
	}
	defer f.Close()
	_, _ = io.Copy(w, f)
}

func (s *Server) page(w http.ResponseWriter) {
	html, err := s.asset("index.html")
	if err != nil {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, "UI is not built")
		return
	}
	head := headTag.FindIndex(html)
	if head == nil {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, "UI index has no head")
		return
	}
	nonce := rand.Text()
	scripts := scriptHashes(html)
	html = slices.Insert(html, head[1], []byte(`<meta property="csp-nonce" nonce="`+nonce+`">`)...)
	h := w.Header()
	h.Set("Content-Security-Policy", pageCSP(nonce, scripts))
	h.Set("Cache-Control", "no-cache")
	h.Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(html)
}

func (s *Server) asset(name string) ([]byte, error) {
	if f, err := s.ui.Open(name + ".gz"); err == nil {
		defer f.Close()
		z, err := gzip.NewReader(f)
		if err != nil {
			return nil, err
		}
		defer func() { _ = z.Close() }()
		return io.ReadAll(io.LimitReader(z, maxAsset))
	}
	return fs.ReadFile(s.ui, name)
}

func acceptsGzip(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept-Encoding"), "gzip")
}

func (s *Server) hasAsset(name string) bool {
	for _, candidate := range []string{name, name + ".gz"} {
		if _, err := fs.Stat(s.ui, candidate); err == nil {
			return true
		}
	}
	return false
}
