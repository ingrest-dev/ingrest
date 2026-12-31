package postgres

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	readerRole        = "ingrest_reader"
	defaultQueryRows  = 100
	maxQueryRows      = 1000
	maxQueryCell      = 4 << 10
	maxQueryBytes     = 8 << 20
	maxQueryMessage   = 32 << 20
	maxExecSQL        = 1 << 20
	maxReaders        = 5
	minReaderVersion  = 100000
	grantBatch        = 200
	cellCost          = 8
	queryTimeout      = 30 * time.Second
	terminateTimeout  = 5 * time.Second
	dropReaderTimeout = 15 * time.Second
	defaultExecTime   = 60
)

const (
	createReaderIfMissing = `DO $$ BEGIN
		IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'ingrest_reader') THEN CREATE ROLE ingrest_reader NOLOGIN; END IF;
	END $$`
	readerSchemas = `SELECT quote_ident(n.nspname) FROM pg_namespace n
		WHERE n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'
		AND has_schema_privilege(current_user, n.oid, 'USAGE WITH GRANT OPTION')
		AND NOT has_schema_privilege($1, n.oid, 'USAGE') ORDER BY 1`
	readerRelations = `SELECT quote_ident(n.nspname) || '.' || quote_ident(c.relname) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind IN (%s) AND n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'
		AND has_table_privilege(current_user, c.oid, 'SELECT WITH GRANT OPTION')
		AND NOT has_table_privilege($1, c.oid, 'SELECT') ORDER BY 1`
)

var copyInRe = regexp.MustCompile(`(?is)\bCOPY\b[^;]*\bFROM\s+STDIN\b`)

type PgQueryInput struct {
	SQL     string `json:"sql" minLength:"1" maxLength:"65536" doc:"One statement. It runs in a read-only transaction as a role that can only read"`
	MaxRows int    `json:"max_rows,omitempty" minimum:"1" maximum:"1000" doc:"Rows to return, default 100"`
}

type PgExecInput struct {
	SQL     string `json:"sql" minLength:"1" maxLength:"1048576" doc:"One or more statements. Several statements run in one transaction unless they contain their own COMMIT"`
	MaxRows int    `json:"max_rows,omitempty" minimum:"1" maximum:"1000" doc:"Rows to return per statement, default 100"`
	Timeout int    `json:"timeout,omitempty" minimum:"1" maximum:"300" doc:"Seconds to wait, default 60"`

	Superuser bool `json:"superuser,omitempty" doc:"Run as the instance administrator. Triggers, views, checks and other functions that apps made in this database then run with administrator rights over the whole instance: use it only when the statement needs them and you trust the code in the database"`
}

type PgResult struct {
	Tag       string      `json:"tag,omitempty" doc:"Command tag such as SELECT 3 or UPDATE 12; empty when the result was cut"`
	Columns   []string    `json:"columns"`
	Rows      [][]*string `json:"rows" doc:"Values as PostgreSQL prints them; null is NULL. Values over 4 KiB are cut"`
	Truncated bool        `json:"truncated,omitempty" doc:"Rows were left out at max_rows or at 8 MiB of text: narrow the query"`
	Cut       bool        `json:"cut,omitempty" doc:"At least one value was cut at 4 KiB"`
}

type PgExecResult struct {
	Results []PgResult `json:"results" doc:"One result per statement"`
}

func cell(v []byte) *string {
	if v == nil {
		return nil
	}
	if len(v) > maxQueryCell {
		v = v[:maxQueryCell]
		for len(v) > 0 && !utf8.Valid(v[len(v)-1:]) && !utf8.Valid(v) {
			v = v[:len(v)-1]
		}
	}
	out := strings.ToValidUTF8(string(v), "�")
	return &out
}

func (p *PgResult) add(raw [][]byte, limit int, budget *int) bool {
	if len(p.Rows) >= limit || *budget <= 0 {
		p.Truncated = true
		return false
	}
	row := make([]*string, len(raw))
	for i, v := range raw {
		row[i] = cell(v)
		*budget -= cellCost
		if row[i] != nil {
			*budget -= len(*row[i])
		}
		if len(v) > maxQueryCell {
			p.Cut = true
		}
	}
	p.Rows = append(p.Rows, row)
	return true
}

