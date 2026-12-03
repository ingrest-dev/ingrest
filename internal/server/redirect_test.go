package server

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestEntryRedirectStaysLocal(t *testing.T) {
	for _, c := range []struct {
		to, want string
	}{
		{"", "/"},
		{"/", "/"},
		{"/sites?tab=edge#files", "/sites?tab=edge#files"},
		{"/@evil.example", "/@evil.example"},
		{"//evil.example", "/"},
		{"///evil.example", "/"},
		{"/\\evil.example", "/"},
		{"/\t/evil.example", "/"},
		{"/\r\nLocation: https://evil.example", "/"},
		{"https://evil.example", "/"},
		{"http:evil.example", "/"},
		{"javascript:alert(1)", "/"},
		{"evil.example", "/"},
		{"\\\\evil.example", "/"},
		{"/a/..//evil.example", "/a/..//evil.example"},
	} {
		got := localTarget(c.to)
		if got != c.want {
			t.Fatalf("localTarget(%q) = %q, want %q", c.to, got, c.want)
		}
		w := httptest.NewRecorder()
		http.Redirect(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "https://panel.example/entry", nil), got, http.StatusFound)
		loc := w.Header().Get("Location")
		u, err := url.Parse(loc)
		if err != nil || u.Scheme != "" || u.Host != "" || !strings.HasPrefix(loc, "/") || strings.HasPrefix(loc, "//") || strings.ContainsAny(loc, "\\\r\n") {
			t.Fatalf("redirect for %q leaves the panel: Location %q", c.to, loc)
		}
	}
}
