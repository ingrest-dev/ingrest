package postgres

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestPromoteRerunFinishesLive(t *testing.T) {
	l := live(t)
	ctx := t.Context()
	st := l.svc.deps.Store
	if _, err := st.DB.ExecContext(ctx, "UPDATE pg_instances SET kind = ? WHERE id = ?", KindManaged, l.id); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := st.Q.InsertPgStandby(ctx, db.InsertPgStandbyParams{InstanceID: l.id, PrimaryInstance: "01a1ccce-7958-7e9b-b117-1728a2089d12", PrimaryLabel: "a", Host: "192.0.2.7", Port: 5432, Role: "ingrest_repl_x", ClientKey: []byte{}, State: standbyStreaming, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	state := func(step, want string) {
		t.Helper()
		sb, err := l.svc.standbyRow(ctx, l.id)
		if err != nil || sb == nil || sb.State != want {
			t.Fatalf("%s: standby %+v %v, want %s", step, sb, err, want)
		}
	}
	if _, err := st.DB.ExecContext(ctx, `CREATE TRIGGER promote_fails BEFORE UPDATE OF state ON pg_standbys BEGIN SELECT RAISE(ABORT, 'disk is full'); END`); err != nil {
		t.Fatal(err)
	}
	rec := &progressRec{}
	if err := l.svc.RunPromote(ctx, rec, PromoteParams{ID: l.id}); err == nil {
		t.Fatal("a promote whose record failed succeeded")
	}
	state("record fails after the server left recovery", standbyStreaming)
	if _, err := st.DB.ExecContext(ctx, `DROP TRIGGER promote_fails`); err != nil {
		t.Fatal(err)
	}
	rec = &progressRec{}
	if err := l.svc.RunPromote(ctx, rec, PromoteParams{ID: l.id}); err != nil {
		t.Fatalf("rerun: %v", err)
	}
	state("rerun", standbyPromoted)
	if !slices.Contains(rec.lines, "%s already left recovery: finishing the promotion") || slices.Contains(rec.lines, "Promoting %s") {
		t.Fatalf("rerun log %q", rec.lines)
	}
	if err := l.svc.RunPromote(ctx, rec, PromoteParams{ID: l.id}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("promote of a promoted standby: %v", err)
	}
}
