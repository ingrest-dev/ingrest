package realtime

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestFeedRunsWhileSubscribed(t *testing.T) {
	var starts atomic.Int32
	values := make(chan int)
	f := NewFeed(func(ctx context.Context, publish func(int)) {
		starts.Add(1)
		for {
			select {
			case <-ctx.Done():
				return
			case v := <-values:
				publish(v)
			}
		}
	})
	recv := func(step string, ch <-chan int, want int) {
		t.Helper()
		select {
		case v := <-ch:
			if v != want {
				t.Fatalf("%s: got %d, want %d", step, v, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: nothing arrived", step)
		}
	}
	until := func(step string, ok func() bool) {
		t.Helper()
		for range 200 {
			if ok() {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal(step)
	}
	if f.Running() {
		t.Fatal("running before a subscriber")
	}
	ctx1, cancel1 := context.WithCancel(t.Context())
	a := f.Subscribe(ctx1)
	ctx2, cancel2 := context.WithCancel(t.Context())
	b := f.Subscribe(ctx2)
	if !f.Running() {
		t.Fatal("not running with subscribers")
	}
	values <- 1
	recv("first subscriber", a, 1)
	recv("second subscriber", b, 1)
	late, cancelLate := context.WithCancel(t.Context())
	recv("late subscriber gets the last value", f.Subscribe(late), 1)
	cancel1()
	cancelLate()
	values <- 2
	recv("remaining subscriber", b, 2)
	closed := make(chan struct{})
	go func() {
		for range a {
		}
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("a cancelled subscription stays open")
	}
	cancel2()
	until("the feed did not stop after the last subscriber", func() bool { return !f.Running() })
	ctx3, cancel3 := context.WithCancel(t.Context())
	defer cancel3()
	c := f.Subscribe(ctx3)
	select {
	case v := <-c:
		t.Fatalf("a value from the stopped run leaked: %d", v)
	case <-time.After(50 * time.Millisecond):
	}
	values <- 3
	recv("restarted feed", c, 3)
	if n := starts.Load(); n != 2 {
		t.Fatalf("run started %d times, want 2", n)
	}
}
