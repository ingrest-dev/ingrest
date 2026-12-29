package egress

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/resolver"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func (w *world) nameCount(t *testing.T, workload string) (rows int64, rest db.DnsName) {
	t.Helper()
	counts, err := w.s.d.Store.Q.CountDNSNames(t.Context(), store.LocalNode)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range counts {
		if c.Workload == workload {
			rows = c.Names
		}
	}
	list, err := w.s.d.Store.Q.ListDNSNames(t.Context(), db.ListDNSNamesParams{NodeID: store.LocalNode, Workload: workload, Query: resolver.OtherNames, Lim: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) > 0 {
		rest = list[0]
	}
	return rows, rest
}

func TestNewNamesAreLimitedPerHour(t *testing.T) {
	w := newWorld(t)
	w.state(t, dnsOn)
	ask := func(workload, name string) {
		w.s.buf.addStat(resolver.Stat{StatKey: resolver.StatKey{Workload: workload, Name: name}, Count: 1})
	}
	for round := range 2 {
		for i := range maxNewNames {
			ask("container:web", fmt.Sprintf("r%d-%d.test", round, i))
		}
		ask("container:api", fmt.Sprintf("api%d.test", round))
		w.s.flush(t.Context(), stored{})
	}
	rows, rest := w.nameCount(t, "container:web")
	if rows != maxNewNames+1 || rest.Queries != maxNewNames {
		t.Fatalf("%d rows, %d folded", rows, rest.Queries)
	}
	if rows, rest := w.nameCount(t, "container:api"); rows != 2 || rest.ID != "" {
		t.Fatalf("another workload keeps its names: %d %+v", rows, rest)
	}
	ask("container:web", "r0-1.test")
	w.s.flush(t.Context(), stored{})
	list, err := w.s.Names(t.Context(), Filter{Workload: "container:web", Query: "r0-1.test", Limit: 5})
	if err != nil || len(list) != 1 || list[0].Queries != 2 {
		t.Fatalf("a known name must still be counted: %v %+v", err, list)
	}
	w.s.newNames.hour = w.s.newNames.hour.Add(-time.Hour)
	ask("container:web", "later.test")
	w.s.flush(t.Context(), stored{})
	if list, err = w.s.Names(t.Context(), Filter{Workload: "container:web", Query: "later.test", Limit: 5}); err != nil || len(list) != 1 {
		t.Fatalf("the next hour takes new names again: %v %+v", err, list)
	}
}

func TestFullBufferFoldsNames(t *testing.T) {
	b := newBuffer()
	for i := range maxBuffered + 10 {
		b.addStat(resolver.Stat{StatKey: resolver.StatKey{Workload: "w", Name: fmt.Sprint(i)}, Count: 1})
	}
	if _, names := b.take(); len(names) != maxBuffered+1 || names[nameKey{"w", resolver.OtherNames}].queries != 10 {
		t.Fatalf("%d names", len(names))
	}
}

func TestFairShareSparesQuietWorkloads(t *testing.T) {
	rows := []db.CountDNSNamesRow{{Workload: "a", Names: 900}, {Workload: "b", Names: 800}, {Workload: "c", Names: 20}}
	if got := fairShare(rows, 1000, 5000); got != 1000 {
		t.Fatal(got)
	}
	if got := fairShare(rows, 1000, 500); got < 20 || got*2+20 > 500 {
		t.Fatal(got)
	}
}

func TestTrimKeepsRecentNames(t *testing.T) {
	w := newWorld(t)
	now := store.Now()
	for i := range 10 {
		seen := now.Add(-time.Duration(i) * time.Minute)
		if _, err := w.s.d.Store.Q.AddDNSName(t.Context(), db.AddDNSNameParams{ID: uuid.Must(uuid.NewV7()).String(), NodeID: store.LocalNode, Workload: "w", Name: fmt.Sprintf("n%d.test", i), Queries: 1, FirstSeen: seen, LastSeen: seen}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.s.d.Store.Q.TrimDNSNames(t.Context(), db.TrimDNSNamesParams{NodeID: store.LocalNode, Workload: "w", Keep: 3}); err != nil {
		t.Fatal(err)
	}
	list, err := w.s.Names(t.Context(), Filter{Workload: "w", Limit: 20})
	if err != nil || len(list) != 3 || list[0].Name != "n0.test" || list[2].Name != "n2.test" {
		t.Fatalf("%v %+v", err, list)
	}
}
