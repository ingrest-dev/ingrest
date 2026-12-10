package app

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestBackgroundStopWaitsAbortCancels(t *testing.T) {
	var b background
	var done, cancelled atomic.Int32
	release, finished := make(chan struct{}), make(chan struct{})
	b.Go(func(ctx context.Context) {
		defer close(finished)
		<-release
		if ctx.Err() == nil {
			done.Add(1)
		}
	})
	b.Go(func(ctx context.Context) { <-ctx.Done(); cancelled.Add(1) })
	quick := make(chan struct{})
	b.Go(func(context.Context) { done.Add(1); close(quick) })
	wg := b.stop()
	b.Go(func(context.Context) { done.Add(100) })
	close(release)
	<-finished
	<-quick
	if waitGroup(wg, 50*time.Millisecond) {
		t.Fatal("stop cancelled a task that waits on its context")
	}
	if n := done.Load(); n != 2 {
		t.Fatalf("finished %d with a live context, want the two tasks started before stop", n)
	}
	b.abort()
	if !waitGroup(wg, time.Second) || cancelled.Load() != 1 {
		t.Fatalf("abort: cancelled %d", cancelled.Load())
	}
	b.Go(func(context.Context) { done.Add(100) })
	if !waitGroup(b.stop(), time.Second) || done.Load() != 2 {
		t.Fatalf("a second stop: ran %d", done.Load())
	}
}
