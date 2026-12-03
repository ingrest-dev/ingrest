package containers

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/distribution/reference"
)

func TestRegistryIndex(t *testing.T) {
	multi := []byte(`{"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[{"platform":{"os":"linux","architecture":"amd64"}},{"platform":{"os":"linux","architecture":"arm64","variant":"v8"}},{"platform":{"os":"unknown","architecture":"unknown"}}]}`)
	single := []byte(`{"mediaType":"application/vnd.oci.image.manifest.v1+json","layers":[]}`)
	sum := func(b []byte) string { s := sha256.Sum256(b); return "sha256:" + hex.EncodeToString(s[:]) }
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			_, _ = w.Write([]byte(`{"token":"t0k"}`))
			return
		}
		if r.Header.Get("Authorization") != "Bearer t0k" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+srv.URL+`/token",service="test"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch strings.TrimPrefix(r.URL.Path, "/v2/org/app/manifests/") {
		case "multi":
			w.Header().Set("Docker-Content-Digest", sum(multi))
			_, _ = w.Write(multi)
		case "single":
			_, _ = w.Write(single)
		case "lying":
			w.Header().Set("Docker-Content-Digest", sum(single))
			_, _ = w.Write(multi)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := newRegistryClient(nil)
	c.http = srv.Client()
	host := strings.TrimPrefix(srv.URL, "https://")
	get := func(tag string) (*ImageIndex, error) {
		named, err := reference.ParseNormalizedNamed(host + "/org/app:" + tag)
		if err != nil {
			t.Fatal(err)
		}
		return c.index(t.Context(), named.(reference.NamedTagged))
	}
	idx, err := get("multi")
	if err != nil || idx.Digest != sum(multi) || !slices.Equal(idx.Platforms, []string{"linux/amd64", "linux/arm64"}) {
		t.Fatalf("multi: %+v %v", idx, err)
	}
	if idx, err := get("single"); err != nil || idx.Digest != sum(single) || len(idx.Platforms) != 0 {
		t.Fatalf("single: %+v %v", idx, err)
	}
	if _, err := get("lying"); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("lying registry: %v", err)
	}
	if _, err := get("gone"); err == nil {
		t.Fatal("missing tag")
	}
}
