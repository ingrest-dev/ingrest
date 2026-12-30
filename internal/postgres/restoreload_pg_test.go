package postgres

import (
	"os"
	"strings"
	"testing"
)

func (l *liveDB) reload(t *testing.T, path string) string {
	t.Helper()
	log, err := l.restore(t, RestoreInput{Path: path, Database: l.db, Mode: "clean"})
	if err != nil {
		t.Fatalf("%v\n%s", err, log)
	}
	l.clean(t, path)
	return log
}

func TestRestoreRunsEveryPartOfAStatementLive(t *testing.T) {
	l := live(t)
	l.localTools(t)
	l.roles(t, map[string]string{"zz_app": "LOGIN"})
	l.exec(t, "CREATE TABLE public.old (id int); ALTER TABLE public.old OWNER TO zz_app")
	log := l.reload(t, l.sqlFile(t, `CREATE TABLE public.a (id int); ALTER TABLE public.a ADD COLUMN n int, ADD COLUMN m int DEFAULT 7, OWNER TO zz_app;
CREATE TABLE public.b (id int); ALTER TABLE public.b ADD COLUMN n int, OWNER TO `+ident(l.db)+`;
COPY public.a (id, n) FROM stdin;
1	2
\.
SET search_path = public;
CREATE TABLE r1 (id int); ALTER TABLE r1 ENABLE ROW LEVEL SECURITY; ALTER TABLE r1 RENAME TO "R one";
CREATE TABLE r2 (id int); ALTER TABLE r2 ENABLE ROW LEVEL SECURITY; ALTER TABLE r2 DISABLE ROW LEVEL SECURITY;
CREATE TABLE r3 (id int); ALTER TABLE r3 ENABLE ROW LEVEL SECURITY; DROP TABLE r3;
CREATE TABLE r4 (id int); ALTER TABLE r4 ADD COLUMN n int, ENABLE ROW LEVEL SECURITY;
BEGIN; CREATE TABLE r5 (id int); ALTER TABLE r5 ENABLE ROW LEVEL SECURITY; ROLLBACK;
CREATE TABLE r6 (id int); ALTER TABLE r6 ENABLE ROW LEVEL SECURITY; ALTER TABLE r6 FORCE ROW LEVEL SECURITY; INSERT INTO r6 VALUES (1);
SET search_path = '';
`))
	if got := l.value(t, "SELECT (SELECT n || ' ' || m FROM public.a) || ' ' || pg_get_userbyid(relowner) || ' ' || (SELECT count(n) FROM public.b) FROM pg_class WHERE oid = 'public.a'::regclass"); got != "2 7 zz_app 0" {
		t.Fatalf("got %s\n%s", got, log)
	}
	if got := l.value(t, "SELECT string_agg(relname || '=' || relrowsecurity, ' ' ORDER BY relname COLLATE \"C\") FROM pg_class WHERE relnamespace = 'public'::regnamespace AND relkind = 'r' AND lower(relname) LIKE 'r%'"); got != "R one=true r2=false r4=true r6=true" {
		t.Fatalf("got %s\n%s", got, log)
	}
	if got := l.value(t, "SELECT count(*) FROM public.r6"); got != "1" {
		t.Fatalf("rows of r6: %s\n%s", got, log)
	}
}

func TestRestoreFailsWhenRowsNeedAMissingRoleLive(t *testing.T) {
	l := live(t)
	l.localTools(t)
	l.roles(t, map[string]string{"zz_gone": ""})
	l.exec(t, "CREATE TABLE public.t (r regrole); INSERT INTO public.t VALUES ('zz_gone'); CREATE TABLE public.keep (id int); INSERT INTO public.keep VALUES (1)")
	paths := map[string]string{"plain": l.dumpFile(t, "plain"), "custom": l.dumpFile(t, "custom"), "tar": l.dumpFile(t, "tar")}
	l.exec(t, "TRUNCATE public.t; DROP ROLE zz_gone")
	for format, path := range paths {
		log, err := l.restore(t, RestoreInput{Path: path, Database: l.db, Mode: "clean"})
		if err == nil {
			t.Fatalf("%s: a table without its rows counts as restored\n%s", format, log)
		}
		l.clean(t, format)
		if got := l.value(t, "SELECT count(*) FROM public.keep"); got != "1" {
			t.Fatalf("%s: the live database changed", format)
		}
	}
}

