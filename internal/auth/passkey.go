package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

type adminUser struct {
	admin db.Admin
	creds []webauthn.Credential
}

func (u *adminUser) WebAuthnID() []byte                         { return u.admin.WebAuthnUserID }
func (u *adminUser) WebAuthnName() string                       { return u.admin.Username }
func (u *adminUser) WebAuthnDisplayName() string                { return u.admin.Username }
func (u *adminUser) WebAuthnCredentials() []webauthn.Credential { return u.creds }

type Passkey struct {
	ID         string
	Name       string
	CreatedAt  time.Time
	LastUsedAt *time.Time
}

func (s *Service) loadAdminUser(ctx context.Context) (*adminUser, error) {
	admin, err := s.st.Q.GetAdmin(ctx)
	if err != nil {
		return nil, notFound(err)
	}
	rows, err := s.st.Q.ListWebAuthnCredentials(ctx)
	if err != nil {
		return nil, err
	}
	u := &adminUser{admin: admin}
	for _, r := range rows {
		var c webauthn.Credential
		if err := json.Unmarshal(r.Data, &c); err != nil {
			return nil, err
		}
		u.creds = append(u.creds, c)
	}
	return u, nil
}

func (s *Service) passkeyRequired(ctx context.Context, q *db.Queries) (bool, error) {
	if s.cfg.Dev.InsecureSkip2FA || s.webAuthn(ctx) == nil {
		return false, nil
	}
	n, err := q.CountWebAuthnCredentials(ctx)
	return n > 0, err
}

