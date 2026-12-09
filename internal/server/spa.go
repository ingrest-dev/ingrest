package server

import (
	"compress/gzip"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/api"
)

const maxAsset = 64 << 20

const spaCSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; " +
	"font-src 'self'; connect-src 'self'; worker-src 'self' blob:; frame-ancestors 'none'; base-uri 'none'; " +
	"form-action 'self' https://github.com; object-src 'none'"

func (s *Server) spa(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if name == "api" || strings.HasPrefix(name, "api/") {
		writeProblem(w, api.NotFound())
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
	h := w.Header()
	h.Set("Content-Security-Policy", spaCSP)
	if name == "index.html" {
		h.Set("Cache-Control", "no-cache")
	} else if strings.HasPrefix(name, "assets/") {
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
