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

func TestFinishedJobIsNotHeld(t *testing.T) {
	st, r, _ := setup(t)
	entered := make(chan struct{})
	finish := make(chan struct{})
	r.Register(Kind{Name: "retry", Handler: func(ctx context.Context, _ *Run) (any, error) {
		entered <- struct{}{}
		return nil, await(ctx, finish)
	}})
	start(t, r)
	within := func(ok func() bool) bool {
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
			if ok() {
				return true
			}
		}
		return false
	}
	for round := range 3 {
		j, err := r.Submit(t.Context(), Spec{Kind: "retry", Target: "a", LockKey: "pg:a"})
		if err != nil {
			t.Fatal(err)
		}
		<-entered
		if !r.Held("pg:a") {
			t.Fatalf("round %d: running job not held", round)
		}
		tx, err := st.DB.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		finish <- struct{}{}
		if !within(func() bool { return !r.Held("pg:a") }) {
			tx.Rollback()
			t.Fatalf("round %d: held after its handler returned", round)
		}
		if got, err := r.Get(t.Context(), j.ID); err != nil || got.Done() {
			tx.Rollback()
			t.Fatalf("round %d: status written under a held write lock: %v %v", round, got, err)
		}
		if release, ok := r.TryHold("pg:a"); ok {
			release()
			tx.Rollback()
			t.Fatalf("round %d: hold granted before the job recorded its end", round)
		}
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
		if !within(func() bool {
			got, err := r.Get(t.Context(), j.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Done() && r.Held("pg:a") {
				t.Fatalf("round %d: done job still held", round)
			}
			return got.Done()
		}) {
			t.Fatalf("round %d: job never finished", round)
		}
		if !within(func() bool {
			release, ok := r.TryHold("pg:a")
			if ok {
				release()
			}
			return ok
		}) {
			t.Fatalf("round %d: key never freed", round)
		}
	}
}