func columns(fields []pgconn.FieldDescription) []string {
	out := make([]string, len(fields))
	for i, f := range fields {
		out[i] = f.Name
	}
	return out
}

func rowLimit(n int) int {
	if n < 1 {
		return defaultQueryRows
	}
	return min(n, maxQueryRows)
}

func auditSQL(ctx context.Context, sql string) {
	audit.Detail(ctx, "sql", audit.SQL(sql))
	audit.Detail(ctx, "sql_sha256", audit.SQLHash(sql))
}

func limitBody(conn *pgx.Conn) { conn.PgConn().Frontend().SetMaxBodyLen(maxQueryMessage) }

func tooLarge(err error) bool {
	var e *pgproto3.ExceededMaxBodyLenErr
	return errors.As(err, &e)
}

func (s *Service) lockReader(ctx context.Context, id string) (func(), error) {
	return lockIn(ctx, &s.readerLocks, id)
}

func (s *Service) lockRoles(ctx context.Context, id string) (func(), error) {
	return lockIn(ctx, &s.roleLocks, id)
}

func lockIn(ctx context.Context, locks *sync.Map, id string) (func(), error) {
	v, _ := locks.LoadOrStore(id, make(chan struct{}, 1))
	lock := v.(chan struct{})
	select {
	case lock <- struct{}{}:
		return func() { <-lock }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type readerState struct {
	super, createRole, standby bool
	version                    int
	expires                    string
}

func readState(ctx context.Context, tx pgx.Tx) (readerState, error) {
	var st readerState
	err := tx.QueryRow(ctx, `SELECT r.rolsuper, r.rolcreaterole, pg_is_in_recovery(), current_setting('server_version_num')::int, (now() + interval '1 minute')::text
		FROM pg_roles r WHERE r.rolname = current_user`).Scan(&st.super, &st.createRole, &st.standby, &st.version, &st.expires)
	return st, err
}

func (st readerState) check(admin string) error {
	switch {
	case st.version < minReaderVersion:
		return &SQLError{Msg: fmt.Sprintf("SQL tools need PostgreSQL 10 or newer, this server is %d", st.version/10000)}
	case st.standby:
		return &SQLError{Msg: "this server is a standby or is recovering, and the read role cannot be set up there; query the primary"}
	case !st.super && !st.createRole:
		return &SQLError{Msg: fmt.Sprintf("the instance administrator %s needs SUPERUSER or CREATEROLE to set up the read role", admin)}
	}
	return nil
}

func readerAttrs(st readerState, verifier string) string {
	attrs := "LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS"
	if !st.super {
		attrs = "LOGIN"
	}
	return fmt.Sprintf("ALTER ROLE %s %s CONNECTION LIMIT %d VALID UNTIL %s PASSWORD %s", ident(readerRole), attrs, maxReaders, literal(st.expires), literal(verifier))
}

func ensureReaderRole(ctx context.Context, tx pgx.Tx, st readerState) error {
	var exists, risky bool
	err := tx.QueryRow(ctx, "SELECT count(*) > 0, coalesce(bool_or(rolsuper OR rolbypassrls), false) FROM pg_roles WHERE rolname = $1", readerRole).Scan(&exists, &risky)
	if err != nil {
		return err
	}
	if risky && !st.super {
		return &SQLError{Msg: fmt.Sprintf("the role %s has SUPERUSER or BYPASSRLS and the instance administrator cannot remove them; drop the role or remove them by hand", readerRole)}
	}
	if !exists {
		_, err = tx.Exec(ctx, "CREATE ROLE "+ident(readerRole)+" NOLOGIN")
	}
	return err
}

func dropReadAll(ctx context.Context, tx pgx.Tx) error {
	const member = `SELECT EXISTS (SELECT 1 FROM pg_auth_members m JOIN pg_roles g ON g.oid = m.roleid JOIN pg_roles u ON u.oid = m.member WHERE g.rolname = 'pg_read_all_data' AND u.rolname = $1)`
	var held bool
	if err := tx.QueryRow(ctx, member, readerRole).Scan(&held); err != nil || !held {
		return err
	}
	if _, err := tx.Exec(ctx, "REVOKE pg_read_all_data FROM "+ident(readerRole)); err != nil {
		return err
	}
	if err := tx.QueryRow(ctx, member, readerRole).Scan(&held); err != nil {
		return err
	}
	if held {
		return &SQLError{Msg: fmt.Sprintf("the role %s still holds pg_read_all_data, granted by another role; revoke it by hand", readerRole)}
	}
	return nil
}

func grantInBatches(ctx context.Context, tx pgx.Tx, format string, names []string) error {
	for batch := range slices.Chunk(names, grantBatch) {
		if _, err := tx.Exec(ctx, fmt.Sprintf(format, strings.Join(batch, ", "), ident(readerRole))); err != nil {
			return err
		}
	}
	return nil
}

func listIdents(ctx context.Context, tx pgx.Tx, query string) ([]string, error) {
	rows, err := tx.Query(ctx, query, readerRole)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func grantReader(ctx context.Context, tx pgx.Tx) error {
	var connect bool
	if err := tx.QueryRow(ctx, "SELECT has_database_privilege($1, current_database(), 'CONNECT')", readerRole).Scan(&connect); err != nil {
		return err
	}
	if !connect {
		var name string
		if err := tx.QueryRow(ctx, "SELECT current_database()").Scan(&name); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf("GRANT CONNECT ON DATABASE %s TO %s", ident(name), ident(readerRole))); err != nil {
			return err
		}
	}
	schemas, err := listIdents(ctx, tx, readerSchemas)
	if err != nil {
		return err
	}
	if err := grantInBatches(ctx, tx, "GRANT USAGE ON SCHEMA %s TO %s", schemas); err != nil {
		return err
	}
	tables, err := listIdents(ctx, tx, fmt.Sprintf(readerRelations, "'r', 'p', 'v', 'm', 'f'"))
	if err != nil {
		return err
	}
	if err := grantInBatches(ctx, tx, "GRANT SELECT ON TABLE %s TO %s", tables); err != nil {
		return err
	}
	sequences, err := listIdents(ctx, tx, fmt.Sprintf(readerRelations, "'S'"))
	if err != nil {
		return err
	}
	return grantInBatches(ctx, tx, "GRANT SELECT ON SEQUENCE %s TO %s", sequences)
}

func prepareReader(ctx context.Context, conn *pgx.Conn, admin, verifier string) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	st, err := readState(ctx, tx)
	if err != nil {
		return err
	}
	if err := st.check(admin); err != nil {
		return err
	}
	steps := []func() error{
		func() error { _, err := tx.Exec(ctx, "SET LOCAL lock_timeout = '5s'"); return err },
		func() error { return ensureReaderRole(ctx, tx, st) },
		func() error { _, err := tx.Exec(ctx, readerAttrs(st, verifier)); return err },
		func() error { return dropReadAll(ctx, tx) },
		func() error { return grantReader(ctx, tx) },
		func() error { return tx.Commit(ctx) },
	}
	for _, step := range steps {
		if err := step(); err != nil {
			return readerErr(err)
		}
	}
	return nil
}

func readerErr(err error) error {
	var se *SQLError
	if errors.As(err, &se) {
		return err
	}
	return fmt.Errorf("prepare the read role: %w", sqlErr(err))
}

func readerConnErr(r db.PgInstance, err error, probe func() error) error {
	var pe *pgconn.PgError
	if !errors.As(err, &pe) {
		return connFailure(err, probe)
	}
	switch pe.Code {
	case "53300":
		return fmt.Errorf("%w: at most %d read queries run at a time", ErrBusy, maxReaders)
	case "28000":
		if r.Kind == KindManaged {
			return &SQLError{Msg: fmt.Sprintf("pg_hba.conf has no rule for %s; apply the access preset of this instance again", readerRole)}
		}
		return &SQLError{Msg: fmt.Sprintf("pg_hba.conf has no rule for %s; add one for the panel address", readerRole)}
	}
	return connFailure(err, probe)
}

func (s *Service) readerConn(ctx context.Context, r db.PgInstance, database string) (*pgx.Conn, error) {
	unlock, err := s.lockReader(ctx, r.ID)
	if err != nil {
		return nil, err
	}
	defer unlock()
	pw := generatePassword()
	verifier, err := scramVerifier(pw)
	if err != nil {
		return nil, err
	}
	err = s.withRow(ctx, r, database, func(conn *pgx.Conn) error { return prepareReader(ctx, conn, r.Username, verifier) })
	if err != nil {
		return nil, err
	}
	cfg, err := pgx.ParseConfig(connString(r.Host, int(r.Port), readerRole, pw, database, r.Sslmode))
	if err != nil {
		return nil, err
	}
	cfg.RuntimeParams["statement_timeout"] = strconv.FormatInt((queryTimeout + time.Second).Milliseconds(), 10)
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, readerConnErr(r, err, func() error { return s.connState(ctx, r) })
	}
	limitBody(conn)
	return conn, nil
}

