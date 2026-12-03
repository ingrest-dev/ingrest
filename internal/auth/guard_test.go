package auth

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const guardPassword = "a very long password"

func setupAdmin(t *testing.T, s *Service) (string, *LoginResult) {
	t.Helper()
	ctx := context.Background()
	tok, err := s.IssueSetupToken(ctx)
	if err != nil {
		t.Fatal(err)
	}
	step, err := s.Setup(ctx, "198.51.100.1", tok, "admin", guardPassword)
	if err != nil {
		t.Fatal(err)
	}
	secret := enabledTOTP(t, s, step)
	step, err = s.Password(ctx, "198.51.100.1", "admin", guardPassword, "")
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.TOTP(ctx, "198.51.100.1", "ua", step.Challenge, codeAt(t, secret, time.Now().Add(30*time.Second)), true)
	if err != nil {
		t.Fatal(err)
	}
	return secret, res
}

func enabledTOTP(t *testing.T, s *Service, step *LoginStep) string {
	t.Helper()
	first, err := s.TOTP(context.Background(), "198.51.100.1", "ua", step.Challenge, "-", false)
	if err != nil {
		t.Fatal(err)
	}
	secret, _, _ := s.enableTOTP(t, s.mustSession(t, first.Session.Token, "198.51.100.1"), "198.51.100.1")
	return secret
}

