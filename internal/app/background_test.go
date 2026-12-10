package app

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestBackgroundStopCancelsWaitsAndRefuses(t *testing.T) {
	var b background
	var done atomic.Int32
	release := make(chan struct{})
	b.Go(func(context.Context) { <-release; done.Add(1) })
	b.Go(func(ctx context.Context) { <-ctx.Done(); done.Add(1) })
	b.Go(func(context.Context) { done.Add(1) })
	wg := b.stop()
	b.Go(func(context.Context) { done.Add(100) })
	if waitGroup(wg, 50*time.Millisecond) {
		t.Fatal("stop did not wait for a running task")
	}
	close(release)
	if !waitGroup(wg, time.Second) {
		t.Fatal("tasks did not finish: a task waiting on its context was not cancelled")
	}
	if n := done.Load(); n != 3 {
		t.Fatalf("ran %d, want the three tasks started before stop", n)
	}
	b.Go(func(context.Context) { done.Add(100) })
	if !waitGroup(b.stop(), time.Second) || done.Load() != 3 {
		t.Fatalf("a second stop: ran %d", done.Load())
	}
}
