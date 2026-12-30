package postgres

import (
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
)

func statements(t *testing.T, text string) []string {
	t.Helper()
	s := newScript(strings.NewReader(text))
	var out []string
	for {
		stmt, err := s.next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, stmt)
		if copyStdinRe.MatchString(stmt) {
			rows, err := s.rows()
			if err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(rows)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, "data:"+string(data))
		}
	}
}

func TestScriptStatements(t *testing.T) {
	long := strings.Repeat("x", 600<<10)
	cases := map[string]struct {
		in   string
		want []string
	}{
		"comments":       {"-- a; b\n/* c; /* d; */ e; */ SELECT 1; -- tail\nSELECT/* ; */2;\n", []string{"SELECT 1;", "SELECT 2;"}},
		"quotes":         {`SELECT 'a;''b', "c;""d"; SELECT E'\';', 'x\';`, []string{`SELECT 'a;''b', "c;""d";`, `SELECT E'\';', 'x\';`}},
		"doubled quotes": {`SELECT E'it''s \'; a'; SELECT 'a''\'; SELECT "a""\";`, []string{`SELECT E'it''s \'; a';`, `SELECT 'a''\';`, `SELECT "a""\";`}},
		"old strings":    {"SET standard_conforming_strings = off;\nSELECT 'it\\';s';\nSET standard_conforming_strings TO on;\nSELECT '\\';", []string{"SET standard_conforming_strings = off;", `SELECT 'it\';s';`, "SET standard_conforming_strings TO on;", `SELECT '\';`}},
		"dollars":        {"DO $$ a; $x$ b; $$; SELECT $x$ $y$; $$ ;$x$, a$1;", []string{"DO $$ a; $x$ b; $$;", "SELECT $x$ $y$; $$ ;$x$, a$1;"}},
		"standard body":  {"CREATE OR REPLACE FUNCTION f() RETURNS int BEGIN ATOMIC SELECT CASE WHEN true THEN 1 END; SELECT 2; END; SELECT 3;", []string{"CREATE OR REPLACE FUNCTION f() RETURNS int BEGIN ATOMIC SELECT CASE WHEN true THEN 1 END; SELECT 2; END;", "SELECT 3;"}},
		"rule":           {"CREATE RULE r AS ON INSERT TO t DO ALSO (SELECT 1; SELECT 2); SELECT 3;", []string{"CREATE RULE r AS ON INSERT TO t DO ALSO (SELECT 1; SELECT 2);", "SELECT 3;"}},
		"restrict":       {"\\restrict abc\n\nSELECT 1;\n\n\\unrestrict abc\n", []string{"SELECT 1;"}},
		"copy":           {"COPY public.t (a, b) FROM stdin;\n1\t;'$$\n\\\\.\tx\n\\.\n\nSELECT 1;", []string{"COPY public.t (a, b) FROM stdin;", "data:1\t;'$$\n\\\\.\tx\n", "SELECT 1;"}},
		"copy windows":   {"COPY t FROM stdin;\r\n1\r\n\\.\r\nSELECT 1;\r\n", []string{"COPY t FROM stdin;", "data:1\r\n", "SELECT 1;"}},
		"copy long line": {"COPY t FROM stdin;\n" + long + "\n\\.\nSELECT 1;", []string{"COPY t FROM stdin;", "data:" + long + "\n", "SELECT 1;"}},
		"no last end":    {"\ufeffSELECT 1;;\nSELECT 2", []string{"SELECT 1;", "SELECT 2"}},
	}
	for name, c := range cases {
		if got := statements(t, c.in); !slices.Equal(got, c.want) {
			t.Errorf("%s:\n got %.200q\nwant %.200q", name, got, c.want)
		}
	}
}

func TestScriptRefusesPsqlCommands(t *testing.T) {
	for _, in := range []string{"SELECT 1;\n\\i other.sql\n", "SELECT 1 \\gset\n", "\\set a 1\n"} {
		if _, err := scriptExtensions(strings.NewReader(in)); err == nil || !strings.Contains(err.Error(), "the psql command") {
			t.Errorf("%q: %v", in, err)
		}
	}
}

