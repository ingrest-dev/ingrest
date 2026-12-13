package postgres

import (
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestStatsReadManagedOnly(t *testing.T) {
	ctx := t.Context()
	s := newPitrService(t, t.TempDir())
	box, err := secrets.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	s.deps.Box = box
	now := store.Now()
	add := func(id, name, kind, node string) {
		sealed, err := box.Seal([]byte("adminpw"), "pg-instance:"+id)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.deps.Store.Q.InsertPgInstance(ctx, db.InsertPgInstanceParams{ID: id, NodeID: node, Name: name, Kind: kind, Major: 18, Host: "127.0.0.1", Port: 1, Username: "postgres", Password: sealed, Sslmode: "disable", Dbname: "postgres", CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	if list, err := s.Stats(ctx); err != nil || len(list) != 0 {
		t.Fatalf("no instances: %v %v", list, err)
	}
	add("01900000-0000-7000-8000-000000000001", "main", KindManaged, store.LocalNode)
	add("01900000-0000-7000-8000-000000000002", "far", KindExternal, store.LocalNode)
	start := time.Now()
	list, err := s.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Instance != "main" || !strings.HasPrefix(list[0].Error, "cannot connect") || list[0].Size != 0 {
		t.Fatalf("stats %+v", list)
	}
	if strings.Contains(list[0].Error, "adminpw") {
		t.Fatalf("error leaks the password: %s", list[0].Error)
	}
	if d := time.Since(start); d > statWait+time.Second {
		t.Fatalf("took %s", d)
	}
	s.runner = jobs.NewRunner(s.deps.Store, events.NewBroker(), 1)
	release, err := s.runner.Hold(ctx, "pg:01900000-0000-7000-8000-000000000001")
	if err != nil {
		t.Fatal(err)
	}
	if list, err := s.Stats(ctx); err != nil || len(list) != 1 || !list[0].Busy || list[0].Error != "" {
		t.Fatalf("a busy instance is read: %+v %v", list, err)
	}
	release()
	if list, err := s.Stats(ctx); err != nil || len(list) != 1 || list[0].Busy || list[0].Error == "" {
		t.Fatalf("released instance: %+v %v", list, err)
	}
	if err := store.SaveJSON(ctx, s.deps.Store.Q, stoppedKey, []string{"01900000-0000-7000-8000-000000000001"}); err != nil {
		t.Fatal(err)
	}
	if list, err := s.Stats(ctx); err != nil || len(list) != 0 {
		t.Fatalf("a stopped instance is not unreachable: %+v %v", list, err)
	}
}
