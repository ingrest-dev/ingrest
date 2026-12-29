package auth

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func newTestService(t *testing.T) *Service {
	t.Helper()
	st := storetest.Open(t)
	box, err := secrets.New(make([]byte, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	svc, err := NewService(config.Default(), st, box)
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func codeAt(t *testing.T, secret string, at time.Time) string {
	t.Helper()
	c, err := totp.GenerateCode(secret, at)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestSetupLoginFlow(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	const ip = "198.51.100.7"

	if _, err := s.Setup(ctx, ip, "bogus", "admin", "a very long password"); !errors.Is(err, ErrInvalidSetupToken) {
		t.Fatalf("setup with bogus token: %v", err)
	}
	tok, err := s.IssueSetupToken(ctx)
	if err != nil {
		t.Fatal(err)
	}
	step, err := s.Setup(ctx, ip, tok, "admin", "a very long password")
	if err != nil {
		t.Fatal(err)
	}
	if step.Next != StepNone {
		t.Fatalf("next = %s", step.Next)
	}
	if _, err := s.Setup(ctx, ip, tok, "admin", "a very long password"); !errors.Is(err, ErrAlreadySetUp) {
		t.Fatalf("second setup: %v", err)
	}
	first, err := s.TOTP(ctx, ip, "ua", step.Challenge, "-", false)
	if err != nil || !first.PasswordOnly {
		t.Fatalf("password-only setup login: %v %+v", err, first)
	}
	sessID := s.mustSession(t, first.Session.Token, ip)
	secret, used, codes := s.enableTOTP(t, sessID, ip)
	res := &LoginResult{Session: first.Session}
	p, err := s.SessionPrincipal(ctx, res.Session.Token, anySecret, ip)
	if err != nil || p.SessionID == "" {
		t.Fatalf("session principal: %v", err)
	}

	if _, err := s.Password(ctx, ip, "admin", "wrong password here", ""); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong password: %v", err)
	}
	if _, err := s.Password(ctx, ip, "root", "a very long password", ""); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong username: %v", err)
	}
	step, err = s.Password(ctx, ip, "admin", "a very long password", "")
	if err != nil || step.Next != StepTOTP {
		t.Fatalf("password: %v %+v", err, step)
	}
	if _, err := s.TOTP(ctx, "203.0.113.1", "ua", step.Challenge, "123456", false); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("challenge from other ip: %v", err)
	}
	if _, err := s.TOTP(ctx, ip, "ua", step.Challenge, used, false); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("replayed code: %v", err)
	}
	if _, err := s.Recovery(ctx, ip, "ua", step.Challenge, codes[0]); err != nil {
		t.Fatalf("recovery: %v", err)
	}
	step, _ = s.Password(ctx, ip, "admin", "a very long password", "")
	if _, err := s.Recovery(ctx, ip, "ua", step.Challenge, codes[0]); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("reused recovery code: %v", err)
	}
	if _, err := s.TOTP(ctx, ip, "ua", step.Challenge, codeAt(t, secret, time.Now().Add(30*time.Second)), false); err != nil {
		t.Fatalf("next step code: %v", err)
	}

	s.cfg.Dev.InsecureSkip2FA = true
	step, err = s.Password(ctx, ip, "admin", "a very long password", "")
	if err != nil || step.Next != StepNone {
		t.Fatalf("dev skip: %v %+v", err, step)
	}
	dev, err := s.TOTP(ctx, ip, "ua", step.Challenge, "-", true)
	if err != nil || dev.DeviceToken == "" {
		t.Fatalf("dev skip login: %v", err)
	}
	if p, err := s.SessionPrincipal(ctx, dev.Session.Token, anySecret, ip); err != nil || !p.InSudo(time.Now()) {
		t.Fatalf("dev skip sudo: %v %+v", err, p)
	}
	s.cfg.Dev.InsecureSkip2FA = false

	step, err = s.Password(ctx, ip, "admin", "a very long password", "bogus")
	if err != nil || step.Next != StepTOTP {
		t.Fatalf("unknown device: %v %+v", err, step)
	}
	step, err = s.Password(ctx, ip, "admin", "a very long password", dev.DeviceToken)
	if err != nil || step.Next != StepNone {
		t.Fatalf("trusted device: %v %+v", err, step)
	}
	trusted, err := s.TOTP(ctx, ip, "ua", step.Challenge, "-", true)
	if err != nil || trusted.TrustedDevice == "" || trusted.DeviceToken != "" {
		t.Fatalf("trusted login: %v %+v", err, trusted)
	}
	if _, err := s.Password(ctx, ip, "admin", "wrong password here", dev.DeviceToken); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("trusted device skipped the password: %v", err)
	}

	if err := s.ResetSecondFactors(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SessionPrincipal(ctx, res.Session.Token, anySecret, ip); err == nil {
		t.Fatal("session survived 2FA reset")
	}
	if list, _ := s.ListTrustedDevices(ctx); len(list) != 0 {
		t.Fatalf("trusted devices survived 2FA reset: %d", len(list))
	}
	step, err = s.Password(ctx, ip, "admin", "a very long password", "")
	if err != nil || step.Next != StepNone {
		t.Fatalf("after reset: %v %+v", err, step)
	}
}