func TestScriptExtensions(t *testing.T) {
	got, err := scriptExtensions(strings.NewReader("CREATE EXTENSION IF NOT EXISTS hstore WITH SCHEMA public;\nCREATE EXTENSION \"uuid-ossp\" SCHEMA \"My Ext\" VERSION '1.1';\nCREATE EXTENSION citext;\nCREATE EXTENSION earthdistance WITH SCHEMA public CASCADE;\nCREATE EXTENSION cube cascade ;\nCOPY t FROM stdin;\nCREATE EXTENSION fake;\n\\.\nSELECT 'CREATE EXTENSION no;';\n"))
	want := []dumpExtension{{"hstore", "public", false}, {"uuid-ossp", "My Ext", false}, {"citext", "", false}, {"earthdistance", "public", true}, {"cube", "", true}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("%v %v", got, err)
	}
}

func TestKeepSchemas(t *testing.T) {
	schemas := []string{"public", "My Ext"}
	for stmt, want := range map[string]string{
		"DROP SCHEMA public CASCADE;":                          "",
		"DROP SCHEMA IF EXISTS public;":                        "",
		`drop schema if exists "My Ext" , PUBLIC restrict`:     "",
		"DROP SCHEMA shop;":                                    "DROP SCHEMA shop;",
		`DROP SCHEMA IF EXISTS shop, "My Ext", "a,b" CASCADE;`: `DROP SCHEMA IF EXISTS shop, "a,b" CASCADE;`,
		"DROP TABLE public.t;":                                 "DROP TABLE public.t;",
	} {
		if got := keepSchemas(stmt, schemas); got != want {
			t.Errorf("%s: %q, want %q", stmt, got, want)
		}
	}
}

func skippedCommands(out string) ([]skippedSQL, bool) {
	l := &restoreLog{}
	for len(out) > 0 {
		n := min(7, len(out))
		_, _ = l.Write([]byte(out[:n]))
		out = out[n:]
	}
	return l.skipped()
}

func TestSkippedCommands(t *testing.T) {
	out := `pg_restore: while PROCESSING TOC:
pg_restore: error: could not execute query: ERROR:  role "app_ro" does not exist
Command was: GRANT SELECT ON TABLE public.t TO app_ro;


pg_restore: from TOC entry 3430; 3466 16574 EVENT TRIGGER e postgres
pg_restore: error: could not execute query: ERROR:  permission denied to create event trigger "e"
HINT:  Must be superuser to create an event trigger.
Command was: CREATE EVENT TRIGGER e ON ddl_command_end
   EXECUTE FUNCTION public.f();


pg_restore: error: could not execute query: ERROR:  role "app_ro" does not exist
Command was: CREATE POLICY p ON public.t TO app_ro;


pg_restore: warning: errors ignored on restore: 3
`
	got, ok := skippedCommands(out)
	if !ok || len(got) != 3 || got[1].stmt != "CREATE EVENT TRIGGER e ON ddl_command_end\n   EXECUTE FUNCTION public.f();" {
		t.Fatalf("%q %v", got, ok)
	}
	for name, text := range map[string]string{
		"another error":   out + "pg_restore: error: could not execute query: ERROR:  no space left on device\n",
		"a refused table": out + "pg_restore: error: could not execute query: ERROR:  permission denied for schema x\nCommand was: CREATE TABLE x.t (id int);\n",
		"lost rows":       out + "pg_restore: error: COPY failed for table \"t\": ERROR:  role \"bob\" does not exist\nCONTEXT:  COPY t, line 1, column r: \"bob\"\n",
		"a lost table":    out + "pg_restore: error: could not execute query: ERROR:  role \"bob\" does not exist\nCommand was: CREATE TABLE public.t (r regrole DEFAULT 'bob'::regrole);\n",
		"nothing":         "pg_restore: warning: nothing\n",
	} {
		if _, ok := skippedCommands(text); ok {
			t.Errorf("%s was ignored", name)
		}
	}
}