func (s *Service) dropReader(ctx context.Context, r db.PgInstance) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dropReaderTimeout)
	defer cancel()
	err := s.withRow(ctx, r, "", func(conn *pgx.Conn) error {
		var exists bool
		if err := conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)", readerRole).Scan(&exists); err != nil || !exists {
			return err
		}
		names, err := databases(ctx, conn)
		if err != nil {
			return err
		}
		for _, name := range names {
			if err := s.withRow(ctx, r, name, func(c *pgx.Conn) error {
				_, err := c.Exec(ctx, "DROP OWNED BY "+ident(readerRole))
				return err
			}); err != nil {
				slog.Warn("read role grants not removed", "instance", r.ID, "database", name, "err", err)
			}
		}
		if _, err := conn.Exec(ctx, "DROP ROLE "+ident(readerRole)); err == nil {
			return nil
		}
		_, err = conn.Exec(ctx, "ALTER ROLE "+ident(readerRole)+" NOLOGIN")
		return err
	})
	if err != nil {
		slog.Warn("read role not removed", "instance", r.ID, "err", err)
	}
}

func (s *Service) terminate(r db.PgInstance, database, role string, pid uint32) {
	ctx, cancel := context.WithTimeout(context.Background(), terminateTimeout)
	defer cancel()
	err := s.withRow(ctx, r, database, func(conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE pid = $1 AND usename = $2", int64(pid), role)
		return err
	})
	if err != nil {
		slog.Warn("postgres backend not terminated", "instance", r.ID, "pid", pid, "err", err)
	}
}

