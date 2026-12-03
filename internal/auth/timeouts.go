package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const timeoutsKey = "auth.session"

type Timeouts struct {
	Idle     time.Duration
	Absolute time.Duration
	Sudo     time.Duration
}

type storedTimeouts struct {
	Idle     int64 `json:"idle"`
	Absolute int64 `json:"absolute"`
	Sudo     int64 `json:"sudo"`
}

var (
	idleRange     = [2]time.Duration{5 * time.Minute, 7 * 24 * time.Hour}
	absoluteRange = [2]time.Duration{15 * time.Minute, 90 * 24 * time.Hour}
	sudoRange     = [2]time.Duration{time.Minute, 4 * time.Hour}
)

type TimeoutsError struct{ Msg string }

func (e *TimeoutsError) Error() string { return e.Msg }

func (t Timeouts) Validate() error {
	check := func(name string, v time.Duration, r [2]time.Duration) error {
		if v < r[0] || v > r[1] {
			return &TimeoutsError{fmt.Sprintf("%s must be between %s and %s", name, r[0], r[1])}
		}
		return nil
	}
	if err := errors.Join(check("idle timeout", t.Idle, idleRange), check("session lifetime", t.Absolute, absoluteRange), check("sudo timeout", t.Sudo, sudoRange)); err != nil {
		return err
	}
	if t.Absolute < t.Idle {
		return &TimeoutsError{"session lifetime must not be shorter than the idle timeout"}
	}
	return nil
}

func (s *Service) configTimeouts() Timeouts {
	c := s.cfg.Session
	return Timeouts{Idle: c.IdleTimeout, Absolute: c.AbsoluteTimeout, Sudo: c.SudoTimeout}
}

func (s *Service) Timeouts(ctx context.Context) Timeouts {
	if t := s.timeouts.Load(); t != nil {
		return *t
	}
	out := s.configTimeouts()
	var v storedTimeouts
	found, err := store.LoadJSON(ctx, s.st.Q, timeoutsKey, &v)
	switch {
	case errors.Is(err, store.ErrDamaged):
		slog.Warn("session timeouts", "err", err)
	case err != nil:
		slog.Warn("session timeouts", "err", err)
		return out
	case found:
		t := Timeouts{Idle: time.Duration(v.Idle) * time.Second, Absolute: time.Duration(v.Absolute) * time.Second, Sudo: time.Duration(v.Sudo) * time.Second}
		if err := t.Validate(); err != nil {
			slog.Warn("session timeouts", "err", err)
			break
		}
		out = t
	}
	s.timeouts.Store(&out)
	return out
}

func (s *Service) SetTimeouts(ctx context.Context, t Timeouts) error {
	if err := t.Validate(); err != nil {
		return err
	}
	if err := store.SaveJSON(ctx, s.st.Q, timeoutsKey, storedTimeouts{Idle: int64(t.Idle.Seconds()), Absolute: int64(t.Absolute.Seconds()), Sudo: int64(t.Sudo.Seconds())}); err != nil {
		return err
	}
	s.timeouts.Store(&t)
	return nil
}

func (s *Service) ResetTimeouts(ctx context.Context) (Timeouts, error) {
	if err := s.st.Q.DeleteSetting(ctx, timeoutsKey); err != nil {
		return Timeouts{}, err
	}
	t := s.configTimeouts()
	s.timeouts.Store(&t)
	return t, nil
}

func sessionExpiry(sess db.Session, t Timeouts) time.Time {
	if end := sess.CreatedAt.Add(t.Absolute); end.Before(sess.ExpiresAt) {
		return end
	}
	return sess.ExpiresAt
}
