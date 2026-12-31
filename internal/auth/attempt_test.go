package auth

import (
	"context"
	"encoding/base64"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
)

func TestLimiterBeginCountsInflight(t *testing.T) {
	l := newLimiter(3, time.Hour)
	var dones []func(bool)
	for i := range 3 {
		done, d := l.Begin("k")
		if d != nil {
			t.Fatalf("attempt %d refused", i)
		}
		dones = append(dones, done)
	}
	if _, d := l.Begin("k"); d == nil || !d.Busy {
		t.Fatal("a fourth concurrent attempt passed a limit of 3, or was not marked busy")
	}
	dones[0](false)
	done, d := l.Begin("k")
	if d != nil {
		t.Fatal("a finished attempt did not free its slot")
	}
	done(true)
	dones[1](true)
	dones[2](true)
	dones[2](true)
	if d := l.Blocked("k"); d == 0 {
		t.Fatal("three failures must lock")
	}
	l.mu.Lock()
	st := l.state["k"]
	if st.failures != 3 || st.inflight != 0 {
		t.Fatalf("failures %d inflight %d", st.failures, st.inflight)
	}
	st.lockedUntil = time.Time{}
	l.mu.Unlock()
	first, d := l.Begin("k")
	if d != nil {
		t.Fatal("an expired lock must allow one attempt")
	}
	if _, d := l.Begin("k"); d == nil {
		t.Fatal("after a lock only one attempt may run at a time")
	}
	l.Reset("k")
	l.mu.Lock()
	if st := l.state["k"]; st == nil || st.inflight != 1 || st.failures != 0 {
		t.Fatalf("reset during an attempt must keep its slot: %+v", st)
	}
	l.mu.Unlock()
	first(false)
	l.Reset("k")
	if done, d := l.Begin("k"); d != nil {
		t.Fatal("reset must clear the counters")
	} else {
		done(false)
	}
}

