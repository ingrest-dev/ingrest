package app

import (
	"sync/atomic"
	"testing"
	"time"
)

func TestBackgroundStopWaitsAndRefuses(t *testing.T) {
	var b background
	var done atomic.Int32
	release := make(chan struct{})
	b.Go(func() { <-release; done.Add(1) })
	b.Go(func() { done.Add(1) })
	wg := b.stop()
	b.Go(func() { done.Add(100) })
	if waitGroup(wg, 50*time.Millisecond) {
		t.Fatal("stop did not wait for a running task")
	}
	close(release)
	if !waitGroup(wg, time.Second) {
		t.Fatal("tasks did not finish")
	}
	if n := done.Load(); n != 2 {
		t.Fatalf("ran %d, want the two tasks started before stop", n)
	}
	b.Go(func() { done.Add(100) })
	if waitGroup(b.stop(), time.Second); done.Load() != 2 {
		t.Fatal("a task started after stop")
	}
}
