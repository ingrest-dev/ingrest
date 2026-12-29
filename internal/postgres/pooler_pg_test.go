package postgres

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestPoolerAuthLive(t *testing.T) {
	l := live(t)
	ctx := t.Context()
	r, err := l.svc.row(ctx, l.id)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := l.svc.connect(ctx, r, "")
	if err != nil {
		t.Fatal(err)
	}
	roles := map[string]string{
		"zz_app":    "LOGIN PASSWORD 'app-pw-1'",
		"zz_super":  "LOGIN SUPERUSER PASSWORD 'x-pw-1'",
		"zz_repl":   "LOGIN REPLICATION PASSWORD 'x-pw-1'",
		"zz_bypass": "LOGIN BYPASSRLS PASSWORD 'x-pw-1'",
		"zz_nolog":  "NOLOGIN PASSWORD 'x-pw-1'",
	}
	t.Cleanup(func() {
		bg := context.Background()
		for name := range roles {
			_, _ = admin.Exec(bg, "DROP ROLE IF EXISTS "+name)
		}
		_, _ = admin.Exec(bg, "DROP FUNCTION IF EXISTS ingrest.pooler_auth(text)")
		_, _ = admin.Exec(bg, "DROP SCHEMA IF EXISTS ingrest")
		_, _ = admin.Exec(bg, "DROP ROLE IF EXISTS "+poolerRole)
		closeConn(admin)
	})
	for name, opts := range roles {
		if _, err := admin.Exec(ctx, "CREATE ROLE "+name+" "+opts); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := l.svc.ensurePoolerAuth(ctx, r, "", "pooler-pw-1"); err != nil {
			t.Fatalf("ensure is repeatable: %v", err)
		}
	}
	as := func(user, pw string) *pgx.Conn {
		t.Helper()
		c, err := pgx.Connect(ctx, connString(r.Host, int(r.Port), user, pw, r.Dbname, "disable"))
		if err != nil {
			t.Fatalf("login as %s: %v", user, err)
		}
		t.Cleanup(func() { closeConn(c) })
		return c
	}
	pooler := as(poolerRole, "pooler-pw-1")
	lookup := func(name string) string {
		t.Helper()
		var hash *string
		err := pooler.QueryRow(ctx, "SELECT phash FROM ingrest.pooler_auth($1)", name).Scan(&hash)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && hash == nil {
			return ""
		}
		if err != nil {
			t.Fatalf("lookup %s: %v", name, err)
		}
		return *hash
	}
	first := lookup("zz_app")
	if first == "" {
		t.Fatal("an ordinary login role must be found")
	}
	for _, name := range []string{"zz_super", "zz_repl", "zz_bypass", "zz_nolog", poolerRole, readerRole, r.Username, "pg_monitor", "nobody_here"} {
		if h := lookup(name); h != "" {
			t.Errorf("%s must not be found", name)
		}
	}
	if _, err := admin.Exec(ctx, "ALTER ROLE zz_app PASSWORD 'app-pw-2'"); err != nil {
		t.Fatal(err)
	}
	if again := lookup("zz_app"); again == "" || again == first {
		t.Fatal("a rotated password must show at once")
	}
	app := as("zz_app", "app-pw-2")
	var pe *pgconn.PgError
	if _, err := app.Exec(ctx, "SELECT * FROM ingrest.pooler_auth('zz_app')"); !errors.As(err, &pe) || pe.Code != "42501" {
		t.Fatalf("an ordinary role must not call the lookup: %v", err)
	}
	if err := l.svc.ensurePoolerAuth(ctx, r, "", "pooler-pw-2"); err != nil {
		t.Fatal(err)
	}
	if c, err := pgx.Connect(ctx, connString(r.Host, int(r.Port), poolerRole, "pooler-pw-1", r.Dbname, "disable")); err == nil {
		closeConn(c)
		t.Fatal("the old pooler password still works")
	}
	as(poolerRole, "pooler-pw-2")
}
