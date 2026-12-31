package auth

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/randutil"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

var ErrSessionInvalid = errors.New("session invalid or expired")

const AdminActor = "admin"

type NewSession struct {
	Token   string
	Session db.Session
	NewIP   bool
}

func (s *Service) createSession(ctx context.Context, q *db.Queries, ip, userAgent string) (*NewSession, error) {
	now := store.Now()
	t := s.Timeouts(ctx)
	raw := randutil.Token(32)
	sess := db.Session{
		ID:         uuid.Must(uuid.NewV7()).String(),
		TokenHash:  hashToken(raw),
		CsrfToken:  randutil.Token(24),
		IP:         ip,
		UserAgent:  textx.Cut(userAgent, 512),
		CreatedAt:  now,
		LastSeenAt: now,
		ExpiresAt:  now.Add(t.Absolute),
	}
	err := q.CreateSession(ctx, db.CreateSessionParams{
		ID: sess.ID, TokenHash: sess.TokenHash, CsrfToken: sess.CsrfToken, IP: sess.IP,
		UserAgent: sess.UserAgent, CreatedAt: now, LastSeenAt: now, ExpiresAt: sess.ExpiresAt,
	})
	if err != nil {
		return nil, err
	}
	first, err := q.UpsertKnownIP(ctx, db.UpsertKnownIPParams{IP: ip, FirstSeenAt: now, LastSeenAt: now})
	if err != nil {
		return nil, err
	}
	return &NewSession{Token: raw, Session: sess, NewIP: first.Equal(now)}, nil
}

func (s *Service) SessionPrincipal(ctx context.Context, raw string, bound Binding, ip string) (*Principal, error) {
	if raw == "" {
		return nil, ErrSessionInvalid
	}
	sess, err := s.st.Q.GetSessionByHash(ctx, hashToken(raw))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSessionInvalid
	}
	if err != nil {
		return nil, err
	}
	if !bound(sess.CsrfToken) {
		return nil, ErrSessionInvalid
	}
	now := store.Now()
	t := s.Timeouts(ctx)
	if now.After(sessionExpiry(sess, t)) || now.Sub(sess.LastSeenAt) > t.Idle {
		_, _ = s.st.Q.DeleteSession(ctx, sess.ID)
		return nil, ErrSessionInvalid
	}
	touched := now.Sub(sess.LastSeenAt) >= s.touchGap || sess.IP != ip
	if touched {
		if err := s.st.Q.TouchSession(ctx, db.TouchSessionParams{LastSeenAt: now, IP: ip, ID: sess.ID}); err != nil {
			return nil, err
		}
	}
	p := &Principal{Source: SourceUI, Actor: AdminActor, SessionID: sess.ID, CSRFToken: sess.CsrfToken, Touched: touched}
	if sess.SudoUntil.Valid {
		p.SudoUntil = sess.SudoUntil.Time
	}
	if s.cfg.Dev.InsecureSkip2FA {
		p.SudoUntil = now.Add(t.Sudo)
	}
	return p, nil
}

func (s *Service) SessionActive(ctx context.Context, id string) bool {
	sess, err := s.st.Q.GetSession(ctx, id)
	if err != nil {
		return false
	}
	now := store.Now()
	t := s.Timeouts(ctx)
	return !now.After(sessionExpiry(sess, t)) && now.Sub(sess.LastSeenAt) <= t.Idle
}

func (s *Service) Logout(ctx context.Context, sessionID string) error {
	_, err := s.st.Q.DeleteSession(ctx, sessionID)
	return err
}

func (s *Service) PurgeExpiredSessions(ctx context.Context) error {
	now := store.Now()
	if err := s.st.Q.DeleteExpiredTrustedDevices(ctx, now); err != nil {
		return err
	}
	t := s.Timeouts(ctx)
	return s.st.Q.DeleteExpiredSessions(ctx, db.DeleteExpiredSessionsParams{
		ExpiresAt:  now,
		LastSeenAt: now.Add(-t.Idle),
		CreatedAt:  now.Add(-t.Absolute),
	})
}

func (s *Service) ListSessions(ctx context.Context) ([]db.Session, error) {
	return s.st.Q.ListSessions(ctx)
}

func (s *Service) RevokeSession(ctx context.Context, id string) error {
	n, err := s.st.Q.DeleteSession(ctx, id)
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Service) RevokeOtherSessions(ctx context.Context, keepID string) error {
	return s.st.Q.DeleteOtherSessions(ctx, keepID)
}
