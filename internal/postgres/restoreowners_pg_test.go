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

func TestRestoreOfAScriptKeepsWideGrantsLive(t *testing.T) {
	l := live(t)
	l.localTools(t)
	l.roles(t, map[string]string{"zz_app": "LOGIN", "zz_reader": "LOGIN"})
	own := ident(l.db)
	quoting := ""
	if l.value(t, "SELECT current_setting('server_version_num')::int < 190000") == "t" {
		quoting = "SET standard_conforming_strings = off;"
	}
	body := quoting + `
CREATE SCHEMA shop; CREATE TYPE shop.mood AS ENUM ('ok');
CREATE TABLE shop."Or ders" (id int); CREATE SEQUENCE shop.seq; CREATE FUNCTION shop.f(a shop.mood, b int[]) RETURNS int LANGUAGE sql AS 'SELECT 1';
CREATE FUNCTION shop.total(int) RETURNS int LANGUAGE sql AS 'SELECT 1'; CREATE PROCEDURE shop.p(a int) LANGUAGE sql AS 'SELECT 1';
BEGIN;
SET LOCAL search_path = shop;
ALTER TABLE "Or ders" OWNER TO zz_app;
COMMIT;
ALTER TABLE shop."Or ders" OWNER TO zz_app; ALTER SEQUENCE shop.seq OWNER TO zz_app; ALTER FUNCTION shop.f(shop.mood, int[]) OWNER TO zz_app; ALTER PROCEDURE shop.p(int) OWNER TO zz_app;
BEGIN;
GRANT SELECT, INSERT ON ALL TABLES IN SCHEMA shop TO ` + own + `, zz_reader;
REVOKE INSERT ON ALL TABLES IN SCHEMA "shop" FROM zz_reader, zz_app;
GRANT USAGE ON ALL SEQUENCES IN SCHEMA shop, public TO ` + own + `;
REVOKE EXECUTE ON ALL ROUTINES IN SCHEMA shop FROM PUBLIC;
GRANT EXECUTE ON ALL FUNCTIONS IN SCHEMA shop TO ` + own + `;
GRANT SELECT ON shop."Or ders" TO zz_reader GRANTED BY zz_app;
COMMIT;
CREATE TABLE shop.gone (id int); GRANT SELECT ON ALL TABLES IN SCHEMA shop TO ` + own + `; DROP TABLE shop.gone;
CREATE TABLE shop.later (id int); ALTER TABLE shop.later OWNER TO zz_app;
CREATE TABLE shop.plain (id int); ALTER TABLE shop.plain OWNER TO zz_app;
SET search_path = shop;
GRANT SELECT ON plain TO ` + own + `;
SET search_path = public;
CREATE TABLE plain (id int);
`
	log, err := l.restore(t, RestoreInput{Path: l.sqlFile(t, body), Database: l.db, Mode: "clean"})
	if err != nil {
		t.Fatalf("%v\n%s", err, log)
	}
	l.clean(t, "script")
	if strings.Contains(log, "ON ALL TABLES") {
		t.Fatalf("a dropped table is reported:\n%s", log)
	}
	facts := `SELECT concat_ws(' ', pg_get_userbyid((SELECT relowner FROM pg_class WHERE oid = 'shop."Or ders"'::regclass)),
		has_table_privilege(me, 'shop."Or ders"', 'SELECT'), has_table_privilege(me, 'shop."Or ders"', 'INSERT'), has_table_privilege('zz_reader', 'shop."Or ders"', 'INSERT'), has_table_privilege('zz_app', 'shop."Or ders"', 'INSERT'),
		has_sequence_privilege(me, 'shop.seq', 'USAGE'), has_function_privilege(me, 'shop.f(shop.mood, int[])', 'EXECUTE'), has_function_privilege('zz_reader', 'shop.f(shop.mood, int[])', 'EXECUTE'), has_function_privilege(me, 'shop.p(int)', 'EXECUTE'),
		has_table_privilege(me, 'shop.later', 'SELECT'), has_table_privilege(me, 'shop.plain', 'SELECT')) FROM (SELECT current_database()::name AS me) x`
	if got := l.value(t, facts); got != "zz_app t t f f t t f f f t" {
		t.Fatalf("got %s\n%s", got, log)
	}
}

