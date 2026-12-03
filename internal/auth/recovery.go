package auth

import (
	"context"
	"strings"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/randutil"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	recoveryCodeCount    = 10
	recoveryCodeAlphabet = "abcdefghjkmnpqrstuvwxyz23456789"
)

func normalizeRecoveryCode(code string) string {
	return strings.ToLower(strings.NewReplacer("-", "", " ", "").Replace(code))
}

func newRecoveryCode() string {
	var b strings.Builder
	for i := range 12 {
		if i > 0 && i%4 == 0 {
			b.WriteByte('-')
		}
		b.WriteByte(recoveryCodeAlphabet[randutil.Int(0, len(recoveryCodeAlphabet))])
	}
	return b.String()
}

func replaceRecoveryCodes(ctx context.Context, q *db.Queries) ([]string, error) {
	if err := q.DeleteRecoveryCodes(ctx); err != nil {
		return nil, err
	}
	now := store.Now()
	codes := make([]string, recoveryCodeCount)
	for i := range codes {
		codes[i] = newRecoveryCode()
		err := q.CreateRecoveryCode(ctx, db.CreateRecoveryCodeParams{
			ID:        uuid.Must(uuid.NewV7()).String(),
			CodeHash:  hashToken(normalizeRecoveryCode(codes[i])),
			CreatedAt: now,
		})
		if err != nil {
			return nil, err
		}
	}
	return codes, nil
}

func (s *Service) RegenerateRecoveryCodes(ctx context.Context) ([]string, error) {
	var codes []string
	err := s.st.Tx(ctx, func(q *db.Queries) error {
		admin, err := q.GetAdmin(ctx)
		if err != nil {
			return err
		}
		if !admin.TotpEnabled {
			return ErrTOTPOff
		}
		codes, err = replaceRecoveryCodes(ctx, q)
		return err
	})
	return codes, err
}

func (s *Service) UnusedRecoveryCodes(ctx context.Context) (int64, error) {
	return s.st.Q.CountUnusedRecoveryCodes(ctx)
}
