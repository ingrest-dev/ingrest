package auth

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/randutil"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	DeviceCookie     = "__Host-ingrest-device"
	TrustedDeviceTTL = 30 * 24 * time.Hour
)

func liveDevice(d db.TrustedDevice, err error) (db.TrustedDevice, bool) {
	return d, err == nil && !store.Now().After(d.ExpiresAt)
}

func (s *Service) deviceRow(ctx context.Context, raw string) (db.TrustedDevice, bool) {
	if raw == "" {
		return db.TrustedDevice{}, false
	}
	return liveDevice(s.st.Q.GetTrustedDeviceByHash(ctx, hashToken(raw)))
}

func deviceExists(ctx context.Context, q *db.Queries, id string) (bool, error) {
	d, err := q.GetTrustedDevice(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return !store.Now().After(d.ExpiresAt), nil
}

func (s *Service) touchDevice(ctx context.Context, id, ip string) bool {
	return s.st.Q.TouchTrustedDevice(ctx, db.TouchTrustedDeviceParams{LastUsedAt: store.Now(), IP: ip, ID: id}) == nil
}

func (s *Service) rememberDevice(ctx context.Context, ip, userAgent string) (string, error) {
	now := store.Now()
	raw := randutil.Token(32)
	err := s.st.Q.CreateTrustedDevice(ctx, db.CreateTrustedDeviceParams{
		ID: uuid.Must(uuid.NewV7()).String(), TokenHash: hashToken(raw), IP: ip, UserAgent: textx.Cut(userAgent, 512),
		CreatedAt: now, LastUsedAt: now, ExpiresAt: now.Add(TrustedDeviceTTL),
	})
	if err != nil {
		return "", err
	}
	return raw, nil
}

func (s *Service) ListTrustedDevices(ctx context.Context) ([]db.TrustedDevice, error) {
	rows, err := s.st.Q.ListTrustedDevices(ctx)
	now := store.Now()
	return slices.DeleteFunc(rows, func(d db.TrustedDevice) bool { return now.After(d.ExpiresAt) }), err
}

func (s *Service) ForgetTrustedDevice(ctx context.Context, id string) error {
	n, err := s.st.Q.DeleteTrustedDevice(ctx, id)
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Service) ForgetAllTrustedDevices(ctx context.Context) error {
	return s.st.Q.DeleteAllTrustedDevices(ctx)
}

func (s *Service) TrustedDeviceID(ctx context.Context, raw string) string {
	d, ok := s.deviceRow(ctx, raw)
	if !ok {
		return ""
	}
	return d.ID
}