func (s *Service) Query(ctx context.Context, id, database string, in PgQueryInput) (*PgResult, error) {
	r, err := s.row(ctx, id)
	if err != nil {
		return nil, err
	}
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	conn, err := s.readerConn(ctx, r, database)
	if err != nil {
		return nil, err
	}
	finished := false
	pid := conn.PgConn().PID()
	defer func() {
		closeConn(conn)
		if !finished {
			s.terminate(r, database, readerRole, pid)
		}
	}()
	fail := func(err, shown error) error {
		finished = serverAnswered(err)
		if lostOn(ctx, conn, err) {
			return s.connLost(parent, r, shown)
		}
		return shown
	}
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fail(err, sqlErr(err))
	}
	rows, err := tx.Query(ctx, in.SQL, pgx.QueryResultFormats{pgx.TextFormatCode})
	if err != nil {
		return nil, fail(err, querySQLErr(err, in.SQL))
	}
	defer rows.Close()
	limit := rowLimit(in.MaxRows)
	budget := maxQueryBytes
	out := &PgResult{Columns: columns(rows.FieldDescriptions()), Rows: [][]*string{}}
	for rows.Next() {
		if !out.add(rows.RawValues(), limit, &budget) {
			cancel()
			return out, nil
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fail(err, querySQLErr(err, in.SQL))
	}
	finished = true
	out.Tag = rows.CommandTag().String()
	if strings.HasPrefix(out.Tag, "COPY") {
		return nil, &SQLError{Msg: "COPY returns no rows here; use SELECT"}
	}
	return out, nil
}

