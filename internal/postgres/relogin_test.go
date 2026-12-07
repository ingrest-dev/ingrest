package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestReloginWaitsForRoleLockAndUsesFreshPassword(t *testing.T) {
	r := newSwapRig(t, 17)
	ctx := t.Context()
	got := make(chan string, 1)
	r.svc.setLogin = func(_ context.Context, _ *client.Client, _ db.PgInstance, pw string) error {
		got <- pw
		return nil
	}
	unlock, err := r.svc.lockRoles(ctx, "pg1")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := r.svc.relogin(ctx, r.docker.cli, "pg1")
		done <- err
	}()
	select {
	case pw := <-got:
		t.Fatalf("login set to %q while a password change held the role lock", pw)
	case <-time.After(100 * time.Millisecond):
	}
	sealed, err := r.box.Seal([]byte("rotated"), "pg-instance:pg1")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.st.Q.SetPgPassword(ctx, db.SetPgPasswordParams{Password: sealed, UpdatedAt: time.Now().UTC(), ID: "pg1"}); err != nil {
		t.Fatal(err)
	}
	unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if pw := <-got; pw != "rotated" {
		t.Fatalf("login set to %q, want the password stored when the lock was taken", pw)
	}
}
