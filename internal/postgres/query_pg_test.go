package postgres

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/secrets"
)

type liveDB struct {
	svc  *Service
	id   string
	conn *pgx.Conn
	db   string
}

func live(t *testing.T) *liveDB {
	t.Helper()
	addr := os.Getenv("INGREST_TEST_PG")
	if addr == "" {
		t.Skip("set INGREST_TEST_PG to host:port of a throwaway server, user and password postgres")
	}
	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(portText)
	s := newPitrService(t, t.TempDir())
	box, err := secrets.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	s.deps.Box = box
	pw := "postgres"
	ctx := t.Context()
	inst, err := s.Connect(ctx, PgConnectInput{Name: "live", Host: host, Port: port, User: "postgres", Password: &pw, SSLMode: "disable"})
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.row(ctx, inst.ID)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("zz_%d", time.Now().UnixNano())
	admin, err := s.connect(ctx, r, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "CREATE ROLE "+name); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name+" OWNER "+name+" TEMPLATE template0 LOCALE_PROVIDER icu ICU_LOCALE 'und'"); err != nil {
		t.Fatal(err)
	}
	conn, err := s.connect(ctx, r, name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "RESET search_path"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		bg := context.Background()
		closeConn(conn)
		_, _ = admin.Exec(bg, "DROP DATABASE "+name+" WITH (FORCE)")
		_, _ = admin.Exec(bg, "DROP DATABASE "+name)
		_, _ = admin.Exec(bg, "DROP ROLE "+name)
		_, _ = admin.Exec(bg, "DROP OWNED BY zz_cloud CASCADE")
		_, _ = admin.Exec(bg, "DROP ROLE IF EXISTS zz_cloud")
		_, _ = admin.Exec(bg, "DROP ROLE IF EXISTS "+readerRole)
		closeConn(admin)
	})
	return &liveDB{svc: s, id: inst.ID, conn: conn, db: name}
}

