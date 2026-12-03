package files

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/auth"
)

func tusRequest(t *testing.T, h http.Handler, p *auth.Principal, method, target, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), p), method, target, strings.NewReader(body))
	r.Header.Set("Tus-Resumable", tusVersion)
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestTusUpload(t *testing.T) {
	s, base := newTestService(t)
	var changed string
	u := NewUploads(s, nil, func(p string) { changed = p })
	p := &auth.Principal{Actor: "admin", Source: auth.SourceToken, Scopes: []string{"files:write", auth.ScopeSudo}}
	dir := filepath.Join(base, "sites")
	meta := "filename " + base64.StdEncoding.EncodeToString([]byte("hello.txt")) + ",dir " + base64.StdEncoding.EncodeToString([]byte(dir))

	w := tusRequest(t, u, p, http.MethodPost, UploadPath, "", map[string]string{"Upload-Length": "11", "Upload-Metadata": meta})
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	loc := w.Header().Get("Location")
	patch := map[string]string{"Content-Type": uploadContent, "Upload-Offset": "0"}
	if w := tusRequest(t, u, p, http.MethodPatch, loc, "hello", patch); w.Code != http.StatusNoContent || w.Header().Get("Upload-Offset") != "5" {
		t.Fatalf("patch 1: %d %v", w.Code, w.Header())
	}
	if w := tusRequest(t, u, p, http.MethodPatch, loc, "xx", patch); w.Code != http.StatusConflict {
		t.Fatalf("wrong offset: %d", w.Code)
	}
	other := &auth.Principal{Actor: "eve", Source: auth.SourceToken, Scopes: []string{"files:write", auth.ScopeSudo}}
	if w := tusRequest(t, u, other, http.MethodHead, loc, "", nil); w.Code != http.StatusNotFound {
		t.Fatalf("other actor head: %d", w.Code)
	}
	if w := tusRequest(t, u, p, http.MethodHead, loc, "", nil); w.Header().Get("Upload-Offset") != "5" {
		t.Fatalf("head: %v", w.Header())
	}
	patch["Upload-Offset"] = "5"
	if w := tusRequest(t, u, p, http.MethodPatch, loc, " world", patch); w.Code != http.StatusNoContent {
		t.Fatalf("patch 2: %d %s", w.Code, w.Body)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "hello.txt")); err != nil || string(b) != "hello world" {
		t.Fatalf("%v %q", err, b)
	}
	if changed != filepath.Join(dir, "hello.txt") {
		t.Fatalf("change %q", changed)
	}
	if w := tusRequest(t, u, p, http.MethodPost, UploadPath, "", map[string]string{"Upload-Length": "1", "Upload-Metadata": meta}); w.Code != http.StatusConflict {
		t.Fatalf("existing file: %d", w.Code)
	}
	outside := "filename " + base64.StdEncoding.EncodeToString([]byte("x")) + ",dir " + base64.StdEncoding.EncodeToString([]byte(filepath.Join(base, "data")))
	plain := &auth.Principal{Actor: "admin", Source: auth.SourceCLI, Scopes: []string{"files:write"}}
	if w := tusRequest(t, u, plain, http.MethodPost, UploadPath, "", map[string]string{"Upload-Length": "1", "Upload-Metadata": outside}); w.Code != http.StatusForbidden {
		t.Fatalf("protected dir: %d", w.Code)
	}
	noSudo := &auth.Principal{Actor: "admin", Source: auth.SourceToken, Scopes: []string{"files:write"}}
	fresh := "filename " + base64.StdEncoding.EncodeToString([]byte("new.php")) + ",dir " + base64.StdEncoding.EncodeToString([]byte(dir))
	if w := tusRequest(t, u, noSudo, http.MethodPost, UploadPath, "", map[string]string{"Upload-Length": "1", "Upload-Metadata": fresh}); w.Code != http.StatusForbidden {
		t.Fatalf("a token without sudo started an upload: %d", w.Code)
	}
	w = tusRequest(t, u, p, http.MethodPost, UploadPath, "", map[string]string{"Upload-Length": "1", "Upload-Metadata": fresh})
	if w.Code != http.StatusCreated {
		t.Fatalf("create with sudo: %d %s", w.Code, w.Body)
	}
	if w := tusRequest(t, u, noSudo, http.MethodPatch, w.Header().Get("Location"), "x", map[string]string{"Content-Type": uploadContent, "Upload-Offset": "0"}); w.Code != http.StatusForbidden {
		t.Fatalf("a token without sudo of the same actor finished an upload: %d", w.Code)
	}
	if _, err := os.Stat(filepath.Join(dir, "new.php")); !os.IsNotExist(err) {
		t.Fatalf("the refused upload landed: %v", err)
	}
	reader := &auth.Principal{Actor: "ro", Source: auth.SourceToken, Scopes: []string{"files:read"}}
	if w := tusRequest(t, u, reader, http.MethodPost, UploadPath, "", map[string]string{"Upload-Length": "1", "Upload-Metadata": meta}); w.Code != http.StatusForbidden {
		t.Fatalf("read scope: %d", w.Code)
	}
}

