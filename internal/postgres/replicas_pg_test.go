package postgres

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestRemoveReplicaLive(t *testing.T) {
	l := live(t)
	ctx := t.Context()
	l.svc.deps.Engines = dockerEngines{d: newDockerFake(t)}
	st := l.svc.deps.Store
	if _, err := st.DB.ExecContext(ctx, "UPDATE pg_instances SET kind = ? WHERE id = ?", KindManaged, l.id); err != nil {
		t.Fatal(err)
	}
	r, err := l.svc.row(ctx, l.id)
	if err != nil {
		t.Fatal(err)
	}
	role := fmt.Sprintf("ingrest_repl_%012x", time.Now().UnixNano()&0xffffffffffff)
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = l.conn.Exec(bg, "SELECT pg_drop_replication_slot(slot_name) FROM pg_replication_slots WHERE slot_name = $1", role)
		_, _ = l.conn.Exec(bg, "DROP ROLE IF EXISTS "+ident(role))
	})
	l.exec(t, "CREATE ROLE "+ident(role)+" REPLICATION LOGIN")
	if _, err := l.conn.Exec(ctx, "SELECT pg_create_physical_replication_slot($1)", role); err != nil {
		t.Fatal(err)
	}
	if err := st.Q.InsertPgReplica(ctx, db.InsertPgReplicaParams{ID: "r1", InstanceID: l.id, ReplicaInstance: "01a1ccce-7958-7e9b-b117-1728a2089d12", Label: "b", Role: role, Sources: `["192.0.2.7"]`, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	check := func(step string, want bool) {
		t.Helper()
		var hasRole, hasSlot bool
		if err := l.conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1), EXISTS (SELECT 1 FROM pg_replication_slots WHERE slot_name = $1)", role).Scan(&hasRole, &hasSlot); err != nil {
			t.Fatal(err)
		}
		_, err := st.Q.GetPgReplica(ctx, db.GetPgReplicaParams{InstanceID: l.id, ID: "r1"})
		hasRow := err == nil
		if hasRole != want || hasSlot != want || hasRow != want {
			t.Fatalf("%s: role %v, slot %v, row %v; want all %v", step, hasRole, hasSlot, hasRow, want)
		}
	}
	setPort := func(port int) {
		t.Helper()
		if _, err := st.DB.ExecContext(ctx, "UPDATE pg_instances SET port = ? WHERE id = ?", port, l.id); err != nil {
			t.Fatal(err)
		}
	}
	check("added", true)

	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	down := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	setPort(down)
	if err := l.svc.RemoveReplica(ctx, l.id, "r1"); err == nil {
		t.Fatal("remove with the server down succeeded")
	}
	setPort(int(r.Port))
	check("remove with the server down", true)

	err = l.svc.RemoveReplica(ctx, l.id, "r1")
	t.Logf("remove after the server is back: %v", err)
	check("remove after the server is back", false)
	if err := l.svc.RemoveReplica(ctx, l.id, "r1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second remove: %v", err)
	}
}
