package postgres

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ingrest-dev/ingrest/internal/racetest"
)

func loginAs(t *testing.T, role, pw, database string) error {
	t.Helper()
	u := url.URL{Scheme: "postgres", User: url.UserPassword(role, pw), Host: os.Getenv("INGREST_TEST_PG"), Path: "/" + database, RawQuery: "sslmode=disable"}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, u.String())
	if err != nil {
		return err
	}
	return conn.Close(ctx)
}

func storedLogsIn(t *testing.T, l *liveDB, role string) error {
	t.Helper()
	pw, _, err := l.svc.Credentials(t.Context(), l.id, role)
	if err != nil {
		return err
	}
	return loginAs(t, role, pw, l.db)
}

func TestConcurrentRotationsKeepStoredPasswordLive(t *testing.T) {
	l := live(t)
	ctx := t.Context()
	role := fmt.Sprintf("zz_rot_%d", time.Now().UnixNano())
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = l.conn.Exec(bg, "ALTER ROLE postgres PASSWORD 'postgres'")
		_, _ = l.conn.Exec(bg, "DROP ROLE IF EXISTS "+ident(role))
	})
	if _, err := l.svc.CreateRole(ctx, l.id, PgRoleInput{Name: role}); err != nil {
		t.Fatal(err)
	}
	for round := range 20 {
		errs := make([]error, 5)
		fns := make([]func(), len(errs))
		for i := range fns {
			target := role
			if i == 0 {
				target = "postgres"
			}
			fns[i] = func() { _, errs[i] = l.svc.RotatePassword(ctx, l.id, target) }
		}
		racetest.Together(fns...)
		for _, err := range errs {
			if err != nil {
				t.Fatalf("round %d: %v", round, err)
			}
		}
		for _, r := range []string{role, "postgres"} {
			if err := storedLogsIn(t, l, r); err != nil {
				t.Fatalf("round %d: stored password of %s does not log in: %v", round, r, err)
			}
		}
	}
}

func TestRotationRacingDropLeavesNoStaleSecretLive(t *testing.T) {
	l := live(t)
	ctx := t.Context()
	for round := range 10 {
		role := fmt.Sprintf("zz_rd_%d_%d", round, time.Now().UnixNano())
		t.Cleanup(func() { _, _ = l.conn.Exec(context.Background(), "DROP ROLE IF EXISTS "+ident(role)) })
		if _, err := l.svc.CreateRole(ctx, l.id, PgRoleInput{Name: role}); err != nil {
			t.Fatal(err)
		}
		var rotErr, dropErr error
		racetest.Together(
			func() { _, rotErr = l.svc.RotatePassword(ctx, l.id, role) },
			func() { dropErr = l.svc.DropRole(ctx, l.id, role) },
		)
		if dropErr != nil {
			t.Fatalf("round %d: drop: %v", round, dropErr)
		}
		_, _, err := l.svc.Credentials(ctx, l.id, role)
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("round %d: dropped role still has a stored password (rotate: %v): %v", round, rotErr, err)
		}
	}
}
