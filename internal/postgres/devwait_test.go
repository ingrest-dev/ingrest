package postgres

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestReplicaDownWaitSetting(t *testing.T) {
	for _, c := range []struct {
		name   string
		set    time.Duration
		before time.Duration
	}{
		{"production", 0, replicaDownWait},
		{"dev", 30 * time.Second, 30 * time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			board := drift.New()
			now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
			s := &Service{deps: Deps{Drift: board}, now: func() time.Time { return now }}
			s.SetReplicaDownWait(c.set)
			inst := db.PgInstance{ID: "pg1", Name: "main"}
			rows := []db.PgReplica{{ID: "r1", Label: "second", Role: "ingrest_repl_aaaaaaaaaaaa"}}
			idle := map[string]replSlot{rows[0].Role: {wal: "extended"}}
			s.replicaDrift(inst, rows, idle)
			now = now.Add(c.before - time.Second)
			s.replicaDrift(inst, rows, idle)
			if got := driftCodes(board); len(got) != 0 {
				t.Fatalf("down before %s: %v", c.before, got)
			}
			now = now.Add(time.Second)
			s.replicaDrift(inst, rows, idle)
			if got := driftCodes(board)["pg.repl.r1"]; got != "pg_replica_down" {
				t.Fatalf("after %s: %q", c.before, got)
			}
		})
	}
}

func TestRestoreFastFailEnv(t *testing.T) {
	s := &Service{}
	if env := s.fetchEnv(); env != nil {
		t.Fatalf("production adds %v", env)
	}
	s.SetRestoreFastFail(true)
	env := slices.Concat(walgEnv("/tmp", "WALG_FILE_PREFIX=/x", "k", "pw", db.PgInstance{}, db.PgPitr{}), s.fetchEnv())
	last := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		last[k] = v
	}
	if last["WALG_DOWNLOAD_FILE_RETRIES"] != "0" || last["WALG_DOWNLOAD_CONCURRENCY"] != "1" {
		t.Fatalf("fast fail does not win over the defaults: %v", env)
	}
}

func TestDriftEverySetting(t *testing.T) {
	s := &Service{}
	for _, d := range []time.Duration{0, -time.Second} {
		s.SetDriftEvery(d)
		if got := s.DriftInterval(); got != DriftEvery {
			t.Fatalf("set %s: %s, want the production %s", d, got, DriftEvery)
		}
	}
	s.SetDriftEvery(10 * time.Second)
	if got := s.DriftInterval(); got != 10*time.Second {
		t.Fatalf("dev drift interval %s", got)
	}
}
