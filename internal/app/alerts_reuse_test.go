package app

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestReuseSequence(t *testing.T) {
	var r reuse[int]
	now := time.Unix(1000, 0)
	r.clock = func() time.Time { return now }
	calls, val := 0, 1
	var fail error
	fn := func(context.Context) (int, error) {
		calls++
		return val, fail
	}
	ctx := t.Context()
	step := func(name string, at time.Time, want, wantCalls int, wantErr bool) {
		t.Helper()
		now = at
		v, err := r.get(ctx, time.Minute, fn)
		if (err != nil) != wantErr || (!wantErr && v != want) || calls != wantCalls {
			t.Fatalf("%s: v=%d err=%v calls=%d, want %d %v %d", name, v, err, calls, want, wantErr, wantCalls)
		}
	}
	t0 := time.Unix(1000, 0)
	step("first", t0, 1, 1, false)
	val = 2
	step("reused", t0.Add(30*time.Second), 1, 1, false)
	step("expired", t0.Add(time.Minute), 2, 2, false)
	val = 3
	r.reset()
	step("after reset", t0.Add(61*time.Second), 3, 3, false)
	step("small clock step back", t0.Add(30*time.Second), 3, 3, false)
	step("clock far back", t0.Add(-time.Hour), 3, 4, false)
	fail = errors.New("down")
	step("error", t0.Add(10*time.Minute), 0, 5, true)
	step("error reused briefly", t0.Add(10*time.Minute+10*time.Second), 0, 5, true)
	fail, val = nil, 4
	step("error expires sooner", t0.Add(10*time.Minute+failedReuse), 4, 6, false)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	fail = errors.New("interrupted")
	r.reset()
	if _, err := r.get(canceled, time.Minute, fn); err == nil || calls != 7 {
		t.Fatalf("canceled fetch: err=%v calls=%d", err, calls)
	}
	fail = nil
	step("canceled fetch not kept", t0.Add(11*time.Minute), 4, 8, false)
}

func TestReuseConcurrentAndReset(t *testing.T) {
	var r reuse[int]
	ctx := t.Context()
	inside, release := make(chan struct{}), make(chan struct{})
	calls := 0
	fn := func(context.Context) (int, error) {
		calls++
		if calls == 1 {
			close(inside)
			<-release
		}
		return calls, nil
	}
	var wg sync.WaitGroup
	got := make([]int, 2)
	wg.Go(func() { got[0], _ = r.get(ctx, time.Minute, fn) })
	<-inside
	reset := make(chan struct{})
	go func() { r.reset(); close(reset) }()
	select {
	case <-reset:
	case <-time.After(5 * time.Second):
		t.Fatal("reset waits for a running fetch")
	}
	wg.Go(func() { got[1], _ = r.get(ctx, time.Minute, fn) })
	close(release)
	wg.Wait()
	if got[0] != 1 || got[1] != 2 || calls != 2 {
		t.Fatalf("a fetch from before the reset was reused: %v, %d calls", got, calls)
	}
	if v, _ := r.get(ctx, time.Minute, fn); v != 2 || calls != 2 {
		t.Fatalf("after reset: %d, %d calls", v, calls)
	}
}

func TestReusePanicDoesNotBlock(t *testing.T) {
	var r reuse[int]
	ctx := t.Context()
	func() {
		defer func() { _ = recover() }()
		_, _ = r.get(ctx, time.Minute, func(context.Context) (int, error) { panic("boom") })
	}()
	done := make(chan int, 1)
	go func() {
		v, _ := r.get(ctx, time.Minute, func(context.Context) (int, error) { return 7, nil })
		done <- v
	}()
	select {
	case v := <-done:
		if v != 7 {
			t.Fatalf("got %d", v)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("get blocks after a panic")
	}
}