func TestAccountLockout(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	_, res := setupAdmin(t, s)
	for i := range accountFreeFailures {
		_, _ = s.Password(ctx, "203.0.113."+strconv.Itoa(i+1), "admin", "wrong password here", "")
	}
	var locked *LockedError
	if _, err := s.Password(ctx, "192.0.2.50", "admin", guardPassword, ""); !errors.As(err, &locked) {
		t.Fatalf("distributed guessing must lock the account: %v", err)
	}
	step, err := s.Password(ctx, "192.0.2.50", "admin", guardPassword, res.DeviceToken)
	if err != nil || step.Next != StepNone {
		t.Fatalf("trusted browser must bypass the account lock: %v", err)
	}
	if _, err := s.TOTP(ctx, "192.0.2.50", "ua", step.Challenge, "-", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Password(ctx, "192.0.2.51", "admin", guardPassword, ""); err != nil {
		t.Fatalf("a successful sign-in must clear the account lock: %v", err)
	}
}

func TestChallengeCaps(t *testing.T) {
	s := newTestService(t)
	first := s.newChallenge(&challenge{kind: kindTOTP, ip: "198.51.100.9"})
	for i := range maxAnonChallenges + 50 {
		s.newChallenge(&challenge{kind: kindPasskeyLogin, ip: "2001:db8:" + strconv.Itoa(i) + "::1"})
	}
	if _, ok := s.pending[first]; !ok {
		t.Fatal("anonymous challenges evicted a password-verified one")
	}
	anon := 0
	for _, c := range s.pending {
		if c.kind == kindPasskeyLogin {
			anon++
		}
	}
	if anon > maxAnonChallenges {
		t.Fatalf("%d anonymous challenges", anon)
	}
	for range maxChallengesPerIP + 5 {
		s.newChallenge(&challenge{kind: kindPasskeySudo, ip: "2001:db8:aa:bb::" + strconv.Itoa(len(s.pending)%9+1)})
	}
	n := 0
	for _, c := range s.pending {
		if c.kind == kindPasskeySudo {
			n++
		}
	}
	if n != maxChallengesPerIP {
		t.Fatalf("one /64 holds %d challenges", n)
	}
}

func TestChangePasswordRevokes(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	_, res := setupAdmin(t, s)
	raw, _, err := s.CreateToken(ctx, TokenSpec{Name: "ci", Scopes: []string{"*"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ChangePassword(ctx, res.Session.Session.ID, "198.51.100.1", guardPassword, "another long password", false); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.ListTrustedDevices(ctx); len(list) != 0 {
		t.Fatalf("trusted browsers survived a password change: %d", len(list))
	}
	if list, _ := s.ListTokens(ctx); len(list) != 1 {
		t.Fatal("tokens must stay without revoke_api")
	}
	if err := s.ChangePassword(ctx, res.Session.Session.ID, "198.51.100.1", "another long password", guardPassword, true); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.ListTokens(ctx); len(list) != 0 {
		t.Fatal("revoke_api kept the tokens")
	}
	if _, err := s.TokenPrincipal(ctx, raw, netip.MustParseAddr("10.0.0.1")); err == nil {
		t.Fatal("revoked token still works")
	}
}

func TestSudoScope(t *testing.T) {
	if ScopeGrants("*", ScopeSudo) || ScopeGrants("*:write", ScopeSudo) {
		t.Fatal("wildcards must not grant sudo")
	}
	if !ScopeGrants(ScopeSudo, ScopeSudo) {
		t.Fatal("sudo scope must grant itself")
	}
	if !scopeRe.MatchString(ScopeSudo) {
		t.Fatal("tokens must accept the sudo scope")
	}
}

func TestTOTPChallengeAttemptCap(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	const ip = "198.51.100.1"
	tok, err := s.IssueSetupToken(ctx)
	if err != nil {
		t.Fatal(err)
	}
	setup, err := s.Setup(ctx, ip, tok, "admin", guardPassword)
	if err != nil {
		t.Fatal(err)
	}
	secret := enabledTOTP(t, s, setup)
	step, err := s.Password(ctx, ip, "admin", guardPassword, "")
	if err != nil {
		t.Fatal(err)
	}
	for i := range challengeMaxAttempts {
		if _, err := s.TOTP(ctx, ip, "ua", step.Challenge, "not-a-code", false); !errors.Is(err, ErrInvalidCode) {
			t.Fatalf("attempt %d: %v", i+1, err)
		}
	}
	s.limiter.Reset(ip)
	good := codeAt(t, secret, time.Now().Add(30*time.Second))
	if _, err := s.TOTP(ctx, ip, "ua", step.Challenge, good, false); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("challenge outlived its attempts: %v", err)
	}
}

func TestChallengeSurvivesFailuresBelowCap(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	const ip = "198.51.100.1"
	tok, err := s.IssueSetupToken(ctx)
	if err != nil {
		t.Fatal(err)
	}
	setup, err := s.Setup(ctx, ip, tok, "admin", guardPassword)
	if err != nil {
		t.Fatal(err)
	}
	secret := enabledTOTP(t, s, setup)
	step, err := s.Password(ctx, ip, "admin", guardPassword, "")
	if err != nil {
		t.Fatal(err)
	}
	for range challengeMaxAttempts - 1 {
		if _, err := s.TOTP(ctx, ip, "ua", step.Challenge, "not-a-code", false); !errors.Is(err, ErrInvalidCode) {
			t.Fatal(err)
		}
	}
	good := codeAt(t, secret, time.Now().Add(30*time.Second))
	if _, err := s.TOTP(ctx, ip, "ua", step.Challenge, good, false); err != nil {
		t.Fatalf("last attempt refused: %v", err)
	}
}

func TestUsernameBounds(t *testing.T) {
	cases := []struct {
		name string
		ok   bool
	}{
		{"ab", false},
		{"abc", true},
		{strings.Repeat("a", 64), true},
		{strings.Repeat("a", 65), false},
		{strings.Repeat("\u043f", 64), true},
		{"a b c", false},
		{"ab\tc", false},
	}
	for _, c := range cases {
		if err := ValidateUsername(c.name); (err == nil) != c.ok {
			t.Errorf("%q: %v", c.name, err)
		}
	}
}

func TestRecoveryCodeShape(t *testing.T) {
	shape := regexp.MustCompile(`^[a-z2-9]{4}-[a-z2-9]{4}-[a-z2-9]{4}$`)
	for range 20 {
		code := newRecoveryCode()
		if !shape.MatchString(code) {
			t.Fatalf("code %q", code)
		}
		if strings.ContainsAny(code, "01ilo") {
			t.Fatalf("ambiguous character in %q", code)
		}
	}
}

func TestPasswordOnlyBrowserBypassesAccountLock(t *testing.T) {
	for _, insecure := range []bool{false, true} {
		t.Run(fmt.Sprint("insecure_skip_2fa=", insecure), func(t *testing.T) { passwordOnlyBrowser(t, insecure) })
	}
}

func passwordOnlyBrowser(t *testing.T, insecure bool) {
	ctx := context.Background()
	s := newTestService(t)
	s.cfg.Dev.InsecureSkip2FA = insecure
	tok, err := s.IssueSetupToken(ctx)
	if err != nil {
		t.Fatal(err)
	}
	step, err := s.Setup(ctx, "198.51.100.1", tok, "admin", guardPassword)
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.TOTP(ctx, "198.51.100.1", "ua", step.Challenge, "-", false)
	if err != nil || !first.PasswordOnly || first.DeviceToken == "" {
		t.Fatalf("setup sign-in must remember the browser: %+v %v", first, err)
	}
	devices := func(step string, want int) {
		t.Helper()
		list, err := s.ListTrustedDevices(ctx)
		if err != nil || len(list) != want {
			t.Fatalf("%s: %d trusted devices, want %d (%v)", step, len(list), want, err)
		}
	}
	devices("after setup", 1)
	signIn := func(name, ip, device string) *LoginResult {
		t.Helper()
		step, err := s.Password(ctx, ip, "admin", guardPassword, device)
		if err != nil || step.Next != StepNone {
			t.Fatalf("%s: %+v %v", name, step, err)
		}
		res, err := s.TOTP(ctx, ip, "ua", step.Challenge, "-", false)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return res
	}
	if res := signIn("known browser", "198.51.100.1", first.DeviceToken); res.DeviceToken != "" {
		t.Fatal("a known browser got a second device")
	}
	devices("after a known browser", 1)
	for i := range accountFreeFailures {
		_, _ = s.Password(ctx, "203.0.113."+strconv.Itoa(i+1), "admin", "wrong password here", "")
	}
	var locked *LockedError
	if _, err := s.Password(ctx, "192.0.2.50", "admin", guardPassword, ""); !errors.As(err, &locked) {
		t.Fatalf("distributed guessing must lock the account: %v", err)
	}
	signIn("locked account, known browser", "192.0.2.50", first.DeviceToken)
	devices("after the lock", 1)
	other := signIn("new browser", "192.0.2.51", "")
	if other.DeviceToken == "" {
		t.Fatal("a new browser was not remembered")
	}
	devices("after a new browser", 2)
	s.enableTOTP(t, s.mustSession(t, other.Session.Token, "192.0.2.51"), "192.0.2.51")
	devices("after enabling TOTP", 0)
	step, err = s.Password(ctx, "198.51.100.1", "admin", guardPassword, first.DeviceToken)
	if want := map[bool]string{false: StepTOTP, true: StepNone}[insecure]; err != nil || step.Next != want {
		t.Fatalf("a browser remembered without TOTP skipped the code: %+v %v", step, err)
	}
}

func TestSudoPasswordFeedsAccountLock(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	tok, err := s.IssueSetupToken(ctx)
	if err != nil {
		t.Fatal(err)
	}
	step, err := s.Setup(ctx, "198.51.100.1", tok, "admin", guardPassword)
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.TOTP(ctx, "198.51.100.1", "ua", step.Challenge, "-", false)
	if err != nil {
		t.Fatal(err)
	}
	sess := s.mustSession(t, first.Session.Token, "198.51.100.1")
	for i := range accountFreeFailures {
		if _, err := s.SudoPassword(ctx, sess, "203.0.113."+strconv.Itoa(i+1), "wrong password here"); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("guess %d: %v", i, err)
		}
	}
	var locked *LockedError
	if _, err := s.SudoPassword(ctx, sess, "192.0.2.60", guardPassword); !errors.As(err, &locked) {
		t.Fatalf("sudo guesses from many addresses must lock sudo: %v", err)
	}
	if _, err := s.Password(ctx, "192.0.2.61", "admin", guardPassword, ""); !errors.As(err, &locked) {
		t.Fatalf("sudo guesses must lock the account: %v", err)
	}
	if _, err := s.Password(ctx, "192.0.2.61", "admin", guardPassword, first.DeviceToken); err != nil {
		t.Fatalf("remembered browser: %v", err)
	}
}

func TestAnonymousAccountLockKeepsSudo(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	tok, err := s.IssueSetupToken(ctx)
	if err != nil {
		t.Fatal(err)
	}
	step, err := s.Setup(ctx, "198.51.100.1", tok, "admin", guardPassword)
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.TOTP(ctx, "198.51.100.1", "ua", step.Challenge, "-", false)
	if err != nil {
		t.Fatal(err)
	}
	sess := s.mustSession(t, first.Session.Token, "198.51.100.1")
	var locked *LockedError
	lockAccount := func() {
		t.Helper()
		for i := range accountFreeFailures {
			if _, err := s.Password(ctx, "203.0.113."+strconv.Itoa(i+1), "admin", "wrong password here", ""); !errors.Is(err, ErrInvalidCredentials) && !errors.As(err, &locked) {
				t.Fatalf("anonymous guess %d: %v", i, err)
			}
		}
		if _, err := s.Password(ctx, "192.0.2.70", "admin", guardPassword, ""); !errors.As(err, &locked) {
			t.Fatalf("anonymous guesses must lock the account: %v", err)
		}
	}
	lockAccount()
	if _, err := s.SudoPassword(ctx, sess, "198.51.100.1", guardPassword); err != nil {
		t.Fatalf("an anonymous account lock blocked sudo of a signed-in session: %v", err)
	}
	if _, err := s.Password(ctx, "192.0.2.71", "admin", guardPassword, ""); !errors.As(err, &locked) {
		t.Fatalf("sudo lifted the account lock: %v", err)
	}
	step, err = s.Password(ctx, "192.0.2.72", "admin", guardPassword, first.DeviceToken)
	if err != nil {
		t.Fatalf("remembered browser during the lock: %v", err)
	}
	second, err := s.TOTP(ctx, "192.0.2.72", "ua", step.Challenge, "-", false)
	if err != nil {
		t.Fatal(err)
	}
	other := s.mustSession(t, second.Session.Token, "192.0.2.72")
	lockAccount()
	for i := range accountFreeFailures {
		if _, err := s.SudoPassword(ctx, sess, "198.18.0."+strconv.Itoa(i+1), "wrong password here"); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("sudo guess %d: %v", i, err)
		}
	}
	if _, err := s.SudoPassword(ctx, sess, "192.0.2.73", guardPassword); !errors.As(err, &locked) {
		t.Fatalf("sudo guesses from many addresses must lock sudo of that session: %v", err)
	}
	if _, err := s.SudoPassword(ctx, other, "192.0.2.72", guardPassword); err != nil {
		t.Fatalf("guesses in one session locked sudo of another: %v", err)
	}
	if err := s.ChangePassword(ctx, sess, "192.0.2.74", guardPassword, "another long password", false); !errors.As(err, &locked) {
		t.Fatalf("a session that guessed its way into a sudo lock changed the password: %v", err)
	}
	third := s.mustSession(t, s.mustTrustedLogin(t, first.DeviceToken, "192.0.2.75"), "192.0.2.75")
	for i := range accountFreeFailures {
		if err := s.ChangePassword(ctx, third, "198.18.1."+strconv.Itoa(i+1), "wrong password here", "another long password", false); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("password change guess %d: %v", i, err)
		}
	}
	if err := s.ChangePassword(ctx, third, "192.0.2.76", guardPassword, "another long password", false); !errors.As(err, &locked) {
		t.Fatalf("current password guesses from many addresses must lock that session: %v", err)
	}
	if err := s.ChangePassword(ctx, other, "192.0.2.72", guardPassword, "another long password", false); err != nil {
		t.Fatalf("an anonymous account lock or another session's guesses blocked the password change: %v", err)
	}
}

