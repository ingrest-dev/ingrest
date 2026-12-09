package auth

import (
	"cmp"
	"context"
	"crypto/subtle"
	"errors"
	"sync"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	StepTOTP    = "totp"
	StepPasskey = "passkey"
	StepNone    = "none"
)

var dummyHash = sync.OnceValue(func() string {
	h, _ := HashPassword("ingrest-dummy-password")
	return h
})

type LoginStep struct {
	Challenge string
	Next      string
}

type LoginResult struct {
	Session       *NewSession
	DeviceToken   string
	TrustedDevice string
	PasswordOnly  bool
	KnownDevice   bool
}

type attemptMode int

const (
	ipOnly attemptMode = iota
	countAccount
	enforceAccount
)

func (s *Service) attempt(ip string, mode attemptMode) (func(failed bool), error) {
	if s.rateExempt(ip) {
		if d := s.account.Blocked(accountKey); mode == enforceAccount && d > 0 {
			return nil, &LockedError{RetryAfter: d}
		}
		return func(bool) {}, nil
	}
	ipDone, locked := s.limiter.Begin(ip)
	if locked != nil {
		return nil, locked
	}
	var accDone func(failed bool)
	switch mode {
	case ipOnly:
		accDone = func(bool) {}
	case countAccount:
		accDone = func(failed bool) {
			if failed {
				s.account.Fail(accountKey)
			}
		}
	case enforceAccount:
		if accDone, locked = s.account.Begin(accountKey); locked != nil {
			ipDone(false)
			return nil, locked
		}
	}
	return func(failed bool) {
		ipDone(failed)
		accDone(failed)
	}, nil
}

func (s *Service) sudoAttempt(ip, sessionID string) (func(failed bool), error) {
	if s.rateExempt(ip) {
		if d := s.account.Blocked("sudo|" + sessionID); d > 0 {
			return nil, &LockedError{RetryAfter: d}
		}
		return func(bool) {}, nil
	}
	done, err := s.attempt(ip, countAccount)
	if err != nil {
		return nil, err
	}
	sessDone, locked := s.account.Begin("sudo|" + sessionID)
	if locked != nil {
		done(false)
		return nil, locked
	}
	return func(failed bool) {
		sessDone(failed)
		done(failed)
	}, nil
}

func (s *Service) ipBlocked(ip string) error {
	if d := s.limiter.Blocked(ip); d > 0 {
		return &LockedError{RetryAfter: d}
	}
	return nil
}

func (s *Service) Password(ctx context.Context, ip, username, password, device string) (*LoginStep, error) {
	if err := s.ipBlocked(ip); err != nil {
		return nil, err
	}
	dev, known := s.deviceRow(ctx, device)
	mode := enforceAccount
	if known {
		mode = countAccount
	}
	done, err := s.attempt(ip, mode)
	if err != nil {
		return nil, err
	}
	failed := false
	defer func() { done(failed) }()
	admin, err := s.st.Q.GetAdmin(ctx)
	if err != nil && !errors.Is(notFound(err), ErrNotFound) {
		return nil, err
	}
	hash := admin.PasswordHash
	if hash == "" {
		hash = dummyHash()
	}
	pwOK, err := VerifyPassword(hash, password)
	if err != nil {
		return nil, err
	}
	userOK := subtle.ConstantTimeCompare([]byte(admin.Username), []byte(username)) == 1
	if !pwOK || !userOK || admin.ID == "" {
		failed = true
		return nil, ErrInvalidCredentials
	}
	if !admin.TotpEnabled {
		required, err := s.passkeyRequired(ctx, s.st.Q)
		if err != nil {
			return nil, err
		}
		if required {
			s.newChallenge(&challenge{kind: kindPasswordPassed, ip: ip})
			return &LoginStep{Next: StepPasskey}, nil
		}
	}
	trusted := known && s.touchDevice(ctx, dev.ID, ip)
	if !admin.TotpEnabled {
		knownID := ""
		if trusted {
			knownID = dev.ID
		}
		return s.passwordOnlyStep(ip, admin.PasswordHash, knownID), nil
	}
	if trusted {
		id := s.newChallenge(&challenge{kind: kindTOTP, ip: ip, pwHash: admin.PasswordHash, deviceID: dev.ID})
		return &LoginStep{Challenge: id, Next: StepNone}, nil
	}
	id := s.newChallenge(&challenge{kind: kindTOTP, ip: ip, pwHash: admin.PasswordHash})
	if s.cfg.Dev.InsecureSkip2FA {
		return &LoginStep{Challenge: id, Next: StepNone}, nil
	}
	return &LoginStep{Challenge: id, Next: StepTOTP}, nil
}

func (s *Service) passwordOnlyStep(ip, pwHash, knownID string) *LoginStep {
	return &LoginStep{Challenge: s.newChallenge(&challenge{kind: kindTOTP, ip: ip, pwHash: pwHash, password: true, knownID: knownID}), Next: StepNone}
}