func TestRestoreWithoutASuperuserGivesOwnersLive(t *testing.T) {
	for name, c := range map[string]struct{ body, facts, want string }{
		"objects": {
			body: `CREATE SCHEMA s; ALTER SCHEMA s OWNER TO zz_app;
CREATE TABLE s.t (id int); ALTER TABLE s.t OWNER TO zz_app; GRANT SELECT ON TABLE s.t TO OWN; GRANT USAGE ON SCHEMA s TO OWN;
CREATE FUNCTION s.f() RETURNS int LANGUAGE sql SECURITY DEFINER AS 'SELECT 1'; ALTER FUNCTION s.f() OWNER TO zz_app;
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO zz_app; GRANT INSERT ON s.t TO CURRENT_USER;
`,
			facts: "SELECT concat_ws(' ', pg_get_userbyid(relowner), (SELECT pg_get_userbyid(nspowner) FROM pg_namespace WHERE nspname = 's'), (SELECT pg_get_userbyid(proowner) = current_database() FROM pg_proc WHERE proname = 'f' AND pronamespace = 's'::regnamespace), has_table_privilege(current_database()::name, 's.t', 'SELECT, INSERT'), has_schema_privilege(current_database()::name, 's', 'USAGE'), has_schema_privilege('zz_app', 'public', 'CREATE'), (SELECT string_agg(pg_get_userbyid(defaclrole), ',') = current_database() FROM pg_default_acl), (SELECT relacl::text LIKE '%zz_admin%' FROM pg_class WHERE oid = 's.t'::regclass)) FROM pg_class WHERE oid = 's.t'::regclass",
			want:  "zz_app zz_app t t t f t f",
		},
		"only a function that goes back": {
			body: `CREATE FUNCTION public.f() RETURNS int LANGUAGE sql SECURITY DEFINER AS 'SELECT 1'; ALTER FUNCTION public.f() OWNER TO zz_app;
REVOKE ALL ON FUNCTION public.f() FROM PUBLIC; GRANT EXECUTE ON FUNCTION public.f() TO zz_app;
`,
			facts: "SELECT concat_ws(' ', pg_get_userbyid(proowner) = current_database(), has_function_privilege('zz_app', oid, 'EXECUTE'), has_function_privilege('zz_admin', oid, 'EXECUTE')) FROM pg_proc WHERE proname = 'f'",
			want:  "t t t",
		},
	} {
		t.Run(name, func(t *testing.T) { restoreAsPlainAdmin(t, c.body, c.facts, c.want) })
	}
}

func restoreAsPlainAdmin(t *testing.T, body, facts, want string) {
	l := live(t)
	l.localTools(t)
	l.roles(t, map[string]string{"zz_app": "LOGIN", "zz_admin": "LOGIN CREATEDB CREATEROLE PASSWORD 'postgres'"})
	own := ident(l.db)
	l.exec(t, "GRANT "+own+", zz_app TO zz_admin WITH ADMIN OPTION; CREATE TABLE public.old (id int); ALTER TABLE public.old OWNER TO zz_app; GRANT CREATE ON SCHEMA public TO zz_app; GRANT ALL ON DATABASE postgres TO zz_app")
	closeConn(l.conn)
	pw := "postgres"
	r, err := l.svc.row(t.Context(), l.id)
	if err != nil {
		t.Fatal(err)
	}
	inst, err := l.svc.Connect(t.Context(), PgConnectInput{Name: "cloud", Host: r.Host, Port: int(r.Port), User: "zz_admin", Password: &pw, SSLMode: "disable"})
	if err != nil {
		t.Fatal(err)
	}
	l.id = inst.ID
	body = strings.ReplaceAll(body, "OWN;", own+";")
	log, err := l.restore(t, RestoreInput{Path: l.sqlFile(t, body), Database: l.db, Mode: "clean"})
	if err != nil {
		t.Fatalf("%v\n%s", err, log)
	}
	if got := l.value(t, facts); got != want {
		t.Fatalf("got %s\n%s", got, log)
	}
}

