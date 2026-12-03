package drift

import (
	"testing"
	"time"
)

func TestBoard(t *testing.T) {
	b := New()
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	b.now = func() time.Time { return now }
	b.Set(Item{Key: "a", Code: "x"})
	b.Note(Item{Key: "b", Code: "y"}, time.Hour)
	b.Set(Item{Key: "pg.1", Code: "z"})
	b.Set(Item{Key: "pg.2", Code: "z"})
	if got := len(b.List()); got != 4 {
		t.Fatalf("items = %d", got)
	}
	first := b.List()[0].At
	now = now.Add(2 * time.Hour)
	b.Set(Item{Key: "a", Code: "x"})
	l := b.List()
	if len(l) != 3 || l[0].Key != "a" || !l[0].At.Equal(first) {
		t.Fatalf("after expiry: %+v", l)
	}
	b.ClearPrefix("pg.", func(k string) bool { return k == "pg.2" })
	b.Clear("a")
	if l := b.List(); len(l) != 1 || l[0].Key != "pg.2" {
		t.Fatalf("after clear: %+v", l)
	}
	var nb *Board
	nb.Set(Item{Key: "a"})
	if nb.List() != nil {
		t.Fatal("nil board")
	}
}

func TestBoardGet(t *testing.T) {
	b := New()
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	b.now = func() time.Time { return now }
	if _, ok := b.Get("a"); ok {
		t.Fatal("empty board has a")
	}
	b.Set(Item{Key: "a", Code: "x", Args: []string{"n", "msg"}})
	b.Note(Item{Key: "b", Code: "y"}, time.Hour)
	if it, ok := b.Get("a"); !ok || it.Args[1] != "msg" {
		t.Fatalf("a = %+v %v", it, ok)
	}
	if _, ok := b.Get("b"); !ok {
		t.Fatal("note before expiry")
	}
	now = now.Add(2 * time.Hour)
	if _, ok := b.Get("b"); ok {
		t.Fatal("note after expiry")
	}
	b.Clear("a")
	if _, ok := b.Get("a"); ok {
		t.Fatal("cleared a")
	}
	var nb *Board
	if _, ok := nb.Get("a"); ok {
		t.Fatal("nil board")
	}
}