func (l *liveDB) exec(t *testing.T, sql string) {
	t.Helper()
	if _, err := l.conn.Exec(t.Context(), sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func (l *liveDB) query(t *testing.T, sql string) *PgResult {
	t.Helper()
	res, err := l.svc.Query(t.Context(), l.id, l.db, PgQueryInput{SQL: sql})
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return res
}

func (l *liveDB) invariants(t *testing.T) {
	t.Helper()
	for _, sql := range []string{"SELECT * FROM pg_authid", "SELECT * FROM pg_shadow", "SELECT * FROM pg_user_mapping", "SELECT * FROM pg_statistic", "SELECT * FROM pg_subscription"} {
		_, err := l.svc.Query(t.Context(), l.id, l.db, PgQueryInput{SQL: sql})
		if err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	var super bool
	var until *time.Time
	err := l.conn.QueryRow(t.Context(), "SELECT rolsuper, rolvaliduntil FROM pg_roles WHERE rolname = $1", readerRole).Scan(&super, &until)
	if err != nil {
		t.Fatal(err)
	}
	if super || until == nil || time.Until(*until) > 2*time.Minute {
		t.Fatalf("role state: super %v until %v", super, until)
	}
}

func TestReaderSequence(t *testing.T) {
	l := live(t)
	l.exec(t, "CREATE SCHEMA app")
	l.exec(t, "CREATE TABLE app.a (id serial, secret text)")
	l.exec(t, "INSERT INTO app.a (secret) VALUES ('x')")
	if res := l.query(t, "SELECT count(*) FROM app.a"); *res.Rows[0][0] != "1" {
		t.Fatalf("got %+v", res)
	}
	l.invariants(t)
	l.exec(t, "CREATE TABLE app.b (v int)")
	l.exec(t, "CREATE SCHEMA other")
	l.exec(t, "CREATE TABLE other.\"Odd name\" (v int)")
	l.exec(t, "CREATE SEQUENCE other.s")
	l.exec(t, "CREATE MATERIALIZED VIEW app.m AS SELECT 1 AS v")
	l.exec(t, "CREATE VIEW app.w AS SELECT 2 AS v")
	for _, sql := range []string{"SELECT * FROM app.b", `SELECT * FROM other."Odd name"`, "SELECT last_value FROM other.s", "SELECT * FROM app.m", "SELECT * FROM app.w"} {
		l.query(t, sql)
		l.invariants(t)
	}
	if _, err := l.svc.Query(t.Context(), l.id, l.db, PgQueryInput{SQL: "INSERT INTO app.b VALUES (1)"}); err == nil {
		t.Fatal("write through the read role")
	}
	if res := l.query(t, "SELECT count(*) FROM app.b"); *res.Rows[0][0] != "0" {
		t.Fatalf("got %+v", res)
	}
}

func TestReaderDropsOldMembership(t *testing.T) {
	l := live(t)
	var has bool
	if err := l.conn.QueryRow(t.Context(), "SELECT current_setting('server_version_num')::int >= 140000").Scan(&has); err != nil {
		t.Fatal(err)
	}
	if !has {
		t.Skip("no pg_read_all_data here")
	}
	l.query(t, "SELECT 1")
	l.exec(t, "GRANT pg_read_all_data TO "+readerRole)
	l.invariants(t)
	if err := l.conn.QueryRow(t.Context(), "SELECT pg_has_role($1, 'pg_read_all_data', 'MEMBER')", readerRole).Scan(&has); err != nil {
		t.Fatal(err)
	}
	if has {
		t.Fatal("membership survived")
	}
}

func TestReaderAdminWithoutSuperuser(t *testing.T) {
	l := live(t)
	l.exec(t, "DROP ROLE IF EXISTS "+readerRole)
	l.exec(t, "CREATE ROLE zz_cloud LOGIN PASSWORD 'cloud' CREATEROLE")
	l.exec(t, "CREATE SCHEMA mine AUTHORIZATION zz_cloud")
	l.exec(t, "SET ROLE zz_cloud")
	l.exec(t, "CREATE TABLE mine.t AS SELECT 1 AS v")
	l.exec(t, "RESET ROLE")
	l.exec(t, "CREATE TABLE public.closed (v int)")
	ctx := t.Context()
	r, err := l.svc.row(ctx, l.id)
	if err != nil {
		t.Fatal(err)
	}
	pw := "cloud"
	r.Username = "zz_cloud"
	r.Password, err = l.svc.deps.Box.Seal([]byte(pw), "pg-instance:"+r.ID)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := l.svc.readerConn(ctx, r, l.db)
	if err != nil {
		t.Fatal(err)
	}
	defer closeConn(conn)
	var v int
	if err := conn.QueryRow(ctx, "SELECT v FROM mine.t").Scan(&v); err != nil || v != 1 {
		t.Fatalf("own table: %d %v", v, err)
	}
	if _, err := conn.Exec(ctx, "SELECT * FROM public.closed"); err == nil {
		t.Fatal("a table the admin cannot grant was readable")
	}
	if _, err := l.svc.Query(ctx, l.id, l.db, PgQueryInput{SQL: "SELECT * FROM pg_authid"}); err == nil || !strings.Contains(err.Error(), "read role") {
		t.Fatalf("denial must explain itself: %v", err)
	}
	l.exec(t, "ALTER ROLE zz_cloud NOCREATEROLE")
	_, err = l.svc.readerConn(ctx, r, l.db)
	var se *SQLError
	if !errors.As(err, &se) || !strings.Contains(se.Msg, "CREATEROLE") {
		t.Fatalf("admin without rights: %v", err)
	}
}

func TestQueryDeadlineFreesTheSlot(t *testing.T) {
	l := live(t)
	const stuck = `DO $$ BEGIN LOOP BEGIN PERFORM pg_sleep(60); EXCEPTION WHEN query_canceled THEN NULL; END; END LOOP; END $$`
	active := func() int {
		var n int
		if err := l.conn.QueryRow(t.Context(), "SELECT count(*) FROM pg_stat_activity WHERE usename = $1", readerRole).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if _, err := l.svc.Query(ctx, l.id, l.db, PgQueryInput{SQL: stuck}); err == nil {
		t.Fatal("the loop returned")
	}
	for range 20 {
		if active() == 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if n := active(); n != 0 {
		t.Fatalf("%d backends left", n)
	}
	out := l.query(t, "SELECT 1")
	if len(out.Rows) != 1 {
		t.Fatalf("got %+v", out)
	}
}

func TestExecuteDeadlineKillsTheBackend(t *testing.T) {
	l := live(t)
	stuck := fmt.Sprintf(`DO $$ BEGIN LOOP BEGIN PERFORM pg_sleep(60); EXCEPTION WHEN query_canceled THEN NULL; END; END LOOP; END $$ /* %s */`, l.db)
	_, err := l.svc.Execute(t.Context(), l.id, l.db, PgExecInput{SQL: stuck, Timeout: 1})
	var ee *ExecError
	if !errors.As(err, &ee) || !strings.Contains(ee.Msg, "did not finish") {
		t.Fatalf("got %v", err)
	}
	var n int
	for range 20 {
		if err := l.conn.QueryRow(t.Context(), "SELECT count(*) FROM pg_stat_activity WHERE state = 'active' AND query LIKE '%pg_sleep%' AND pid <> pg_backend_pid() AND datname = $1", l.db).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("%d backends left", n)
}

func TestResponseIsBounded(t *testing.T) {
	l := live(t)
	res, err := l.svc.Query(t.Context(), l.id, l.db, PgQueryInput{SQL: "SELECT repeat('x', 3000000) FROM generate_series(1, 5)", MaxRows: 1000})
	if err != nil || !res.Cut || len(res.Rows) != 5 {
		t.Fatalf("cut values: %v %+v", err, res != nil)
	}
	res, err = l.svc.Query(t.Context(), l.id, l.db, PgQueryInput{SQL: "SELECT " + strings.Repeat("repeat('x', 4096), ", 1500) + "1 FROM generate_series(1, 1000)", MaxRows: 1000})
	if err != nil || !res.Truncated || len(res.Rows) >= 1000 {
		t.Fatalf("byte budget: %v", err)
	}
	_, err = l.svc.Query(t.Context(), l.id, l.db, PgQueryInput{SQL: "SELECT repeat('x', 64000000)"})
	if err == nil || !strings.Contains(err.Error(), "MiB") {
		t.Fatalf("huge row: %v", err)
	}
	if _, err = l.svc.Query(t.Context(), l.id, l.db, PgQueryInput{SQL: "COPY (SELECT 1) TO STDOUT"}); err == nil || !strings.Contains(err.Error(), "COPY") {
		t.Fatalf("copy: %v", err)
	}
	out, err := l.svc.Execute(t.Context(), l.id, l.db, PgExecInput{SQL: "SELECT repeat('x', 4096) FROM generate_series(1, 3000); SELECT 1"})
	if err != nil || len(out.Results) != 2 || out.Results[1].Tag != "SELECT 1" {
		t.Fatalf("execute: %v %+v", err, out != nil)
	}
	if _, err = l.svc.Execute(t.Context(), l.id, l.db, PgExecInput{SQL: "SELECT repeat('x', 64000000)"}); err == nil || !strings.Contains(err.Error(), "MiB") {
		t.Fatalf("execute huge row: %v", err)
	}
}

func TestExecuteFailureReports(t *testing.T) {
	l := live(t)
	_, err := l.svc.Execute(t.Context(), l.id, l.db, PgExecInput{SQL: "CREATE TABLE done (v int); COMMIT; SELECT 1/0"})
	var ee *ExecError
	if !errors.As(err, &ee) || !strings.Contains(ee.Msg, "CREATE TABLE") || !strings.Contains(ee.Msg, "division") {
		t.Fatalf("got %v", err)
	}
	l.exec(t, "SELECT * FROM done")
	if _, err := l.svc.Execute(t.Context(), l.id, l.db, PgExecInput{SQL: "-- COPY\ncopy done from stdin; SELECT 1"}); err == nil {
		t.Fatal("copy from stdin must be refused")
	}
	if _, err := l.svc.Execute(t.Context(), l.id, l.db, PgExecInput{SQL: "SELECT 'COPY a FROM STDIN'"}); err != nil {
		t.Fatalf("a string is not a copy: %v", err)
	}
}

func TestForgetDropsReader(t *testing.T) {
	l := live(t)
	l.exec(t, "CREATE TABLE gone (v int)")
	l.query(t, "SELECT * FROM gone")
	if _, err := l.svc.Forget(t.Context(), l.id); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := l.conn.QueryRow(t.Context(), "SELECT count(*) FROM pg_roles WHERE rolname = $1", readerRole).Scan(&n); err != nil || n != 0 {
		t.Fatalf("role left: %d %v", n, err)
	}
}

func TestReadersAreCounted(t *testing.T) {
	l := live(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	errs := make(chan error, maxReaders+2)
	for range maxReaders + 2 {
		go func() {
			_, err := l.svc.Query(ctx, l.id, l.db, PgQueryInput{SQL: "SELECT pg_sleep(1)"})
			errs <- err
		}()
	}
	busy := 0
	for range maxReaders + 2 {
		if err := <-errs; errors.Is(err, ErrBusy) {
			busy++
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if busy == 0 {
		t.Fatal("no call hit the limit")
	}
}

func TestConsoleLostConnection(t *testing.T) {
	l := live(t)
	sleep := fmt.Sprintf("SELECT pg_sleep(30) /* %s */", l.db)
	for _, c := range []struct {
		name string
		call func(ctx context.Context) error
	}{
		{"query", func(ctx context.Context) error {
			_, err := l.svc.Query(ctx, l.id, l.db, PgQueryInput{SQL: sleep})
			return err
		}},
		{"execute", func(ctx context.Context) error {
			_, err := l.svc.Execute(ctx, l.id, l.db, PgExecInput{SQL: sleep, Timeout: 60})
			return err
		}},
	} {
		done := make(chan error, 1)
		go func() { done <- c.call(t.Context()) }()
		killed := 0
		for range 100 {
			if err := l.conn.QueryRow(t.Context(), "SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity WHERE query = $1 AND pid <> pg_backend_pid()", sleep).Scan(&killed); err != nil {
				t.Fatal(err)
			}
			if killed > 0 {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if killed == 0 {
			t.Fatalf("%s: backend never showed up", c.name)
		}
		var ae *api.Error
		if err := <-done; !errors.As(apiErr(err), &ae) || ae.Status != http.StatusBadGateway || !strings.HasPrefix(ae.Detail, "connection lost: ") {
			t.Fatalf("%s: %v, want 502 connection lost", c.name, err)
		}
	}
	l.query(t, "SELECT 1")
}

func TestSQLErrorsNameTheirPlace(t *testing.T) {
	l := live(t)
	for _, c := range []struct{ sql, want string }{
		{"select now()::date day", `syntax error at or near "day" (line 1, column 20)`},
		{"select 'ё',\n  now()::date day", `syntax error at or near "day" (line 2, column 15)`},
		{"select 1 from", `syntax error at end of input (line 1, column 14)`},
	} {
		if _, err := l.svc.Query(t.Context(), l.id, l.db, PgQueryInput{SQL: c.sql}); err == nil || err.Error() != c.want {
			t.Fatalf("query %q: %v, want %q", c.sql, err, c.want)
		}
		if _, err := l.svc.Execute(t.Context(), l.id, l.db, PgExecInput{SQL: c.sql}); err == nil || err.Error() != c.want {
			t.Fatalf("execute %q: %v, want %q", c.sql, err, c.want)
		}
	}
	if _, err := l.svc.Query(t.Context(), l.id, l.db, PgQueryInput{SQL: "select now()::date AS day"}); err != nil {
		t.Fatalf("fixed query: %v", err)
	}
}
