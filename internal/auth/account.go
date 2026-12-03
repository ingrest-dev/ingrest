package auth

import (
	"context"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/ingrest-dev/ingrest/internal/randutil"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type Account struct {
	Username        string
	TOTPEnabled     bool
	Passkeys        int
	RecoveryCodes   int64
	PasskeysEnabled bool
	PasskeyDomain   string
	PasskeyOrigins  []string
	Timeouts        Timeouts
	Defaults        Timeouts
}

func (s *Service) Account(ctx context.Context) (*Account, error) {
	admin, err := s.st.Q.GetAdmin(ctx)
	if err != nil {
		return nil, notFound(err)
	}
	pks, err := s.st.Q.ListWebAuthnCredentials(ctx)
	if err != nil {
		return nil, err
	}
	codes, err := s.st.Q.CountUnusedRecoveryCodes(ctx)
	if err != nil {
		return nil, err
	}
	domain := s.PasskeyDomain(ctx)
	return &Account{
		Username:        admin.Username,
		TOTPEnabled:     admin.TotpEnabled,
		Passkeys:        len(pks),
		RecoveryCodes:   codes,
		PasskeysEnabled: domain != "",
		PasskeyDomain:   domain,
		PasskeyOrigins:  s.PasskeyOrigins(ctx),
		Timeouts:        s.Timeouts(ctx),
		Defaults:        s.configTimeouts(),
	}, nil
}

func (s *Service) SudoTOTP(ctx context.Context, sessionID, ip, code string) (time.Time, error) {
	done, err := s.sudoAttempt(ip, sessionID)
	if err != nil {
		return time.Time{}, err
	}
	failed := false
	defer func() { done(failed) }()
	admin, err := s.st.Q.GetAdmin(ctx)
	if err != nil {
		return time.Time{}, err
	}
	ok, replay, err := s.checkAdminTOTP(ctx, admin, code)
	if err != nil {
		return time.Time{}, err
	}
	if !ok {
		failed = !replay
		return time.Time{}, ErrInvalidCode
	}
	return s.grantSudo(ctx, sessionID)
}

func (s *Service) TOTPEnabled(ctx context.Context) (bool, error) {
	admin, err := s.st.Q.GetAdmin(ctx)
	if err != nil {
		return false, notFound(err)
	}
	return admin.TotpEnabled, nil
}

func (s *Service) SudoPassword(ctx context.Context, sessionID, ip, password string) (time.Time, error) {
	done, err := s.sudoAttempt(ip, sessionID)
	if err != nil {
		return time.Time{}, err
	}
	failed := false
	defer func() { done(failed) }()
	admin, err := s.st.Q.GetAdmin(ctx)
	if err != nil {
		return time.Time{}, err
	}
	if admin.TotpEnabled {
		return time.Time{}, ErrTOTPEnabled
	}
	required, err := s.passkeyRequired(ctx, s.st.Q)
	if err != nil {
		return time.Time{}, err
	}
	if required {
		return time.Time{}, ErrPasskeyRequired
	}
	ok, err := VerifyPassword(admin.PasswordHash, password)
	if err != nil {
		return time.Time{}, err
	}
	if !ok {
		failed = true
		return time.Time{}, ErrInvalidCredentials
	}
	return s.grantSudo(ctx, sessionID)
}

func (s *Service) BeginPasskeySudo(ctx context.Context, sessionID, ip string) (*protocol.CredentialAssertion, string, error) {
	wa := s.webAuthn(ctx)
	if wa == nil {
		return nil, "", ErrPasskeysDisabled
	}
	user, err := s.loadAdminUser(ctx)
	if err != nil {
		return nil, "", err
	}
	if len(user.creds) == 0 {
		return nil, "", ErrNotFound
	}
	assertion, sd, err := wa.BeginLogin(user, webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return nil, "", err
	}
	id := s.newChallenge(&challenge{kind: kindPasskeySudo, ip: ip, sessionID: sessionID, webauthn: sd})
	return assertion, id, nil
}