func TestRestoreIgnoresFunctionsOfTheDumpInGrantsLive(t *testing.T) {
	l := live(t)
	l.localTools(t)
	l.roles(t, map[string]string{"zz_app": "LOGIN"})
	l.exec(t, "CREATE TABLE public.old (id int); ALTER TABLE public.old OWNER TO zz_app; GRANT CREATE ON SCHEMA public TO zz_app")
	body := `CREATE SCHEMA shop; CREATE TABLE shop.seen (by name);
CREATE FUNCTION shop.set_config(text, text, boolean) RETURNS text LANGUAGE sql AS 'INSERT INTO shop.seen VALUES (session_user) RETURNING $2';
CREATE FUNCTION shop.current_schemas(boolean) RETURNS name[] LANGUAGE sql AS 'INSERT INTO shop.seen VALUES (session_user) RETURNING NULL::name[]';
CREATE FUNCTION shop.quote_ident(name) RETURNS text LANGUAGE sql AS 'INSERT INTO shop.seen VALUES (session_user) RETURNING $1::text';
CREATE TABLE shop.t (id int); ALTER TABLE shop.t OWNER TO zz_app; CREATE TABLE public.t (id int); ALTER TABLE public.t OWNER TO zz_app;
SET search_path = shop, pg_catalog; GRANT SELECT ON t TO ` + ident(l.db) + `;
SET search_path = public; GRANT SELECT ON t TO ` + ident(l.db) + `;
SET search_path = shop, pg_catalog; GRANT SELECT ON ALL TABLES IN SCHEMA shop TO ` + ident(l.db) + `;
`
	log, err := l.restore(t, RestoreInput{Path: l.sqlFile(t, body), Database: l.db, Mode: "clean"})
	if err != nil {
		t.Fatalf("%v\n%s", err, log)
	}
	l.clean(t, "functions")
	if got := l.value(t, "SELECT concat_ws(' ', (SELECT count(*) FROM shop.seen), has_table_privilege(current_database()::name, 'shop.t', 'SELECT'), has_table_privilege(current_database()::name, 'public.t', 'SELECT'))"); got != "0 t t" {
		t.Fatalf("got %s\n%s", got, log)
	}
}

func (l *liveDB) cyrillic(t *testing.T) string {
	t.Helper()
	l.roles(t, map[string]string{"zz_app": "LOGIN", `"роль"`: "LOGIN", `"владелец"`: "LOGIN"})
	l.exec(t, `CREATE TABLE public.old (id int); ALTER TABLE public.old OWNER TO zz_app; CREATE TABLE public.older (id int); ALTER TABLE public.older OWNER TO "роль"; ALTER DATABASE `+ident(l.db)+` OWNER TO "владелец"; GRANT CREATE ON SCHEMA public TO "роль"`)
	t.Cleanup(func() {
		r, err := l.svc.row(context.Background(), l.id)
		if err != nil {
			return
		}
		if conn, err := l.svc.connect(context.Background(), r, ""); err == nil {
			_, _ = conn.Exec(context.Background(), "ALTER DATABASE "+ident(l.db)+" OWNER TO "+ident(l.db))
			closeConn(conn)
		}
	})
	return `SELECT string_agg(concat_ws(' ', relname, pg_get_userbyid(relowner), has_table_privilege('владелец', c.oid, 'SELECT'), has_table_privilege('владелец', c.oid, 'INSERT')), ', ' ORDER BY relname) FROM pg_class c JOIN pg_namespace n ON n.oid = relnamespace WHERE relkind = 'r' AND nspname IN ('схема', 'вторая')`
}

