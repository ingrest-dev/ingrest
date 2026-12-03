package updlog

import (
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func newLog(t *testing.T) *Log {
	t.Helper()
	st := storetest.Open(t)
	return New(st)
}

func TestHistoryOrderDedupeAndPrune(t *testing.T) {
	l := newLog(t)
	ctx := t.Context()
	if empty, err := l.List(ctx, nil, time.Time{}, "", 10); err != nil || empty == nil {
		t.Fatalf("empty history must be an empty list: %#v %v", empty, err)
	}
	base := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Second)
	steps := []struct {
		name  string
		e     UpdateEntry
		total int
		first string
	}{
		{"update", UpdateEntry{At: base, Kind: KindPanel, Object: "ingrest", From: "0.1.0", To: "0.1.1", JobID: "j1"}, 1, "0.1.1"},
		{"same job again", UpdateEntry{At: base, Kind: KindPanel, Object: "ingrest", From: "0.1.0", To: "0.1.1", JobID: "j1"}, 1, "0.1.1"},
		{"rollback recorded later for an earlier time", UpdateEntry{At: base.Add(time.Minute), Kind: KindPanel, Object: "ingrest", From: "0.1.1", To: "0.1.0", Result: ResultRollback}, 2, "0.1.0"},
		{"old event inserted last", UpdateEntry{At: base.Add(-time.Hour), Kind: KindEdge, Object: "ingrest-edge", To: "1.31.8.1", JobID: "j0"}, 3, "0.1.0"},
		{"failure of the same job is its own row", UpdateEntry{At: base.Add(2 * time.Minute), Kind: KindPanel, Object: "ingrest", To: "0.1.2", Result: ResultFail, Error: "boom", JobID: "j1"}, 4, "0.1.2"},
	}
	for _, s := range steps {
		if err := l.Insert(ctx, s.e); err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		all, err := l.List(ctx, nil, time.Time{}, "", 50)
		if err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		if len(all) != s.total || all[0].To != s.first {
			t.Fatalf("%s: %d rows, first %+v", s.name, len(all), all[0])
		}
		for i := 1; i < len(all); i++ {
			if all[i].At.After(all[i-1].At) {
				t.Fatalf("%s: rows out of time order: %v", s.name, all)
			}
		}
	}
	edge, err := l.List(ctx, []string{KindEdge}, time.Time{}, "", 50)
	if err != nil || len(edge) != 1 || edge[0].Result != ResultOK {
		t.Fatalf("kind filter: %+v %v", edge, err)
	}
	page, err := l.List(ctx, nil, base.Add(time.Minute), "", 50)
	if err != nil || len(page) != 2 || page[0].JobID != "j1" {
		t.Fatalf("before cursor: %+v %v", page, err)
	}
	mixed, err := l.List(ctx, []string{KindEdge, KindPanel}, time.Time{}, "", 3)
	if err != nil || len(mixed) != 3 || mixed[0].To != "0.1.2" || mixed[2].To != "0.1.1" {
		t.Fatalf("several kinds: %+v %v", mixed, err)
	}
	if mixed, err = l.List(ctx, []string{KindEdge, KindPanel}, base, "", 10); err != nil || len(mixed) != 1 || mixed[0].Kind != KindEdge {
		t.Fatalf("several kinds before a cursor: %+v %v", mixed, err)
	}
	for i := range keep + 5 {
		l.Record(ctx, UpdateEntry{At: base.Add(time.Duration(i+10) * time.Minute), Kind: KindOS, Object: "packages"})
	}
	all, err := l.List(ctx, nil, time.Time{}, "", 2000)
	if err != nil || len(all) != keep {
		t.Fatalf("prune kept %d rows: %v", len(all), err)
	}
	if all[len(all)-1].Kind != KindOS {
		t.Fatalf("prune kept an old row: %+v", all[len(all)-1])
	}
}

func TestHistoryPagesThroughEntriesOfOneSecond(t *testing.T) {
	l := newLog(t)
	ctx := t.Context()
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	for i := range 7 {
		kind := KindEdge
		if i%2 == 0 {
			kind = KindPanel
		}
		if err := l.Insert(ctx, UpdateEntry{At: at, Kind: kind, Object: "x", To: string(rune('a' + i))}); err != nil {
			t.Fatal(err)
		}
	}
	for _, kinds := range [][]string{nil, {KindEdge, KindPanel}} {
		seen := map[string]bool{}
		before, beforeID := time.Time{}, ""
		for range 10 {
			page, err := l.List(ctx, kinds, before, beforeID, 3)
			if err != nil {
				t.Fatal(err)
			}
			if len(page) == 0 {
				break
			}
			for _, e := range page {
				if e.ID == "" || seen[e.ID] {
					t.Fatalf("kinds %v: entry repeated or without id: %+v", kinds, e)
				}
				seen[e.ID] = true
			}
			last := page[len(page)-1]
			before, beforeID = last.At, last.ID
		}
		if len(seen) != 7 {
			t.Fatalf("kinds %v: paged %d of 7 entries", kinds, len(seen))
		}
	}
}