func serverAnswered(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe)
}

func querySQLErr(err error, sql string) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		if pe.Code == "42501" {
			return &SQLError{Msg: pe.Message + "; the read role sees what the instance administrator can grant, system catalogs with credentials stay closed"}
		}
		return &SQLError{Msg: sqlErr(err).Error() + errorAt(pe, sql), Code: pe.Code}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &SQLError{Msg: fmt.Sprintf("the query did not finish within %s", queryTimeout)}
	}
	if tooLarge(err) {
		return &SQLError{Msg: fmt.Sprintf("a row is over %d MiB; select fewer or shorter columns", maxQueryMessage>>20)}
	}
	return &SQLError{Msg: err.Error()}
}

func (s *Service) Execute(ctx context.Context, id, database string, in PgExecInput) (*PgExecResult, error) {
	if copyInRe.MatchString(audit.MaskSQL(in.SQL)) {
		return nil, invalid("sql", "COPY FROM STDIN cannot run here; use INSERT or COPY from a file on the server")
	}
	r, err := s.row(ctx, id)
	if err != nil {
		return nil, err
	}
	parent := ctx
	seconds := in.Timeout
	if seconds < 1 {
		seconds = defaultExecTime
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(seconds)*time.Second)
	defer cancel()
	conn, run, err := s.consoleConn(ctx, r, database, in.Superuser, time.Duration(seconds)*time.Second+runRoleSpare)
	if err != nil {
		return nil, err
	}
	limitBody(conn)
	finished := false
	pid := conn.PgConn().PID()
	defer func() {
		closeConn(conn)
		switch {
		case run != nil:
			s.dropRun(ctx, r, run)
		case !finished:
			s.terminate(r, database, r.Username, pid)
		}
	}()
	limit := rowLimit(in.MaxRows)
	budget := maxQueryBytes
	out := &PgExecResult{Results: []PgResult{}}
	fail := func(err error, sql string) error {
		finished = serverAnswered(err)
		shown := execErr(err, out, seconds, sql, run)
		if lostOn(ctx, conn, err) {
			return s.connLost(parent, r, shown)
		}
		return shown
	}
	res := conn.PgConn().Exec(ctx, in.SQL)
	defer func() { _ = res.Close() }()
	for res.NextResult() {
		rr := res.ResultReader()
		cur := PgResult{Columns: columns(rr.FieldDescriptions()), Rows: [][]*string{}}
		for rr.NextRow() {
			cur.add(rr.Values(), limit, &budget)
		}
		tag, err := rr.Close()
		if err != nil {
			return nil, fail(err, in.SQL)
		}
		cur.Tag = tag.String()
		out.Results = append(out.Results, cur)
	}
	if err := res.Close(); err != nil {
		return nil, fail(err, in.SQL)
	}
	finished = true
	return out, nil
}

