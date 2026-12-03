package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCrossOriginGuardsCookieRequests(t *testing.T) {
	h := crossOrigin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	for _, c := range []struct {
		name   string
		method string
		site   string
		bearer bool
		want   int
	}{
		{"same origin post", http.MethodPost, "same-origin", false, http.StatusNoContent},
		{"cross site post with a cookie", http.MethodPost, "cross-site", false, http.StatusForbidden},
		{"cross site delete with a cookie", http.MethodDelete, "cross-site", false, http.StatusForbidden},
		{"cross site get", http.MethodGet, "cross-site", false, http.StatusNoContent},
		{"cross site post with a token", http.MethodPost, "cross-site", true, http.StatusNoContent},
		{"no browser headers", http.MethodPost, "", false, http.StatusNoContent},
	} {
		r := httptest.NewRequestWithContext(t.Context(), c.method, "https://panel.example.com/api/v1/sites", nil)
		if c.site != "" {
			r.Header.Set("Sec-Fetch-Site", c.site)
		}
		r.AddCookie(&http.Cookie{Name: SessionCookie, Value: "x"})
		if c.bearer {
			r.Header.Set("Authorization", "Bearer igt_x")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Errorf("%s: %d, want %d", c.name, w.Code, c.want)
		}
	}
}
