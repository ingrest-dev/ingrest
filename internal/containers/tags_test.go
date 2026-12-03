package containers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/distribution/reference"
)

func TestPickTags(t *testing.T) {
	tags := []string{
		"latest", "alpine", "1", "1.25", "1.25-alpine",
		"1.25.3", "1.25.4", "1.25.10", "1.26.0", "1.27.1", "2.0.0", "1.27.2-rc1", "1.28.0-beta.1",
		"1.25.3-alpine", "1.25.5-alpine", "1.26.1-alpine", "1.26.2-alpine3.20", "2.1.0-alpine",
		"v2.38.1", "v2.38.2", "v2.39.0", "2.39.1", "v3.0.0",
		"16.4-bookworm", "16.6-bookworm", "16.5", "17.1-bookworm",
		"8.0", "8.0.1", "8.1",
		"20241105", "20251231",
	}
	for _, tc := range []struct {
		cur, patch, minor string
		skip              []string
	}{
		{cur: "1.25.3", patch: "1.25.10", minor: "1.27.1"},
		{cur: "1.25.3", patch: "1.25.4", minor: "1.26.0", skip: []string{"1.25.10", "1.27.1"}},
		{cur: "1.25.3-alpine", patch: "1.25.5-alpine", minor: "1.26.1-alpine"},
		{cur: "v2.38.1", patch: "v2.38.2", minor: "v2.39.0"},
		{cur: "16.4-bookworm", minor: "16.6-bookworm"},
		{cur: "8.0", minor: "8.1"},
		{cur: "1.27.1"},
		{cur: "2.0.0", minor: "2.39.1"},
		{cur: "latest"},
		{cur: "20241105"},
		{cur: "1.27.2-rc1"},
		{cur: "1"},
	} {
		skip := func(s string) bool { return strings.Contains(" "+strings.Join(tc.skip, " ")+" ", " "+s+" ") }
		got := pickTags(tc.cur, tags, skip)
		if got.Patch != tc.patch || got.Minor != tc.minor {
			t.Errorf("%s: got patch %q minor %q, want %q %q", tc.cur, got.Patch, got.Minor, tc.patch, tc.minor)
		}
		if got.target(FollowDigest) != "" || got.target(FollowSecurity) != "" {
			t.Errorf("%s: digest and security never take a tag", tc.cur)
		}
	}
}

func TestParseTagVersion(t *testing.T) {
	for tag, ok := range map[string]bool{
		"1.2.3": true, "v1.2": true, "1.2.3-alpine3.20": true, "1.2.3-r1": true,
		"1": false, "1.2.3.4": false, "1.2.3-rc.1": false, "1.2.3-alpha": false, "1.2-dev": false,
		"1.2.3-nightly-alpine": false, "latest": false, "1.2.x": false, "": false, "1.2.3+build": false,
	} {
		if _, got := parseTagVersion(tag); got != ok {
			t.Errorf("%s: followable %v, want %v", tag, got, ok)
		}
	}
}

func TestRegistryTags(t *testing.T) {
	var srv *httptest.Server
	pages := 0
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			if r.URL.Query().Get("scope") != "repository:org/app:pull" {
				http.Error(w, "bad scope", http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"token":"t0k"}`))
		case "/v2/org/app/tags/list":
			if r.Header.Get("Authorization") != "Bearer t0k" {
				w.Header().Set("WWW-Authenticate", `Bearer realm="`+srv.URL+`/token",service="test"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			pages++
			switch r.URL.Query().Get("last") {
			case "":
				w.Header().Set("Link", `</v2/org/app/tags/list?last=1.1&n=1000>; rel="next"`)
				_, _ = w.Write([]byte(`{"name":"org/app","tags":["1.0","1.1"]}`))
			case "1.1":
				_, _ = w.Write([]byte(`{"name":"org/app","tags":["1.2"]}`))
			}
		case "/v2/loop/app/tags/list":
			w.Header().Set("Link", `</v2/loop/app/tags/list?last=x>; rel="next"`)
			_, _ = w.Write([]byte(`{"tags":["x"]}`))
		case "/v2/away/app/tags/list":
			w.Header().Set("Link", `<https://example.com/v2/away/app/tags/list?last=x>; rel="next"`)
			_, _ = w.Write([]byte(`{"tags":["x"]}`))
		case "/v2/big/app/tags/list":
			_, _ = fmt.Fprintf(w, `{"tags":["%s"]}`, strings.Repeat("a", maxManifest))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "https://")
	c := newRegistryClient(nil)
	c.http = srv.Client()
	for _, tc := range []struct {
		repo, want, err string
	}{
		{"org/app", "1.0 1.1 1.2", ""},
		{"loop/app", "", "more than"},
		{"away/app", "", "invalid next page link"},
		{"big/app", "", "too large"},
		{"none/app", "", "not found"},
	} {
		ref, err := reference.ParseNormalizedNamed(host + "/" + tc.repo)
		if err != nil {
			t.Fatal(err)
		}
		got, err := c.Tags(context.Background(), ref)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%s: err %v, want %q", tc.repo, err, tc.err)
			}
			continue
		}
		if err != nil || strings.Join(got, " ") != tc.want {
			t.Errorf("%s: %v %v, want %s", tc.repo, got, err, tc.want)
		}
	}
	if pages != 2 {
		t.Errorf("org/app took %d pages, want 2", pages)
	}
}
