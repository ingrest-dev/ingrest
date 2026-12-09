package auth

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/httpx"
)

func TestRateLimitExemptSkipsSignInLimits(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	s.cfg.Dev.RateLimitExempt = []string{"fd00::5"}
	setupAdmin(t, s)
	const exempt, neighbour, other = "fd00::5", "fd00::6", "203.0.113.9"
	neighbourLocked := false
	for i := range 3 * accountFreeFailures {
		if _, err := s.Password(ctx, exempt, "admin", "wrong password here", ""); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("step %d: exempt address: %v", i, err)
		}
		s.limiter.Fail("token|" + exempt)
		if d := s.limiter.Blocked("token|" + exempt); d != 0 {
			t.Fatalf("step %d: exempt token key blocked for %v", i, d)
		}
		var locked *LockedError
		_, err := s.Password(ctx, neighbour, "admin", "wrong password here", "")
		switch {
		case errors.As(err, &locked):
			neighbourLocked = true
		case neighbourLocked:
			t.Fatalf("step %d: the neighbour was let in again: %v", i, err)
		}
		if i >= limiterFreeFailures && !neighbourLocked {
			t.Fatalf("step %d: %s in the /64 of an exempt address is not limited", i, neighbour)
		}
	}
	for range limiterFreeFailures {
		s.limiter.Fail("token|" + other)
	}
	if s.limiter.Blocked("token|"+other) == 0 {
		t.Fatal("a token key outside the list is not limited")
	}
	if _, err := s.Password(ctx, "198.51.100.7", "admin", guardPassword, ""); err != nil {
		t.Fatalf("failures of an exempt address locked the account: %v", err)
	}
}

func TestRateLimitExemptSkipsSudoLimit(t *testing.T) {
	s := newTestService(t)
	s.cfg.Dev.RateLimitExempt = []string{"192.168.1.241"}
	for i := range 3 * accountFreeFailures {
		done, err := s.sudoAttempt("192.168.1.241", "sess")
		if err != nil {
			t.Fatalf("step %d: exempt address: %v", i, err)
		}
		done(true)
	}
	for i := range accountFreeFailures + 1 {
		done, err := s.sudoAttempt(fmt.Sprintf("203.0.113.%d", i+1), "sess")
		if err != nil {
			if i != accountFreeFailures {
				t.Fatalf("sudo key locked after %d failures, want %d: exempt failures were counted", i, accountFreeFailures)
			}
			return
		}
		done(true)
	}
	t.Fatal("sudo key never locked for addresses outside the list")
}

func TestRateLimitExemptKeepsOtherLocks(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	s.cfg.Dev.RateLimitExempt = []string{"fd00::5"}
	_, res := setupAdmin(t, s)
	var locked *LockedError
	for range limiterFreeFailures {
		_, _ = s.Password(ctx, "fd00::6", "admin", "wrong password here", "")
	}
	if _, err := s.Password(ctx, "fd00::6", "admin", guardPassword, ""); !errors.As(err, &locked) {
		t.Fatalf("neighbour not locked: %v", err)
	}
	s.mustTrustedLogin(t, res.DeviceToken, "fd00::5")
	if _, err := s.Password(ctx, "fd00::6", "admin", guardPassword, ""); !errors.As(err, &locked) {
		t.Fatalf("a sign-in of the exempt address unlocked its /64 neighbour: %v", err)
	}
	for i := 0; s.account.Blocked(accountKey) == 0; i++ {
		if i > 2*accountFreeFailures {
			t.Fatal("account never locked")
		}
		_, _ = s.Password(ctx, fmt.Sprintf("203.0.113.%d", i+1), "admin", "wrong password here", "")
	}
	if _, err := s.Password(ctx, "fd00::5", "admin", guardPassword, ""); !errors.As(err, &locked) {
		t.Fatalf("the exempt address passed an account lock set by others: %v", err)
	}
}

func TestRateLimitExemptChallengesUseTheirOwnPool(t *testing.T) {
	s := newTestService(t)
	s.cfg.Dev.RateLimitExempt = []string{"fd00::5", "fd00::7"}
	others := map[string]string{s.newChallenge(&challenge{kind: kindTOTP, ip: "fd00::7"}): "another exempt address"}
	for i := range maxChallengesPerIP {
		others[s.newChallenge(&challenge{kind: kindTOTP, ip: "fd00::6"})] = "fd00::6"
		others[s.newChallenge(&challenge{kind: kindPasskeyLogin, ip: fmt.Sprintf("203.0.113.%d", i+1)})] = "anon"
	}
	var mine []string
	check := func(step string) {
		t.Helper()
		s.mu.Lock()
		defer s.mu.Unlock()
		for id, who := range others {
			if s.pending[id] == nil {
				t.Fatalf("%s: a challenge of %s was dropped", step, who)
			}
		}
		held := 0
		for _, id := range mine {
			if s.pending[id] != nil {
				held++
			}
		}
		if want := min(len(mine), maxExemptChallenges); held != want {
			t.Fatalf("%s: exempt address holds %d challenges, want %d", step, held, want)
		}
	}
	for i := range maxExemptChallenges + 5 {
		kind := kindTOTP
		if i%2 == 1 {
			kind = kindPasskeyLogin
		}
		mine = append(mine, s.newChallenge(&challenge{kind: kind, ip: "fd00::5"}))
		if i%100 == 0 || i >= maxExemptChallenges {
			check(fmt.Sprintf("exempt challenge %d", i))
		}
	}
	s.newChallenge(&challenge{kind: kindTOTP, ip: "fd00::6"})
	s.mu.Lock()
	n := 0
	for _, p := range s.pending {
		if !p.exempt && httpx.LimitKey(p.ip) == httpx.LimitKey("fd00::6") {
			n++
		}
	}
	s.mu.Unlock()
	if n != maxChallengesPerIP {
		t.Fatalf("the /64 of fd00::6 holds %d challenges, want its own cap %d", n, maxChallengesPerIP)
	}
	for id, who := range others {
		if who != "anon" {
			delete(others, id)
		}
	}
	check("after the neighbour")
}
