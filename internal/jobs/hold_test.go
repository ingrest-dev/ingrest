package jobs

import (
	"context"
	"testing"
	"time"
)

func TestHoldKeepsQueuedJobWaiting(t *testing.T) {
	_, r, _ := setup(t)
	started := make(chan struct{}, 1)
	r.Register(Kind{Name: "held", Handler: func(context.Context, *Run) (any, error) {
		started <- struct{}{}
		return nil, nil
	}})
	release, ok := r.TryHold("pg:a")
	if !ok {
		t.Fatal("first hold refused")
	}
	if !r.Held("pg:a") {
		t.Fatal("key not reported as held")
	}
	if _, ok := r.TryHold("pg:a"); ok {
		t.Fatal("second hold granted")
	}
	if err := r.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Submit(t.Context(), Spec{Kind: "held", Target: "a", LockKey: "pg:a"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
		t.Fatal("job ran under a held key")
	case <-time.After(300 * time.Millisecond):
	}
	release()
	release()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("job did not start after release")
	}
}

func TestHoldWaitsForRunningJob(t *testing.T) {
	_, r, _ := setup(t)
	running, done := make(chan struct{}), make(chan struct{})
	r.Register(Kind{Name: "busy", Handler: func(context.Context, *Run) (any, error) {
		close(running)
		<-done
		return nil, nil
	}})
	if err := r.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Submit(t.Context(), Spec{Kind: "busy", Target: "a", LockKey: "pg:a"}); err != nil {
		t.Fatal(err)
	}
	<-running
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if _, err := r.Hold(ctx, "pg:a"); err == nil {
		t.Fatal("hold granted over a running job")
	}
	close(done)
	release, err := r.Hold(t.Context(), "pg:a")
	if err != nil {
		t.Fatal(err)
	}
	release()
}