func (s *Service) TOTP(ctx context.Context, ip, userAgent, challengeID, code string, remember bool) (*LoginResult, error) {
	res, err := s.totp(ctx, ip, userAgent, challengeID, code)
	if err != nil || res.TrustedDevice != "" || res.KnownDevice || !remember && !res.PasswordOnly {
		return res, err
	}
	if res.DeviceToken, err = s.rememberDevice(ctx, ip, userAgent); err != nil {
		return nil, err
	}
	return res, nil
}

func (s *Service) totp(ctx context.Context, ip, userAgent, challengeID, code string) (*LoginResult, error) {
	if err := s.ipBlocked(ip); err != nil {
		return nil, err
	}
	c, err := s.getChallenge(challengeID, ip, kindTOTP)
	if err != nil {
		return nil, err
	}
	admin, err := s.loginAdmin(ctx, s.st.Q, c)
	if err != nil {
		return nil, err
	}
	mode := enforceAccount
	if c.deviceID != "" || c.password && !admin.TotpEnabled || s.cfg.Dev.InsecureSkip2FA {
		mode = ipOnly
	}
	done, err := s.attempt(ip, mode)
	if err != nil {
		return nil, err
	}
	failed := false
	defer func() { done(failed) }()
	if c.deviceID != "" {
		res, err := s.completeLogin(ctx, c, ip, userAgent)
		if err != nil {
			return nil, err
		}
		res.TrustedDevice = c.deviceID
		return res, nil
	}
	if !admin.TotpEnabled && c.password {
		if required, err := s.passkeyRequired(ctx, s.st.Q); err != nil || required {
			s.dropChallenge(c)
			return nil, cmp.Or(err, ErrInvalidChallenge)
		}
		res, err := s.completeLogin(ctx, c, ip, userAgent)
		if err == nil {
			res.PasswordOnly, res.KnownDevice = true, c.knownID != ""
		}
		return res, err
	}
	if s.cfg.Dev.InsecureSkip2FA {
		return s.completeLogin(ctx, c, ip, userAgent)
	}
	ok, replay, err := s.checkAdminTOTP(ctx, admin, code)
	if err != nil {
		return nil, err
	}
	if !ok {
		failed = !replay
		if !s.failChallenge(c) {
			return nil, ErrInvalidChallenge
		}
		return nil, ErrInvalidCode
	}
	return s.completeLogin(ctx, c, ip, userAgent)
}

func (s *Service) loginAdmin(ctx context.Context, q *db.Queries, c *challenge) (db.Admin, error) {
	admin, err := q.GetAdmin(ctx)
	if err != nil {
		return db.Admin{}, err
	}
	stale := subtle.ConstantTimeCompare([]byte(admin.PasswordHash), []byte(c.pwHash)) != 1 ||
		!admin.TotpEnabled && !c.password && c.deviceID == ""
	for _, id := range []string{c.deviceID, c.knownID} {
		if stale || id == "" {
			continue
		}
		ok, err := deviceExists(ctx, q, id)
		if err != nil {
			return db.Admin{}, err
		}
		stale = !ok
	}
	if stale {
		s.dropChallenge(c)
		return db.Admin{}, ErrInvalidChallenge
	}
	return admin, nil
}

func (s *Service) Recovery(ctx context.Context, ip, userAgent, challengeID, code string) (*LoginResult, error) {
	if err := s.ipBlocked(ip); err != nil {
		return nil, err
	}
	c, err := s.getChallenge(challengeID, ip, kindTOTP)
	if err != nil {
		return nil, err
	}
	if _, err := s.loginAdmin(ctx, s.st.Q, c); err != nil {
		return nil, err
	}
	done, err := s.attempt(ip, countAccount)
	if err != nil {
		return nil, err
	}
	failed := false
	defer func() { done(failed) }()
	n, err := s.st.Q.UseRecoveryCode(ctx, db.UseRecoveryCodeParams{
		UsedAt:   store.NullTime(store.Now()),
		CodeHash: hashToken(normalizeRecoveryCode(code)),
	})
	if err != nil {
		return nil, err
	}
	if n != 1 {
		failed = true
		if !s.failChallenge(c) {
			return nil, ErrInvalidChallenge
		}
		return nil, ErrInvalidCode
	}
	return s.completeLogin(ctx, c, ip, userAgent)
}

func (s *Service) completeLogin(ctx context.Context, c *challenge, ip, userAgent string) (*LoginResult, error) {
	if c.kind == kindTOTP && !s.dropChallenge(c) {
		return nil, ErrInvalidChallenge
	}
	var sess *NewSession
	err := s.st.Tx(ctx, func(q *db.Queries) error {
		if c.kind == kindTOTP {
			if _, err := s.loginAdmin(ctx, q, c); err != nil {
				return err
			}
		}
		var err error
		sess, err = s.createSession(ctx, q, ip, userAgent)
		return err
	})
	if err != nil {
		return nil, err
	}
	if !s.rateExempt(ip) {
		s.limiter.Reset(ip)
		s.account.Reset(accountKey)
	}
	return &LoginResult{Session: sess}, nil
}
