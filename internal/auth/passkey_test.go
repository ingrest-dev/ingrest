package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/httpx"
)

func assertionWith(t *testing.T, origin string) []byte {
	t.Helper()
	b64 := base64.RawURLEncoding.EncodeToString
	client, _ := json.Marshal(map[string]string{"type": "webauthn.get", "challenge": b64([]byte("challenge-bytes-0123456789")), "origin": origin})
	rp := sha256.Sum256([]byte("panel.example.com"))
	auth := append(rp[:], 0x05, 0, 0, 0, 1)
	id := b64([]byte("credential-id"))
	body, _ := json.Marshal(map[string]any{
		"id": id, "rawId": id, "type": "public-key",
		"response": map[string]string{
			"clientDataJSON":    b64(client),
			"authenticatorData": b64(auth),
			"signature":         b64([]byte("not a signature")),
			"userHandle":        b64([]byte("user")),
		},
	})
	return body
}

func failures(s *Service, ip string) int {
	s.limiter.mu.Lock()
	defer s.limiter.mu.Unlock()
	if st, ok := s.limiter.state[httpx.LimitKey(ip)]; ok {
		return st.failures
	}
	return 0
}

func TestPasskeyOriginSequence(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	tok, err := s.IssueSetupToken(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Setup(ctx, "198.51.100.1", tok, "admin", "a very long password"); err != nil {
		t.Fatal(err)
	}
	origins := []string{"https://panel.example.com:8443", "https://panel.example.com"}
	s.SetPasskeyOrigins(func(context.Context) []string { return origins })
	if got := s.PasskeyOrigins(ctx); len(got) != 2 {
		t.Fatalf("origins %v", got)
	}
	const ip = "203.0.113.9"
	for i, step := range []struct {
		origin string
		want   error
		fails  bool
	}{
		{"https://sub.panel.example.com", ErrPasskeyOrigin, false},
		{"https://192.0.2.1:8443", ErrPasskeyOrigin, false},
		{"https://panel.example.com:9999", ErrPasskeyOrigin, false},
		{"https://panel.example.com", ErrInvalidCredentials, true},
		{"https://panel.example.com:8443/", ErrInvalidCredentials, true},
		{"https://evil.example.com", ErrPasskeyOrigin, false},
		{"https://PANEL.example.com:443", ErrInvalidCredentials, true},
		{"https://panel.example.com:8443", ErrInvalidCredentials, true},
	} {
		_, id, err := s.BeginPasskeyLogin(ctx, ip)
		if err != nil {
			t.Fatalf("step %d begin: %v", i, err)
		}
		failsBefore := failures(s, ip)
		_, err = s.FinishPasskeyLogin(ctx, ip, "ua", id, assertionWith(t, step.origin))
		if !errors.Is(err, step.want) {
			t.Fatalf("step %d %s: %v", i, step.origin, err)
		}
		var oe *OriginError
		if errors.As(err, &oe) && len(oe.Want) != 2 {
			t.Fatalf("step %d: error names %v", i, oe.Want)
		}
		if counted := failures(s, ip) > failsBefore; counted != step.fails {
			t.Fatalf("step %d %s: lockout counted %v", i, step.origin, counted)
		}
	}
	origins = nil
	if _, _, err := s.BeginPasskeyLogin(ctx, ip); !errors.Is(err, ErrPasskeysDisabled) {
		t.Fatalf("no origins: %v", err)
	}
	if got := s.PasskeyOrigins(ctx); got != nil {
		t.Fatalf("origins without passkeys: %v", got)
	}
}