func TestPublicationStatements(t *testing.T) {
	for stmt, want := range map[string]bool{
		`CREATE PUBLICATION pa FOR ALL TABLES WITH (publish = 'insert, update, delete, truncate');`:                                                                       true,
		`CREATE PUBLICATION "P a" FOR ALL TABLES WITH (publish = 'insert', publish_generated_columns = 'stored');`:                                                        true,
		`CREATE PUBLICATION p FOR ALL TABLES WITH (publish = 'insert, update, delete, truncate', publish_via_partition_root = true, publish_generated_columns = stored);`: true,
		`ALTER PUBLICATION ps ADD TABLES IN SCHEMA public;`:                                                                                                               true,
		`CREATE PUBLICATION pa FOR ALL TABLES; SELECT 1;`:                                                                                                                 false,
		`CREATE PUBLICATION pa FOR ALL TABLES WITH (publish = 'insert'); ALTER PUBLICATION ps ADD TABLES IN SCHEMA public`:                                                false,
		`GRANT SELECT ON t TO app;`: false,
	} {
		if got := publicationRe.MatchString(stmt); got != want {
			t.Errorf("%s: %v", stmt, got)
		}
	}
}

func TestRestoreLists(t *testing.T) {
	toc := "; Dumped by pg_dump version: 18.7\n6; 2615 16385 SCHEMA - ext app\n7; 2615 16386 SCHEMA - shop app\n8; 2615 16387 SCHEMA - ext odd role\n9; 2615 16388 SCHEMA - extra app\n2; 3079 16393 EXTENSION - hstore \n3592; 0 0 COMMENT - EXTENSION hstore \n223; 1259 16565 TABLE ext t app\n3600; 0 16565 ROW SECURITY ext t app\n3601; 2606 16566 FK CONSTRAINT ext t t_fk app\n"
	want := "; Dumped by pg_dump version: 18.7\n7; 2615 16386 SCHEMA - shop app\n9; 2615 16388 SCHEMA - extra app\n223; 1259 16565 TABLE ext t app\n3601; 2606 16566 FK CONSTRAINT ext t t_fk app\n"
	got, last := restoreLists(toc, []string{"6; 2615 16385 SCHEMA - ext app\n", "8; 2615 16387 SCHEMA - ext odd role\n"})
	if got != want || last != "3600; 0 16565 ROW SECURITY ext t app\n" {
		t.Fatalf("%q %q", got, last)
	}
}

func TestGiveOwnerStatements(t *testing.T) {
	for stmt, want := range map[string]string{
		`ALTER TABLE public.t OWNER TO app;`:                                      `ALTER TABLE public.t OWNER TO`,
		`ALTER TABLE ONLY "My S"."a;b" OWNER TO "App";`:                           `ALTER TABLE ONLY "My S"."a;b" OWNER TO`,
		`ALTER MATERIALIZED VIEW public.t OWNER TO app`:                           `ALTER MATERIALIZED VIEW public.t OWNER TO`,
		`ALTER FUNCTION public.f(a integer, OUT b numeric(1,2)) OWNER TO app;`:    `ALTER FUNCTION public.f(a integer, OUT b numeric(1,2)) OWNER TO`,
		`ALTER SCHEMA shop OWNER TO app;`:                                         `ALTER SCHEMA shop OWNER TO`,
		`ALTER LARGE OBJECT 42 OWNER TO app;`:                                     `ALTER LARGE OBJECT 42 OWNER TO`,
		`ALTER TABLE t OWNER TO app;`:                                             "",
		`ALTER TABLE public.t ADD COLUMN n int DEFAULT public.f(), OWNER TO app;`: "",
		`ALTER EVENT TRIGGER e OWNER TO app;`:                                     "",
		`ALTER FUNCTION public.f() OWNER TO app; SELECT 1;`:                       "",
	} {
		got := ""
		if m := giveOwnerRe.FindStringSubmatch(stmt); m != nil {
			got = m[1]
		}
		if got != want {
			t.Errorf("%s: %q", stmt, got)
		}
	}
}

