package postgres

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func (l *liveDB) sqlFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "a.sql")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func (l *liveDB) roles(t *testing.T, defs map[string]string) {
	t.Helper()
	r, err := l.svc.row(t.Context(), l.id)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := l.svc.connect(t.Context(), r, "")
	if err != nil {
		t.Fatal(err)
	}
	drop := func(ctx context.Context) {
		for name := range defs {
			_, _ = admin.Exec(ctx, "DROP OWNED BY "+name+" CASCADE")
			_, _ = admin.Exec(ctx, "DROP ROLE IF EXISTS "+name)
		}
	}
	drop(t.Context())
	for name, opts := range defs {
		if _, err := admin.Exec(t.Context(), "CREATE ROLE "+name+" "+opts); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = l.conn.Exec(bg, "RESET ROLE")
		for name := range defs {
			_, _ = l.conn.Exec(bg, "DROP OWNED BY "+name+" CASCADE")
		}
		drop(bg)
		closeConn(admin)
	})
}

const ownersOf = `SELECT string_agg(o, ' ' ORDER BY o) FROM (
	SELECT relname || '=' || pg_get_userbyid(relowner) AS o FROM pg_class WHERE relnamespace IN ('public'::regnamespace, 'shop'::regnamespace) AND relkind IN ('r', 'v', 'S')
	UNION ALL SELECT proname || '=' || pg_get_userbyid(proowner) FROM pg_proc WHERE pronamespace = 'public'::regnamespace
	UNION ALL SELECT nspname || '=' || pg_get_userbyid(nspowner) FROM pg_namespace WHERE nspname = 'shop') x`

