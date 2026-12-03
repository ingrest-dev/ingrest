package postgres

import (
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestReplicaDriftSequence(t *testing.T) {
	board := drift.New()
	now := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	s := &Service{deps: Deps{Drift: board}, now: func() time.Time { return now }}
	inst := db.PgInstance{ID: "pg1", Name: "main"}
	rows := []db.PgReplica{{ID: "r1", Label: "second", Role: "ingrest_repl_aaaaaaaaaaaa"}, {ID: "r2", Label: "third", Role: "ingrest_repl_bbbbbbbbbbbb"}}
	up := replSlot{active: true, wal: "reserved"}
	idle := replSlot{wal: "extended"}
	steps := []struct {
		name  string
		after time.Duration
		r1    replSlot
		r2    *replSlot
		want  map[string]string
	}{
		{"both stream", 0, up, &up, map[string]string{}},
		{"r1 disconnects", time.Minute, idle, &up, map[string]string{}},
		{"r1 still down after 3 minutes", 3 * time.Minute, idle, &up, map[string]string{}},
		{"r1 down past 5 minutes", 150 * time.Second, idle, &up, map[string]string{"pg.repl.r1": "pg_replica_down"}},
		{"r1 reconnects", time.Minute, up, &up, map[string]string{}},
		{"r1 drops again: the wait starts over", time.Minute, idle, &up, map[string]string{}},
		{"r1 slot lost", time.Minute, replSlot{wal: "lost"}, &up, map[string]string{"pg.repl.r1": "pg_slot_lost"}},
		{"r2 slot dropped outside the panel", time.Minute, replSlot{wal: "lost"}, nil, map[string]string{"pg.repl.r1": "pg_slot_lost", "pg.repl.r2": "pg_slot_lost"}},
		{"both rebuilt and streaming", time.Minute, up, &up, map[string]string{}},
		{"short drop after a rebuild", time.Minute, idle, &idle, map[string]string{}},
		{"both down past 5 minutes", 5 * time.Minute, idle, &idle, map[string]string{"pg.repl.r1": "pg_replica_down", "pg.repl.r2": "pg_replica_down"}},
	}
	for _, st := range steps {
		now = now.Add(st.after)
		slots := map[string]replSlot{rows[0].Role: st.r1}
		if st.r2 != nil {
			slots[rows[1].Role] = *st.r2
		}
		s.replicaDrift(inst, rows, slots)
		got := driftCodes(board)
		if len(got) != len(st.want) {
			t.Fatalf("%s: %v, want %v", st.name, got, st.want)
		}
		for k, v := range st.want {
			if got[k] != v {
				t.Fatalf("%s: %v, want %v", st.name, got, st.want)
			}
		}
		for _, it := range board.List() {
			if it.Link != "/database/pg1#replication" || len(it.Args) != 2 || it.Args[0] != "main" {
				t.Fatalf("%s: item %+v", st.name, it)
			}
		}
	}
}

func TestReplicaBehind(t *testing.T) {
	now := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	n := func(v int64) *int64 { return &v }
	at := func(d time.Duration) *time.Time { v := now.Add(-d); return &v }
	for _, c := range []struct {
		name string
		p    PgReplica
		want float64
	}{
		{"idle and caught up", PgReplica{LagBytes: n(0), ReplyAt: at(time.Hour)}, 0},
		{"replay lag only", PgReplica{LagBytes: n(100), ReplayLagMs: n(2500), ReplyAt: at(time.Second)}, 2.5},
		{"standby stopped answering while WAL piles up", PgReplica{LagBytes: n(1 << 20), ReplayLagMs: n(300), ReplyAt: at(90 * time.Second)}, 90},
		{"old reply but nothing to replay", PgReplica{LagBytes: n(0), ReplayLagMs: n(40), ReplyAt: at(90 * time.Second)}, 0.04},
		{"no data", PgReplica{}, 0},
	} {
		if got := replicaBehind(c.p, now); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestReplicaDriftKeys(t *testing.T) {
	r := newSwapRig(t, 17)
	ctx := t.Context()
	board := drift.New()
	r.svc.deps.Drift = board
	if err := r.st.Q.InsertPgReplica(ctx, db.InsertPgReplicaParams{ID: "r1", InstanceID: "pg1", ReplicaInstance: "01a1ccce-7958-7e9b-b117-1728a2089d12", Label: "b", Role: "ingrest_repl_1728a2089d12", Sources: `["192.0.2.7"]`, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	board.Set(drift.Item{Key: "pg.repl.r1", Code: "pg_replica_down", Args: []string{"x", "b"}})
	r.svc.slotDown.Store("r1", time.Now())
	if err := r.svc.checkDrift(ctx); err != nil {
		t.Fatal(err)
	}
	if driftCodes(board)["pg.repl.r1"] != "pg_replica_down" {
		t.Fatalf("an unreachable primary dropped its replica items: %v", driftCodes(board))
	}
	if _, ok := r.svc.slotDown.Load("r1"); !ok {
		t.Fatal("an unreachable primary reset the down timer")
	}
	if err := r.st.Q.DeletePgReplica(ctx, db.DeletePgReplicaParams{InstanceID: "pg1", ID: "r1"}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.checkDrift(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := driftCodes(board)["pg.repl.r1"]; ok {
		t.Fatalf("a removed replica kept its item: %v", driftCodes(board))
	}
	if _, ok := r.svc.slotDown.Load("r1"); ok {
		t.Fatal("a removed replica kept its down timer")
	}
}

func TestReplicaLagsUnreachableAndFenced(t *testing.T) {
	r := newSwapRig(t, 17)
	ctx := t.Context()
	if got, err := r.svc.ReplicaLags(ctx); err != nil || len(got) != 0 {
		t.Fatalf("no replicas: %+v %v", got, err)
	}
	if err := r.st.Q.InsertPgReplica(ctx, db.InsertPgReplicaParams{ID: "r1", InstanceID: "pg1", ReplicaInstance: "01a1ccce-7958-7e9b-b117-1728a2089d12", Label: "b", Role: "ingrest_repl_1728a2089d12", Sources: `["192.0.2.7"]`, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	got, err := r.svc.ReplicaLags(ctx)
	if err != nil || len(got) != 1 || !got[0].Unknown || got[0].ReplicaID != "r1" || got[0].Instance != "x" || got[0].Label != "b" {
		t.Fatalf("unreachable primary: %+v %v", got, err)
	}
	writeControl(t, r.docker.volume(ContainerName("x"), "pg1"), controlShutOff, 0x28)
	if _, err := r.svc.Fence(ctx, "pg1", "failover"); err != nil {
		t.Fatal(err)
	}
	if got, err := r.svc.ReplicaLags(ctx); err != nil || len(got) != 0 {
		t.Fatalf("fenced primary: %+v %v", got, err)
	}
}

func TestDriftReportsStoreErrors(t *testing.T) {
	r := newSwapRig(t, 17)
	r.svc.deps.Drift = drift.New()
	if err := r.svc.checkDrift(t.Context()); err != nil {
		t.Fatalf("a healthy check failed: %v", err)
	}
	if err := r.st.DB.Close(); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.checkDrift(t.Context()); err == nil {
		t.Fatal("a check that could not read the instances reported success")
	}
}