func TestArchiveDatabaseOwner(t *testing.T) {
	head := ";\n; Archive created at 2026-12-30 10:00:00 UTC\n;     dbname: "
	for toc, want := range map[string]string{
		head + "shop\n;     TOC Entries: 4\n;\n4021; 1262 16384 DATABASE - shop app\n4022; 0 0 ACL - DATABASE shop app\n": "app",
		head + "my shop\n4021; 1262 16384 DATABASE - my shop odd role\n":                                                  "odd role",
		head + "shop\r\n4021; 1262 16384 DATABASE - shop app\r\n":                                                         "app",
		head + "shop\n4021; 1262 16384 DATABASE - other app\n":                                                            "",
		head + "shop\n5; 1259 1 TABLE public t app\n":                                                                     "",
		"": "",
	} {
		if got := archiveDatabaseOwner(toc); got != want {
			t.Errorf("%q: %q, want %q", toc, got, want)
		}
	}
}

func TestScriptOwners(t *testing.T) {
	src := "\\restrict abc\nSET standard_conforming_strings = on;\nCREATE FUNCTION public.f() RETURNS text LANGUAGE sql AS $_$ SELECT 'ALTER TABLE public.t OWNER TO nobody;' $_$;\nALTER FUNCTION public.f() OWNER TO \"My App\";\n-- Name: x; Type: TABLE; Owner: ghost\nALTER TABLE public.t OWNER TO mine;\nALTER TABLE public.t OWNER TO app;\nGRANT SELECT ON TABLE public.t TO x;\nALTER DEFAULT PRIVILEGES FOR ROLE app GRANT SELECT ON TABLES TO x;\nCOMMENT ON TABLE public.t IS 'x\nALTER TABLE public.t OWNER TO nobody;\n';\n\\unrestrict abc\n"
	got, err := scriptOwners(strings.NewReader(src), "mine")
	if err != nil {
		t.Fatal(err)
	}
	want := []ownerSQL{{"ALTER FUNCTION public.f() OWNER TO \"My App\";", "My App"}, {"ALTER TABLE public.t OWNER TO app;", "app"}}
	if !slices.Equal(got.changes, want) || len(got.grants) != 2 || got.grants[0].stmt != "GRANT SELECT ON TABLE public.t TO x;" || got.grants[1].stmt != "ALTER DEFAULT PRIVILEGES FOR ROLE app GRANT SELECT ON TABLES TO x;" {
		t.Fatalf("got %+v", got)
	}
}

func TestRepeatableGrants(t *testing.T) {
	for stmt, want := range map[string]bool{
		"GRANT SELECT ON TABLE public.t TO app;":                          true,
		"REVOKE ALL ON FUNCTION public.f(a integer) FROM PUBLIC;":         true,
		`GRANT UPDATE("a b") ON TABLE public.t TO app;`:                   true,
		"ALTER DEFAULT PRIVILEGES FOR ROLE app GRANT ALL ON TABLES TO x;": true,
		"GRANT SELECT ON orders TO app;":                                  true,
		"GRANT SELECT ON ALL TABLES IN SCHEMA shop TO app;":               true,
		"GRANT SELECT ON shop.orders TO app;":                             true,
		"GRANT USAGE ON SCHEMA shop TO app;":                              true,
		"GRANT app TO other;":                                             false,
		"GRANT CONNECT ON DATABASE shop TO app;":                          false,
		`GRANT ALL ON\nDATABASE"shop" TO app;`:                            false,
		`GRANT SELECT("x ON TABLE y") ON DATABASE shop TO app;`:           false,
		"GRANT CREATE ON TABLESPACE fast TO app;":                         false,
		"GRANT SET ON PARAMETER work_mem TO app;":                         false,
		"CREATE TABLE public.t (id int);":                                 false,
	} {
		if got := repeatable(strings.ReplaceAll(stmt, `\n`, "\n")); got != want {
			t.Errorf("%s: %v", stmt, got)
		}
	}
}