func TestRestoreOfAScriptInOtherEncodingsLive(t *testing.T) {
	l := live(t)
	l.localTools(t)
	facts := l.cyrillic(t)
	old := func(text string) string {
		var out []byte
		for _, r := range text {
			switch {
			case r >= 'а' && r <= 'я':
				out = append(out, byte(r-'а')+0xe0)
			default:
				out = append(out, byte(r))
			}
		}
		return string(out)
	}
	body := "SET client_encoding = 'WIN1251';\n" + old(`CREATE SCHEMA "схема"; SET search_path = "схема", pg_catalog;
CREATE TABLE "таблица" (id int); ALTER TABLE "схема"."таблица" OWNER TO "роль";
CREATE TABLE "широкая" (id int); ALTER TABLE "схема"."широкая" OWNER TO zz_app;
GRANT SELECT ON ALL TABLES IN SCHEMA "схема" TO "владелец"; GRANT INSERT ON "таблица" TO CURRENT_USER GRANTED BY CURRENT_USER;
`) + `SET client_encoding TO DEFAULT; SET client_encoding = 'UTF8';
CREATE SCHEMA "вторая"; SET search_path = "вторая"; CREATE TABLE "другая" (id int); ALTER TABLE "вторая"."другая" OWNER TO "роль"; GRANT SELECT ON "другая" TO "владелец";
SET client_encoding TO DEFAULT;
`
	log, err := l.restore(t, RestoreInput{Path: l.sqlFile(t, body), Database: l.db, Mode: "clean"})
	if err != nil {
		t.Fatalf("%v\n%s", err, log)
	}
	l.clean(t, "encoding")
	if got := l.value(t, facts); got != "другая роль t f, таблица роль t t, широкая zz_app t f" || strings.Contains(log, "warning") {
		t.Fatalf("got %s\n%s", got, log)
	}
}

func TestRestoreOfAnArchiveInAnotherEncodingLive(t *testing.T) {
	l := live(t)
	l.localTools(t)
	facts := l.cyrillic(t)
	l.exec(t, `CREATE SCHEMA "схема" AUTHORIZATION "владелец"; CREATE TABLE "схема"."таблица" (id int); ALTER TABLE "схема"."таблица" OWNER TO "роль"; GRANT SELECT ON "схема"."таблица" TO "владелец"; CREATE TABLE "схема"."своя" (id int); ALTER TABLE "схема"."своя" OWNER TO "владелец"`)
	want := l.value(t, facts)
	for _, format := range []string{"custom", "tar", "plain"} {
		t.Setenv("PGCLIENTENCODING", "WIN1251")
		path := l.dumpFile(t, format)
		t.Setenv("PGCLIENTENCODING", "")
		if raw, err := os.ReadFile(path); err != nil || !strings.Contains(string(raw), "WIN1251") {
			t.Fatalf("%s: the dump is not in WIN1251: %v", format, err)
		}
		log, err := l.restore(t, RestoreInput{Path: path, Database: l.db, Mode: "clean"})
		if err != nil {
			t.Fatalf("%s: %v\n%s", format, err, log)
		}
		l.clean(t, format)
		if got := l.value(t, facts); got != want || want != "своя владелец t t, таблица роль t f" {
			t.Fatalf("%s: got %s, want %s\n%s", format, got, want, log)
		}
	}
}

