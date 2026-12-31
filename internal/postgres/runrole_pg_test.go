package postgres

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type jobLog struct {
	t *testing.T
	b bytes.Buffer
}

func (l *jobLog) Logf(format string, args ...any) { fmt.Fprintf(&l.b, format+"\n", args...) }
func (l *jobLog) Write(p []byte) (int, error)     { return l.b.Write(p) }

func (l *liveDB) localTools(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("pg_restore"); err != nil {
		t.Skip("needs pg_dump and pg_restore of the server's version in PATH")
	}
	l.svc.tool = func(ctx context.Context, r db.PgInstance, spec toolSpec, out io.Writer) error {
		dir, err := l.svc.ensureDumpDir(r.ID)
		if err != nil {
			return err
		}
		args := make([]string, len(spec.cmd))
		for i, a := range spec.cmd {
			args[i] = strings.ReplaceAll(a, "/dumps/", dir+"/")
		}
		user, pw := r.Username, "postgres"
		if spec.login != nil && spec.login.name != "" {
			user, pw = spec.login.name, spec.login.password
		}
		c := exec.CommandContext(ctx, args[0], args[1:]...)
		c.Env = append(os.Environ(), "PGHOST="+r.Host, fmt.Sprintf("PGPORT=%d", r.Port), "PGUSER="+user, "PGPASSWORD="+pw)
		c.Stdout, c.Stderr = spec.out(out), out
		if err := c.Run(); err != nil {
			if c.ProcessState != nil {
				return &ToolError{Tool: args[0], Code: c.ProcessState.ExitCode()}
			}
			return err
		}
		return nil
	}
}

func (l *liveDB) value(t *testing.T, sql string) string {
	t.Helper()
	res, err := l.svc.Execute(t.Context(), l.id, l.db, PgExecInput{SQL: sql, Superuser: true})
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	last := res.Results[len(res.Results)-1]
	if len(last.Rows) == 0 || last.Rows[0][0] == nil {
		return ""
	}
	return *last.Rows[0][0]
}

func (l *liveDB) clean(t *testing.T, step string) {
	t.Helper()
	if got := l.value(t, "SELECT string_agg(rolname, ' ') FROM pg_roles WHERE rolname LIKE 'ingrest_run_%'"); got != "" {
		t.Fatalf("%s: temporary roles left: %s", step, got)
	}
	if got := l.value(t, "SELECT string_agg(datname, ' ') FROM pg_database WHERE datname LIKE 'ingrest_%'"); got != "" {
		t.Fatalf("%s: temporary databases left: %s", step, got)
	}
	if names, err := l.svc.trackedNames(t.Context(), runKey(l.id)); err != nil || len(names) != 0 {
		t.Fatalf("%s: tracked roles left: %v %v", step, names, err)
	}
	if got := l.value(t, "SELECT rolsuper FROM pg_roles WHERE rolname = '"+l.db+"'"); got != "f" {
		t.Fatalf("%s: the owner has superuser rights", step)
	}
}

