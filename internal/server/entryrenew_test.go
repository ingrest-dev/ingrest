package server

import (
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/httpx/httpxtest"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestActiveSessionRenewsItsEntry(t *testing.T) {
	s, _, st := guardStore(t)
	h := s.Handler()
	now := store.Now()
	hash := sha256.Sum256([]byte("raw"))
	if err := st.Q.CreateSession(t.Context(), db.CreateSessionParams{
		ID: "01a22ba0-c06c-7a97-8ecd-000000000001", TokenHash: hash[:], CsrfToken: "secret", IP: "192.0.2.1",
		CreatedAt: now, LastSeenAt: now.Add(-5 * time.Minute), ExpiresAt: now.Add(24 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	do := func(token, secret, entry string) *http.Cookie {
		t.Helper()
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/auth/status", nil)
		r.AddCookie(&http.Cookie{Name: SessionCookie, Value: token})
		r.Header.Set(api.CSRFHeader, secret)
		if entry != "" {
			r.AddCookie(&http.Cookie{Name: EntryCookie, Value: entry})
		}
		w := httptest.NewRecorder()
		_ = httpxtest.Aborted(h, w, r)
		for _, c := range w.Result().Cookies() {
			if c.Name == EntryCookie {
				return c
			}
		}
		return nil
	}
	for _, c := range []struct{ name, token, secret, entry string }{
		{"unknown session", "other", "secret", s.entryToken()},
		{"wrong secret", "raw", "wrong", s.entryToken()},
	} {
		if got := do(c.token, c.secret, c.entry); got != nil {
			t.Fatalf("%s renews the entry: %v", c.name, got)
		}
	}
	got := do("raw", "secret", s.entryToken())
	if got == nil || got.Value != s.entryToken() || got.MaxAge != int(entryMaxAge.Seconds()) {
		t.Fatalf("an active session keeps the old entry: %v", got)
	}
	if got := do("raw", "secret", s.entryToken()); got != nil {
		t.Fatalf("the entry is renewed on every request: %v", got)
	}
	idle := func() {
		t.Helper()
		if err := st.Q.TouchSession(t.Context(), db.TouchSessionParams{LastSeenAt: now.Add(-5 * time.Minute), IP: "192.0.2.1", ID: "01a22ba0-c06c-7a97-8ecd-000000000001"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, entry := range []string{"", "stale"} {
		idle()
		if got := do("raw", "secret", entry); got != nil {
			t.Fatalf("a session without a valid entry %q gets one: %v", entry, got)
		}
	}
}