func TestNewGrant(t *testing.T) {
	for stmt, want := range map[string]string{
		"GRANT SELECT ON shop.t TO app;":                                                 "GRANT SELECT ON shop.t TO app;",
		"GRANT SELECT ON shop.t TO app GRANTED BY CURRENT_USER;":                         "GRANT SELECT ON shop.t TO app",
		"REVOKE SELECT ON shop.t FROM app GRANTED BY \"a b\" CASCADE;":                   "REVOKE SELECT ON shop.t FROM app CASCADE",
		"GRANT SELECT ON shop.t TO current_user, app;":                                   "GRANT SELECT ON shop.t TO \"mine\", app;",
		"GRANT SELECT ON \"current_user\" TO \"a session_user\", SESSION_USER;":          "GRANT SELECT ON \"current_user\" TO \"a session_user\", \"mine\";",
		"ALTER DEFAULT PRIVILEGES IN SCHEMA a, b FOR ROLE app GRANT ALL ON TABLES TO x;": "ALTER DEFAULT PRIVILEGES IN SCHEMA a, b FOR ROLE app GRANT ALL ON TABLES TO x;",
		"ALTER DEFAULT PRIVILEGES FOR USER app IN SCHEMA a GRANT ALL ON TABLES TO x;":    "ALTER DEFAULT PRIVILEGES FOR USER app IN SCHEMA a GRANT ALL ON TABLES TO x;",
		"ALTER DEFAULT PRIVILEGES IN SCHEMA a GRANT ALL ON TABLES TO x;":                 "",
		"ALTER DEFAULT PRIVILEGES GRANT ALL ON TABLES TO x;":                             "",
	} {
		g, again := newGrant(stmt, "mine")
		if again != (want != "") || again && g.runs[0] != want {
			t.Errorf("%s: %v %q", stmt, again, g.runs[0])
		}
	}
}

func TestSplitOwner(t *testing.T) {
	for stmt, want := range map[string][2]string{
		"ALTER TABLE public.t OWNER TO app;":                                                                                       {"", "ALTER TABLE public.t OWNER TO app;"},
		"ALTER TABLE public.t ADD COLUMN n int, OWNER TO app;":                                                                     {"ALTER TABLE public.t ADD COLUMN n int", "ALTER TABLE public.t OWNER TO app"},
		"ALTER TABLE ONLY \"a b\".\"c,d\" ADD x int DEFAULT 1, ADD y int, OWNER TO \"My App\";":                                    {"ALTER TABLE ONLY \"a b\".\"c,d\" ADD x int DEFAULT 1, ADD y int", "ALTER TABLE ONLY \"a b\".\"c,d\" OWNER TO \"My App\""},
		"ALTER TABLE owners ADD COLUMN owner_id int, OWNER TO app":                                                                 {"ALTER TABLE owners ADD COLUMN owner_id int", "ALTER TABLE owners OWNER TO app"},
		"ALTER TABLE IF EXISTS t OWNER TO app, ADD COLUMN a text[] DEFAULT ARRAY['x,', E'\\','], ADD CHECK (a <> '{}'), ADD b int": {"ALTER TABLE IF EXISTS t ADD COLUMN a text[] DEFAULT ARRAY['x,', E'\\','], ADD CHECK (a <> '{}'), ADD b int", "ALTER TABLE t OWNER TO app"},
		"ALTER TABLE t ALTER COLUMN a SET DEFAULT ', OWNER TO app';":                                                               {"", "ALTER TABLE t ALTER COLUMN a SET DEFAULT ', OWNER TO app';"},
		"ALTER FUNCTION public.f(a integer, b integer) OWNER TO app;":                                                              {"", "ALTER FUNCTION public.f(a integer, b integer) OWNER TO app;"},
	} {
		if rest, change := splitOwner(stmt, true); rest != want[0] || change != want[1] {
			t.Errorf("%s: %q %q", stmt, rest, change)
		}
	}
}