func tusMeta(kv ...string) string {
	var parts []string
	for i := 0; i < len(kv); i += 2 {
		parts = append(parts, kv[i]+" "+base64.StdEncoding.EncodeToString([]byte(kv[i+1])))
	}
	return strings.Join(parts, ",")
}

func tusSend(t *testing.T, u http.Handler, p *auth.Principal, meta, body string) *httptest.ResponseRecorder {
	t.Helper()
	w := tusRequest(t, u, p, http.MethodPost, UploadPath, "", map[string]string{"Upload-Length": strconv.Itoa(len(body)), "Upload-Metadata": meta})
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	return tusRequest(t, u, p, http.MethodPatch, w.Header().Get("Location"), body, map[string]string{"Content-Type": uploadContent, "Upload-Offset": "0"})
}

func TestTusFolders(t *testing.T) {
	old := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(old) })
	s, base := newTestService(t)
	u := NewUploads(s, nil, nil)
	p := &auth.Principal{Actor: "admin", Source: auth.SourceToken, Scopes: []string{"files:write", auth.ScopeSudo}}
	sites := filepath.Join(base, "sites")
	plain := &auth.Principal{Actor: "admin", Source: auth.SourceToken, Scopes: []string{"*"}}
	if w := tusRequest(t, u, plain, http.MethodPost, UploadPath, "", map[string]string{"Upload-Length": "1", "Upload-Metadata": tusMeta("filename", "x", "dir", base)}); w.Code != http.StatusForbidden {
		t.Fatalf("token without sudo wrote outside sites: %d", w.Code)
	}

	if w := tusSend(t, u, p, tusMeta("filename", "a.txt", "dir", sites, "relative", "app/src"), "aaa"); w.Code != http.StatusNoContent {
		t.Fatalf("relative: %d %s", w.Code, w.Body)
	}
	if b, err := os.ReadFile(filepath.Join(sites, "app", "src", "a.txt")); err != nil || string(b) != "aaa" {
		t.Fatalf("%v %q", err, b)
	}
	if w := tusRequest(t, u, p, http.MethodPost, UploadPath, "", map[string]string{"Upload-Length": "1", "Upload-Metadata": tusMeta("filename", "x", "dir", sites, "relative", "../etc")}); w.Code != http.StatusUnprocessableEntity && w.Code != http.StatusBadRequest {
		t.Fatalf("dot-dot relative: %d", w.Code)
	}

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, body := range map[string]string{"sites/app/src/a.txt": "new", "sites/app/b.txt": "bbb", "etc/config.yaml": "pwned", "sites/empty/": ""} {
		h := &tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}
		if strings.HasSuffix(name, "/") {
			h.Typeflag, h.Mode = tar.TypeDir, 0o755
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	w := tusSend(t, u, p, tusMeta("filename", "bundle.tar", "dir", base, "bundle", "1"), buf.String())
	if w.Code != http.StatusNoContent || w.Header().Get("Upload-Skipped") != "2" {
		t.Fatalf("bundle: %d %v %s", w.Code, w.Header(), w.Body)
	}
	if b, _ := os.ReadFile(filepath.Join(sites, "app", "src", "a.txt")); string(b) != "aaa" {
		t.Fatalf("existing file overwritten: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(sites, "app", "b.txt")); string(b) != "bbb" {
		t.Fatalf("bundle file: %q", b)
	}
	if st, err := os.Stat(filepath.Join(sites, "empty")); err != nil || !st.IsDir() {
		t.Fatalf("empty dir: %v", err)
	}
	for _, d := range []string{"app", "app/src", "empty"} {
		if st, _ := os.Stat(filepath.Join(sites, d)); st.Mode().Perm() != 0o755 {
			t.Fatalf("%s mode %v under umask 077", d, st.Mode().Perm())
		}
	}
	if st, _ := os.Stat(filepath.Join(sites, "app", "b.txt")); st.Mode().Perm() != 0o644 {
		t.Fatalf("bundle file mode %v", st.Mode().Perm())
	}
	if b, _ := os.ReadFile(filepath.Join(base, "etc", "config.yaml")); string(b) != "secret: 1\n" {
		t.Fatalf("protected file written: %q", b)
	}
	if _, err := os.Stat(filepath.Join(base, "bundle.tar")); err == nil {
		t.Fatal("bundle archive left behind")
	}
	w = tusSend(t, u, p, tusMeta("filename", "bundle.tar", "dir", base, "bundle", "1", "overwrite", "1"), buf.String())
	if w.Code != http.StatusNoContent || w.Header().Get("Upload-Skipped") != "1" {
		t.Fatalf("bundle overwrite: %d %v", w.Code, w.Header())
	}
	if b, _ := os.ReadFile(filepath.Join(sites, "app", "src", "a.txt")); string(b) != "new" {
		t.Fatalf("overwrite: %q", b)
	}
}

func TestModesUnderStrictUmask(t *testing.T) {
	old := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(old) })
	s, base := newTestService(t)
	dir := filepath.Join(base, "sites", "made")
	if err := s.Mkdir(dir, true); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.Copy(dir, filepath.Join(base, "sites", "copy"), false, true); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"made", "copy"} {
		if st, _ := os.Stat(filepath.Join(base, "sites", d)); st.Mode().Perm() != 0o755 {
			t.Fatalf("%s mode %v", d, st.Mode().Perm())
		}
	}
}

