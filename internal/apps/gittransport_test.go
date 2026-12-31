package apps

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestGitErrorAnswerIsBounded(t *testing.T) {
	var sent atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		chunk := []byte(strings.Repeat("x", 64<<10))
		for r.Context().Err() == nil && sent.Load() < 256<<20 {
			n, err := w.Write(chunk)
			sent.Add(int64(n))
			if err != nil {
				return
			}
		}
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	src := AppSource{URL: srv.URL + "/acme/app.git", Branch: "main", Auth: "none", Trigger: "branch"}
	if _, err := ListRefs(ctx, src, &Credentials{}); err == nil || ctx.Err() != nil {
		t.Fatalf("err %v, context %v", err, ctx.Err())
	}
	if n := sent.Load(); n > 64<<20 {
		t.Fatalf("the server could send %d bytes", n)
	}
}

type answer struct {
	status int
	body   string
}

func (a answer) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: a.status, Body: io.NopCloser(strings.NewReader(a.body)), Request: r}, nil
}

func TestGitTransportLimits(t *testing.T) {
	for _, c := range []struct {
		name, method string
		status, size int
		want         int
		fails        bool
	}{
		{"refs at the limit", http.MethodGet, 200, 8, 8, false},
		{"refs over the limit", http.MethodGet, 200, 9, 8, true},
		{"pack at the limit", http.MethodPost, 200, 16, 16, false},
		{"pack over the limit", http.MethodPost, 200, 40, 16, true},
		{"error text is cut", http.MethodGet, 404, 40, 4, false},
		{"error text of a pack is cut", http.MethodPost, 500, 40, 4, false},
	} {
		tr := gitTransport{next: answer{c.status, strings.Repeat("a", c.size)}, failed: 4, refs: 8, pack: 16}
		r, err := http.NewRequestWithContext(t.Context(), c.method, "https://git.example.com/a.git/info/refs", nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := tr.RoundTrip(r)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if len(got) != c.want || (err != nil) != c.fails {
			t.Errorf("%s: read %d, err %v", c.name, len(got), err)
		}
	}
}

func TestRepoComposeFileSize(t *testing.T) {
	for _, big := range []string{"", "compose.yml", ".env"} {
		dir := t.TempDir()
		for name, body := range map[string]string{"compose.yml": "services:\n  web:\n    image: nginx:${V}\n", ".env": "V=1\n"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if name == big {
				if err := os.Truncate(filepath.Join(dir, name), 1<<40); err != nil {
					t.Fatal(err)
				}
			}
		}
		_, err := loadComposeAt(t.Context(), "shop", dir, dir, "compose.yml", nil, nil, nil)
		if errors.Is(err, errTooLarge) != (big != "") || (big == "" && err != nil) {
			t.Fatalf("%q: %v", big, err)
		}
	}
}