func (s *Service) mustSession(t *testing.T, token, ip string) string {
	t.Helper()
	p, err := s.SessionPrincipal(context.Background(), token, anySecret, ip)
	if err != nil {
		t.Fatal(err)
	}
	return p.SessionID
}

func (s *Service) enableTOTP(t *testing.T, sessionID, ip string) (string, string, []string) {
	t.Helper()
	ctx := context.Background()
	e, id, err := s.BeginTOTPReplace(ctx, sessionID, ip)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishTOTPReplace(ctx, sessionID, ip, id, "000000"); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("bad enrollment code: %v", err)
	}
	code := codeAt(t, e.Secret, time.Now())
	codes, err := s.FinishTOTPReplace(ctx, sessionID, ip, id, code)
	if err != nil {
		t.Fatal(err)
	}
	return e.Secret, code, codes
}

func TestLockout(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	for range limiterFreeFailures {
		_, _ = s.Password(ctx, "192.0.2.1", "x", "y", "")
	}
	var locked *LockedError
	if _, err := s.Password(ctx, "192.0.2.1", "x", "y", ""); !errors.As(err, &locked) {
		t.Fatalf("expected lockout, got %v", err)
	}
}

func TestTokenPrincipal(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	raw, tok, err := s.CreateToken(ctx, TokenSpec{Name: "ci", Scopes: []string{"sites:write"}, Sources: []string{"10.0.0.0/8"}})
	if err != nil {
		t.Fatal(err)
	}
	if tok.Prefix != raw[:10] {
		t.Fatalf("prefix %q", tok.Prefix)
	}
	p, err := s.TokenPrincipal(ctx, raw, netip.MustParseAddr("10.1.2.3"))
	if err != nil {
		t.Fatal(err)
	}
	if !p.Allows("sites:read") || p.Allows("certs:read") {
		t.Fatal("scope check failed")
	}
	if _, err := s.TokenPrincipal(ctx, raw, netip.MustParseAddr("192.0.2.1")); err == nil {
		t.Fatal("token accepted from disallowed address")
	}
	if _, _, err := s.CreateToken(ctx, TokenSpec{Name: "bad", Scopes: []string{"root"}}); err == nil {
		t.Fatal("invalid scope accepted")
	}
	if err := s.DeleteToken(ctx, tok.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TokenPrincipal(ctx, raw, netip.MustParseAddr("10.1.2.3")); err == nil {
		t.Fatal("deleted token accepted")
	}
}

func TestStoreOutageIsNotInvalidCredentials(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	raw, _, err := s.CreateToken(ctx, TokenSpec{Name: "ci", Scopes: []string{"sites:read"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.TokenPrincipal(ctx, "igt_unknown", netip.MustParseAddr("10.1.2.3")); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("unknown token: %v", err)
	}
	if _, err := s.SessionPrincipal(ctx, "unknown", anySecret, "10.1.2.3"); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("unknown session: %v", err)
	}
	s.st.Close()
	if _, err := s.TokenPrincipal(ctx, raw, netip.MustParseAddr("10.1.2.3")); err == nil || errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("token with a closed store: %v", err)
	}
	if _, err := s.SessionPrincipal(ctx, "any", anySecret, "10.1.2.3"); err == nil || errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("session with a closed store: %v", err)
	}
}

