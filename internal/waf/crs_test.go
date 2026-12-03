package waf

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func archive(t *testing.T, top string, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: top + "/" + name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

func TestSwitch(t *testing.T) {
	st := storetest.Open(t)
	good := archive(t, "coreruleset-4.31.0", map[string]string{initRules: "x", "rules/REQUEST-942-APPLICATION-ATTACK-SQLI.conf": "y", "../evil.conf": "z"})
	bad := archive(t, "coreruleset-4.32.0", map[string]string{"rules/other.conf": "y"})
	mux := http.NewServeMux()
	mux.HandleFunc("/coreruleset/coreruleset/releases/download/v4.31.0/coreruleset-4.31.0-minimal.tar.gz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(good) })
	mux.HandleFunc("/coreruleset/coreruleset/releases/download/v4.32.0/coreruleset-4.32.0-minimal.tar.gz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(bad) })
	mux.HandleFunc("/coreruleset/coreruleset/releases/download/v4.30.0/coreruleset-4.30.0-minimal.tar.gz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(good) })
	mux.HandleFunc("/repos/coreruleset/coreruleset/releases/latest", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"tag_name":"v4.31.0"}`)) })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	dir := filepath.Join(t.TempDir(), "crs")
	s := NewService(Deps{Store: st, Dir: dir, GitHub: srv.URL, GitHubAPI: srv.URL})
	ctx := t.Context()

	if rules, v, err := s.Current(ctx); err != nil || rules != "" || v != DefaultCRS {
		t.Fatalf("current: %q %q %v", rules, v, err)
	}
	if err := s.Ensure(ctx); err == nil {
		t.Fatal("pinned checksum not enforced")
	}
	latest, err := s.Latest(ctx)
	if err != nil || latest != "v4.31.0" {
		t.Fatalf("latest: %q %v", latest, err)
	}
	prev, err := s.Switch(ctx, latest)
	if err != nil || prev != DefaultCRS {
		t.Fatalf("switch: %q %v", prev, err)
	}
	rules, v, err := s.Current(ctx)
	if err != nil || v != "v4.31.0" || rules != filepath.Join(dir, "v4.31.0", "rules") {
		t.Fatalf("current: %q %q %v", rules, v, err)
	}
	st2, _ := s.Status(ctx)
	if !st2.Installed || st2.Rules != 2 || st2.Previous != DefaultCRS || st2.UpdatedAt == nil {
		t.Fatalf("status: %+v", st2)
	}
	if _, err := os.Stat(filepath.Join(dir, "evil.conf")); err == nil {
		t.Fatal("path traversal")
	}
	if _, err := s.Switch(ctx, "v4.33.0"); !errors.Is(err, ErrVersion) {
		t.Fatalf("missing release: %v", err)
	}
	if _, err := s.Switch(ctx, "v4.32.0"); err == nil {
		t.Fatal("archive without the initialization rules accepted")
	}
	if _, err := s.Switch(ctx, "v5.0.0"); err == nil {
		t.Fatal("unexpected major accepted")
	}
	if _, v, _ := s.Current(ctx); v != "v4.31.0" {
		t.Fatalf("failed switch changed the version: %s", v)
	}
	if SetupVersion("v4.30.0") != 4300 || SetupVersion("v4.25.12") != 4262 || SetupVersion("x") != 0 {
		t.Fatal("setup version")
	}
}
