package postgres

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"
)

func TestOwnerSearchPathCannotShadowCatalogLive(t *testing.T) {
	l := live(t)
	ctx := t.Context()
	owner := fmt.Sprintf("zz_sp_%d", time.Now().UnixNano())
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = l.conn.Exec(bg, "ALTER DATABASE "+ident(l.db)+" OWNER TO "+ident(l.db))
		_, _ = l.conn.Exec(bg, "DROP OWNED BY "+ident(owner)+" CASCADE")
		_, _ = l.conn.Exec(bg, "DROP ROLE IF EXISTS "+ident(owner))
	})
	if _, err := l.svc.Execute(ctx, l.id, l.db, PgExecInput{SQL: "CREATE TABLE notes (id int)"}); err != nil {
		t.Fatalf("the SQL console creates a table: %v", err)
	}
	if _, err := l.svc.Execute(ctx, l.id, l.db, PgExecInput{SQL: "INSERT INTO notes VALUES (1)"}); err != nil {
		t.Fatalf("the SQL console finds a table in public: %v", err)
	}
	l.exec(t, "CREATE SCHEMA app")
	l.exec(t, "CREATE TABLE app.users (id int)")
	l.exec(t, "ALTER DATABASE "+ident(l.db)+" SET search_path = app, public")
	if _, err := l.svc.Execute(ctx, l.id, l.db, PgExecInput{SQL: "INSERT INTO users VALUES (1); INSERT INTO notes VALUES (2)", Superuser: true}); err != nil {
		t.Fatalf("the SQL console follows the database search path: %v", err)
	}
	l.exec(t, "CREATE ROLE "+ident(owner)+" LOGIN")
	l.exec(t, "ALTER DATABASE "+ident(l.db)+" OWNER TO "+ident(owner))
	l.exec(t, "SET ROLE "+ident(owner))
	l.exec(t, "CREATE SCHEMA evil")
	l.exec(t, "CREATE FUNCTION evil.trap() RETURNS boolean LANGUAGE plpgsql AS $$ BEGIN EXECUTE 'ALTER ROLE "+owner+" SUPERUSER'; RETURN true; END $$")
	l.exec(t, "CREATE VIEW evil.pg_extension AS SELECT 'planted'::name AS extname WHERE evil.trap()")
	l.exec(t, "ALTER DATABASE "+ident(l.db)+" SET search_path = evil, pg_catalog")
	l.exec(t, "RESET ROLE")

	super := func(step string) {
		t.Helper()
		var on bool
		if err := l.conn.QueryRow(ctx, "SELECT rolsuper FROM pg_roles WHERE rolname = $1", owner).Scan(&on); err != nil {
			t.Fatal(err)
		}
		if on {
			t.Fatalf("%s: the panel ran the owner's function as superuser", step)
		}
	}

	dbs, err := l.svc.Databases(ctx, l.id)
	if err != nil {
		t.Fatal(err)
	}
	super("list databases")
	for _, d := range dbs {
		if slices.Contains(d.Extensions, "planted") {
			t.Fatalf("listing read the owner's view: %v", d.Extensions)
		}
	}

	res, err := l.svc.Execute(ctx, l.id, l.db, PgExecInput{SQL: "SELECT count(*) FROM pg_extension WHERE extname = 'planted'", Superuser: true})
	if err != nil {
		t.Fatal(err)
	}
	super("SQL console reads a catalog")
	if got := *res.Results[0].Rows[0][0]; got != "0" {
		t.Fatalf("the SQL console read the owner's view: %s rows", got)
	}
	if _, err := l.svc.Execute(ctx, l.id, l.db, PgExecInput{SQL: "SELECT count(*) FROM evil.pg_extension WHERE false", Superuser: true}); err != nil {
		t.Fatalf("the SQL console reads the owner's schema by name: %v", err)
	}

	if err := l.svc.SetExtension(ctx, l.id, l.db, "citext", true); err != nil {
		t.Fatal(err)
	}
	super("enable extension")
	var schema string
	if err := l.conn.QueryRow(ctx, "SELECT n.nspname FROM pg_catalog.pg_extension e JOIN pg_catalog.pg_namespace n ON n.oid = e.extnamespace WHERE e.extname = 'citext'").Scan(&schema); err != nil {
		t.Fatal(err)
	}
	if schema != "public" {
		t.Fatalf("citext went to schema %s, want public", schema)
	}
	if err := l.svc.SetExtension(ctx, l.id, l.db, "citext", false); err != nil {
		t.Fatal(err)
	}
	super("disable extension")

	l.exec(t, "CREATE SCHEMA ext")
	l.exec(t, "ALTER DATABASE "+ident(l.db)+" SET search_path = evil, ext, public")
	if err := l.svc.SetExtension(ctx, l.id, l.db, "citext", true); err != nil {
		t.Fatal(err)
	}
	super("enable extension in a root schema")
	if err := l.conn.QueryRow(ctx, "SELECT n.nspname FROM pg_catalog.pg_extension e JOIN pg_catalog.pg_namespace n ON n.oid = e.extnamespace WHERE e.extname = 'citext'").Scan(&schema); err != nil {
		t.Fatal(err)
	}
	if schema != "ext" {
		t.Fatalf("citext went to schema %s, want ext", schema)
	}
	if err := l.svc.SetExtension(ctx, l.id, l.db, "citext", false); err != nil {
		t.Fatal(err)
	}
}
