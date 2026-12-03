package containers

import (
	"testing"
	"time"
)

func TestWatchBumpsRunningGeneration(t *testing.T) {
	r := newRig(t)
	h := r.s.runtimes(t.Context())[0]
	before := r.s.runningGen()
	done := make(chan struct{})
	go func() {
		r.s.watch(t.Context(), h)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("watch did not return on a broken stream")
	}
	if got := r.s.runningGen(); got != before+2 {
		t.Fatalf("generation %d, want %d: one bump on subscribe, one on the stream end", got, before+2)
	}
}
