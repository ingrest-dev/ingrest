package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/ncruces/go-sqlite3"
	_ "github.com/ncruces/go-sqlite3/driver"
	"github.com/pressly/goose/v3"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const LocalNode = "local"

func LocalRow[T any](r T, node string, err error, notFound error) (T, error) {
	if errors.Is(err, sql.ErrNoRows) || (err == nil && node != LocalNode) {
		return r, notFound
	}
	return r, err
}

//go:embed migrations/*.sql
var migrations embed.FS

type Store struct {
	DB *sql.DB
	Q  *db.Queries
}

func Open(ctx context.Context, path string) (*Store, error) {
	q := url.Values{}
	q.Set("_timefmt", "sqlite")
	q.Set("_txlock", "immediate")
	q.Add("_pragma", "busy_timeout(10000)")
	q.Add("_pragma", "journal_mode(wal)")
	q.Add("_pragma", "synchronous(normal)")
	q.Add("_pragma", "foreign_keys(on)")
	conn, err := sql.Open("sqlite3", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	conn.SetMaxOpenConns(8)
	conn.SetConnMaxIdleTime(5 * time.Minute)
	if err := conn.PingContext(ctx); err != nil {
		conn.Close()
		return nil, fmt.Errorf("open database %s: %w", path, err)
	}
	return &Store{DB: conn, Q: db.New(conn)}, nil
}

func OpenMigrated(ctx context.Context, path string) (*Store, error) {
	st, err := Open(ctx, path)
	if err != nil {
		return nil, err
	}
	if err := st.Migrate(ctx); err != nil {
		st.Close()
		return nil, err
	}
	return st, nil
}

func (s *Store) Migrate(ctx context.Context) error {
	count, newest := knownMigrations()
	if err := s.refuseForeign(ctx, newest); err != nil {
		return err
	}
	if s.upToDate(ctx, count, newest) {
		return nil
	}
	p, err := goose.NewProvider(goose.DialectSQLite3, s.DB, migrationsFS())
	if err != nil {
		return err
	}
	if _, err := p.Up(ctx); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	return nil
}

func NewestMigration() int64 {
	_, v := knownMigrations()
	return v
}

func Migrations() []int64 {
	files, err := fs.ReadDir(migrations, "migrations")
	if err != nil {
		return nil
	}
	out := make([]int64, 0, len(files))
	for _, f := range files {
		head, _, _ := strings.Cut(f.Name(), "_")
		if v, err := strconv.ParseInt(head, 10, 64); err == nil {
			out = append(out, v)
		}
	}
	slices.Sort(out)
	return out
}

func knownMigrations() (int64, int64) {
	known := Migrations()
	if len(known) == 0 {
		return 0, 0
	}
	return int64(len(known)), known[len(known)-1]
}

func (s *Store) upToDate(ctx context.Context, count, newest int64) bool {
	if newest == 0 {
		return false
	}
	var applied, latest int64
	err := s.DB.QueryRowContext(ctx, "SELECT COUNT(*), COALESCE(MAX(version_id), 0) FROM goose_db_version WHERE is_applied AND version_id > 0").Scan(&applied, &latest)
	return err == nil && applied == count && latest == newest
}

func (s *Store) SchemaVersion(ctx context.Context) (int64, error) {
	var v int64
	err := s.DB.QueryRowContext(ctx, "SELECT COALESCE(MAX(version_id), 0) FROM goose_db_version WHERE is_applied").Scan(&v)
	return v, err
}

func (s *Store) refuseForeign(ctx context.Context, newest int64) error {
	var tables int64
	if err := s.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'goose_db_version'").Scan(&tables); err != nil || tables == 0 {
		return err
	}
	rows, err := s.DB.QueryContext(ctx, "SELECT DISTINCT version_id FROM goose_db_version WHERE is_applied AND version_id > 0 ORDER BY version_id")
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	var applied []int64
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			return err
		}
		applied = append(applied, v)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var mark int64
	if err := s.DB.QueryRowContext(ctx, "PRAGMA user_version").Scan(&mark); err != nil {
		return err
	}
	return foreignMigration(applied, Migrations(), newest, mark == chainMark)
}

const chainMark = 20261129

func CheckChain(ctx context.Context, path string) error {
	if _, err := os.Stat(path); err != nil {
		return err
	}
	st, err := Open(ctx, path)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	_, newest := knownMigrations()
	return st.refuseForeign(ctx, newest)
}

func foreignMigration(applied, known []int64, newest int64, marked bool) error {
	if len(applied) == 0 {
		return nil
	}
	if !marked {
		return fmt.Errorf("migrate: the database is at migration %d of a chain from before the November 2026 squash; reinstall the panel", applied[len(applied)-1])
	}
	if applied[len(applied)-1] > newest {
		return fmt.Errorf("migrate: the database is at migration %d, this panel knows migrations up to %d; run a newer panel", applied[len(applied)-1], newest)
	}
	for _, v := range applied {
		if !slices.Contains(known, v) {
			return fmt.Errorf("migrate: the database has migration %d, which this panel does not know; reinstall if the database predates the November 2026 squash of the migration chain", v)
		}
	}
	return nil
}

func (s *Store) Tx(ctx context.Context, fn func(q *db.Queries) error) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(s.Q.WithTx(tx)); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func (s *Store) Backup(ctx context.Context, dest string) error {
	_, err := s.DB.ExecContext(ctx, "VACUUM INTO ?", dest)
	return err
}

func (s *Store) Close() error { return s.DB.Close() }

func ValidID(id string) bool {
	u, err := uuid.Parse(id)
	return err == nil && u.String() == id
}

func Now() time.Time { return time.Now().UTC().Truncate(time.Second) }

func NullTime(t time.Time) sql.NullTime { return sql.NullTime{Time: t, Valid: true} }

func IsUniqueViolation(err error) bool {
	return errors.Is(err, sqlite3.CONSTRAINT_UNIQUE) || errors.Is(err, sqlite3.CONSTRAINT_PRIMARYKEY)
}

func LogErr(what string, err error) {
	if err != nil {
		slog.Error(what, "err", err)
	}
}
