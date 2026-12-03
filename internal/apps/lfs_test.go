package apps

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestFetchLFS(t *testing.T) {
	blob := []byte("binary asset contents")
	sum := sha256.Sum256(blob)
	oid := hex.EncodeToString(sum[:])
	pointer := fmt.Sprintf("version https://git-lfs.github.com/spec/v1\noid sha256:%s\nsize %d\n", oid, len(blob))
	var auth string
	mux := http.NewServeMux()
	var srv *httptest.Server
	mux.HandleFunc("POST /acme/shop.git/info/lfs/objects/batch", func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		var req struct {
			Objects []lfsObject `json:"objects"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", lfsMediaType)
		out := []map[string]any{}
		for _, o := range req.Objects {
			out = append(out, map[string]any{"oid": o.Oid, "size": o.Size, "actions": map[string]any{"download": map[string]any{"href": srv.URL + "/blob/" + o.Oid, "header": map[string]string{"X-Sig": "1"}}}})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"objects": out})
	})
	mux.HandleFunc("GET /blob/{oid}", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Sig") != "1" || r.PathValue("oid") != oid {
			http.Error(w, "no", http.StatusForbidden)
			return
		}
		_, _ = w.Write(blob)
	})
	srv = httptest.NewServer(mux)
	defer srv.Close()

	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"assets/a.bin": pointer, "assets/copy.bin": pointer, "readme.md": "hello"})
	src := AppSource{URL: srv.URL + "/acme/shop", Auth: "token", Provider: "github"}
	if err := FetchLFS(t.Context(), dir, src, &Credentials{Token: "tok"}, t.Logf); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"assets/a.bin", "assets/copy.bin"} {
		if got, _ := os.ReadFile(filepath.Join(dir, f)); string(got) != string(blob) {
			t.Fatalf("%s = %q", f, got)
		}
	}
	if auth != "Basic eC1hY2Nlc3MtdG9rZW46dG9r" {
		t.Fatalf("auth %q", auth)
	}

	writeFiles(t, dir, map[string]string{"bad.bin": fmt.Sprintf("version https://git-lfs.github.com/spec/v1\noid sha256:%s\nsize 3\n", oid)})
	if err := FetchLFS(t.Context(), dir, src, &Credentials{Token: "tok"}, t.Logf); err == nil {
		t.Fatal("size mismatch accepted")
	}
}

func TestLFSTargets(t *testing.T) {
	if u, _ := lfsURL("https://user@gitlab.com/acme/shop.git/"); u != "https://gitlab.com/acme/shop.git/info/lfs" {
		t.Fatal(u)
	}
	if _, err := lfsURL("file:///tmp/repo"); err == nil {
		t.Fatal("file remote accepted")
	}
	user, host, repo, _ := sshTarget("git@github.com:acme/shop.git")
	if user != "git" || host != "github.com:22" || repo != "acme/shop.git" {
		t.Fatal(user, host, repo)
	}
	user, host, repo, _ = sshTarget("ssh://deploy@git.example.com:2222/acme/shop.git")
	if user != "deploy" || host != "git.example.com:2222" || repo != "acme/shop.git" {
		t.Fatal(user, host, repo)
	}
}
