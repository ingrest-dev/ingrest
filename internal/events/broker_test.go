package events

import (
	"context"
	"testing"
	"time"
)

func TestBroker(t *testing.T) {
	b := NewBroker()
	ctx, cancel := context.WithCancel(context.Background())
	all := b.Subscribe(ctx)
	jobs := b.Subscribe(ctx, "job:1")
	b.Publish("job:2", "status", 1)
	b.Publish("job:1", "status", 2)
	if e := <-all; e.Topic != "job:2" {
		t.Fatalf("all got %v", e)
	}
	if e := <-all; e.Topic != "job:1" {
		t.Fatalf("all got %v", e)
	}
	if e := <-jobs; e.Topic != "job:1" {
		t.Fatalf("filtered got %v", e)
	}
	cancel()
	select {
	case _, ok := <-jobs:
		if ok {
			t.Fatal("unexpected event")
		}
	case <-time.After(time.Second):
		t.Fatal("channel not closed")
	}
}