func TestRestoreNamesRightsOnExtensionObjectsLive(t *testing.T) {
	l := live(t)
	l.localTools(t)
	l.exec(t, "CREATE EXTENSION dblink SCHEMA public; REVOKE ALL ON FUNCTION public.dblink_connect(text) FROM PUBLIC; CREATE TABLE public.t (id int); GRANT SELECT ON public.t TO PUBLIC")
	for _, format := range []string{"plain", "custom", "tar"} {
		path := l.dumpFile(t, format)
		log := l.reload(t, path)
		if strings.Count(log, "left out: REVOKE ALL ON FUNCTION public.dblink_connect") != 1 || strings.Contains(log, "left out: GRANT SELECT") {
			t.Fatalf("%s: the lost REVOKE is not named once:\n%s", format, log)
		}
		if got := l.value(t, "REVOKE ALL ON FUNCTION public.dblink_connect(text) FROM PUBLIC; SELECT has_table_privilege('public', 'public.t', 'SELECT')"); got != "t" {
			t.Fatalf("%s: %s", format, got)
		}
	}
}

func TestRestoreKeepsPublicationsWithOptionsLive(t *testing.T) {
	l := live(t)
	l.localTools(t)
	l.exec(t, "CREATE TABLE public.t (id int); CREATE PUBLICATION zz_all FOR ALL TABLES WITH (publish_via_partition_root)")
	for _, format := range []string{"plain", "custom", "tar"} {
		log := l.reload(t, l.dumpFile(t, format))
		if got := l.value(t, "SELECT string_agg(pubname || puballtables || pubviaroot, ',') FROM pg_publication"); got != "zz_alltruetrue" || strings.Contains(log, "left out") {
			t.Fatalf("%s: %q\n%s", format, got, log)
		}
	}
}

func TestRestoreLeavesOutContentOfExtensionTablesLive(t *testing.T) {
	l := live(t)
	l.localTools(t)
	if l.value(t, "SELECT count(*) FROM pg_available_extensions WHERE name = 'zz_conf'") == "0" {
		t.Skip("copy testdata/extension into the extension directory of the server")
	}
	l.roles(t, map[string]string{`"zz odd role"`: "LOGIN"})
	l.exec(t, `CREATE SCHEMA zz_conf AUTHORIZATION "zz odd role"; CREATE EXTENSION zz_conf; INSERT INTO zz_conf.part_config (name) VALUES ('a'), ('b'); CREATE TABLE public.part_config (id int); INSERT INTO public.part_config VALUES (5)`)
	paths := map[string]string{}
	for _, format := range []string{"plain", "custom", "tar"} {
		paths[format] = l.dumpFile(t, format)
	}
	raw, err := os.ReadFile(paths["plain"])
	if err != nil {
		t.Fatal(err)
	}
	paths["inserts"] = l.sqlFile(t, strings.Replace(string(raw), "SELECT pg_catalog.setval(", "INSERT INTO zz_conf.part_config VALUES (8, 'c');\nINSERT INTO zz_conf.part_config VALUES (9, 'd');\nSELECT pg_catalog.setval(", 1))
	for format, path := range paths {
		log := l.reload(t, path)
		if strings.Count(log, "left out: the content of zz_conf.part_config ") != 1 || strings.Count(log, "left out: the content of zz_conf.part_config_id_seq ") != 1 {
			t.Fatalf("%s: the content is not named once:\n%s", format, log)
		}
		if got := l.value(t, "SELECT (SELECT count(*) FROM zz_conf.part_config) || ' ' || (SELECT sum(id) FROM public.part_config)"); got != "0 5" {
			t.Fatalf("%s: got %s\n%s", format, got, log)
		}
	}
}