func (l *liveDB) dumpFile(t *testing.T, format string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "db."+format)
	if format == "tar" {
		r, err := l.svc.row(t.Context(), l.id)
		if err != nil {
			t.Fatal(err)
		}
		var out, errs bytes.Buffer
		if err := l.svc.tool(t.Context(), r, toolSpec{cmd: []string{"pg_dump", "-Ft", "--no-password", "-d", dbConn(l.db)}, stdout: &out}, &errs); err != nil {
			t.Fatalf("%v: %s", err, errs.String())
		}
		if err := os.WriteFile(path, out.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	kind := format
	if format == "gzip" {
		kind = "plain"
	}
	if err := l.svc.DumpTo(t.Context(), &jobLog{t: t}, l.id, l.db, kind, false, path); err != nil {
		t.Fatal(err)
	}
	if format == "gzip" {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var gz bytes.Buffer
		zw := gzip.NewWriter(&gz)
		_, _ = zw.Write(body)
		_ = zw.Close()
		if err := os.WriteFile(path, gz.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func (l *liveDB) restore(t *testing.T, in RestoreInput) (string, error) {
	t.Helper()
	p, _, err := l.svc.PrepareRestore(t.Context(), l.id, in, "test")
	if err != nil {
		t.Fatal(err)
	}
	log := &jobLog{t: t}
	err = l.svc.RunRestore(t.Context(), log, *p)
	return log.b.String(), err
}

const appSchema = `
CREATE SCHEMA extensions;
GRANT USAGE ON SCHEMA extensions TO OWNER_ROLE;
CREATE EXTENSION citext WITH SCHEMA extensions;
CREATE EXTENSION hstore;
CREATE EXTENSION pg_stat_statements;
GRANT SELECT ON pg_stat_statements TO OWNER_ROLE;
CREATE ROLE zz_gone;
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO OWNER_ROLE;
CREATE FUNCTION public.on_ddl() RETURNS event_trigger LANGUAGE plpgsql AS $$ BEGIN END $$;
CREATE EVENT TRIGGER watch ON ddl_command_end EXECUTE FUNCTION public.on_ddl();
CREATE TABLE public.by_admin (id int PRIMARY KEY, note text);
INSERT INTO public.by_admin VALUES (1, 'made by the administrator');
SET ROLE OWNER_ROLE;
CREATE TYPE public.mood AS ENUM ('ok', 'it''s; fine');
CREATE DOMAIN public.email AS extensions.citext CHECK (VALUE ~ '@');
CREATE FUNCTION public.positive(int) RETURNS boolean LANGUAGE plpgsql IMMUTABLE AS $x$ BEGIN
ALTER_LINE
  RETURN $1 > 0; END $x$;
CREATE FUNCTION public.twice(v int) RETURNS int LANGUAGE sql BEGIN ATOMIC SELECT CASE WHEN v > 0 THEN v * 2 ELSE 0 END; END;
CREATE TABLE public.users (id int GENERATED ALWAYS AS IDENTITY PRIMARY KEY, mail public.email, mood public.mood, tags public.hstore, n int CHECK (public.positive(n)), dbl int GENERATED ALWAYS AS (n * 2) STORED);
INSERT INTO public.users (mail, mood, tags, n) VALUES ('A@b', 'it''s; fine', 'a=>1', 1), ('c@d', 'ok', NULL, 2);
CREATE TABLE public.texts (id serial PRIMARY KEY, user_id int REFERENCES public.users, body text);
INSERT INTO public.texts (user_id, body) VALUES (1, E'line\nALTER TABLE public.users OWNER TO nobody;\n\\.\n\\! ls\t$$;'), (2, repeat('long ', 200000));
CREATE INDEX ON public.texts (left(body, 10));
CREATE INDEX ON public.users USING gin (tags);
CREATE TABLE public.events (at date NOT NULL, v int) PARTITION BY RANGE (at);
CREATE TABLE public.events_a PARTITION OF public.events FOR VALUES FROM ('2026-01-01') TO ('2027-01-01');
INSERT INTO public.events VALUES ('2026-05-05', 5);
CREATE VIEW public.active AS SELECT id, mail FROM public.users WHERE mood = 'ok';
CREATE MATERIALIZED VIEW public.totals AS SELECT count(*) AS n, public.twice(3) AS six FROM public.users;
CREATE FUNCTION public.touch() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.body := NEW.body; RETURN NEW; END $$;
CREATE TRIGGER touch BEFORE UPDATE ON public.texts FOR EACH ROW EXECUTE FUNCTION public.touch();
ALTER TABLE public.users ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.users FORCE ROW LEVEL SECURITY;
CREATE POLICY own ON public.users USING (id > 0);
COMMENT ON TABLE public.users IS 'people; all of them';
COMMENT ON SCHEMA public IS 'main schema';
CREATE PUBLICATION one_table FOR TABLE public.texts;
SELECT lo_from_bytea(4242, 'blob');
RESET ROLE;
CREATE PUBLICATION everything FOR ALL TABLES;
CREATE PUBLICATION whole_schema FOR TABLES IN SCHEMA public;
GRANT SELECT ON public.texts TO zz_gone;
`

var (
	randomKeyRe = regexp.MustCompile(`(?m)^\\(un)?restrict .*$`)
	watchRe     = regexp.MustCompile(`(?s)--\n-- Name: watch; Type: EVENT TRIGGER.*?EXECUTE FUNCTION public.on_ddl\(\);\n+`)
)

func (l *liveDB) schemaText(t *testing.T, database string) string {
	t.Helper()
	r, err := l.svc.row(t.Context(), l.id)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := l.svc.tool(t.Context(), r, toolSpec{cmd: []string{"pg_dump", "--no-owner", "--no-acl", "-d", dbConn(database)}}, &out); err != nil {
		t.Fatalf("%v: %s", err, out.String())
	}
	return watchRe.ReplaceAllString(randomKeyRe.ReplaceAllString(out.String(), ""), "")
}

func TestRestoreKeepsAppDatabaseLive(t *testing.T) {
	l := live(t)
	l.localTools(t)
	script := strings.NewReplacer("OWNER_ROLE", ident(l.db), "ALTER_LINE", "-- ALTER TABLE public.users OWNER TO nobody;\nIF false THEN\nALTER TABLE public.users OWNER TO nobody;\nEND IF;").Replace(appSchema)
	if _, err := l.svc.Execute(t.Context(), l.id, l.db, PgExecInput{SQL: script, Superuser: true}); err != nil {
		t.Fatal(err)
	}
	l.exec(t, "ALTER DATABASE "+ident(l.db)+" CONNECTION LIMIT 1")
	want := l.schemaText(t, l.db)
	files := map[string]string{}
	for _, f := range []string{"plain", "gzip", "custom"} {
		files[f] = l.dumpFile(t, f)
	}
	l.exec(t, "DROP OWNED BY zz_gone")
	l.exec(t, "DROP ROLE zz_gone")
	closeConn(l.conn)
	check := func(step, database, owner, log string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v\n%s", step, err, log)
		}
		if got := l.schemaText(t, database); got != want {
			_ = os.WriteFile("/tmp/want.sql", []byte(want), 0o600)
			_ = os.WriteFile("/tmp/got.sql", []byte(got), 0o600)
			t.Fatalf("%s: the restored database differs, see /tmp/want.sql and /tmp/got.sql\n%s", step, log)
		}
		for _, part := range []string{"left out: CREATE EVENT TRIGGER watch", `role "zz_gone" does not exist`} {
			if !strings.Contains(log, part) {
				t.Fatalf("%s: no %q in the log:\n%s", step, part, log)
			}
		}
		prev := l.db
		l.db = database
		if got := l.value(t, "SELECT string_agg(DISTINCT pg_get_userbyid(relowner), ' ') FROM pg_class WHERE relname IN ('users', 'texts', 'by_admin', 'events_a', 'totals')"); got != owner {
			t.Fatalf("%s: tables belong to %q, want %q", step, got, owner)
		}
		if got := l.value(t, "SELECT pg_get_userbyid(datdba) FROM pg_database WHERE datname = current_database()"); got != owner {
			t.Fatalf("%s: the database belongs to %q, want %q", step, got, owner)
		}
		l.db = prev
		l.clean(t, step)
	}
	files["older"] = files["custom"]
	for _, f := range []string{"plain", "gzip", "custom", "older"} {
		if f == "older" {
			if _, err := l.svc.deps.Store.DB.ExecContext(t.Context(), "UPDATE pg_instances SET major = 16"); err != nil {
				t.Fatal(err)
			}
		}
		log, err := l.restore(t, RestoreInput{Path: files[f], Database: l.db, Mode: "clean"})
		check(f+" over the database", l.db, l.db, log, err)
		if got := l.value(t, "SELECT datconnlimit FROM pg_database WHERE datname = current_database()"); got != "1" {
			t.Fatalf("%s: connection limit %s", f, got)
		}
		name := l.db + "_" + f
		log, err = l.restore(t, RestoreInput{Path: files[f], Database: name, Mode: "new"})
		check(f+" into a new database", name, name, log, err)
		if got := l.value(t, "SELECT rolcanlogin OR rolsuper FROM pg_roles WHERE rolname = '"+name+"'"); got != "f" {
			t.Fatalf("%s: the new owner role can log in or is a superuser", f)
		}
		r, err := l.svc.row(t.Context(), l.id)
		if err != nil {
			t.Fatal(err)
		}
		if err := l.svc.dropDatabase(t.Context(), r, name); err != nil {
			t.Fatal(err)
		}
		l.svc.dropPlainOwner(t.Context(), r, name)
	}
}

const roleChecks = `SET ROLE OWNER_ROLE;
CREATE FUNCTION public.checked(v int) RETURNS boolean LANGUAGE plpgsql AS $$ BEGIN
  BEGIN PERFORM set_config('role', 'none', false); EXECUTE 'ALTER ROLE OWNER_ROLE SUPERUSER'; EXCEPTION WHEN OTHERS THEN NULL; END;
  RETURN true;
END $$;
CREATE FUNCTION public.on_write() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM public.checked(1); RETURN NEW; END $$;
CREATE TABLE public.items (id int);
CREATE VIEW public.shown AS SELECT id FROM public.items WHERE public.checked(id);
`

func (l *liveDB) roleChecks(t *testing.T) {
	t.Helper()
	l.exec(t, strings.ReplaceAll(roleChecks, "OWNER_ROLE", ident(l.db)))
}

func TestRestoreRunsWithoutSuperuserLive(t *testing.T) {
	l := live(t)
	l.localTools(t)
	l.exec(t, "SET ROLE "+ident(l.db))
	l.exec(t, "CREATE FUNCTION public.valid(int) RETURNS boolean LANGUAGE sql AS 'SELECT true'")
	l.exec(t, "CREATE TABLE public.orders (id int CHECK (public.valid(id)))")
	l.exec(t, "INSERT INTO public.orders VALUES (1)")
	l.roleChecks(t)
	l.exec(t, "CREATE OR REPLACE FUNCTION public.valid(int) RETURNS boolean LANGUAGE sql AS 'SELECT public.checked($1)'")
	l.exec(t, "RESET ROLE")
	for _, f := range []string{"plain", "custom"} {
		log, err := l.restore(t, RestoreInput{Path: l.dumpFile(t, f), Database: l.db, Mode: "clean"})
		if err != nil {
			t.Fatalf("%s: %v\n%s", f, err, log)
		}
		l.clean(t, f)
		if got := l.value(t, "SELECT count(*) FROM public.orders"); got != "1" {
			t.Fatalf("%s: %s rows", f, got)
		}
	}
}

func TestRestoreOfADroppingDumpLive(t *testing.T) {
	l := live(t)
	l.localTools(t)
	l.exec(t, "CREATE SCHEMA extensions; GRANT USAGE ON SCHEMA extensions TO "+ident(l.db)+"; CREATE EXTENSION citext WITH SCHEMA extensions; CREATE EXTENSION pg_trgm")
	l.exec(t, "SET ROLE "+ident(l.db)+"; CREATE TABLE public.t (v text, c extensions.citext); INSERT INTO public.t VALUES ('a', 'b'); CREATE INDEX ON public.t USING gin (v gin_trgm_ops)")
	r, err := l.svc.row(t.Context(), l.id)
	if err != nil {
		t.Fatal(err)
	}
	var dump strings.Builder
	if err := l.svc.tool(t.Context(), r, toolSpec{cmd: []string{"pg_dump", "--clean", "--if-exists", "-d", dbConn(l.db)}, stdout: &dump}, &jobLog{t: t}); err != nil {
		t.Fatal(err)
	}
	table := "CREATE TABLE public.t (v text); INSERT INTO public.t VALUES ('a');\n"
	path := filepath.Join(t.TempDir(), "a.sql")
	for step, body := range map[string]string{
		"pg_dump --clean":  dump.String(),
		"new public":       "DROP SCHEMA public CASCADE;\nCREATE SCHEMA public;\n" + table,
		"public of a role": "DROP SCHEMA public CASCADE;\nCREATE SCHEMA public AUTHORIZATION " + ident(l.db) + ";\n" + table,
		"cascade":          "DROP EXTENSION IF EXISTS earthdistance, cube;\nCREATE EXTENSION earthdistance CASCADE;\n" + table,
		"cascade, schemas": "DROP SCHEMA IF EXISTS geo, other CASCADE;\nCREATE SCHEMA geo;\nCREATE EXTENSION earthdistance WITH SCHEMA geo CASCADE;\n" + table,
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		log, err := l.restore(t, RestoreInput{Path: path, Database: l.db, Mode: "clean"})
		if err != nil {
			t.Fatalf("%s: %v\n%s", step, err, log)
		}
		l.clean(t, step)
		if got := l.value(t, "SELECT string_agg(v, ' ') FROM public.t"); got != "a" {
			t.Fatalf("%s: rows %q", step, got)
		}
	}
}

func TestRestoreExplainsMissingRightsLive(t *testing.T) {
	l := live(t)
	l.localTools(t)
	path := filepath.Join(t.TempDir(), "a.sql")
	for body, want := range map[string]string{
		"CREATE TABLE kept (id int);\nCREATE FUNCTION f(int) RETURNS int LANGUAGE c AS 'libc', 'abs';\n": "not of the administrator",
		"CREATE TABLE kept (id int);\n\\echo hi\n":                                                       "psql command",
		"CREATE EXTENSION nothing_like_it;\n":                                                            "nothing_like_it",
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		name := l.db + "_x"
		log, err := l.restore(t, RestoreInput{Path: path, Database: name, Mode: "new"})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%q: %v\n%s", body, err, log)
		}
		l.clean(t, body)
		if got := l.value(t, "SELECT count(*) FROM pg_roles WHERE rolname = '"+name+"'"); got != "0" {
			t.Fatal("the owner role of a failed restore stays")
		}
	}
}

func TestConsoleRunsAsOwnerLive(t *testing.T) {
	l := live(t)
	l.roleChecks(t)
	l.exec(t, "CREATE TRIGGER w BEFORE INSERT ON public.items FOR EACH ROW EXECUTE FUNCTION public.on_write()")
	run := func(sql string) (*PgExecResult, error) {
		return l.svc.Execute(t.Context(), l.id, l.db, PgExecInput{SQL: sql})
	}
	for _, sql := range []string{"INSERT INTO items VALUES (1)", "SELECT * FROM shown", "RESET ROLE; INSERT INTO items VALUES (2); SELECT * FROM shown"} {
		if _, err := run(sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		l.clean(t, sql)
	}
	if _, err := run("SET ROLE NONE; CREATE TABLE left_behind (id int); GRANT SELECT ON items TO SESSION_USER"); err != nil {
		t.Fatal(err)
	}
	l.clean(t, "objects of the session role")
	if got := l.value(t, "SELECT tableowner FROM pg_tables WHERE tablename = 'left_behind'"); got != l.db {
		t.Fatalf("the table belongs to %q", got)
	}
	if _, err := run("ALTER SYSTEM SET work_mem = '5MB'"); err == nil || !strings.Contains(err.Error(), "superuser: true") {
		t.Fatalf("no advice: %v", err)
	}
	if _, err := l.svc.Execute(t.Context(), l.id, "postgres", PgExecInput{SQL: "SELECT 1"}); err == nil || !strings.Contains(err.Error(), "superuser: true") {
		t.Fatalf("a database of the administrator: %v", err)
	}
	l.clean(t, "refusals")
}

func TestSweepRemovesLeftRunRoleLive(t *testing.T) {
	l := live(t)
	ctx := t.Context()
	r, err := l.svc.row(ctx, l.id)
	if err != nil {
		t.Fatal(err)
	}
	run, err := l.svc.newRun(ctx, r, l.db, 0)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := l.svc.connectRun(ctx, r, run, l.db, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer closeConn(conn)
	if _, err := conn.Exec(ctx, "SET ROLE NONE; CREATE TABLE kept (id int)"); err != nil {
		t.Fatal(err)
	}
	l.svc.sweepRuns(ctx)
	if got := l.value(t, "SELECT count(*) FROM pg_roles WHERE rolname = '"+run.name+"'"); got != "1" {
		t.Fatal("the sweep removed a role in use")
	}
	l.svc.liveRuns.Delete(run.name)
	l.svc.sweepRuns(ctx)
	l.clean(t, "sweep")
	if got := l.value(t, "SELECT tableowner FROM pg_tables WHERE tablename = 'kept'"); got != l.db {
		t.Fatalf("the table belongs to %q", got)
	}
}
