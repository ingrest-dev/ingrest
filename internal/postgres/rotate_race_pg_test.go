package postgres

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/racetest"
	"github.com/ingrest-dev/ingrest/internal/store/db"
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

func TestCreateRoleRacingRotateAndDropLive(t *testing.T) {
	l := live(t)
	ctx := t.Context()
	for round := range 8 {
		role := fmt.Sprintf("zz_cr_%d_%d", round, time.Now().UnixNano())
		t.Cleanup(func() { _, _ = l.conn.Exec(context.Background(), "DROP ROLE IF EXISTS "+ident(role)) })
		tx, err := l.svc.deps.Store.DB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		created := make(chan error, 1)
		go func() {
			_, err := l.svc.CreateRole(ctx, l.id, PgRoleInput{Name: role})
			created <- err
		}()
		for deadline := time.Now().Add(5 * time.Second); ; {
			var exists bool
			if err := l.conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)", role).Scan(&exists); err != nil {
				t.Fatal(err)
			}
			if exists {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("role was never created")
			}
			time.Sleep(time.Millisecond)
		}
		second := make(chan error, 1)
		go func() {
			if round%2 == 1 {
				second <- l.svc.DropRole(ctx, l.id, role)
				return
			}
			_, err := l.svc.RotatePassword(ctx, l.id, role)
			second <- err
		}()
		time.Sleep(200 * time.Millisecond)
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
		if err := <-created; err != nil {
			t.Fatalf("round %d: create: %v", round, err)
		}
		if err := <-second; err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		var exists bool
		if err := l.conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)", role).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		_, _, credErr := l.svc.Credentials(ctx, l.id, role)
		switch {
		case !exists && !errors.Is(credErr, ErrNotFound):
			t.Fatalf("round %d: dropped role keeps a stored password: %v", round, credErr)
		case exists:
			if err := storedLogsIn(t, l, role); err != nil {
				t.Fatalf("round %d: stored password does not log in: %v", round, err)
			}
		}
	}
}

func TestRotateLinkedPushesTheLastPasswordLive(t *testing.T) {
	l := live(t)
	ctx := t.Context()
	role := fmt.Sprintf("zz_rl_%d", time.Now().UnixNano())
	t.Cleanup(func() { _, _ = l.conn.Exec(context.Background(), "DROP ROLE IF EXISTS "+ident(role)) })
	if _, err := l.svc.CreateRole(ctx, l.id, PgRoleInput{Name: role}); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var pushed string
	calls := 0
	l.svc.deps.Rotated = func(_ context.Context, _, _, pw, _ string) []PgLinkUpdate {
		mu.Lock()
		calls++
		first := calls%2 == 1
		mu.Unlock()
		if first {
			time.Sleep(20 * time.Millisecond)
		}
		mu.Lock()
		pushed = pw
		mu.Unlock()
		return nil
	}
	for round := range 10 {
		errs := make([]error, 2)
		racetest.Together(
			func() { _, _, errs[0] = l.svc.RotateLinked(ctx, l.id, role, "test") },
			func() { _, _, errs[1] = l.svc.RotateLinked(ctx, l.id, role, "test") },
		)
		for _, err := range errs {
			if err != nil {
				t.Fatalf("round %d: %v", round, err)
			}
		}
		stored, _, err := l.svc.Credentials(ctx, l.id, role)
		if err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		last := pushed
		mu.Unlock()
		if last != stored {
			t.Fatalf("round %d: linked apps got an older password than the stored one", round)
		}
	}
}

func TestPitrFinishSetsTheStoredAdminPasswordLive(t *testing.T) {
	l := live(t)
	ctx := t.Context()
	t.Cleanup(func() { _, _ = l.conn.Exec(context.Background(), "ALTER ROLE postgres PASSWORD 'postgres'") })
	d := newDockerFake(t)
	d.boxes[ContainerName("live")] = &fakeBox{name: ContainerName("live"), running: true}
	l.svc.promoteTick = time.Millisecond
	l.svc.setLogin = func(ctx context.Context, _ *client.Client, r db.PgInstance, pw string) error {
		secret, err := passwordClause(pw)
		if err != nil {
			return err
		}
		_, err = l.conn.Exec(ctx, fmt.Sprintf("ALTER ROLE %s PASSWORD %s", ident(r.Username), secret))
		return err
	}
	l.svc.probe = func(context.Context, *client.Client, db.PgInstance) (bool, string, error) { return false, "", nil }
	for round := range 6 {
		atStart, err := l.svc.row(ctx, l.id)
		if err != nil {
			t.Fatal(err)
		}
		old, err := l.svc.password(atStart)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := l.svc.RotatePassword(ctx, l.id, "postgres"); err != nil {
			t.Fatal(err)
		}
		if _, err := l.conn.Exec(ctx, "ALTER ROLE postgres PASSWORD "+literal(old)); err != nil {
			t.Fatal(err)
		}
		var held func()
		if round%2 == 1 {
			held = l.svc.confLock(l.id)
		}
		finished := make(chan error, 1)
		go func() { finished <- l.svc.finishRecovery(ctx, d.cli, atStart, nopLog{}, []string{"archive_timeout"}) }()
		rotated := make(chan struct{})
		if held != nil {
			time.Sleep(100 * time.Millisecond)
			go func() {
				_, _ = l.svc.RotatePassword(ctx, l.id, "postgres")
				close(rotated)
			}()
			time.Sleep(100 * time.Millisecond)
			held()
		} else {
			close(rotated)
		}
		if err := <-finished; err != nil {
			t.Fatalf("round %d: finish after a rotation during the restore: %v", round, err)
		}
		<-rotated
		if err := storedLogsIn(t, l, "postgres"); err != nil {
			t.Fatalf("round %d: stored admin password does not log in after the restore: %v", round, err)
		}
	}
}
