package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/randutil"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	setupTokenKey = "setup_token"
	setupTokenTTL = 24 * time.Hour
)

var ErrInvalidUsername = errors.New("username must be 3 to 64 characters without spaces")

type setupToken struct {
	Hash      []byte    `json:"hash"`
	ExpiresAt time.Time `json:"expires_at"`
}

func ValidateUsername(u string) error {
	n := utf8.RuneCountInString(u)
	if n < 3 || n > 64 || !utf8.ValidString(u) || strings.IndexFunc(u, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsGraphic(r) }) >= 0 {
		return ErrInvalidUsername
	}
	return nil
}

func (s *Service) NeedsSetup(ctx context.Context) (bool, error) {
	n, err := s.st.Q.CountAdmins(ctx)
	return n == 0, err
}

func (s *Service) IssueSetupToken(ctx context.Context) (string, error) {
	needs, err := s.NeedsSetup(ctx)
	if err != nil {
		return "", err
	}
	if !needs {
		return "", ErrAlreadySetUp
	}
	raw := randutil.Token(24)
	if err := store.SaveJSON(ctx, s.st.Q, setupTokenKey, setupToken{Hash: hashToken(raw), ExpiresAt: store.Now().Add(setupTokenTTL)}); err != nil {
		return "", err
	}
	return raw, nil
}

func (s *Service) Setup(ctx context.Context, ip, rawToken, username, password string) (*LoginStep, error) {
	done, err := s.attempt(ip, ipOnly)
	if err != nil {
		return nil, err
	}
	failed := false
	defer func() { done(failed) }()
	if err := ValidateUsername(username); err != nil {
		return nil, err
	}
	if err := s.checkSetupToken(ctx, s.st.Q, rawToken); err != nil {
		failed = errors.Is(err, ErrInvalidSetupToken)
		return nil, err
	}
	hash, err := HashPassword(password)
	if err != nil {
		return nil, err
	}
	var admin db.Admin
	err = s.st.Tx(ctx, func(q *db.Queries) error {
		if err := s.checkSetupToken(ctx, q, rawToken); err != nil {
			return err
		}
		if err := q.DeleteSetting(ctx, setupTokenKey); err != nil {
			return err
		}
		now := store.Now()
		admin = db.Admin{
			ID:             uuid.Must(uuid.NewV7()).String(),
			Username:       username,
			PasswordHash:   hash,
			WebAuthnUserID: randutil.Bytes(32),
		}
		return q.CreateAdmin(ctx, db.CreateAdminParams{
			ID: admin.ID, Username: admin.Username, PasswordHash: admin.PasswordHash,
			WebAuthnUserID: admin.WebAuthnUserID, CreatedAt: now, UpdatedAt: now,
		})
	})
	if err != nil {
		failed = errors.Is(err, ErrInvalidSetupToken)
		return nil, err
	}
	return s.passwordOnlyStep(ip, admin.PasswordHash, ""), nil
}

func (s *Service) checkSetupToken(ctx context.Context, q *db.Queries, rawToken string) error {
	n, err := q.CountAdmins(ctx)
	if err != nil {
		return err
	}
	if n > 0 {
		return ErrAlreadySetUp
	}
	var tok setupToken
	if found, err := store.LoadJSON(ctx, q, setupTokenKey, &tok); !found || err != nil {
		return ErrInvalidSetupToken
	}
	if store.Now().After(tok.ExpiresAt) || subtle.ConstantTimeCompare(tok.Hash, hashToken(rawToken)) != 1 {
		return ErrInvalidSetupToken
	}
	return nil
}