func (s *Service) consoleConn(ctx context.Context, r db.PgInstance, database string, super bool, ttl time.Duration) (*pgx.Conn, *runLogin, error) {
	admin, err := s.connect(ctx, r, database)
	if err != nil {
		return nil, nil, missingDB(err, database)
	}
	var rights dbRights
	if !super {
		rights, err = rightsOf(ctx, admin, database)
	}
	if err == nil && !rights.adminSuper {
		if err = setConsolePath(ctx, admin); err == nil {
			return admin, nil, nil
		}
	}
	lost := lostOn(ctx, admin, err)
	closeConn(admin)
	switch {
	case lost:
		return nil, nil, s.connLost(ctx, r, sqlErr(err))
	case errors.Is(err, ErrMissing):
		return nil, nil, err
	case err != nil:
		return nil, nil, &ExecError{Msg: sqlErr(err).Error()}
	case rights.standby:
		return nil, nil, &SQLError{Msg: "this server is a standby or is recovering, and a temporary role cannot be made there; run the statement on the primary, or repeat it with superuser: true to read as the administrator"}
	case rights.ownerSuper:
		return nil, nil, &SQLError{Msg: fmt.Sprintf("database %s belongs to %s, which has administrator rights, so there is no ordinary owner to run the statement as; give the database an ordinary owner, or repeat with superuser: true", database, rights.owner)}
	}
	run, err := s.newRun(ctx, r, rights.owner, ttl)
	if err != nil {
		return nil, nil, err
	}
	conn, err := s.connectRun(ctx, r, run, database, nil)
	if err == nil {
		if err = setConsolePath(ctx, conn); err != nil {
			closeConn(conn)
		}
	}
	if err != nil {
		s.dropRun(ctx, r, run)
		return nil, nil, missingDB(err, database)
	}
	return conn, run, nil
}

func setConsolePath(ctx context.Context, conn *pgx.Conn) error {
	var def string
	if err := conn.QueryRow(ctx, "SELECT reset_val FROM pg_catalog.pg_settings WHERE name = 'search_path'", pgx.QueryExecModeSimpleProtocol).Scan(&def); err != nil {
		return err
	}
	_, err := conn.Exec(ctx, "SELECT pg_catalog.set_config('search_path', $1, false)", pgx.QueryExecModeSimpleProtocol, consolePath(def))
	return err
}

func consolePath(def string) string {
	names, ok := splitIdents(def)
	if !ok {
		return `"$user", public`
	}
	var kept []string
	for _, n := range names {
		if n == "pg_catalog" || strings.HasPrefix(n, "pg_temp") {
			continue
		}
		kept = append(kept, `"`+strings.ReplaceAll(n, `"`, `""`)+`"`)
	}
	return strings.Join(kept, ", ")
}

const identSpace = " \t\n\r\f\v"

func splitIdents(s string) ([]string, bool) {
	var out []string
	i := 0
	space := func() {
		for i < len(s) && strings.IndexByte(identSpace, s[i]) >= 0 {
			i++
		}
	}
	space()
	if i == len(s) {
		return nil, true
	}
	for {
		var name string
		var ok bool
		if s[i] == '"' {
			name, i, ok = quotedIdent(s, i+1)
		} else {
			name, i, ok = plainIdent(s, i)
		}
		if !ok {
			return nil, false
		}
		out = append(out, textx.Cut(name, 63))
		space()
		if i == len(s) {
			return out, true
		}
		if s[i] != ',' {
			return nil, false
		}
		i++
		space()
		if i == len(s) {
			return nil, false
		}
	}
}

func quotedIdent(s string, i int) (string, int, bool) {
	var name strings.Builder
	for {
		j := strings.IndexByte(s[i:], '"')
		if j < 0 {
			return "", i, false
		}
		name.WriteString(s[i : i+j])
		i += j + 1
		if i >= len(s) || s[i] != '"' {
			return name.String(), i, name.Len() > 0
		}
		name.WriteByte('"')
		i++
	}
}

func plainIdent(s string, i int) (string, int, bool) {
	start := i
	for i < len(s) && s[i] != ',' && strings.IndexByte(identSpace, s[i]) < 0 {
		i++
	}
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s[start:i]), i, i > start
}

func errorAt(pe *pgconn.PgError, sql string) string {
	n := int(pe.Position) - 1
	if n < 0 || n > utf8.RuneCountInString(sql) || sql == "" {
		return ""
	}
	line, col := 1, 1
	for _, r := range sql {
		if n == 0 {
			break
		}
		n--
		col++
		if r == '\n' {
			line, col = line+1, 1
		}
	}
	return fmt.Sprintf(" (line %d, column %d)", line, col)
}