func (s *Service) mustTrustedLogin(t *testing.T, device, ip string) string {
	t.Helper()
	step, err := s.Password(t.Context(), ip, "admin", guardPassword, device)
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.TOTP(t.Context(), ip, "ua", step.Challenge, "-", false)
	if err != nil {
		t.Fatal(err)
	}
	return res.Session.Token
}

func TestResetsReportLiveAccess(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	tok, err := s.IssueSetupToken(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Setup(ctx, "198.51.100.1", tok, "admin", guardPassword); err != nil {
		t.Fatal(err)
	}
	live := func(step string, wantTokens, wantGrants int) {
		t.Helper()
		tokens, grants, err := s.LiveAccess(ctx)
		if err != nil || tokens != wantTokens || grants != wantGrants {
			t.Fatalf("%s: %d tokens, %d grants (%v), want %d and %d", step, tokens, grants, err, wantTokens, wantGrants)
		}
	}
	live("fresh", 0, 0)
	if _, _, err := s.CreateToken(ctx, TokenSpec{Name: "ci", Scopes: []string{"sites:read"}}); err != nil {
		t.Fatal(err)
	}
	soon := time.Now().Add(time.Hour)
	if _, _, err := s.CreateToken(ctx, TokenSpec{Name: "short", Scopes: []string{"sites:read"}, ExpiresAt: &soon}); err != nil {
		t.Fatal(err)
	}
	now := store.Now()
	if err := s.st.Q.CreateOAuthClient(ctx, db.CreateOAuthClientParams{ID: "c1", Name: "x", RedirectUris: `["https://a.test/cb"]`, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	for i, exp := range []time.Time{now.Add(time.Hour), now.Add(-time.Hour)} {
		if err := s.st.Q.CreateOAuthGrant(ctx, db.CreateOAuthGrantParams{ID: "g" + strconv.Itoa(i), ClientID: "c1", Actor: "admin", Scopes: "*:read", RefreshHash: "h" + strconv.Itoa(i), CreatedAt: now, RefreshedAt: now, ExpiresAt: exp}); err != nil {
			t.Fatal(err)
		}
	}
	live("two tokens, one live grant", 2, 1)
	if _, err := s.st.DB.ExecContext(ctx, "UPDATE api_tokens SET expires_at = ? WHERE name = 'short'", now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	live("one token expired", 1, 1)
	if _, _, err := s.ResetPassword(ctx); err != nil {
		t.Fatal(err)
	}
	live("after reset-password", 1, 1)
	if err := s.ResetSecondFactors(ctx); err != nil {
		t.Fatal(err)
	}
	live("after reset-2fa", 1, 1)
}

func TestOpenStreamsFollowTokenEdits(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	raw, tok, err := s.CreateToken(ctx, TokenSpec{Name: "ci", Scopes: []string{"jobs:read", "events:read", "sites:read"}})
	if err != nil {
		t.Fatal(err)
	}
	ip := netip.MustParseAddr("198.51.100.7")
	p, err := s.TokenPrincipal(ctx, raw, ip)
	if err != nil {
		t.Fatal(err)
	}
	step := func(name string, spec TokenSpec, want bool) {
		t.Helper()
		if _, err := s.UpdateToken(ctx, tok.ID, spec); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := s.TokenActive(ctx, p); got != want {
			t.Fatalf("%s: stream of the token active %v, want %v", name, got, want)
		}
	}
	step("same scopes in another order", TokenSpec{Name: "ci", Scopes: []string{"sites:read", "events:read", "jobs:read"}}, true)
	step("address range that still holds it", TokenSpec{Name: "ci", Scopes: []string{"sites:read", "events:read", "jobs:read"}, AllowedCIDRs: []string{"198.51.100.0/24"}}, true)
	step("address range without it", TokenSpec{Name: "ci", Scopes: []string{"sites:read", "events:read", "jobs:read"}, AllowedCIDRs: []string{"203.0.113.0/24"}}, false)
	step("range lifted again", TokenSpec{Name: "ci", Scopes: []string{"sites:read", "events:read", "jobs:read"}}, true)
	step("an area dropped", TokenSpec{Name: "ci", Scopes: []string{"events:read", "jobs:read"}}, false)
	step("scopes widened", TokenSpec{Name: "ci", Scopes: []string{"events:read", "jobs:read", "sites:read", "files:read"}}, false)
}
