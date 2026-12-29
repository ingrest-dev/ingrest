package auth

import (
	"context"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
)

func TestTimeouts(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	if got := s.Timeouts(ctx); got != s.configTimeouts() {
		t.Fatalf("defaults: %+v", got)
	}
	bad := []Timeouts{
		{Idle: time.Minute, Absolute: time.Hour, Sudo: time.Minute},
		{Idle: 2 * time.Hour, Absolute: time.Hour, Sudo: time.Minute},
		{Idle: time.Hour, Absolute: 91 * 24 * time.Hour, Sudo: time.Minute},
		{Idle: time.Hour, Absolute: 2 * time.Hour, Sudo: 5 * time.Hour},
	}
	for _, b := range bad {
		if err := s.SetTimeouts(ctx, b); err == nil {
			t.Fatalf("accepted %+v", b)
		}
	}
	want := Timeouts{Idle: 8 * time.Hour, Absolute: 30 * 24 * time.Hour, Sudo: 30 * time.Minute}
	if err := s.SetTimeouts(ctx, want); err != nil {
		t.Fatal(err)
	}
	s.timeouts.Store(nil)
	if got := s.Timeouts(ctx); got != want {
		t.Fatalf("stored: %+v", got)
	}
	if got, err := s.ResetTimeouts(ctx); err != nil || got != s.configTimeouts() {
		t.Fatalf("reset: %+v %v", got, err)
	}
	s.timeouts.Store(nil)
	if got := s.Timeouts(ctx); got != s.configTimeouts() {
		t.Fatalf("after reset: %+v", got)
	}
}

func TestShorterLifetimeEndsSessions(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	ns, err := s.createSession(ctx, s.st.Q, "127.0.0.1", "test")
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if _, err := s.st.DB.ExecContext(ctx, "UPDATE sessions SET created_at = ? WHERE id = ?", old, ns.Session.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SessionPrincipal(ctx, ns.Token, anySecret, "127.0.0.1"); err != nil {
		t.Fatalf("session within 12 h: %v", err)
	}
	if err := s.SetTimeouts(ctx, Timeouts{Idle: 30 * time.Minute, Absolute: time.Hour, Sudo: 15 * time.Minute}); err != nil {
		t.Fatal(err)
	}
	if s.SessionActive(ctx, ns.Session.ID) {
		t.Fatal("session older than the new lifetime is still active")
	}
	if _, err := s.SessionPrincipal(ctx, ns.Token, anySecret, "127.0.0.1"); err == nil {
		t.Fatal("session older than the new lifetime still signs in")
	}
}

func TestTimeoutBounds(t *testing.T) {
	cases := []struct {
		name string
		v    Timeouts
		ok   bool
	}{
		{"idle low", Timeouts{Idle: idleRange[0], Absolute: time.Hour, Sudo: time.Hour}, true},
		{"idle under", Timeouts{Idle: idleRange[0] - time.Second, Absolute: time.Hour, Sudo: time.Hour}, false},
		{"idle high", Timeouts{Idle: idleRange[1], Absolute: absoluteRange[1], Sudo: time.Hour}, true},
		{"idle over", Timeouts{Idle: idleRange[1] + time.Second, Absolute: absoluteRange[1], Sudo: time.Hour}, false},
		{"absolute low", Timeouts{Idle: idleRange[0], Absolute: absoluteRange[0], Sudo: time.Hour}, true},
		{"absolute under", Timeouts{Idle: idleRange[0], Absolute: absoluteRange[0] - time.Second, Sudo: time.Hour}, false},
		{"absolute high", Timeouts{Idle: time.Hour, Absolute: absoluteRange[1], Sudo: time.Hour}, true},
		{"sudo low", Timeouts{Idle: time.Hour, Absolute: time.Hour, Sudo: sudoRange[0]}, true},
		{"sudo under", Timeouts{Idle: time.Hour, Absolute: time.Hour, Sudo: sudoRange[0] - time.Second}, false},
		{"sudo high", Timeouts{Idle: time.Hour, Absolute: time.Hour, Sudo: sudoRange[1]}, true},
		{"sudo over", Timeouts{Idle: time.Hour, Absolute: time.Hour, Sudo: sudoRange[1] + time.Second}, false},
		{"equal", Timeouts{Idle: 2 * time.Hour, Absolute: 2 * time.Hour, Sudo: time.Hour}, true},
		{"lifetime shorter", Timeouts{Idle: 2*time.Hour + time.Second, Absolute: 2 * time.Hour, Sudo: time.Hour}, false},
	}
	for _, c := range cases {
		if err := c.v.Validate(); (err == nil) != c.ok {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

func TestSessionActive(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	ns, err := s.createSession(ctx, s.st.Q, "127.0.0.1", "test")
	if err != nil {
		t.Fatal(err)
	}
	if !s.SessionActive(ctx, ns.Session.ID) {
		t.Fatal("a fresh session must be active")
	}
	if s.SessionActive(ctx, "019a0000-0000-7000-8000-000000000000") {
		t.Fatal("an unknown session must not be active")
	}
	idle := s.Timeouts(ctx).Idle
	setLastSeen(t, s, ns.Session.ID, store.Now().Add(-idle-time.Minute))
	if s.SessionActive(ctx, ns.Session.ID) {
		t.Fatal("an idle session must not be active")
	}
}

func TestSessionTouch(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	ns, err := s.createSession(ctx, s.st.Q, "10.0.0.1", "test")
	if err != nil {
		t.Fatal(err)
	}
	id := ns.Session.ID
	recent := store.Now().Add(-s.touchGap / 2)
	setLastSeen(t, s, id, recent)
	if _, err := s.SessionPrincipal(ctx, ns.Token, anySecret, "10.0.0.1"); err != nil {
		t.Fatal(err)
	}
	row, err := s.st.Q.GetSession(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if !row.LastSeenAt.Equal(recent) {
		t.Fatalf("touched inside the gap: %v, set %v", row.LastSeenAt, recent)
	}
	if _, err := s.SessionPrincipal(ctx, ns.Token, anySecret, "10.0.0.2"); err != nil {
		t.Fatal(err)
	}
	if row, _ = s.st.Q.GetSession(ctx, id); row.IP != "10.0.0.2" {
		t.Fatalf("ip change not recorded: %s", row.IP)
	}
	stale := store.Now().Add(-2 * s.touchGap)
	setLastSeen(t, s, id, stale)
	if _, err := s.SessionPrincipal(ctx, ns.Token, anySecret, "10.0.0.2"); err != nil {
		t.Fatal(err)
	}
	if row, _ = s.st.Q.GetSession(ctx, id); !row.LastSeenAt.After(stale) {
		t.Fatal("activity after the gap must push the idle timeout")
	}
}

func setLastSeen(t *testing.T, s *Service, id string, at time.Time) {
	t.Helper()
	if _, err := s.st.DB.ExecContext(context.Background(), "UPDATE sessions SET last_seen_at = ? WHERE id = ?", at, id); err != nil {
		t.Fatal(err)
	}
}