func TestTOTPWindow(t *testing.T) {
	secret := "JBSWY3DPEHPK3PXP"
	now := time.Unix(1_800_000_000, 0)
	for offset, ok := range map[int]bool{0: true, -1: true, 1: true, -2: false, 2: false} {
		at := now.Add(time.Duration(offset*totpPeriod) * time.Second)
		code, err := totp.GenerateCodeCustom(secret, at, totp.ValidateOpts{Period: totpPeriod, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
		if err != nil {
			t.Fatal(err)
		}
		if _, got := matchTOTP(secret, code, now); got != ok {
			t.Fatalf("step %d: %v", offset, got)
		}
	}
}

func TestTokenSpecBounds(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	if _, _, err := s.CreateToken(ctx, TokenSpec{Name: strings.Repeat("a", 64), Scopes: []string{"sites:read"}}); err != nil {
		t.Fatalf("64 character name: %v", err)
	}
	if _, _, err := s.CreateToken(ctx, TokenSpec{Name: strings.Repeat("a", 65), Scopes: []string{"sites:read"}}); err == nil {
		t.Fatal("65 character name accepted")
	}
	if _, _, err := s.CreateToken(ctx, TokenSpec{Name: "bad", Scopes: []string{"sites:read"}, Sources: []string{"not-a-cidr"}}); err == nil {
		t.Fatal("invalid CIDR accepted")
	}
	_, tok, err := s.CreateToken(ctx, TokenSpec{Name: "cidr", Scopes: []string{"sites:read"}, Sources: []string{"10.1.2.3/8", "192.0.2.1"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"10.0.0.0/8", "192.0.2.1"}; !slices.Equal(tok.Sources, want) {
		t.Fatalf("cidrs %v", tok.Sources)
	}
}

func TestDeleteUnknownToken(t *testing.T) {
	s := newTestService(t)
	if err := s.DeleteToken(context.Background(), "019a0000-0000-7000-8000-000000000000"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete: %v", err)
	}
}

func TestTokenWithoutCIDRsAndUsageTrail(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	raw, tok, err := s.CreateToken(ctx, TokenSpec{Name: "ci", Scopes: []string{"sites:read"}})
	if err != nil {
		t.Fatal(err)
	}
	use := func(ip string) *Token {
		t.Helper()
		if _, err := s.TokenPrincipal(ctx, raw, netip.MustParseAddr(ip)); err != nil {
			t.Fatalf("token from %s: %v", ip, err)
		}
		got, err := s.GetToken(ctx, tok.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	got := use("10.0.0.1")
	if got.LastUsedAt == nil || got.LastUsedIP != "10.0.0.1" {
		t.Fatalf("first use not recorded: %+v", got)
	}
	setUsed := func(at time.Time) {
		t.Helper()
		if _, err := s.st.DB.ExecContext(ctx, "UPDATE api_tokens SET last_used_at = ? WHERE id = ?", at, tok.ID); err != nil {
			t.Fatal(err)
		}
	}
	recent := store.Now().Add(-s.touchGap / 2)
	setUsed(recent)
	if got = use("10.0.0.1"); !got.LastUsedAt.Equal(recent) {
		t.Fatalf("touched inside the gap: %v", got.LastUsedAt)
	}
	if got = use("10.0.0.2"); got.LastUsedIP != "10.0.0.2" {
		t.Fatalf("ip change not recorded: %s", got.LastUsedIP)
	}
	stale := store.Now().Add(-2 * s.touchGap)
	setUsed(stale)
	if got = use("10.0.0.2"); !got.LastUsedAt.After(stale) {
		t.Fatal("use after the gap not recorded")
	}
}

func TestSecondFactorToggleSequence(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	const ip, pw = "198.51.100.9", "a very long password"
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
	check := func(name string, on bool) {
		t.Helper()
		a, err := s.Account(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if a.TOTPEnabled != on {
			t.Fatalf("%s: totp enabled %v", name, a.TOTPEnabled)
		}
		if !on && a.RecoveryCodes != 0 {
			t.Fatalf("%s: %d recovery codes with TOTP off", name, a.RecoveryCodes)
		}
		if list, _ := s.ListTrustedDevices(ctx); on && len(list) != 0 {
			t.Fatalf("%s: browsers remembered before TOTP survived it", name)
		}
		st, err := s.Password(ctx, ip, "admin", pw, "")
		if err != nil {
			t.Fatal(err)
		}
		want := StepNone
		if on {
			want = StepTOTP
		}
		if st.Next != want {
			t.Fatalf("%s: login step %s", name, st.Next)
		}
		_, err = s.TOTP(ctx, ip, "ua", st.Challenge, "000000", false)
		if on != errors.Is(err, ErrInvalidCode) || !on && err != nil {
			t.Fatalf("%s: login without code: %v", name, err)
		}
		_, err = s.SudoPassword(ctx, sess, ip, pw)
		if on != errors.Is(err, ErrTOTPEnabled) || !on && err != nil {
			t.Fatalf("%s: sudo by password: %v", name, err)
		}
		_, err = s.RegenerateRecoveryCodes(ctx)
		if on == errors.Is(err, ErrTOTPOff) {
			t.Fatalf("%s: recovery codes: %v", name, err)
		}
	}
	check("fresh install", false)
	if first.DeviceToken == "" {
		t.Fatal("browser not remembered without a second factor")
	}
	if _, err := s.SudoPassword(ctx, sess, ip, "wrong password here"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("sudo with a wrong password: %v", err)
	}
	pending, err := s.Password(ctx, ip, "admin", pw, "")
	if err != nil {
		t.Fatal(err)
	}
	secret, _, codes := s.enableTOTP(t, sess, ip)
	if len(codes) != recoveryCodeCount {
		t.Fatalf("enable: %d recovery codes", len(codes))
	}
	if _, err := s.TOTP(ctx, ip, "ua", pending.Challenge, "-", false); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("password-only challenge survived enabling TOTP: %v", err)
	}
	check("on", true)
	_, again := func() (string, []string) {
		e, id, err := s.BeginTOTPReplace(ctx, sess, ip)
		if err != nil {
			t.Fatal(err)
		}
		c, err := s.FinishTOTPReplace(ctx, sess, ip, id, codeAt(t, e.Secret, time.Now()))
		if err != nil {
			t.Fatal(err)
		}
		secret = e.Secret
		return e.Secret, c
	}()
	if again != nil {
		t.Fatalf("replacing TOTP returned new recovery codes")
	}
	check("replaced", true)
	st, _ := s.Password(ctx, ip, "admin", pw, "")
	res, err := s.TOTP(ctx, ip, "ua", st.Challenge, codeAt(t, secret, time.Now().Add(30*time.Second)), true)
	if err != nil || res.DeviceToken == "" {
		t.Fatalf("remember browser: %v", err)
	}
	if err := s.DisableTOTP(ctx); err != nil {
		t.Fatal(err)
	}
	check("off again", false)
	if st, _ := s.Password(ctx, ip, "admin", pw, res.DeviceToken); st.Next != StepNone {
		t.Fatalf("old trusted browser: %s", st.Next)
	}
	if _, err := s.Recovery(ctx, ip, "ua", st.Challenge, codes[0]); err == nil {
		t.Fatal("recovery code survived turning TOTP off")
	}
	secret, _, _ = s.enableTOTP(t, sess, ip)
	check("on again", true)
	_ = secret
}

func anySecret(string) bool { return true }
