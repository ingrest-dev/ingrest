package postgres

import (
	"context"
	"net/url"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestImportRoleLive(t *testing.T) {
	l := live(t)
	ctx := t.Context()
	const role, pw = "zz_moved", "pw with 'quote' and spaces"
	t.Cleanup(func() { _, _ = l.conn.Exec(context.Background(), "DROP ROLE IF EXISTS "+role) })
	login := func(step, pass string) error {
		t.Helper()
		u := url.URL{Scheme: "postgres", User: url.UserPassword(role, pass), Host: os.Getenv("INGREST_TEST_PG"), Path: "/postgres", RawQuery: "sslmode=disable"}
		c, err := pgx.Connect(ctx, u.String())
		if err == nil {
			closeConn(c)
		}
		return err
	}
	if _, err := l.svc.ImportRole(ctx, l.id, "pg_moved", pw); err == nil {
		t.Fatal("a reserved name was accepted")
	}
	if _, err := l.svc.ImportRole(ctx, l.id, role, ""); err == nil {
		t.Fatal("an empty password was accepted")
	}
	created, err := l.svc.ImportRole(ctx, l.id, role, pw)
	if err != nil || !created {
		t.Fatalf("import: %v %v", created, err)
	}
	if err := login("import", pw); err != nil {
		t.Fatalf("login with the moved password: %v", err)
	}
	if got, _, err := l.svc.Credentials(ctx, l.id, role); err != nil || got != pw {
		t.Fatalf("stored password %q %v", got, err)
	}
	created, err = l.svc.ImportRole(ctx, l.id, role, "other")
	if err != nil || created {
		t.Fatalf("second import: %v %v", created, err)
	}
	if err := login("second import", pw); err != nil {
		t.Fatalf("an existing role changed its password: %v", err)
	}
	if got, _, _ := l.svc.Credentials(ctx, l.id, role); got != pw {
		t.Fatalf("stored password replaced: %q", got)
	}
}