func (s *Service) PasskeyFallback(ctx context.Context) (bool, error) {
	if s.cfg.Dev.InsecureSkip2FA || s.webAuthn(ctx) != nil {
		return false, nil
	}
	admin, err := s.st.Q.GetAdmin(ctx)
	if err != nil {
		if errors.Is(notFound(err), ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	if admin.TotpEnabled {
		return false, nil
	}
	n, err := s.st.Q.CountWebAuthnCredentials(ctx)
	return n > 0, err
}

func (s *Service) PasskeyRequired(ctx context.Context) (bool, error) {
	return s.passkeyRequired(ctx, s.st.Q)
}

func (s *Service) BeginPasskeyLogin(ctx context.Context, ip string) (*protocol.CredentialAssertion, string, error) {
	wa := s.webAuthn(ctx)
	if wa == nil {
		return nil, "", ErrPasskeysDisabled
	}
	if d := s.limiter.Blocked(ip); d > 0 {
		return nil, "", &LockedError{RetryAfter: d}
	}
	verify := webauthn.WithUserVerification(protocol.VerificationRequired)
	bound := s.passedPassword(ip)
	begin := func() (*protocol.CredentialAssertion, *webauthn.SessionData, error) {
		return wa.BeginDiscoverableLogin(verify)
	}
	if bound {
		user, err := s.loadAdminUser(ctx)
		if err != nil {
			return nil, "", err
		}
		if len(user.creds) > 0 {
			begin = func() (*protocol.CredentialAssertion, *webauthn.SessionData, error) {
				return wa.BeginLogin(user, verify)
			}
		}
	}
	assertion, sd, err := begin()
	if err != nil {
		return nil, "", err
	}
	id := s.newChallenge(&challenge{kind: kindPasskeyLogin, ip: ip, webauthn: sd, bound: bound})
	return assertion, id, nil
}

func (s *Service) FinishPasskeyLogin(ctx context.Context, ip, userAgent, challengeID string, response []byte) (*LoginResult, error) {
	wa := s.webAuthn(ctx)
	if wa == nil {
		return nil, ErrPasskeysDisabled
	}
	done, err := s.attempt(ip, ipOnly)
	if err != nil {
		return nil, err
	}
	failed := false
	defer func() { done(failed) }()
	c, err := s.getChallenge(challengeID, ip, kindPasskeyLogin)
	if err != nil {
		return nil, err
	}
	if !s.dropChallenge(c) {
		return nil, ErrInvalidChallenge
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(response)
	if err != nil {
		failed = true
		return nil, ErrInvalidCredentials
	}
	if err := checkOrigin(wa, parsed.Response.CollectedClientData.Origin); err != nil {
		return nil, err
	}
	user, err := s.loadAdminUser(ctx)
	if err != nil {
		return nil, err
	}
	cred, err := validatePasskey(wa, user, *c.webauthn, parsed)
	if err != nil {
		failed = true
		return nil, ErrInvalidCredentials
	}
	if err := s.saveCredential(ctx, cred); err != nil {
		return nil, err
	}
	return s.completeLogin(ctx, c, ip, userAgent)
}

func validatePasskey(wa *webauthn.WebAuthn, user *adminUser, sd webauthn.SessionData, parsed *protocol.ParsedCredentialAssertionData) (*webauthn.Credential, error) {
	if len(sd.UserID) > 0 {
		return wa.ValidateLogin(user, sd, parsed)
	}
	_, cred, err := wa.ValidatePasskeyLogin(func(_, userHandle []byte) (webauthn.User, error) {
		if !bytes.Equal(userHandle, user.WebAuthnID()) {
			return nil, ErrInvalidCredentials
		}
		return user, nil
	}, sd, parsed)
	return cred, err
}

func (s *Service) saveCredential(ctx context.Context, cred *webauthn.Credential) error {
	if cred.Authenticator.CloneWarning {
		cred.Authenticator.CloneWarning = false
		audit.Detail(ctx, "clone_warning", true)
		slog.Warn("passkey signature counter went back: the key may be cloned", "counter", cred.Authenticator.SignCount)
	}
	data, err := json.Marshal(cred)
	if err != nil {
		return err
	}
	return s.st.Q.UpdateWebAuthnCredentialData(ctx, db.UpdateWebAuthnCredentialDataParams{
		Data: data, LastUsedAt: store.NullTime(store.Now()), CredentialID: cred.ID,
	})
}

func (s *Service) BeginPasskeyRegistration(ctx context.Context, sessionID, ip string) (*protocol.CredentialCreation, string, error) {
	wa := s.webAuthn(ctx)
	if wa == nil {
		return nil, "", ErrPasskeysDisabled
	}
	user, err := s.loadAdminUser(ctx)
	if err != nil {
		return nil, "", err
	}
	exclude := make([]protocol.CredentialDescriptor, 0, len(user.creds))
	for _, c := range user.creds {
		exclude = append(exclude, c.Descriptor())
	}
	creation, sd, err := wa.BeginRegistration(user,
		webauthn.WithExclusions(exclude),
		webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{
			ResidentKey:      protocol.ResidentKeyRequirementRequired,
			UserVerification: protocol.VerificationRequired,
		}),
	)
	if err != nil {
		return nil, "", err
	}
	id := s.newChallenge(&challenge{kind: kindPasskeyRegister, ip: ip, sessionID: sessionID, webauthn: sd})
	return creation, id, nil
}

func (s *Service) FinishPasskeyRegistration(ctx context.Context, sessionID, ip, challengeID, name string, response []byte) (*Passkey, error) {
	wa := s.webAuthn(ctx)
	if wa == nil {
		return nil, ErrPasskeysDisabled
	}
	c, err := s.getChallenge(challengeID, ip, kindPasskeyRegister)
	if err != nil || c.sessionID != sessionID || !s.dropChallenge(c) {
		return nil, ErrInvalidChallenge
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes(response)
	if err != nil {
		return nil, ErrInvalidCredentials
	}
	if err := checkOrigin(wa, parsed.Response.CollectedClientData.Origin); err != nil {
		return nil, err
	}
	user, err := s.loadAdminUser(ctx)
	if err != nil {
		return nil, err
	}
	cred, err := wa.CreateCredential(user, *c.webauthn, parsed)
	if err != nil {
		return nil, ErrInvalidCredentials
	}
	data, err := json.Marshal(cred)
	if err != nil {
		return nil, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = "Passkey"
	}
	pk := &Passkey{ID: uuid.Must(uuid.NewV7()).String(), Name: textx.Cut(name, 64), CreatedAt: store.Now()}
	err = s.st.Q.CreateWebAuthnCredential(ctx, db.CreateWebAuthnCredentialParams{
		ID: pk.ID, Name: pk.Name, CredentialID: cred.ID, Data: data, CreatedAt: pk.CreatedAt,
	})
	if err != nil {
		return nil, err
	}
	return pk, nil
}

func (s *Service) ListPasskeys(ctx context.Context) ([]Passkey, error) {
	rows, err := s.st.Q.ListWebAuthnCredentials(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Passkey, 0, len(rows))
	for _, r := range rows {
		pk := Passkey{ID: r.ID, Name: r.Name, CreatedAt: r.CreatedAt}
		if r.LastUsedAt.Valid {
			pk.LastUsedAt = &r.LastUsedAt.Time
		}
		out = append(out, pk)
	}
	return out, nil
}

func (s *Service) RenamePasskey(ctx context.Context, id, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return ErrInvalidName
	}
	n, err := s.st.Q.RenameWebAuthnCredential(ctx, db.RenameWebAuthnCredentialParams{Name: textx.Cut(name, 64), ID: id})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Service) DeletePasskey(ctx context.Context, id string) error {
	n, err := s.st.Q.DeleteWebAuthnCredential(ctx, id)
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
