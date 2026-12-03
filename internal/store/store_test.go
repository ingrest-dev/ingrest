package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestMigrateAndTimes(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if v, err := s.Q.GetSetting(ctx, "systasks.paused"); err != nil || v != `["vulns.scan"]` {
		t.Fatalf("fresh install paused tasks: %q %v", v, err)
	}
	now := Now()
	err = s.Q.CreateSession(ctx, db.CreateSessionParams{
		ID: "a", TokenHash: []byte{1}, CsrfToken: "c", IP: "127.0.0.1", UserAgent: "ua",
		CreatedAt: now, LastSeenAt: now, ExpiresAt: now.Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Q.GetSessionByHash(ctx, []byte{1})
	if err != nil {
		t.Fatal(err)
	}
	if !got.ExpiresAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("expires_at round trip: %v", got.ExpiresAt)
	}
	if err := s.Q.DeleteExpiredSessions(ctx, db.DeleteExpiredSessionsParams{ExpiresAt: now.Add(2 * time.Hour), LastSeenAt: now, CreatedAt: now.Add(-24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Q.GetSessionByHash(ctx, []byte{1}); err == nil {
		t.Fatal("expected session to be deleted")
	}
	if err := s.Backup(ctx, filepath.Join(t.TempDir(), "backup.db")); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateSkipsOnlyACurrentDatabase(t *testing.T) {
	ctx := t.Context()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	count, newest := knownMigrations()
	if st.upToDate(ctx, count, newest) {
		t.Fatal("an empty database counts as current")
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if !st.upToDate(ctx, count, newest) {
		t.Fatal("a migrated database is not current")
	}
	if _, err := st.DB.ExecContext(ctx, "DELETE FROM goose_db_version WHERE version_id = (SELECT MAX(version_id) FROM goose_db_version)"); err != nil {
		t.Fatal(err)
	}
	if st.upToDate(ctx, count, newest) {
		t.Fatal("a missing migration went unnoticed")
	}
}

func TestMigrateRefusesANewerDatabase(t *testing.T) {
	ctx := t.Context()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	fresh := versions(t, st)
	_, newest := knownMigrations()
	if _, err := st.DB.ExecContext(ctx, "INSERT INTO goose_db_version (version_id, is_applied) VALUES (?, 1)", newest+1); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := st.Migrate(ctx); err == nil || !strings.Contains(err.Error(), "run a newer panel") {
			t.Fatalf("a newer database was accepted: %v", err)
		}
	}
	if _, err := st.DB.ExecContext(ctx, "DELETE FROM goose_db_version WHERE version_id = ?", newest+1); err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if got := versions(t, st); !slices.Equal(got, fresh) {
		t.Fatalf("versions %v, want %v", got, fresh)
	}
}

func TestMigrateRefusesThePreSquashChain(t *testing.T) {
	ctx := t.Context()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.DB.ExecContext(ctx, "CREATE TABLE goose_db_version (id INTEGER PRIMARY KEY AUTOINCREMENT, version_id INTEGER NOT NULL, is_applied INTEGER NOT NULL, tstamp TIMESTAMP DEFAULT (datetime('now')))"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.ExecContext(ctx, "INSERT INTO goose_db_version (version_id, is_applied) VALUES (0, 1), (1, 1)"); err != nil {
		t.Fatal(err)
	}
	oldChain(t, st, 65)
	if err := st.Migrate(ctx); err == nil || !strings.Contains(err.Error(), "migration 65") {
		t.Fatalf("the pre-squash chain was accepted: %v", err)
	}
}

func TestMigrateRefusesTheSecondPreSquashChain(t *testing.T) {
	ctx := t.Context()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.DB.ExecContext(ctx, "CREATE TABLE goose_db_version (id INTEGER PRIMARY KEY AUTOINCREMENT, version_id INTEGER NOT NULL, is_applied INTEGER NOT NULL, tstamp TIMESTAMP DEFAULT (datetime('now')))"); err != nil {
		t.Fatal(err)
	}
	for v := int64(0); v <= 29; v++ {
		if _, err := st.DB.ExecContext(ctx, "INSERT INTO goose_db_version (version_id, is_applied) VALUES (?, 1)", v); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := st.Migrate(ctx); err == nil || !strings.Contains(err.Error(), "migration 29") || !strings.Contains(err.Error(), "reinstall") {
			t.Fatalf("the chain before the second squash was accepted: %v", err)
		}
	}
}

func oldChain(t *testing.T, st *Store, head int64) {
	t.Helper()
	for v := int64(2); v <= head; v++ {
		if v == 47 {
			continue
		}
		if _, err := st.DB.ExecContext(t.Context(), "INSERT INTO goose_db_version (version_id, is_applied) VALUES (?, 1)", v); err != nil {
			t.Fatal(err)
		}
	}
}

func versions(t *testing.T, st *Store) []int64 {
	t.Helper()
	rows, err := st.DB.QueryContext(t.Context(), "SELECT version_id FROM goose_db_version ORDER BY version_id")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []int64
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestOpenMigratedRefusesANewerDatabase(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "db")
	st, err := OpenMigrated(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if got := versions(t, st); len(got) == 0 {
		t.Fatal("no migrations applied")
	}
	_, newest := knownMigrations()
	if _, err := st.DB.ExecContext(ctx, "INSERT INTO goose_db_version (version_id, is_applied) VALUES (?, 1)", newest+1); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if st, err := OpenMigrated(ctx, path); err == nil || st != nil || !strings.Contains(err.Error(), "run a newer panel") {
		t.Fatalf("a newer database was accepted: %v", err)
	}
}

func TestIsUniqueViolationReadsTheCode(t *testing.T) {
	ctx := t.Context()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if _, err := st.DB.ExecContext(ctx, "CREATE TABLE u (id TEXT PRIMARY KEY, name TEXT NOT NULL UNIQUE, n INTEGER CHECK (n > 0))"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.ExecContext(ctx, "INSERT INTO u VALUES ('a', 'x', 1)"); err != nil {
		t.Fatal(err)
	}
	insert := func(q string) error {
		_, err := st.DB.ExecContext(ctx, q)
		return err
	}
	for name, c := range map[string]struct {
		err  error
		want bool
	}{
		"unique":      {insert("INSERT INTO u VALUES ('b', 'x', 1)"), true},
		"primary key": {insert("INSERT INTO u VALUES ('a', 'y', 1)"), true},
		"wrapped":     {fmt.Errorf("create: %w", insert("INSERT INTO u VALUES ('c', 'x', 1)")), true},
		"not null":    {insert("INSERT INTO u VALUES ('d', NULL, 1)"), false},
		"check":       {insert("INSERT INTO u VALUES ('e', 'z', 0)"), false},
		"text only":   {errors.New("UNIQUE constraint failed: u.name"), false},
		"nil":         {nil, false},
	} {
		if got := IsUniqueViolation(c.err); got != c.want {
			t.Errorf("%s: %v gives %v", name, c.err, got)
		}
	}
}

func TestLocalRowHidesOtherNodes(t *testing.T) {
	gone := errors.New("gone")
	broken := errors.New("broken")
	for _, c := range []struct {
		node string
		err  error
		want error
	}{
		{LocalNode, nil, nil},
		{"n1", nil, gone},
		{"", sql.ErrNoRows, gone},
		{"", broken, broken},
		{"n1", broken, broken},
	} {
		r, err := LocalRow(7, c.node, c.err, gone)
		if !errors.Is(err, c.want) || (c.want == nil && err != nil) || r != 7 {
			t.Errorf("node %q err %v: got %d %v, want %v", c.node, c.err, r, err, c.want)
		}
	}
}

func TestForeignMigrationOnceTheChainGrows(t *testing.T) {
	old := []int64{}
	for v := int64(1); v <= 29; v++ {
		old = append(old, v)
	}
	known := []int64{1, 30}
	renumbered := old[:3]
	cases := []struct {
		name    string
		applied []int64
		marked  bool
		known   []int64
		want    string
	}{
		{"fresh", nil, false, known, ""},
		{"current", []int64{1, 30}, true, known, ""},
		{"one behind", []int64{1}, true, known, ""},
		{"old chain below the newest", old, true, known, "migration 2,"},
		{"old chain above the newest", append(old, 31), true, known, "run a newer panel"},
		{"old chain without the mark", old, false, known, "before the November 2026 squash"},
		{"old chain with reused numbers", renumbered, false, renumbered, "before the November 2026 squash"},
		{"new chain with the same numbers", renumbered, true, renumbered, ""},
	}
	for _, c := range cases {
		err := foreignMigration(c.applied, c.known, c.known[len(c.known)-1], c.marked)
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Fatalf("%s: %v, want %q", c.name, err, c.want)
		}
	}
}

func TestFreshDatabaseCarriesTheChainMark(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	st, err := OpenMigrated(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	var mark int64
	if err := st.DB.QueryRowContext(t.Context(), "PRAGMA user_version").Scan(&mark); err != nil || mark != chainMark {
		t.Fatalf("user_version %d, want %d: %v", mark, chainMark, err)
	}
	snapshot := filepath.Join(t.TempDir(), "snapshot.db")
	if err := st.Backup(t.Context(), snapshot); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, snapshot} {
		again, err := OpenMigrated(t.Context(), p)
		if err != nil {
			t.Fatalf("%s was refused on reopen: %v", filepath.Base(p), err)
		}
		_ = again.Close()
	}
}
