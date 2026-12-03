package auth

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestPasskeyGuardSequence(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	const ip, pw = "198.51.100.20", "a very long password"
	tok, err := s.IssueSetupToken(ctx)
	if err != nil {
		t.Fatal(err)
	}
	step, err := s.Setup(ctx, ip, tok, "admin", pw)
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.TOTP(ctx, ip, "ua", step.Challenge, "-", true)
	if err != nil {
		t.Fatal(err)
	}
	sess := s.mustSession(t, first.Session.Token, ip)
	origins := []string{"https://panel.example.com"}
	s.SetPasskeyOrigins(func(context.Context) []string { return origins })
	addPasskey := func() string {
		t.Helper()
		id := uuid.Must(uuid.NewV7()).String()
		if err := s.st.Q.CreateWebAuthnCredential(ctx, db.CreateWebAuthnCredentialParams{
			ID: id, Name: "key", CredentialID: []byte(id), Data: []byte("{}"), CreatedAt: store.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	check := func(name, wantStep string, sudoErr error, wantRequired bool) {
		t.Helper()
		st, err := s.Password(ctx, ip, "admin", pw, first.DeviceToken)
		if err != nil {
			t.Fatalf("%s: password: %v", name, err)
		}
		if st.Next != wantStep {
			t.Fatalf("%s: login step %s, want %s", name, st.Next, wantStep)
		}
		_, err = s.TOTP(ctx, ip, "ua", st.Challenge, "-", false)
		switch wantStep {
		case StepNone:
			if err != nil {
				t.Fatalf("%s: password-only login: %v", name, err)
			}
		default:
			if err == nil {
				t.Fatalf("%s: the password alone signed in", name)
			}
		}
		if wantStep == StepPasskey && st.Challenge != "" {
			t.Fatalf("%s: passkey step carries a password challenge", name)
		}
		if _, err := s.SudoPassword(ctx, sess, ip, pw); !errors.Is(err, sudoErr) || sudoErr == nil && err != nil {
			t.Fatalf("%s: sudo by password: %v, want %v", name, err, sudoErr)
		}
		required, err := s.PasskeyRequired(ctx)
		if err != nil || required != wantRequired {
			t.Fatalf("%s: passkey required %v %v", name, required, err)
		}
		fallback, err := s.PasskeyFallback(ctx)
		if err != nil || fallback != (name == "passkey domain gone") {
			t.Fatalf("%s: password fallback %v %v", name, fallback, err)
		}
	}

	check("no passkey", StepNone, nil, false)

	pending, err := s.Password(ctx, ip, "admin", pw, "")
	if err != nil {
		t.Fatal(err)
	}
	pk := addPasskey()
	if _, err := s.TOTP(ctx, ip, "ua", pending.Challenge, "-", false); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("password challenge from before the passkey signed in: %v", err)
	}
	check("passkey added, remembered browser", StepPasskey, ErrPasskeyRequired, true)

	if st, err := s.Password(ctx, "203.0.113.50", "admin", pw, first.DeviceToken); err != nil || st.Next != StepPasskey {
		t.Fatalf("passkey step from another address: %v %v", st, err)
	}
	if list, _ := s.ListTrustedDevices(ctx); len(list) == 0 || list[0].IP == "203.0.113.50" {
		t.Fatalf("an unfinished sign-in touched the remembered browser: %+v", list)
	}
	s.cfg.Dev.InsecureSkip2FA = true
	check("dev skip 2fa", StepNone, nil, false)
	s.cfg.Dev.InsecureSkip2FA = false

	origins = nil
	check("passkey domain gone", StepNone, nil, false)
	origins = []string{"https://panel.example.com"}
	check("passkey domain back", StepPasskey, ErrPasskeyRequired, true)

	s.enableTOTP(t, sess, ip)
	check("totp on", StepTOTP, ErrTOTPEnabled, true)
	origins = nil
	check("totp on, domain gone", StepTOTP, ErrTOTPEnabled, false)
	origins = []string{"https://panel.example.com"}
	if err := s.DisableTOTP(ctx); err != nil {
		t.Fatal(err)
	}
	check("totp off again", StepPasskey, ErrPasskeyRequired, true)

	second := addPasskey()
	if err := s.DeletePasskey(ctx, pk); err != nil {
		t.Fatal(err)
	}
	check("one of two passkeys deleted", StepPasskey, ErrPasskeyRequired, true)
	if err := s.DeletePasskey(ctx, second); err != nil {
		t.Fatal(err)
	}
	check("last passkey deleted", StepNone, nil, false)
	origins = nil
	if fallback, err := s.PasskeyFallback(ctx); err != nil || fallback {
		t.Fatalf("no passkey and no domain: password fallback %v %v", fallback, err)
	}
	origins = []string{"https://panel.example.com"}

	addPasskey()
	check("passkey added again", StepPasskey, ErrPasskeyRequired, true)
	if err := s.ResetSecondFactors(ctx); err != nil {
		t.Fatal(err)
	}
	st, err := s.Password(ctx, ip, "admin", pw, "")
	if err != nil || st.Next != StepNone {
		t.Fatalf("after reset-2fa: %v %v", st, err)
	}
	if _, err := s.TOTP(ctx, ip, "ua", st.Challenge, "-", false); err != nil {
		t.Fatalf("after reset-2fa the password does not sign in: %v", err)
	}
}