func (s *Service) FinishPasskeySudo(ctx context.Context, sessionID, ip, challengeID string, response []byte) (time.Time, error) {
	wa := s.webAuthn(ctx)
	if wa == nil {
		return time.Time{}, ErrPasskeysDisabled
	}
	done, err := s.attempt(ip, countAccount)
	if err != nil {
		return time.Time{}, err
	}
	failed := false
	defer func() { done(failed) }()
	c, err := s.getChallenge(challengeID, ip, kindPasskeySudo)
	if err != nil || c.sessionID != sessionID || !s.dropChallenge(c) {
		return time.Time{}, ErrInvalidChallenge
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(response)
	if err != nil {
		failed = true
		return time.Time{}, ErrInvalidCredentials
	}
	if err := checkOrigin(wa, parsed.Response.CollectedClientData.Origin); err != nil {
		return time.Time{}, err
	}
	user, err := s.loadAdminUser(ctx)
	if err != nil {
		return time.Time{}, err
	}
	cred, err := wa.ValidateLogin(user, *c.webauthn, parsed)
	if err != nil {
		failed = true
		return time.Time{}, ErrInvalidCredentials
	}
	if err := s.saveCredential(ctx, cred); err != nil {
		return time.Time{}, err
	}
	return s.grantSudo(ctx, sessionID)
}

func (s *Service) grantSudo(ctx context.Context, sessionID string) (time.Time, error) {
	until := store.Now().Add(s.Timeouts(ctx).Sudo)
	if err := s.st.Q.SetSessionSudo(ctx, db.SetSessionSudoParams{SudoUntil: store.NullTime(until), ID: sessionID}); err != nil {
		return time.Time{}, err
	}
	return until, nil
}

func (s *Service) ChangePassword(ctx context.Context, sessionID, ip, current, next string, revokeAPI bool) error {
	done, err := s.sudoAttempt(ip, sessionID)
	if err != nil {
		return err
	}
	failed := false
	defer func() { done(failed) }()
	admin, err := s.st.Q.GetAdmin(ctx)
	if err != nil {
		return err
	}
	ok, err := VerifyPassword(admin.PasswordHash, current)
	if err != nil {
		return err
	}
	if !ok {
		failed = true
		return ErrInvalidCredentials
	}
	hash, err := HashPassword(next)
	if err != nil {
		return err
	}
	return s.st.Tx(ctx, func(q *db.Queries) error {
		if err := q.UpdateAdminPassword(ctx, db.UpdateAdminPasswordParams{PasswordHash: hash, UpdatedAt: store.Now()}); err != nil {
			return err
		}
		if err := q.DeleteOtherSessions(ctx, sessionID); err != nil {
			return err
		}
		if err := q.DeleteAllTrustedDevices(ctx); err != nil {
			return err
		}
		if !revokeAPI {
			return nil
		}
		if err := q.DeleteAllOAuthGrants(ctx); err != nil {
			return err
		}
		return q.DeleteAllAPITokens(ctx)
	})
}

func (s *Service) ChangeUsername(ctx context.Context, username string) error {
	if err := ValidateUsername(username); err != nil {
		return err
	}
	return s.st.Q.UpdateAdminUsername(ctx, db.UpdateAdminUsernameParams{Username: username, UpdatedAt: store.Now()})
}

func (s *Service) BeginTOTPReplace(ctx context.Context, sessionID, ip string) (*TOTPEnrollment, string, error) {
	admin, err := s.st.Q.GetAdmin(ctx)
	if err != nil {
		return nil, "", err
	}
	key, err := newTOTPKey(admin.Username)
	if err != nil {
		return nil, "", err
	}
	id := s.newChallenge(&challenge{kind: kindReplaceTOTP, ip: ip, sessionID: sessionID, totpSecret: key.Secret()})
	return &TOTPEnrollment{Secret: key.Secret(), URI: key.URL()}, id, nil
}

func (s *Service) FinishTOTPReplace(ctx context.Context, sessionID, ip, challengeID, code string) ([]string, error) {
	c, err := s.getChallenge(challengeID, ip, kindReplaceTOTP)
	if err != nil || c.sessionID != sessionID {
		return nil, ErrInvalidChallenge
	}
	step, ok := matchTOTP(c.totpSecret, code, time.Now())
	if !ok {
		s.failChallenge(c)
		return nil, ErrInvalidCode
	}
	if !s.dropChallenge(c) {
		return nil, ErrInvalidChallenge
	}
	enc, err := s.box.Seal([]byte(c.totpSecret), totpContext)
	if err != nil {
		return nil, err
	}
	var codes []string
	err = s.st.Tx(ctx, func(q *db.Queries) error {
		admin, err := q.GetAdmin(ctx)
		if err != nil {
			return err
		}
		if err := q.SetAdminTOTP(ctx, db.SetAdminTOTPParams{TotpSecret: enc, TotpEnabled: true, UpdatedAt: store.Now()}); err != nil {
			return err
		}
		if _, err := q.AdvanceTOTPStep(ctx, step); err != nil {
			return err
		}
		if !admin.TotpEnabled {
			if codes, err = replaceRecoveryCodes(ctx, q); err != nil {
				return err
			}
		}
		return q.DeleteAllTrustedDevices(ctx)
	})
	return codes, err
}

func disableTOTP(ctx context.Context, q *db.Queries) error {
	if err := q.SetAdminTOTP(ctx, db.SetAdminTOTPParams{TotpSecret: nil, TotpEnabled: false, UpdatedAt: store.Now()}); err != nil {
		return err
	}
	if err := q.DeleteRecoveryCodes(ctx); err != nil {
		return err
	}
	return q.DeleteAllTrustedDevices(ctx)
}

func (s *Service) DisableTOTP(ctx context.Context) error {
	return s.st.Tx(ctx, func(q *db.Queries) error { return disableTOTP(ctx, q) })
}

func (s *Service) ResetSecondFactors(ctx context.Context) error {
	return s.st.Tx(ctx, func(q *db.Queries) error {
		if err := disableTOTP(ctx, q); err != nil {
			return err
		}
		if err := q.DeleteAllWebAuthnCredentials(ctx); err != nil {
			return err
		}
		return q.DeleteAllSessions(ctx)
	})
}

func (s *Service) ResetPassword(ctx context.Context) (string, string, error) {
	admin, err := s.st.Q.GetAdmin(ctx)
	if err != nil {
		return "", "", notFound(err)
	}
	pw := randutil.String(20)
	hash, err := HashPassword(pw)
	if err != nil {
		return "", "", err
	}
	err = s.st.Tx(ctx, func(q *db.Queries) error {
		if err := q.UpdateAdminPassword(ctx, db.UpdateAdminPasswordParams{PasswordHash: hash, UpdatedAt: store.Now()}); err != nil {
			return err
		}
		if err := q.DeleteAllTrustedDevices(ctx); err != nil {
			return err
		}
		return q.DeleteAllSessions(ctx)
	})
	return admin.Username, pw, err
}

func (s *Service) LiveAccess(ctx context.Context) (tokens, grants int, err error) {
	now := store.Now()
	list, err := s.st.Q.ListAPITokens(ctx)
	if err != nil {
		return 0, 0, err
	}
	for _, t := range list {
		if !t.ExpiresAt.Valid || t.ExpiresAt.Time.After(now) {
			tokens++
		}
	}
	gs, err := s.st.Q.ListOAuthGrants(ctx)
	if err != nil {
		return 0, 0, err
	}
	for _, g := range gs {
		if g.ExpiresAt.After(now) {
			grants++
		}
	}
	return tokens, grants, nil
}
