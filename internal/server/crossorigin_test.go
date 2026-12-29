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

func TestSignInFromATabOfTheOldPanel(t *testing.T) {
	h := staleTab(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	for _, c := range []struct {
		name, method, path, site, ui string
		want                         int
	}{
		{"old tab", http.MethodPost, "/api/v1/auth/login", "same-origin", "", http.StatusConflict},
		{"old tab, passkey", http.MethodPost, "/api/v1/auth/passkey/begin", "same-origin", "", http.StatusConflict},
		{"new tab", http.MethodPost, "/api/v1/auth/login", "same-origin", "1", http.StatusNoContent},
		{"script", http.MethodPost, "/api/v1/auth/login", "", "", http.StatusNoContent},
		{"another call", http.MethodPost, "/api/v1/sites", "same-origin", "", http.StatusNoContent},
		{"status", http.MethodGet, "/api/v1/auth/status", "same-origin", "", http.StatusNoContent},
	} {
		r := httptest.NewRequestWithContext(t.Context(), c.method, "https://panel.example.com"+c.path, nil)
		if c.site != "" {
			r.Header.Set("Sec-Fetch-Site", c.site)
		}
		if c.ui != "" {
			r.Header.Set(uiHeader, c.ui)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Errorf("%s: %d, want %d", c.name, w.Code, c.want)
		}
	}
}