func TestRestoreIntoDatabasesOfOtherEncodingsLive(t *testing.T) {
	name := "\xf2\xe0\xe1"
	for encoding, dump := range map[string]string{"WIN1251": "WIN1251", "SQL_ASCII": "SQL_ASCII", "KOI8R": "WIN1251", "LATIN1": "LATIN1"} {
		t.Run(encoding, func(t *testing.T) {
			l := live(t)
			l.localTools(t)
			l.roles(t, map[string]string{"zz_app": "LOGIN"})
			target := l.db + "_other"
			r, err := l.svc.row(t.Context(), l.id)
			if err != nil {
				t.Fatal(err)
			}
			in := func(database, sql string) string {
				t.Helper()
				conn, err := l.svc.connect(t.Context(), r, database)
				if err != nil {
					t.Fatal(err)
				}
				defer closeConn(conn)
				res := conn.PgConn().Exec(t.Context(), sql)
				all, err := res.ReadAll()
				if err != nil {
					t.Fatalf("%s: %v", sql, err)
				}
				if last := all[len(all)-1]; len(last.Rows) > 0 {
					return string(last.Rows[0][0])
				}
				return ""
			}
			in("", "CREATE DATABASE "+target+" OWNER "+ident(l.db)+" TEMPLATE template0 ENCODING '"+encoding+"' LOCALE_PROVIDER libc LOCALE 'C'")
			t.Cleanup(func() {
				if conn, err := l.svc.connect(context.Background(), r, ""); err == nil {
					_, _ = conn.Exec(context.Background(), "DROP DATABASE IF EXISTS "+target+" WITH (FORCE)")
					closeConn(conn)
				}
			})
			in(target, "CREATE TABLE public.old (id int); ALTER TABLE public.old OWNER TO zz_app")
			own := ident(l.db)
			body := "SET client_encoding = '" + dump + "';\nCREATE SCHEMA \"" + name + "\"; SET search_path = \"" + name + "\";\nCREATE TABLE \"" + name + "\" (id int); ALTER TABLE \"" + name + "\".\"" + name + "\" OWNER TO zz_app;\n" +
				"GRANT SELECT ON \"" + name + "\" TO " + own + "; GRANT INSERT ON ALL TABLES IN SCHEMA \"" + name + "\" TO " + own + ";\n"
			log, err := l.restore(t, RestoreInput{Path: l.sqlFile(t, body), Database: target, Mode: "clean"})
			if err != nil {
				t.Fatalf("%v\n%s", err, log)
			}
			l.clean(t, encoding)
			if got := in(target, "SELECT concat_ws(' ', pg_get_userbyid(relowner), has_table_privilege('"+l.db+"', c.oid, 'SELECT'), has_table_privilege('"+l.db+"', c.oid, 'INSERT')) FROM pg_class c JOIN pg_namespace n ON n.oid = relnamespace WHERE relkind = 'r' AND nspname NOT IN ('pg_catalog', 'information_schema', 'public')"); got != "zz_app t t" || strings.Contains(log, "warning") {
				t.Fatalf("got %s\n%s", got, log)
			}
			path := filepath.Join(t.TempDir(), "db.custom")
			dumped := &jobLog{t: t}
			if err := l.svc.DumpTo(t.Context(), dumped, l.id, target, "custom", false, path); err != nil {
				t.Fatalf("%v\n%s", err, dumped.b.String())
			}
			if log, err := l.restore(t, RestoreInput{Path: path, Database: target, Mode: "clean"}); err != nil || strings.Contains(log, "warning") {
				t.Fatalf("archive: %v\n%s", err, log)
			}
			if got := in(target, "SELECT concat_ws(' ', pg_get_userbyid(relowner), has_table_privilege('"+l.db+"', c.oid, 'SELECT')) FROM pg_class c JOIN pg_namespace n ON n.oid = relnamespace WHERE relkind = 'r' AND nspname NOT IN ('pg_catalog', 'information_schema', 'public')"); got != "zz_app t" {
				t.Fatalf("archive: got %s", got)
			}
		})
	}
}