func TestTusNewUploadPrunesAbandoned(t *testing.T) {
	s, base := newTestService(t)
	u := NewUploads(s, nil, nil)
	p := &auth.Principal{Actor: "admin", Source: auth.SourceToken, Scopes: []string{"files:write", auth.ScopeSudo}}
	dir := filepath.Join(base, "sites")
	create := func() string {
		t.Helper()
		w := tusRequest(t, u, p, http.MethodPost, UploadPath, "", map[string]string{"Upload-Length": "4", "Upload-Metadata": tusMeta("filename", "a.txt", "dir", dir)})
		if w.Code != http.StatusCreated {
			t.Fatalf("create: %d %s", w.Code, w.Body)
		}
		return filepath.Base(w.Header().Get("Location"))
	}
	stale, fresh := create(), create()
	old := time.Now().Add(-uploadMaxAge - time.Hour)
	for _, f := range []string{u.metaPath(stale), u.dataPath(stale)} {
		if err := os.WriteFile(f, []byte("ab"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(f, old, old); err != nil {
			t.Fatal(err)
		}
	}
	third := create()
	for id, want := range map[string]bool{stale: false, fresh: true, third: true} {
		if _, err := os.Stat(u.metaPath(id)); (err == nil) != want {
			t.Fatalf("upload %s kept=%v, want %v", id, err == nil, want)
		}
	}
}

func TestTusUploadEndedMidwayDoesNotLand(t *testing.T) {
	s, base := newTestService(t)
	u := NewUploads(s, nil, nil)
	p := &auth.Principal{Actor: "admin", Source: auth.SourceToken, Scopes: []string{"files:write", auth.ScopeSudo}}
	dir := filepath.Join(base, "sites")
	meta := "filename " + base64.StdEncoding.EncodeToString([]byte("late.txt")) + ",dir " + base64.StdEncoding.EncodeToString([]byte(dir))
	w := tusRequest(t, u, p, http.MethodPost, UploadPath, "", map[string]string{"Upload-Length": "4", "Upload-Metadata": meta})
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	loc := w.Header().Get("Location")
	ctx, cancel := context.WithCancel(auth.WithPrincipal(t.Context(), p))
	cancel()
	r := httptest.NewRequestWithContext(ctx, http.MethodPatch, loc, strings.NewReader("late"))
	r.Header.Set("Tus-Resumable", tusVersion)
	r.Header.Set("Content-Type", uploadContent)
	r.Header.Set("Upload-Offset", "0")
	rec := httptest.NewRecorder()
	u.ServeHTTP(rec, r)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("revoked mid-upload: %d %s", rec.Code, rec.Body)
	}
	if _, err := os.Stat(filepath.Join(dir, "late.txt")); !os.IsNotExist(err) {
		t.Fatalf("an upload whose credential ended midway landed: %v", err)
	}
	patch := map[string]string{"Content-Type": uploadContent, "Upload-Offset": "4"}
	if w := tusRequest(t, u, p, http.MethodPatch, loc, "", patch); w.Code != http.StatusNoContent {
		t.Fatalf("finish with a live credential: %d %s", w.Code, w.Body)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "late.txt")); err != nil || string(b) != "late" {
		t.Fatalf("after the retry: %v %q", err, b)
	}
}