func execErr(err error, out *PgExecResult, seconds int, sql string, run *runLogin) error {
	msg := sqlErr(err).Error()
	if pe, ok := errors.AsType[*pgconn.PgError](err); ok {
		msg += errorAt(pe, sql)
		if pe.Code == "42501" && run != nil {
			msg += fmt.Sprintf("; the statement ran as %s, the owner of the database; what only the administrator may do needs superuser: true", run.owner)
		}
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		msg = fmt.Sprintf("the statement did not finish within %d s; it was canceled", seconds)
	case tooLarge(err):
		msg = fmt.Sprintf("a row is over %d MiB; it was canceled", maxQueryMessage>>20)
	}
	if len(out.Results) == 0 {
		return &ExecError{Msg: msg}
	}
	tags := make([]string, len(out.Results))
	for i, r := range out.Results {
		tags[i] = r.Tag
	}
	return &ExecError{Msg: fmt.Sprintf("%s; finished before it: %s (rolled back unless the script has its own COMMIT)", msg, strings.Join(tags, ", "))}
}

type pgSQLIn[T any] struct {
	ID       string `path:"id" format:"uuid"`
	Database string `path:"database" maxLength:"63"`
	Body     T
}

type pgQueryOut struct {
	Body PgResult
}

type pgExecOut struct {
	Body PgExecResult
}

func registerQuery(r *api.Registry, svc *Service, tag string) {
	api.Register(r, api.Op{
		ID: "queryPgDatabase", Method: http.MethodPost, Path: "/postgres/{id}/databases/{database}/query", Tag: tag, Scope: "postgres:read", Sudo: true, ReadOnly: true,
		Summary:     "Run a read-only SQL query",
		Description: "The recommended way to read data: nothing it runs can change the database. A PostgreSQL started by a stack or app with a port published on the host can be connected with postgres_connect_server (postgres:write, with a login that can create roles). Runs one statement as the panel role ingrest_reader in a read-only transaction. Before each query the role gets SELECT on the tables and sequences of non-system schemas that the instance administrator can grant; catalogs with credentials stay closed. The backend is terminated after 30 seconds. At most 5 queries run at a time and a result holds at most 8 MiB of text. Row-level security still applies. Every query is written to the audit log. The grants show up in pg_dump output.",
	}, func(ctx context.Context, in *pgSQLIn[PgQueryInput]) (*pgQueryOut, error) {
		audit.Force(ctx)
		audit.SetTarget(ctx, in.Database)
		audit.Detail(ctx, "instance", in.ID)
		auditSQL(ctx, in.Body.SQL)
		res, err := svc.Query(ctx, in.ID, in.Database, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		return &pgQueryOut{Body: *res}, nil
	})

	api.Register(r, api.Op{
		ID: "executePgSql", Method: http.MethodPost, Path: "/postgres/{id}/databases/{database}/execute", Tag: tag, Scope: "postgres:write", Sudo: true, Destructive: true, MaxBody: maxExecSQL + 64<<10, ProxyTimeout: 310 * time.Second,
		Summary:     "Run SQL that changes data or schema",
		Description: "Runs the statements as the owner of the database, through a temporary login without administrator rights. With superuser=true they run as the instance administrator instead: needed for roles, server settings, objects of other owners and databases that belong to the administrator, but then triggers, views and functions that apps made in the database get the same rights over the whole instance. Extensions have their own operation, setPgExtension. Several statements run in one transaction unless they contain their own COMMIT. A failed statement returns 409 sql_failed: earlier work may have been committed, so check before running it again. Prefer postgres_query for reading.",
	}, func(ctx context.Context, in *pgSQLIn[PgExecInput]) (*pgExecOut, error) {
		audit.SetTarget(ctx, in.Database)
		audit.Detail(ctx, "instance", in.ID)
		auditSQL(ctx, in.Body.SQL)
		res, err := svc.Execute(ctx, in.ID, in.Database, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		return &pgExecOut{Body: *res}, nil
	})
}