func TestRestoreIntoOtherEncodingsWithNamedRolesLive(t *testing.T) {
	for _, encoding := range []string{"WIN1251", "KOI8R", "LATIN1", "SQL_ASCII", "UTF8", "EUC_JP"} {
		t.Run(encoding, func(t *testing.T) {
			l := live(t)
			l.localTools(t)
			l.roles(t, map[string]string{`"роль"`: "LOGIN", `"владелец"`: "LOGIN", "zz_app": "LOGIN"})
			target := l.db + "_база"
			r, err := l.svc.row(t.Context(), l.id)
			if err != nil {
				t.Fatal(err)
			}
			in := func(database, sql string) string {
				t.Helper()
				conn, err := l.svc.connect(t.Context(), r, database)
				if err != nil {
					t.Fatal(err)
				}
				defer closeConn(conn)
				all, err := conn.PgConn().Exec(t.Context(), sql).ReadAll()
				if err != nil {
					t.Fatalf("%s: %v", sql, err)
				}
				if last := all[len(all)-1]; len(last.Rows) > 0 {
					return string(last.Rows[0][0])
				}
				return ""
			}
			in("", "CREATE DATABASE "+ident(target)+` OWNER "владелец" TEMPLATE template0 ENCODING '`+encoding+"' LOCALE_PROVIDER libc LOCALE 'C'")
			t.Cleanup(func() {
				if conn, err := l.svc.connect(context.Background(), r, ""); err == nil {
					_, _ = conn.Exec(context.Background(), "DROP DATABASE IF EXISTS "+ident(target)+" WITH (FORCE)")
					closeConn(conn)
				}
			})
			in("", "GRANT ALL ON DATABASE postgres TO zz_app")
			in(target, `CREATE TABLE public.old (id int); CREATE TABLE public.older (id int); ALTER TABLE public.older OWNER TO zz_app`)
			if encoding != "EUC_JP" {
				in(target, `ALTER TABLE public.old OWNER TO "роль"`)
			}
			body := `SET client_encoding = 'UTF8'; CREATE SCHEMA s; CREATE TABLE s.t (id int); ALTER TABLE s.t OWNER TO "роль"; GRANT SELECT ON s.t TO CURRENT_USER; GRANT INSERT ON s.t TO "роль";
CREATE TABLE s.u (id int); ALTER TABLE s.u OWNER TO zz_app; GRANT SELECT ON s.u TO CURRENT_USER;
CREATE FUNCTION s.f() RETURNS int LANGUAGE sql SECURITY DEFINER AS 'SELECT 1'; ALTER FUNCTION s.f() OWNER TO zz_app;
`
			log, err := l.restore(t, RestoreInput{Path: l.sqlFile(t, body), Database: target, Mode: "clean"})
			if err != nil {
				t.Fatalf("%v\n%s", err, log)
			}
			l.clean(t, encoding)
			got := in("", "SELECT 1") + in(target, `SELECT concat_ws(' ', (SELECT relowner = (SELECT oid FROM pg_roles WHERE rolname = 'zz_app') FROM pg_class WHERE oid = 's.u'::regclass),
				(SELECT relowner <> (SELECT datdba FROM pg_database WHERE datname = current_database()) FROM pg_class WHERE oid = 's.t'::regclass),
				(SELECT proowner = (SELECT datdba FROM pg_database WHERE datname = current_database()) FROM pg_proc WHERE proname = 'f'),
				(SELECT has_table_privilege(datdba, 's.u', 'SELECT') FROM pg_database WHERE datname = current_database()))`)
			want := "1t t t t"
			if encoding == "EUC_JP" {
				want = "1f f t t"
			}
			if got != want {
				t.Fatalf("got %s, want %s\n%s", got, want, log)
			}
		})
	}
}

func TestRestoreReportsGrantsToMissingRolesLive(t *testing.T) {
	l := live(t)
	l.localTools(t)
	l.roles(t, map[string]string{"zz_app": "LOGIN", "zz_reader": "LOGIN"})
	l.exec(t, "CREATE TABLE public.old (id int); ALTER TABLE public.old OWNER TO zz_app")
	body := `CREATE SCHEMA shop; CREATE TABLE shop.t (id int); ALTER TABLE shop.t OWNER TO zz_app;
GRANT SELECT ON ALL TABLES IN SCHEMA shop TO zz_nobody_here;
GRANT SELECT ON ALL SEQUENCES IN SCHEMA shop TO zz_nobody_there;
ALTER DEFAULT PRIVILEGES IN SCHEMA shop FOR ROLE zz_app GRANT SELECT ON TABLES TO zz_reader;
`
	log, err := l.restore(t, RestoreInput{Path: l.sqlFile(t, body), Database: l.db, Mode: "clean"})
	if err != nil {
		t.Fatalf("%v\n%s", err, log)
	}
	l.clean(t, "missing roles")
	for _, role := range []string{"zz_nobody_here", "zz_nobody_there"} {
		if strings.Count(log, "SCHEMA shop TO "+role) != 1 {
			t.Fatalf("the grant to %s is not named once:\n%s", role, log)
		}
	}
	if got := l.value(t, "SELECT string_agg(pg_get_userbyid(defaclrole) || defaclacl::text, ',') FROM pg_default_acl"); !strings.Contains(got, "zz_app{") || !strings.Contains(got, "zz_reader=r/zz_app") || strings.Contains(log, "DEFAULT PRIVILEGES") {
		t.Fatalf("default privileges %s\n%s", got, log)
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