func TestConcurrentPasswordGuessesStayUnderTheLimit(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	setupAdmin(t, s)
	const n = 30
	var wg sync.WaitGroup
	var mu sync.Mutex
	verified := 0
	for range n {
		wg.Go(func() {
			_, err := s.Password(ctx, "203.0.113.9", "admin", "wrong password here", "")
			if errors.Is(err, ErrInvalidCredentials) {
				mu.Lock()
				verified++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if verified > limiterFreeFailures {
		t.Fatalf("%d concurrent guesses were checked, limit %d", verified, limiterFreeFailures)
	}
	if failures(s, "203.0.113.9") != verified {
		t.Fatalf("failures %d, verified %d", failures(s, "203.0.113.9"), verified)
	}
}

func TestTOTPGuessesFromManyAddressesLockTheAccount(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	secret, res := setupAdmin(t, s)
	guesses := 0
	for i := 1; guesses < accountFreeFailures; i++ {
		ip := "203.0.113." + strconv.Itoa(i)
		step, err := s.Password(ctx, ip, "admin", guardPassword, "")
		if err != nil {
			t.Fatalf("password from %s: %v", ip, err)
		}
		for range limiterFreeFailures - 1 {
			if _, err := s.TOTP(ctx, ip, "ua", step.Challenge, "000000", false); !errors.Is(err, ErrInvalidCode) {
				t.Fatalf("guess %d from %s: %v", guesses, ip, err)
			}
			if guesses++; guesses == accountFreeFailures {
				break
			}
		}
	}
	var locked *LockedError
	if _, err := s.Password(ctx, "192.0.2.70", "admin", guardPassword, ""); !errors.As(err, &locked) {
		t.Fatalf("TOTP guesses must lock the account: %v", err)
	}
	step, err := s.Password(ctx, "192.0.2.71", "admin", guardPassword, res.DeviceToken)
	if err != nil || step.Next != StepNone {
		t.Fatalf("a trusted browser must still sign in: %+v %v", step, err)
	}
	if _, err := s.TOTP(ctx, "192.0.2.71", "ua", step.Challenge, codeAt(t, secret, time.Now()), false); err != nil {
		t.Fatalf("trusted browser login: %v", err)
	}
}

func TestChangePasswordFeedsAccountLock(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	_, res := setupAdmin(t, s)
	sess := res.Session.Session.ID
	for i := range accountFreeFailures {
		if err := s.ChangePassword(ctx, sess, "203.0.113."+strconv.Itoa(i+1), "wrong password here", "another long password", true); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("guess %d: %v", i, err)
		}
	}
	var locked *LockedError
	if _, err := s.Password(ctx, "192.0.2.81", "admin", guardPassword, ""); !errors.As(err, &locked) {
		t.Fatalf("password change guesses from many addresses must lock the account: %v", err)
	}
	if err := s.ChangePassword(ctx, sess, "192.0.2.80", guardPassword, "another long password", false); !errors.As(err, &locked) {
		t.Fatalf("the session that made the guesses changed the password: %v", err)
	}
	owner := s.mustSession(t, s.mustTrustedLogin(t, res.DeviceToken, "192.0.2.82"), "192.0.2.82")
	if err := s.ChangePassword(ctx, owner, "192.0.2.82", guardPassword, "another long password", false); err != nil {
		t.Fatalf("the owner must still change the password during a lock: %v", err)
	}
}

func TestPendingChallengeDiesWithItsCredentials(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	_, res := setupAdmin(t, s)
	const ip = "192.0.2.90"
	trusted := func(label string) *LoginStep {
		t.Helper()
		step, err := s.Password(ctx, ip, "admin", guardPassword, res.DeviceToken)
		if err != nil || step.Next != StepNone {
			t.Fatalf("%s: %+v %v", label, step, err)
		}
		return step
	}
	finish := func(label string, step *LoginStep, want error) {
		t.Helper()
		if _, err := s.TOTP(ctx, ip, "ua", step.Challenge, "-", false); !errors.Is(err, want) {
			t.Fatalf("%s: %v, want %v", label, err, want)
		}
	}
	finish("untouched trusted browser", trusted("first"), nil)

	step := trusted("before forget")
	devices, err := s.ListTrustedDevices(ctx)
	if err != nil || len(devices) != 1 {
		t.Fatalf("devices %d %v", len(devices), err)
	}
	if err := s.ForgetTrustedDevice(ctx, devices[0].ID); err != nil {
		t.Fatal(err)
	}
	finish("browser forgotten during the challenge", step, ErrInvalidChallenge)
	finish("dropped challenge stays dead", step, ErrInvalidChallenge)

	step, err = s.Password(ctx, ip, "admin", guardPassword, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ResetPassword(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TOTP(ctx, ip, "ua", step.Challenge, "000000", false); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("password reset during the challenge: %v", err)
	}
	if _, err := s.Recovery(ctx, ip, "ua", step.Challenge, "x"); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("recovery after reset: %v", err)
	}
}

func TestPasswordOnlyChallengeDiesWithPasswordChange(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	tok, err := s.IssueSetupToken(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Setup(ctx, "198.51.100.1", tok, "admin", guardPassword); err != nil {
		t.Fatal(err)
	}
	step, err := s.Password(ctx, "192.0.2.91", "admin", guardPassword, "")
	if err != nil || step.Next != StepNone {
		t.Fatalf("%+v %v", step, err)
	}
	other, err := s.Password(ctx, "192.0.2.92", "admin", guardPassword, "")
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.TOTP(ctx, "192.0.2.92", "ua", other.Challenge, "-", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ChangePassword(ctx, first.Session.Session.ID, "192.0.2.92", guardPassword, "another long password", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TOTP(ctx, "192.0.2.91", "ua", step.Challenge, "-", false); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("password-only challenge survived a password change: %v", err)
	}
	if _, err := s.Setup(ctx, "192.0.2.93", "bogus", "admin", guardPassword); !errors.Is(err, ErrAlreadySetUp) {
		t.Fatalf("setup after install: %v", err)
	}
	if failures(s, "192.0.2.93") != 0 {
		t.Fatal("setup after install must not count as a bad token")
	}
}

func TestPasskeySudoCountsButIgnoresTheAccountLock(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	_, res := setupAdmin(t, s)
	s.SetPasskeyOrigins(func(context.Context) []string { return []string{"https://panel.example.com"} })
	sess := res.Session.Session.ID
	finish := func(ip string) error {
		id := s.newChallenge(&challenge{kind: kindPasskeySudo, ip: ip, sessionID: sess, webauthn: &webauthn.SessionData{
			Challenge: base64.RawURLEncoding.EncodeToString([]byte("challenge-bytes-0123456789")), UserID: []byte("user"),
		}})
		_, err := s.FinishPasskeySudo(ctx, sess, ip, id, assertionWith(t, "https://panel.example.com"))
		return err
	}
	for i := range accountFreeFailures {
		if err := finish("203.0.113." + strconv.Itoa(i+1)); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("attempt %d: %v", i, err)
		}
	}
	var locked *LockedError
	if _, err := s.Password(ctx, "192.0.2.96", "admin", guardPassword, ""); !errors.As(err, &locked) {
		t.Fatalf("passkey sudo failures must count on the account: %v", err)
	}
	if err := finish("192.0.2.95"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("passkey sudo must stay open during an account lock: %v", err)
	}
}

func TestTOTPTurnedOnDuringAPasswordOnlyChallenge(t *testing.T) {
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
	pending := make([]*LoginStep, 0, accountFreeFailures)
	for i := range accountFreeFailures / (limiterFreeFailures - 1) {
		p, err := s.Password(ctx, "203.0.113."+strconv.Itoa(i+1), "admin", guardPassword, "")
		if err != nil || p.Next != StepNone {
			t.Fatalf("password-only step: %+v %v", p, err)
		}
		pending = append(pending, p)
	}
	enabledTOTP(t, s, step)
	for i, p := range pending {
		ip := "203.0.113." + strconv.Itoa(i+1)
		for range limiterFreeFailures - 1 {
			if _, err := s.TOTP(ctx, ip, "ua", p.Challenge, "000000", false); !errors.Is(err, ErrInvalidCode) {
				t.Fatalf("guess from %s: %v", ip, err)
			}
		}
	}
	var locked *LockedError
	if _, err := s.Password(ctx, "192.0.2.97", "admin", guardPassword, ""); !errors.As(err, &locked) {
		t.Fatalf("TOTP guesses on old password-only challenges must count on the account: %v", err)
	}
}

func TestRecoveryCountsOnTheAccount(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	setupAdmin(t, s)
	guesses := 0
	for i := 1; guesses < accountFreeFailures; i++ {
		ip := "203.0.113." + strconv.Itoa(i)
		step, err := s.Password(ctx, ip, "admin", guardPassword, "")
		if err != nil {
			t.Fatalf("password from %s: %v", ip, err)
		}
		for range limiterFreeFailures - 1 {
			if _, err := s.Recovery(ctx, ip, "ua", step.Challenge, "aaaa-bbbb-cccc"); !errors.Is(err, ErrInvalidCode) {
				t.Fatalf("recovery guess from %s: %v", ip, err)
			}
			if guesses++; guesses == accountFreeFailures {
				break
			}
		}
	}
	var locked *LockedError
	if _, err := s.Password(ctx, "192.0.2.98", "admin", guardPassword, ""); !errors.As(err, &locked) {
		t.Fatalf("recovery guesses must count on the account: %v", err)
	}
}

func TestTOTPChallengeAfterASecondFactorReset(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	setupAdmin(t, s)
	const ip = "192.0.2.99"
	step, err := s.Password(ctx, ip, "admin", guardPassword, "")
	if err != nil || step.Next != StepTOTP {
		t.Fatalf("%+v %v", step, err)
	}
	if err := s.ResetSecondFactors(ctx); err != nil {
		t.Fatal(err)
	}
	for i := range limiterFreeFailures + 1 {
		if _, err := s.TOTP(ctx, ip, "ua", step.Challenge, "000000", false); !errors.Is(err, ErrInvalidChallenge) {
			t.Fatalf("try %d on a challenge from before the reset: %v", i, err)
		}
	}
	if n := failures(s, ip); n != 0 {
		t.Fatalf("a stale challenge counted %d failures", n)
	}
	if step, err = s.Password(ctx, ip, "admin", guardPassword, ""); err != nil || step.Next != StepNone {
		t.Fatalf("password-only sign-in after the reset: %+v %v", step, err)
	}
	if _, err := s.TOTP(ctx, ip, "ua", step.Challenge, "-", false); err != nil {
		t.Fatal(err)
	}
}

func TestDoubleSubmittedCodeCountsNothing(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	setupAdmin(t, s)
	const ip = "192.0.2.100"
	step, err := s.Password(ctx, ip, "admin", guardPassword, "")
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.getChallenge(step.Challenge, ip, kindTOTP)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.completeLogin(ctx, c, ip, "ua"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.totp(ctx, ip, "ua", step.Challenge, "000000"); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("second submit: %v", err)
	}
	if s.failChallenge(c) {
		t.Fatal("a completed challenge accepted a failure")
	}
	if n := failures(s, ip); n != 0 {
		t.Fatalf("failures after a successful sign-in: %d", n)
	}
}

func TestPasskeyFinishWhileBusyKeepsTheChallenge(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	_, res := setupAdmin(t, s)
	s.SetPasskeyOrigins(func(context.Context) []string { return []string{"https://panel.example.com"} })
	const ip = "192.0.2.101"
	sd := &webauthn.SessionData{Challenge: base64.RawURLEncoding.EncodeToString([]byte("challenge-bytes-0123456789")), UserID: []byte("user")}
	login := s.newChallenge(&challenge{kind: kindPasskeyLogin, ip: ip, webauthn: sd})
	sudo := s.newChallenge(&challenge{kind: kindPasskeySudo, ip: ip, sessionID: res.Session.Session.ID, webauthn: sd})
	var held []func(bool)
	for {
		done, locked := s.limiter.Begin(ip)
		if locked != nil {
			break
		}
		held = append(held, done)
	}
	var locked *LockedError
	if _, err := s.FinishPasskeyLogin(ctx, ip, "ua", login, assertionWith(t, "https://panel.example.com")); !errors.As(err, &locked) || !locked.Busy {
		t.Fatalf("busy passkey login: %v", err)
	}
	if _, err := s.FinishPasskeySudo(ctx, res.Session.Session.ID, ip, sudo, []byte("garbage")); !errors.As(err, &locked) {
		t.Fatalf("busy passkey sudo: %v", err)
	}
	for _, done := range held {
		done(false)
	}
	if _, err := s.FinishPasskeyLogin(ctx, ip, "ua", login, assertionWith(t, "https://panel.example.com")); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("passkey login after busy must still reach validation: %v", err)
	}
	before := failures(s, ip)
	if _, err := s.FinishPasskeySudo(ctx, res.Session.Session.ID, ip, sudo, []byte("garbage")); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("passkey sudo after busy: %v", err)
	}
	if failures(s, ip) != before+1 {
		t.Fatal("a malformed passkey sudo answer must count")
	}
}

func TestCompleteLoginClaimsAndRechecksTheChallenge(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	_, res := setupAdmin(t, s)
	const ip = "192.0.2.110"
	sessions := func() int {
		list, err := s.st.Q.ListSessions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	challengeFor := func() *challenge {
		t.Helper()
		step, err := s.Password(ctx, ip, "admin", guardPassword, res.DeviceToken)
		if err != nil {
			t.Fatal(err)
		}
		c, err := s.getChallenge(step.Challenge, ip, kindTOTP)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	before := sessions()
	c := challengeFor()
	if _, err := s.completeLogin(ctx, c, ip, "ua"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.completeLogin(ctx, c, ip, "ua"); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("a challenge completed twice: %v", err)
	}
	if got := sessions(); got != before+1 {
		t.Fatalf("sessions %d, want %d", got, before+1)
	}

	c = challengeFor()
	for range maxChallengesPerIP {
		s.newChallenge(&challenge{kind: kindPasskeyLogin, ip: ip})
	}
	if _, err := s.completeLogin(ctx, c, ip, "ua"); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("an evicted challenge completed: %v", err)
	}

	c = challengeFor()
	if err := s.ChangePassword(ctx, res.Session.Session.ID, ip, guardPassword, "another long password", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.completeLogin(ctx, c, ip, "ua"); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("a challenge checked before a password change completed after it: %v", err)
	}
}

func TestPasswordOnlyKnownBrowserForgottenDuringTheChallenge(t *testing.T) {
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
	if err != nil || first.DeviceToken == "" {
		t.Fatalf("password-only sign-in must remember the browser: %+v %v", first, err)
	}
	step, err = s.Password(ctx, "198.51.100.1", "admin", guardPassword, first.DeviceToken)
	if err != nil {
		t.Fatal(err)
	}
	devices, err := s.ListTrustedDevices(ctx)
	if err != nil || len(devices) != 1 {
		t.Fatalf("devices %d %v", len(devices), err)
	}
	if err := s.ForgetTrustedDevice(ctx, devices[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TOTP(ctx, "198.51.100.1", "ua", step.Challenge, "-", false); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("a forgotten browser finished a password-only sign-in as known: %v", err)
	}
}

func TestResetPasswordEndsSessionsAndTrustedDevices(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	_, res := setupAdmin(t, s)
	if devices, err := s.ListTrustedDevices(ctx); err != nil || len(devices) != 1 {
		t.Fatalf("devices before the reset: %d %v", len(devices), err)
	}
	if _, err := s.SessionPrincipal(ctx, res.Session.Token, anySecret, "198.51.100.1"); err != nil {
		t.Fatalf("session before the reset: %v", err)
	}
	user, pw, err := s.ResetPassword(ctx)
	if err != nil || user != "admin" {
		t.Fatalf("reset: %q %v", user, err)
	}
	if devices, err := s.ListTrustedDevices(ctx); err != nil || len(devices) != 0 {
		t.Fatalf("trusted browsers survive a password reset: %d %v", len(devices), err)
	}
	if _, err := s.SessionPrincipal(ctx, res.Session.Token, anySecret, "198.51.100.1"); err == nil {
		t.Fatal("a session survives a password reset")
	}
	if _, err := s.Password(ctx, "192.0.2.95", "admin", guardPassword, ""); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("old password after the reset: %v", err)
	}
	if _, err := s.Password(ctx, "192.0.2.96", "admin", pw, ""); err != nil {
		t.Fatalf("new password: %v", err)
	}
}
