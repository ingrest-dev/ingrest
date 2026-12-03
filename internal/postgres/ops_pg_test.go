package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestCreateRollsBackRoleLive(t *testing.T) {
	l := live(t)
	ctx := t.Context()
	dbName := fmt.Sprintf("zz_cdb_%d", time.Now().UnixNano())
	roleName := fmt.Sprintf("zz_crole_%d", time.Now().UnixNano())
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = l.conn.Exec(bg, "DROP DATABASE IF EXISTS "+ident(dbName)+" WITH (FORCE)")
		_, _ = l.conn.Exec(bg, "DROP ROLE IF EXISTS "+ident(dbName))
		_, _ = l.conn.Exec(bg, "DROP ROLE IF EXISTS "+ident(roleName))
	})
	exists := func(sql, name string) bool {
		t.Helper()
		var ok bool
		if err := l.conn.QueryRow(ctx, sql, name).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	role := func(name string) bool {
		return exists("SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)", name)
	}
	database := func(name string) bool {
		return exists("SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)", name)
	}
	secret := func(name string) bool {
		t.Helper()
		list, err := l.svc.deps.Store.Q.ListPgSecrets(ctx, l.id)
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(list, func(s db.PgSecret) bool { return s.Role == name })
	}
	check := func(step string, wantDB, wantOwner, wantRole bool) {
		t.Helper()
		if got := database(dbName); got != wantDB {
			t.Fatalf("%s: database exists %v, want %v", step, got, wantDB)
		}
		if got := role(dbName); got != wantOwner || secret(dbName) != wantOwner {
			t.Fatalf("%s: owner role %v, secret %v, want %v", step, got, secret(dbName), wantOwner)
		}
		if got := role(roleName); got != wantRole || secret(roleName) != wantRole {
			t.Fatalf("%s: role %v, secret %v, want %v", step, got, secret(roleName), wantRole)
		}
	}
	trigger := func(on bool) {
		t.Helper()
		q := "DROP TRIGGER zz_fail_secret"
		if on {
			q = "CREATE TRIGGER zz_fail_secret BEFORE INSERT ON pg_secrets BEGIN SELECT RAISE(ABORT, 'injected secret failure'); END"
		}
		if _, err := l.svc.deps.Store.DB.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}

	trigger(true)
	if _, err := l.svc.CreateDatabase(ctx, l.id, PgDatabaseInput{Name: dbName}); err == nil {
		t.Fatal("create database with a failing secret store succeeded")
	}
	check("database, secret fails", false, false, false)
	if _, err := l.svc.CreateRole(ctx, l.id, PgRoleInput{Name: roleName}); err == nil {
		t.Fatal("create role with a failing secret store succeeded")
	}
	check("role, secret fails", false, false, false)
	trigger(false)

	if _, err := l.svc.CreateDatabase(ctx, l.id, PgDatabaseInput{Name: dbName}); err != nil {
		t.Fatalf("retry create database: %v", err)
	}
	check("database retried", true, true, false)
	if _, err := l.svc.CreateRole(ctx, l.id, PgRoleInput{Name: roleName}); err != nil {
		t.Fatalf("retry create role: %v", err)
	}
	check("role retried", true, true, true)

	if _, err := l.svc.CreateDatabase(ctx, l.id, PgDatabaseInput{Name: dbName}); err == nil {
		t.Fatal("database created twice")
	}
	check("database exists", true, true, true)
	if _, err := l.svc.CreateRole(ctx, l.id, PgRoleInput{Name: roleName}); err == nil {
		t.Fatal("role created twice")
	}
	check("role exists", true, true, true)

	failed := fmt.Errorf("injected failure after create database")
	l.svc.dropNewRole(ctx, l.conn, l.id, dbName, &failed)
	check("owner role owns the database", true, true, true)
}

func TestDroppingWhatIsGoneIsTypedLive(t *testing.T) {
	l := live(t)
	ctx := t.Context()
	name := fmt.Sprintf("zz_gone_%d", time.Now().UnixNano())
	if _, err := l.svc.PrepareDrop(ctx, l.id, name, false, "test"); !errors.Is(err, ErrMissing) {
		t.Fatalf("drop of a missing database: %v", err)
	}
	if err := l.svc.DropRole(ctx, l.id, name); !errors.Is(err, ErrMissing) {
		t.Fatalf("drop of a missing role: %v", err)
	}
	if _, err := l.conn.Exec(ctx, "SELECT 1/0"); err == nil || errors.Is(sqlErr(err), ErrMissing) {
		t.Fatalf("another SQL error counts as missing: %v", err)
	}
}
