package auth

import (
	"time"

	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/ingrest-dev/ingrest/internal/httpx"
	"github.com/ingrest-dev/ingrest/internal/randutil"
)

const (
	challengeTTL         = 5 * time.Minute
	challengeMaxAttempts = 5
	maxPendingChallenges = 1000
	maxChallengesPerIP   = 10
	maxAnonChallenges    = 200
	maxExemptChallenges  = 1000
)

type challengeKind int

const (
	kindTOTP challengeKind = iota + 1
	kindPasskeyLogin
	kindPasskeyRegister
	kindPasskeySudo
	kindReplaceTOTP
	kindPasswordPassed
)

type challenge struct {
	id         string
	kind       challengeKind
	ip         string
	expires    time.Time
	attempts   int
	totpSecret string
	sessionID  string
	deviceID   string
	pwHash     string
	password   bool
	knownID    string
	bound      bool
	exempt     bool
	webauthn   *webauthn.SessionData
}

func (s *Service) newChallenge(c *challenge) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for id, p := range s.pending {
		if now.After(p.expires) {
			delete(s.pending, id)
		}
	}
	c.exempt = s.rateExempt(c.ip)
	if c.exempt {
		s.dropOldest(maxExemptChallenges, func(p *challenge) bool { return p.exempt && p.ip == c.ip })
	} else {
		bucket := httpx.LimitKey(c.ip)
		s.dropOldest(maxChallengesPerIP, func(p *challenge) bool { return !p.exempt && httpx.LimitKey(p.ip) == bucket })
		if c.kind == kindPasskeyLogin && !c.bound {
			s.dropOldest(maxAnonChallenges, func(p *challenge) bool { return !p.exempt && p.kind == kindPasskeyLogin && !p.bound })
		}
		s.dropOldest(maxPendingChallenges, func(p *challenge) bool { return !p.exempt })
	}
	c.id = randutil.Token(24)
	c.expires = now.Add(challengeTTL)
	s.pending[c.id] = c
	return c.id
}

func (s *Service) dropOldest(limit int, match func(*challenge) bool) {
	for {
		var oldest *challenge
		n := 0
		for _, p := range s.pending {
			if !match(p) {
				continue
			}
			n++
			if oldest == nil || p.expires.Before(oldest.expires) {
				oldest = p
			}
		}
		if n < limit {
			return
		}
		delete(s.pending, oldest.id)
	}
}

func (s *Service) getChallenge(id, ip string, kinds ...challengeKind) (*challenge, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.pending[id]
	if !ok || time.Now().After(c.expires) || c.ip != ip {
		return nil, ErrInvalidChallenge
	}
	for _, k := range kinds {
		if c.kind == k {
			return c, nil
		}
	}
	return nil, ErrInvalidChallenge
}

func (s *Service) failChallenge(c *challenge) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending[c.id] != c {
		return false
	}
	c.attempts++
	if c.attempts >= challengeMaxAttempts {
		delete(s.pending, c.id)
	}
	return true
}

func (s *Service) dropChallenge(c *challenge) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending[c.id] != c {
		return false
	}
	delete(s.pending, c.id)
	return true
}

func (s *Service) passedPassword(ip string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for _, p := range s.pending {
		if p.kind == kindPasswordPassed && p.ip == ip && now.Before(p.expires) {
			return true
		}
	}
	return false
}
