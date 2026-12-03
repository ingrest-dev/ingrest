package postgres

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

type fakeBouncer struct {
	mu     sync.Mutex
	down   bool
	paused map[string]bool
	sent   []string
}

func (f *fakeBouncer) cmd(_ context.Context, _ db.PgInstance, _ time.Duration, command string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, command)
	if f.down {
		return true, &ConnError{Err: errors.New("connection refused")}
	}
	verb, target, _ := strings.Cut(command, " ")
	switch verb {
	case "PAUSE", "KILL":
		f.paused[target] = true
	case "RESUME":
		if !f.paused[target] {
			return true, &pgconn.PgError{Code: "08P01", Message: "pooler is not paused/suspended"}
		}
		delete(f.paused, target)
	}
	return true, nil
}

func (f *fakeBouncer) stuck() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for k := range f.paused {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func pauseRig(t *testing.T) (func() *Service, *fakeBouncer, db.PgInstance) {
	t.Helper()
	st := storetest.OpenAt(t, filepath.Join(t.TempDir(), "db"))
	box, err := secrets.New(make([]byte, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	now := store.Now()
	if err := st.Q.InsertPgInstance(t.Context(), db.InsertPgInstanceParams{
		ID: "pg1", NodeID: store.LocalNode, Name: "x", Kind: KindManaged, Major: 17, Image: "postgres:17.1",
		Runtime: "docker", Host: "127.0.0.1", Port: 55432, Username: "app", Password: []byte("x"), Sslmode: "disable", Dbname: "postgres", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	row, err := st.Q.GetPgInstance(t.Context(), "pg1")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeBouncer{paused: map[string]bool{}}
	start := func() *Service {
		s := NewService(Deps{Store: st, Box: box})
		s.poolerCmd = f.cmd
		s.runner = jobs.NewRunner(st, events.NewBroker(), 1)
		return s
	}
	return start, f, row
}

func TestPoolerPauseSurvivesAHardKill(t *testing.T) {
	start, f, row := pauseRig(t)
	ctx := t.Context()
	s := start()
	check := func(step string, want ...string) {
		t.Helper()
		if got := f.stuck(); !slices.Equal(got, want) {
			t.Fatalf("%s: pooler paused for %v, want %v", step, got, want)
		}
		marks, err := s.pausedOf(ctx, row.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(want) == 0 && len(marks) != 0 {
			t.Fatalf("%s: leftover pause marks %v", step, marks)
		}
	}

	done := s.holdPooler(ctx, nopLog{}, row)
	done(true)
	check("clean hold")

	resume, err := s.quietDB(ctx, row, "app", false)
	if err != nil {
		t.Fatal(err)
	}
	resume()
	check("clean quiet")

	resume, err = s.quietDB(ctx, row, "app", false)
	if err != nil {
		t.Fatal(err)
	}
	s.resumeLeftovers(ctx)
	if got := f.stuck(); !slices.Equal(got, []string{"app"}) {
		t.Fatalf("the sweep resumed a pause a clone still holds: %v", got)
	}
	resume()
	check("clone done")

	_ = s.holdPooler(ctx, nopLog{}, row)
	_, _ = s.quietDB(ctx, row, "app", true)
	s = start()
	if got := f.stuck(); len(got) != 2 {
		t.Fatalf("setup: paused %v", got)
	}

	f.down = true
	s.resumeLeftovers(ctx)
	if marks, _ := s.pausedOf(ctx, row.ID); len(marks) != 2 {
		t.Fatal("marks dropped while the pooler was down")
	}
	f.down = false

	release, ok := s.runner.TryHold("pg:" + row.ID)
	if !ok {
		t.Fatal("hold")
	}
	s.resumeLeftovers(ctx)
	if len(f.stuck()) != 2 {
		t.Fatal("resumed while a job holds the instance")
	}
	release()

	s.resumeLeftovers(ctx)
	check("after restart")

	f.paused["other"] = true
	s.resumeLeftovers(ctx)
	if !f.paused["other"] {
		t.Fatal("sweep resumed a pause it did not record")
	}
	delete(f.paused, "other")

	s.notePause(ctx, row.ID, "RESUME", true)
	s.resumeLeftovers(ctx)
	check("stale mark on a pooler that is not paused")
}

type unreadableSettings struct {
	db.DBTX
	fail bool
}

func (u *unreadableSettings) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if u.fail && strings.Contains(query, "FROM settings") {
		return u.DBTX.QueryRowContext(ctx, "SELECT value FROM settings_unreadable")
	}
	return u.DBTX.QueryRowContext(ctx, query, args...)
}

func TestPauseMarksSurviveAFailedRead(t *testing.T) {
	start, _, row := pauseRig(t)
	ctx := t.Context()
	s := start()
	s.notePause(ctx, row.ID, "RESUME", true)
	real := *s.deps.Store
	flaky := &unreadableSettings{DBTX: real.DB}
	broken := real
	broken.Q = db.New(flaky)
	s.deps.Store = &broken
	for _, step := range []struct {
		name   string
		resume string
		on     bool
	}{{"another pause", "RESUME app", true}, {"resume of the other", "RESUME app", false}, {"resume of the first", "RESUME", false}} {
		flaky.fail = true
		s.notePause(ctx, row.ID, step.resume, step.on)
		flaky.fail = false
		marks, err := s.pausedOf(ctx, row.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(marks, "RESUME") {
			t.Fatalf("%s: a failed read dropped the recorded pause: %v", step.name, marks)
		}
	}
}