func TestRestoreGivesTablesOfTheLoginToTheOwnerLive(t *testing.T) {
	l := live(t)
	l.localTools(t)
	l.roles(t, map[string]string{"aa_app": "LOGIN", "zz_app": "LOGIN"})
	l.exec(t, "CREATE TABLE public.old (id int); ALTER TABLE public.old OWNER TO aa_app; CREATE TABLE public.older (id int); ALTER TABLE public.older OWNER TO zz_app")
	log := l.reload(t, l.sqlFile(t, `CREATE TABLE public.a (id int); ALTER TABLE public.a OWNER TO aa_app; CREATE TABLE public.z (id int); ALTER TABLE public.z OWNER TO zz_app;
CREATE SCHEMA own; GRANT ALL ON SCHEMA own TO PUBLIC; SET SESSION AUTHORIZATION DEFAULT; RESET ROLE; CREATE TABLE own.t (id int);
`))
	if got := l.value(t, "SELECT string_agg(relname || (CASE pg_get_userbyid(relowner) WHEN current_database() THEN ' own' ELSE ' ' || pg_get_userbyid(relowner) END), ', ' ORDER BY relname) FROM pg_class WHERE relkind = 'r' AND relname IN ('a', 'z', 't')"); got != "a aa_app, t own, z zz_app" {
		t.Fatalf("got %s\n%s", got, log)
	}
}

func TestRestoreOfAPlainDumpOfItsOwnEncodingLive(t *testing.T) {
	for _, encoding := range []string{"WIN1251", "KOI8R", "UTF8"} {
		t.Run(encoding, func(t *testing.T) {
			l := live(t)
			l.localTools(t)
			l.roles(t, map[string]string{`"Иван"`: "LOGIN"})
			target := l.db + "_other"
			in := l.otherDB(t, target, ident(l.db), encoding)
			in(target, "CREATE TABLE public.t (id int); ALTER TABLE public.t OWNER TO \"Иван\"")
			path := t.TempDir() + "/db.plain"
			if err := l.svc.DumpTo(t.Context(), &jobLog{t: t}, l.id, target, "plain", false, path); err != nil {
				t.Fatal(err)
			}
			log, err := l.restore(t, RestoreInput{Path: path, Database: target, Mode: "clean"})
			if err != nil {
				t.Fatalf("%v\n%s", err, log)
			}
			if got := in(target, "SELECT pg_get_userbyid(relowner) FROM pg_class WHERE oid = 'public.t'::regclass"); got != "Иван" {
				t.Fatalf("got %q\n%s", got, log)
			}
		})
	}
}

func TestRestoreNamesDefaultRightsItCannotReadLive(t *testing.T) {
	l := live(t)
	l.localTools(t)
	l.roles(t, map[string]string{"zz_app": "LOGIN", `"роль"`: "LOGIN"})
	l.exec(t, `CREATE TABLE public.t (id int); ALTER TABLE public.t OWNER TO zz_app; ALTER DEFAULT PRIVILEGES FOR ROLE zz_app GRANT SELECT ON TABLES TO "роль"`)
	path := l.dumpFile(t, "custom")
	target := l.db + "_other"
	in := l.otherDB(t, target, ident(l.db), "LATIN1")
	in(target, "CREATE TABLE public.t (id int); ALTER TABLE public.t OWNER TO zz_app")
	log, err := l.restore(t, RestoreInput{Path: path, Database: target, Mode: "clean"})
	if err != nil {
		t.Fatalf("%v\n%s", err, log)
	}
	if strings.Count(log, "left out: ALTER DEFAULT PRIVILEGES FOR ROLE zz_app") != 1 {
		t.Fatalf("the lost default rights are not named once:\n%s", log)
	}
}
