package jobs

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

func TestHoldKeepsQueuedJobWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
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
		start(t, r)
		if _, err := r.Submit(t.Context(), Spec{Kind: "held", Target: "a", LockKey: "pg:a"}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		if len(started) != 0 {
			t.Fatal("job ran under a held key")
		}
		release()
		release()
		if !eventually(t, func() bool { return len(started) == 1 }) {
			t.Fatal("job did not start after release")
		}
	})
}

func TestHoldWaitsForRunningJob(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, r, _ := setup(t)
		running, done := make(chan struct{}), make(chan struct{})
		r.Register(Kind{Name: "busy", Handler: func(ctx context.Context, _ *Run) (any, error) {
			close(running)
			return nil, await(ctx, done)
		}})
		start(t, r)
		if _, err := r.Submit(t.Context(), Spec{Kind: "busy", Target: "a", LockKey: "pg:a"}); err != nil {
			t.Fatal(err)
		}
		<-running
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		if _, err := r.Hold(ctx, "pg:a"); err == nil {
			t.Fatal("hold granted over a running job")
		}
		close(done)
		before := time.Now()
		release, err := r.Hold(t.Context(), "pg:a")
		if err != nil {
			t.Fatal(err)
		}
		if waited := time.Since(before); waited > holdPoll {
			t.Fatalf("hold took %s after the job ended", waited)
		}
		release()
	})
}