func TestRestoreKeepsOrdinaryOwnersLive(t *testing.T) {
	l := live(t)
	l.localTools(t)
	l.roles(t, map[string]string{"zz_app": "LOGIN", "zz_shared": "LOGIN", "zz_boss": "SUPERUSER", "zz_far": "LOGIN", "zz_member": "LOGIN"})
	l.exec(t, "GRANT "+ident(l.db)+" TO zz_member")
	l.exec(t, "GRANT zz_far TO postgres")
	r, err := l.svc.row(t.Context(), l.id)
	if err != nil {
		t.Fatal(err)
	}
	other, err := l.svc.connect(t.Context(), r, "")
	if err != nil {
		t.Fatal(err)
	}
	defer closeConn(other)
	for _, q := range []string{"CREATE SCHEMA zz_elsewhere AUTHORIZATION zz_far", "GRANT USAGE ON SCHEMA zz_elsewhere TO zz_shared"} {
		if _, err := other.Exec(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	defer func() { _, _ = other.Exec(context.Background(), "DROP SCHEMA zz_elsewhere") }()
	l.exec(t, `CREATE SCHEMA shop AUTHORIZATION zz_app;
CREATE TABLE shop.orders (id serial PRIMARY KEY); INSERT INTO shop.orders DEFAULT VALUES;
CREATE TABLE public.items (id int); CREATE TABLE public.shared (id int); CREATE TABLE public.boss (id int); CREATE TABLE public.far (id int); CREATE TABLE public.mine (id int); CREATE TABLE public.team (id int); ALTER TABLE public.team OWNER TO zz_member;
CREATE VIEW public.seen AS SELECT id FROM public.items;
CREATE FUNCTION public.plain(a int, OUT b numeric) LANGUAGE sql AS 'SELECT 1.0';
CREATE FUNCTION public.definer() RETURNS int LANGUAGE sql SECURITY DEFINER AS 'SELECT 1';
CREATE FUNCTION public.definer_app() RETURNS int LANGUAGE sql SECURITY DEFINER AS 'SELECT 1';
ALTER TABLE shop.orders OWNER TO zz_app; ALTER TABLE public.items OWNER TO zz_app; ALTER VIEW public.seen OWNER TO zz_app;
ALTER TABLE public.shared OWNER TO zz_shared; ALTER FUNCTION public.plain(int) OWNER TO zz_shared; ALTER FUNCTION public.definer() OWNER TO zz_shared; ALTER FUNCTION public.definer_app() OWNER TO zz_app;
ALTER TABLE public.boss OWNER TO zz_boss; ALTER TABLE public.mine OWNER TO `+ident(l.db))
	mine := "=" + l.db
	want := strings.Join([]string{"boss" + mine, "definer" + mine, "definer_app=zz_app", "far" + mine, "items=zz_app", "mine" + mine, "orders=zz_app", "orders_id_seq=zz_app", "plain=zz_shared", "seen=zz_app", "shared=zz_shared", "shop=zz_app", "team=zz_member"}, " ")
	paths := map[string]string{}
	for _, format := range []string{"plain", "custom", "tar"} {
		paths[format] = l.dumpFile(t, format)
	}
	for format, path := range paths {
		for _, step := range []string{format + " first", format + " again"} {
			log, err := l.restore(t, RestoreInput{Path: path, Database: l.db, Mode: "clean"})
			if err != nil {
				t.Fatalf("%s: %v\n%s", step, err, log)
			}
			l.clean(t, step)
			if got := l.value(t, ownersOf); got != want {
				t.Fatalf("%s:\n got %s\nwant %s\n%s", step, got, want, log)
			}
			if got := l.value(t, "SELECT has_schema_privilege('zz_app', 'public', 'CREATE')::text || has_schema_privilege('zz_app', 'shop', 'CREATE')::text || has_database_privilege('zz_app', current_database(), 'CREATE')::text"); got != "falsetruefalse" {
				t.Fatalf("%s: rights of zz_app: %s", step, got)
			}
			if !strings.Contains(log, "objects of zz_boss now belong to "+l.db+": it has more rights") || !strings.Contains(log, "public.definer") {
				t.Fatalf("%s: nothing said about the others:\n%s", step, log)
			}
		}
	}
	path := l.sqlFile(t, "CREATE TABLE public.a (id int);\nALTER TABLE public.a OWNER TO zz_far;\nCREATE TABLE public.b (id int);\nALTER TABLE public.b OWNER TO zz_nobody;\nALTER FUNCTION pg_catalog.pg_sleep(double precision) OWNER TO zz_app;\nALTER SCHEMA pg_catalog OWNER TO zz_app;\n")
	log, err := l.restore(t, RestoreInput{Path: path, Database: l.db, Mode: "clean"})
	if err != nil {
		t.Fatalf("%v\n%s", err, log)
	}
	if got := l.value(t, "SELECT count(*) FROM pg_class WHERE relname IN ('a', 'b') AND pg_get_userbyid(relowner) = current_database()"); got != "2" {
		t.Fatalf("owners of a role used elsewhere:\n%s", log)
	}
	if got := l.value(t, "SELECT pg_get_userbyid(proowner) || pg_get_userbyid(nspowner) FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE proname = 'pg_sleep'"); got != "postgrespostgres" {
		t.Fatalf("system objects changed hands: %s", got)
	}
}

const archiveFacts = `SELECT string_agg(o, ' ' ORDER BY o) FROM (
	SELECT c.oid::regclass::text || '=' || pg_get_userbyid(relowner) AS o FROM pg_class c WHERE relnamespace IN ('public'::regnamespace, '"My shop"'::regnamespace) AND relkind IN ('r', 'p', 'm', 'v')
	UNION ALL SELECT 'type=' || pg_get_userbyid(typowner) FROM pg_type WHERE typname = 'mood'
	UNION ALL SELECT 'lo=' || pg_get_userbyid(lomowner) || convert_from(lo_get(oid), 'UTF8') FROM pg_largeobject_metadata
	UNION ALL SELECT 'schema=' || pg_get_userbyid(nspowner) FROM pg_namespace WHERE nspname = 'My shop'
	UNION ALL SELECT 'rows=' || count(*) FROM "My shop"."a;b"
	UNION ALL SELECT 'secured=' || count(*) FROM pg_class WHERE relname = 'a;b' AND relrowsecurity
	UNION ALL SELECT 'policies=' || count(*) FROM pg_policies
	UNION ALL SELECT 'reads=' || has_table_privilege(current_database()::name, '"My shop"."a;b"', 'SELECT') || has_table_privilege('zz_app', '"My shop"."a;b"', 'TRUNCATE')
	UNION ALL SELECT 'acl=' || relname || relacl::text FROM pg_class WHERE relname IN ('a;b', 'part', 'totals') AND relacl IS NOT NULL
	UNION ALL SELECT 'default=' || pg_get_userbyid(defaclrole) || defaclacl::text FROM pg_default_acl
	UNION ALL SELECT 'acl=' || proname || proacl::text || pg_get_userbyid(proowner) FROM pg_proc WHERE proname = 'closed'
	UNION ALL SELECT 'acl=' || nspname || nspacl::text FROM pg_namespace WHERE nspname IN ('public', 'My shop')
	UNION ALL SELECT 'column=' || attacl::text FROM pg_attribute WHERE attname = 'note' AND attacl IS NOT NULL AND attrelid = '"My shop"."a;b"'::regclass
	UNION ALL SELECT 'view=' || sum(n) FROM public.totals) x`

func TestRestoreOfAnArchiveKeepsOwnersOfEveryKindLive(t *testing.T) {
	l := live(t)
	l.localTools(t)
	l.roles(t, map[string]string{"zz_app": "LOGIN", `"zz Odd ""role"`: "LOGIN"})
	l.exec(t, `CREATE SCHEMA "My shop" AUTHORIZATION zz_app; CREATE TYPE public.mood AS ENUM ('ok', 'OWNER TO nobody;'); ALTER TYPE public.mood OWNER TO "zz Odd ""role";
CREATE TABLE "My shop"."a;b" (id int, n int, note text DEFAULT 'ALTER TABLE x OWNER TO nobody;') PARTITION BY RANGE (id);
CREATE TABLE "My shop".part PARTITION OF "My shop"."a;b" FOR VALUES FROM (0) TO (1000000);
INSERT INTO "My shop"."a;b" SELECT g, 1 FROM generate_series(1, 50000) g;
CREATE MATERIALIZED VIEW public.totals AS SELECT sum(n) AS n FROM "My shop"."a;b";
ALTER TABLE "My shop"."a;b" OWNER TO zz_app; ALTER TABLE "My shop".part OWNER TO "zz Odd ""role"; ALTER MATERIALIZED VIEW public.totals OWNER TO zz_app;
ALTER TABLE "My shop"."a;b" ENABLE ROW LEVEL SECURITY; CREATE POLICY mine ON "My shop"."a;b" TO zz_app USING (id > 0);
GRANT SELECT ON "My shop"."a;b" TO `+ident(l.db)+`; REVOKE TRUNCATE ON "My shop"."a;b" FROM zz_app;
GRANT USAGE ON SCHEMA "My shop" TO `+ident(l.db)+`; GRANT UPDATE (note) ON "My shop"."a;b" TO "zz Odd ""role"; GRANT USAGE ON SCHEMA public TO zz_app;
CREATE FUNCTION public.closed(a int, OUT b int) LANGUAGE sql AS 'SELECT 1'; ALTER FUNCTION public.closed(int) OWNER TO zz_app; REVOKE ALL ON FUNCTION public.closed(int) FROM PUBLIC; GRANT EXECUTE ON FUNCTION public.closed(int) TO `+ident(l.db)+`;
ALTER DEFAULT PRIVILEGES FOR ROLE zz_app IN SCHEMA "My shop" GRANT SELECT ON TABLES TO `+ident(l.db)+`;
SELECT lo_from_bytea(424242, 'big'); ALTER LARGE OBJECT 424242 OWNER TO zz_app;`)
	want := l.value(t, archiveFacts)
	if !strings.Contains(want, "rows=50000") || !strings.Contains(want, "lo=zz_appbig") || !strings.Contains(want, "reads=truefalse") {
		t.Fatalf("fixture: %s", want)
	}
	for _, format := range []string{"custom", "tar", "plain"} {
		log, err := l.restore(t, RestoreInput{Path: l.dumpFile(t, format), Database: l.db, Mode: "clean"})
		if err != nil {
			t.Fatalf("%s: %v\n%s", format, err, log)
		}
		l.clean(t, format)
		if got := l.value(t, archiveFacts); got != want || strings.Contains(log, "warning") {
			t.Fatalf("%s:\n got %s\nwant %s\n%s", format, got, want, log)
		}
	}
}

func TestRestoreOfAnArchiveFromAnotherOwnerLive(t *testing.T) {
	l := live(t)
	l.localTools(t)
	l.roles(t, map[string]string{"zz_old": "LOGIN", "zz_app": "LOGIN"})
	own := ident(l.db)
	owners := func() string {
		t.Helper()
		return l.value(t, "SELECT string_agg(relname || '=' || pg_get_userbyid(relowner), ' ' ORDER BY relname) FROM pg_class WHERE relnamespace = 'public'::regnamespace AND relkind = 'r'")
	}
	l.exec(t, "ALTER DATABASE "+own+" OWNER TO zz_old; CREATE TABLE public.main (id int); ALTER TABLE public.main OWNER TO zz_old; CREATE TABLE public.side (id int); ALTER TABLE public.side OWNER TO zz_app")
	path := l.dumpFile(t, "custom")
	l.exec(t, "DROP TABLE public.main, public.side; ALTER DATABASE "+own+" OWNER TO "+own)
	restore := func(step, want string) {
		t.Helper()
		log, err := l.restore(t, RestoreInput{Path: path, Database: l.db, Mode: "clean"})
		if err != nil {
			t.Fatalf("%s: %v\n%s", step, err, log)
		}
		l.clean(t, step)
		if got := owners(); got != want {
			t.Fatalf("%s: got %s, want %s\n%s", step, got, want, log)
		}
		for _, role := range []string{"zz_old", "zz_app"} {
			if kept := strings.Contains(want, role); strings.Contains(log, "objects of "+role+" now belong to") == kept {
				t.Fatalf("%s: %s:\n%s", step, role, log)
			}
		}
	}
	restore("idle roles", "main="+l.db+" side="+l.db)
	l.value(t, "ALTER TABLE public.side OWNER TO zz_app")
	restore("one role at home", "main="+l.db+" side=zz_app")
	l.value(t, "ALTER TABLE public.side OWNER TO "+own+"; ALTER DATABASE "+own+" OWNER TO zz_old")
	restore("the same database owner", "main=zz_old side=zz_app")
	l.value(t, "ALTER DATABASE "+own+" OWNER TO "+own+"; REASSIGN OWNED BY zz_old TO "+own)
}

func TestRestoreOfAScriptKeepsGrantsInOrderLive(t *testing.T) {
	l := live(t)
	l.localTools(t)
	l.roles(t, map[string]string{"zz_app": "LOGIN", "zz_reader": "LOGIN"})
	body := `CREATE SCHEMA shop; CREATE SCHEMA later;
CREATE TABLE shop.given (id int); ALTER TABLE shop.given OWNER TO zz_app;
SET search_path = shop, pg_catalog;
CREATE TABLE orders (id int); ALTER TABLE orders OWNER TO zz_app; GRANT SELECT ON TABLE orders TO zz_reader;
SET search_path = '';
ALTER DEFAULT PRIVILEGES IN SCHEMA later GRANT SELECT ON TABLES TO zz_reader;
CREATE TABLE later.x (id int);
GRANT SELECT ON TABLE shop.given TO zz_reader, ` + ident(l.db) + `;
GRANT SELECT ON TABLE shop.given TO zz_nobody_here;
`
	log, err := l.restore(t, RestoreInput{Path: l.sqlFile(t, body), Database: l.db, Mode: "clean"})
	if err != nil {
		t.Fatalf("%v\n%s", err, log)
	}
	l.clean(t, "script")
	facts := "SELECT concat_ws(' ', pg_get_userbyid((SELECT relowner FROM pg_class WHERE oid = 'shop.given'::regclass)), has_table_privilege('zz_reader', 'shop.orders', 'SELECT'), has_table_privilege('zz_reader', 'later.x', 'SELECT'), has_table_privilege('zz_reader', 'shop.given', 'SELECT'), has_table_privilege(current_database()::name, 'shop.given', 'SELECT'), has_table_privilege(current_database()::name, 'shop.given', 'INSERT'))"
	if got := l.value(t, facts); got != "zz_app t t t t f" {
		t.Fatalf("got %s\n%s", got, log)
	}
	if strings.Count(log, "zz_nobody_here") != 2 {
		t.Fatalf("the grant to a missing role is not named once:\n%s", log)
	}
}

func TestRestoreRunsGrantsWithoutAdminRightsLive(t *testing.T) {
	l := live(t)
	l.localTools(t)
	l.roles(t, map[string]string{"zz_app": "LOGIN", "zz_made": "LOGIN"})
	body := "SET standard_conforming_strings = off;\nCREATE TABLE public.a (id int);\nALTER TABLE public.a OWNER TO zz_app;\n" +
		"GRANT SELECT ON public.a TO zz_app /* */ GRANTED BY E'x\\'; RESET ROLE; ALTER ROLE zz_made SUPERUSER; --';\n" +
		"ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO zz_app 'x\\'; RESET ROLE; ALTER ROLE zz_made SUPERUSER; --';\n"
	log, err := l.restore(t, RestoreInput{Path: l.sqlFile(t, body), Database: l.db, Mode: "clean"})
	l.clean(t, "grants")
	if got := l.value(t, "SELECT rolsuper FROM pg_roles WHERE rolname = 'zz_made'"); got != "f" {
		t.Fatalf("the dump changed a role: %v\n%s", err, log)
	}
	r, err := l.svc.row(t.Context(), l.id)
	if err != nil {
		t.Fatal(err)
	}
	run, err := l.svc.newRun(t.Context(), r, l.db, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer l.svc.dropRun(context.Background(), r, run)
	conn, err := l.svc.connectRun(t.Context(), r, run, l.db, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer closeConn(conn)
	if refused, err := execOne(t.Context(), conn, "SELECT 1; SELECT 2"); err != nil || refused == nil {
		t.Fatalf("two statements in one: %v %v", refused, err)
	}
	if refused, err := execOne(t.Context(), conn, "ALTER ROLE zz_made SUPERUSER"); err != nil || refused == nil {
		t.Fatalf("the session has administrator rights: %v %v", refused, err)
	}
}

func TestRestoreGivesManyObjectsLive(t *testing.T) {
	l := live(t)
	l.localTools(t)
	l.roles(t, map[string]string{"zz_app": "LOGIN"})
	l.exec(t, "SET max_parallel_workers_per_gather = 0; SET ROLE zz_app; SELECT count(lo_create(0)) FROM generate_series(1, 6000); COMMIT; RESET ROLE; GRANT CREATE ON SCHEMA public TO zz_app; SET ROLE zz_app")
	for i := range 6 {
		l.exec(t, fmt.Sprintf("DO $$ BEGIN FOR i IN 1..1500 LOOP EXECUTE format('CREATE TABLE public.t%%s_%%s (id int)', %d, i); END LOOP; END $$", i))
	}
	l.exec(t, "RESET ROLE")
	log, err := l.restore(t, RestoreInput{Path: l.dumpFile(t, "custom"), Database: l.db, Mode: "clean"})
	if err != nil {
		t.Fatalf("%v\n%.4000s", err, log)
	}
	l.clean(t, "many")
	if got := l.value(t, "SELECT (SELECT count(*) FROM pg_class WHERE relkind = 'r' AND pg_get_userbyid(relowner) = 'zz_app') || ' ' || (SELECT count(*) FROM pg_largeobject_metadata WHERE pg_get_userbyid(lomowner) = 'zz_app')"); got != "9000 6000" {
		t.Fatalf("got %s\n%.4000s", got, log)
	}
}

func TestRestoreOfADumpWithItsOwnTransactionLive(t *testing.T) {
	l := live(t)
	l.localTools(t)
	body := "BEGIN;\nSET transaction_timeout = 0;\nCREATE TABLE public.kept (id int);\nCOPY public.kept (id) FROM stdin;\n1\n2\n\\.\nGRANT SELECT ON public.kept TO zz_nobody_here;\nCREATE POLICY p ON public.kept TO zz_nobody_here;\nCOMMENT ON EXTENSION plpgsql IS 'x';\nINSERT INTO public.kept VALUES (3);\n"
	log, err := l.restore(t, RestoreInput{Path: l.sqlFile(t, body+"COMMIT;\n"), Database: l.db, Mode: "clean"})
	if err != nil {
		t.Fatalf("%v\n%s", err, log)
	}
	if got := l.value(t, "SELECT count(*) FROM public.kept"); got != "3" || !strings.Contains(log, "zz_nobody_here") {
		t.Fatalf("%s rows\n%s", got, log)
	}
	for name, bad := range map[string]string{
		"no commit": body,
		"an error":  "BEGIN;\nCREATE TABLE public.other (id int);\nINSERT INTO public.missing VALUES (1);\nCOMMIT;\n",
	} {
		if log, err := l.restore(t, RestoreInput{Path: l.sqlFile(t, bad), Database: l.db, Mode: "clean"}); err == nil {
			t.Fatalf("%s: restored\n%s", name, log)
		}
		l.clean(t, name)
		if got := l.value(t, "SELECT count(*) FROM public.kept"); got != "3" {
			t.Fatalf("%s: the live database changed: %s", name, got)
		}
	}
}

func TestRestoreOfForeignServersLive(t *testing.T) {
	l := live(t)
	l.localTools(t)
	l.exec(t, "CREATE EXTENSION postgres_fdw; CREATE SERVER far FOREIGN DATA WRAPPER postgres_fdw OPTIONS (host '127.0.0.1', dbname 'x'); CREATE USER MAPPING FOR "+ident(l.db)+" SERVER far OPTIONS (user 'u', password 'p'); CREATE FOREIGN TABLE public.remote (id int) SERVER far; ALTER FOREIGN TABLE public.remote OWNER TO "+ident(l.db))
	for _, format := range []string{"plain", "custom"} {
		log, err := l.restore(t, RestoreInput{Path: l.dumpFile(t, format), Database: l.db, Mode: "clean"})
		if err != nil {
			t.Fatalf("%s: %v\n%s", format, err, log)
		}
		l.clean(t, format)
		if got := l.value(t, "SELECT count(*) FROM pg_foreign_table t JOIN pg_foreign_server s ON s.oid = t.ftserver JOIN pg_user_mapping m ON m.umserver = s.oid"); got != "1" {
			t.Fatalf("%s: foreign table lost\n%s", format, log)
		}
		if got := l.value(t, "SELECT has_foreign_data_wrapper_privilege(current_database()::name, 'postgres_fdw', 'USAGE')"); got != "f" {
			t.Fatalf("%s: the lent right stays: %s", format, got)
		}
	}
}

func TestRestoreOfTheMaintenanceDatabaseKeepsPoolerLoginsLive(t *testing.T) {
	l := live(t)
	l.localTools(t)
	ctx := t.Context()
	r, err := l.svc.row(ctx, l.id)
	if err != nil {
		t.Fatal(err)
	}
	r.Dbname = l.db
	now := store.Now()
	if err := l.svc.deps.Store.Q.UpdatePgInstance(ctx, db.UpdatePgInstanceParams{Name: r.Name, Major: r.Major, Image: r.Image, Host: r.Host, Port: r.Port, Username: r.Username, Password: r.Password, Sslmode: r.Sslmode, Dbname: r.Dbname, UpdatedAt: now, ID: r.ID}); err != nil {
		t.Fatal(err)
	}
	sealed, err := l.svc.deps.Box.Seal([]byte("pooler-pw-1"), "pg-pooler:"+r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.svc.deps.Store.Q.InsertPgPooler(ctx, db.InsertPgPoolerParams{InstanceID: r.ID, Password: sealed, Settings: "{}", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = l.conn.Exec(context.Background(), "DROP SCHEMA IF EXISTS ingrest CASCADE")
	})
	l.roles(t, map[string]string{"zz_app": "LOGIN PASSWORD 'app-pw-1'", poolerRole: "LOGIN"})
	if err := l.svc.ensurePoolerAuth(ctx, r, "", "pooler-pw-1"); err != nil {
		t.Fatal(err)
	}
	for _, format := range []string{"plain", "custom"} {
		log, err := l.restore(t, RestoreInput{Path: l.dumpFile(t, format), Database: l.db, Mode: "clean"})
		if err != nil {
			t.Fatalf("%s: %v\n%s", format, err, log)
		}
		c, err := pgx.Connect(ctx, connString(r.Host, int(r.Port), poolerRole, "pooler-pw-1", l.db, "disable"))
		if err != nil {
			t.Fatalf("%s: %v", format, err)
		}
		var hash string
		err = c.QueryRow(ctx, "SELECT phash FROM ingrest.pooler_auth('zz_app')").Scan(&hash)
		closeConn(c)
		if err != nil || hash == "" {
			t.Fatalf("%s: lookup after the restore: %v\n%s", format, err, log)
		}
		if got := l.value(t, "SELECT string_agg(DISTINCT pg_get_userbyid(p.proowner) || pg_get_userbyid(n.nspowner), ' ') FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname = 'ingrest'"); got != "postgrespostgres" {
			t.Fatalf("%s: owned by %s", format, got)
		}
		owner, err := pgx.Connect(ctx, connString(r.Host, int(r.Port), "zz_app", "app-pw-1", l.db, "disable"))
		if err == nil {
			_, err = owner.Exec(ctx, "SELECT ingrest.pooler_auth('zz_app')")
			closeConn(owner)
		}
		if pe, ok := errors.AsType[*pgconn.PgError](err); !ok || pe.Code != "42501" {
			t.Fatalf("%s: an ordinary role reads the lookup: %v", format, err)
		}
	}
}
