package jobs

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func setup(t *testing.T) (*store.Store, *Runner, *events.Broker) {
	t.Helper()
	st := storetest.Open(t)
	b := events.NewBroker()
	return st, NewRunner(st, b, 2), b
}

func start(t *testing.T, r *Runner) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	if err := r.Start(ctx); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		r.Wait()
	})
}

func eventually(t *testing.T, ok func() bool) bool {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for {
		synctest.Wait()
		if ok() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(time.Millisecond)
	}
}

func waitDone(t *testing.T, r *Runner, id string) *Job {
	t.Helper()
	var j *Job
	if !eventually(t, func() bool {
		var err error
		if j, err = r.Get(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		return j.Done()
	}) {
		t.Fatalf("job %s still %s", id, j.Status)
	}
	return j
}

func waitRunning(t *testing.T, r *Runner, id string) {
	t.Helper()
	if !eventually(t, func() bool { return status(t, r, id) == StatusRunning }) {
		t.Fatalf("job %s did not start", id)
	}
}

func await(ctx context.Context, ch <-chan struct{}) error {
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func pollDone(t *testing.T, r *Runner, id string) *Job {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		j, err := r.Get(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if j.Done() {
			return j
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("job did not finish")
	return nil
}

func status(t *testing.T, r *Runner, id string) Status {
	t.Helper()
	j, err := r.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return j.Status
}

func TestRunner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		_, r, b := setup(t)
		r.Register(Kind{Name: "ok", Handler: func(ctx context.Context, run *Run) (any, error) {
			var p struct{ N int }
			if err := run.Params(&p); err != nil {
				return nil, err
			}
			run.Logf("line %d", p.N)
			run.Progress(50)
			return map[string]int{"n": p.N * 2}, nil
		}})
		r.Register(Kind{Name: "fail", Handler: func(context.Context, *Run) (any, error) { return nil, errors.New("boom") }})
		r.Register(Kind{Name: "wait", Handler: func(ctx context.Context, _ *Run) (any, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}})
		start(t, r)
		sub := b.Subscribe(ctx, TopicJobs)

		j, err := r.Submit(ctx, Spec{Kind: "ok", Target: "t", Params: map[string]int{"N": 21}, Actor: "test"})
		if err != nil {
			t.Fatal(err)
		}
		if got := waitDone(t, r, j.ID); got.Status != StatusSucceeded || string(got.Result) != `{"n":42}` || got.Progress != 100 {
			t.Fatalf("ok job: %+v %s", got, got.Result)
		}
		logs, _ := r.Logs(ctx, j.ID, 0, 100)
		if len(logs) != 1 || logs[0].Line != "line 21" {
			t.Fatalf("logs: %+v", logs)
		}
		if e := <-sub; e.Type != "status" {
			t.Fatalf("event: %+v", e)
		}

		j, _ = r.Submit(ctx, Spec{Kind: "fail", Actor: "test"})
		if got := waitDone(t, r, j.ID); got.Status != StatusFailed || got.Error != "boom" {
			t.Fatalf("fail job: %+v", got)
		}

		j, _ = r.Submit(ctx, Spec{Kind: "wait", Actor: "test"})
		waitRunning(t, r, j.ID)
		if err := r.Cancel(ctx, j.ID); err != nil {
			t.Fatal(err)
		}
		if got := waitDone(t, r, j.ID); got.Status != StatusCanceled {
			t.Fatalf("cancel job: %+v", got)
		}

		if _, err := r.Submit(ctx, Spec{Kind: "nope"}); !errors.Is(err, ErrUnknownKind) {
			t.Fatalf("unknown kind: %v", err)
		}
	})
}

func TestRecoverInterrupted(t *testing.T) {
	ctx := context.Background()
	st, r, _ := setup(t)
	r.Register(Kind{Name: "once", Handler: func(context.Context, *Run) (any, error) { return nil, nil }})
	j, err := r.Submit(ctx, Spec{Kind: "once"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.ExecContext(ctx, "UPDATE jobs SET status = 'running' WHERE id = ?", j.ID); err != nil {
		t.Fatal(err)
	}
	if err := r.recoverInterrupted(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := r.Get(ctx, j.ID)
	if got.Status != StatusFailed {
		t.Fatalf("status after restart: %s", got.Status)
	}
}

func TestParkedJobFreesItsSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		st, _, b := setup(t)
		r := NewRunner(st, b, 1)
		release := make(chan struct{})
		parked := make(chan struct{})
		r.Register(Kind{Name: "park", Handler: func(ctx context.Context, run *Run) (any, error) {
			return nil, run.Parked(func() error {
				close(parked)
				select {
				case <-release:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			})
		}})
		r.Register(Kind{Name: "quick", Handler: func(context.Context, *Run) (any, error) { return nil, nil }})
		start(t, r)
		j, err := r.Submit(ctx, Spec{Kind: "park"})
		if err != nil {
			t.Fatal(err)
		}
		<-parked
		q, err := r.Submit(ctx, Spec{Kind: "quick"})
		if err != nil {
			t.Fatal(err)
		}
		if got := waitDone(t, r, q.ID); got.Status != StatusSucceeded {
			t.Fatalf("quick job %s", got.Status)
		}
		close(release)
		if got := waitDone(t, r, j.ID); got.Status != StatusSucceeded {
			t.Fatalf("parked job %s", got.Status)
		}
		r.mu.Lock()
		running := r.running
		r.mu.Unlock()
		if running != 0 {
			t.Fatalf("running %d after the jobs ended", running)
		}
	})
}

func TestCanceledHookRunsForQueuedJobOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		st, _, b := setup(t)
		r := NewRunner(st, b, 1)
		calls := make(chan string, 4)
		r.Register(Kind{Name: "hold", Handler: func(ctx context.Context, _ *Run) (any, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}, Canceled: func(_ context.Context, j *Job) { calls <- j.ID }})
		start(t, r)
		first, err := r.Submit(ctx, Spec{Kind: "hold"})
		if err != nil {
			t.Fatal(err)
		}
		waitRunning(t, r, first.ID)
		queued, err := r.Submit(ctx, Spec{Kind: "hold"})
		if err != nil {
			t.Fatal(err)
		}
		if err := r.Cancel(ctx, queued.ID); err != nil {
			t.Fatal(err)
		}
		if err := r.Cancel(ctx, first.ID); err != nil {
			t.Fatal(err)
		}
		waitDone(t, r, first.ID)
		if got := <-calls; got != queued.ID {
			t.Fatalf("hook for %s", got)
		}
		if len(calls) != 0 {
			t.Fatal("hook ran for a job that had started")
		}
	})
}

func TestCanceledJobStaysCanceledWhateverItReturns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		st, _, b := setup(t)
		r := NewRunner(st, b, 1)
		started := make(chan struct{})
		var cause error
		r.Register(Kind{Name: "tool", Handler: func(ctx context.Context, _ *Run) (any, error) {
			close(started)
			<-ctx.Done()
			cause = context.Cause(ctx)
			return nil, errors.New("docker compose up exited with code -1")
		}})
		start(t, r)
		j, err := r.Submit(ctx, Spec{Kind: "tool"})
		if err != nil {
			t.Fatal(err)
		}
		<-started
		if err := r.Cancel(ctx, j.ID); err != nil {
			t.Fatal(err)
		}
		if got := waitDone(t, r, j.ID); got.Status != StatusCanceled {
			t.Fatalf("status %s", got.Status)
		}
		if !errors.Is(cause, ErrCanceled) {
			t.Fatalf("cause %v, want the job canceled and not a panel stop", cause)
		}
	})
}

func TestSubmitKeepsCreatedJobWhenReadFails(t *testing.T) {
	ctx := context.Background()
	st, r, _ := setup(t)
	r.Register(Kind{Name: "ok", Handler: func(context.Context, *Run) (any, error) { return nil, nil }})
	if _, err := st.DB.ExecContext(ctx, `CREATE TRIGGER jobs_garble AFTER INSERT ON jobs BEGIN UPDATE jobs SET created_at = 'garbled' WHERE id = NEW.id; END`); err != nil {
		t.Fatal(err)
	}
	j, err := r.Submit(ctx, Spec{Kind: "ok", Target: "t", Actor: "system"})
	if err != nil {
		t.Fatalf("a created job was reported as not created: %v", err)
	}
	if j.ID == "" || j.Status != StatusQueued || j.Kind != "ok" || j.Target != "t" || j.Actor != "system" {
		t.Fatalf("job %+v", j)
	}
	if _, err := r.Get(ctx, j.ID); err == nil {
		t.Fatal("the trigger did not break the read")
	}
	if _, err := r.Submit(ctx, Spec{Kind: "missing"}); !errors.Is(err, ErrUnknownKind) {
		t.Fatalf("unknown kind: %v", err)
	}
}

func TestAcceptRecordsTheJob(t *testing.T) {
	_, r, _ := setup(t)
	r.Register(Kind{Name: "ok", Handler: func(context.Context, *Run) (any, error) { return nil, nil }})
	ctx := audit.WithCollector(t.Context())
	out, err := r.Accept(ctx, Spec{Kind: "ok", Target: "t", Actor: "system"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Body.JobID == "" || out.Body.Status != string(StatusQueued) || audit.Collected(ctx).Details["job"] != out.Body.JobID {
		t.Fatalf("out %+v, audit %+v", out.Body, audit.Collected(ctx))
	}
	if _, err := r.Accept(ctx, Spec{Kind: "missing"}); !errors.Is(err, ErrUnknownKind) {
		t.Fatalf("unknown kind: %v", err)
	}
}

func TestCancelAtStartNeverRunsACanceledJob(t *testing.T) {
	_, r, _ := setup(t)
	var mu sync.Mutex
	ran := map[string]bool{}
	hooked := map[string]bool{}
	r.Register(Kind{Name: "quick", Handler: func(_ context.Context, run *Run) (any, error) {
		mu.Lock()
		ran[run.ID()] = true
		mu.Unlock()
		return nil, nil
	}, Canceled: func(_ context.Context, j *Job) {
		mu.Lock()
		hooked[j.ID] = true
		mu.Unlock()
	}})
	start(t, r)
	var ids []string
	for range 200 {
		j, err := r.Submit(t.Context(), Spec{Kind: "quick"})
		if err != nil {
			t.Fatal(err)
		}
		_ = r.Cancel(t.Context(), j.ID)
		ids = append(ids, j.ID)
	}
	for _, id := range ids {
		j := pollDone(t, r, id)
		mu.Lock()
		if j.Status == StatusCanceled && j.Error == "canceled before start" && ran[id] {
			t.Errorf("job %s ran although canceled before start", id)
		}
		if hooked[id] && ran[id] {
			t.Errorf("job %s ran and got the canceled hook", id)
		}
		mu.Unlock()
	}
}

func TestExclusiveJobWaitsAndHoldsOthersBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		st, _, b := setup(t)
		r := NewRunner(st, b, 3)
		finish := make(chan struct{})
		busy := make(chan struct{})
		r.Register(Kind{Name: "busy", Handler: func(ctx context.Context, _ *Run) (any, error) {
			close(busy)
			return nil, await(ctx, finish)
		}})
		var mu sync.Mutex
		var order []string
		note := func(s string) {
			mu.Lock()
			order = append(order, s)
			mu.Unlock()
		}
		seen := func() []string {
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(order)
		}
		alone := make(chan struct{})
		wait := OthersWait{Wait: time.Minute, Poll: 5 * time.Millisecond, Stuck: time.Hour}
		r.Register(Kind{Name: "gate", Handler: func(ctx context.Context, run *Run) (any, error) {
			release, err := run.Exclusive(ctx, wait)
			if err != nil {
				return nil, err
			}
			defer release()
			note("gate")
			if err := await(ctx, alone); err != nil {
				return nil, err
			}
			note("gate done")
			return nil, nil
		}})
		r.Register(Kind{Name: "late", Handler: func(context.Context, *Run) (any, error) {
			note("late")
			return nil, nil
		}})
		start(t, r)
		if _, err := r.Submit(ctx, Spec{Kind: "busy", LockKey: "a"}); err != nil {
			t.Fatal(err)
		}
		<-busy
		g, err := r.Submit(ctx, Spec{Kind: "gate", LockKey: "runtimes"})
		if err != nil {
			t.Fatal(err)
		}
		if !eventually(t, func() bool { return r.Held("runtimes") }) {
			t.Fatal("gate job did not start")
		}
		late, err := r.Submit(ctx, Spec{Kind: "late", LockKey: "b"})
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(wait.Wait / 2)
		synctest.Wait()
		if got := seen(); len(got) != 0 {
			t.Fatalf("ran beside a running job or under the gate: %v", got)
		}
		close(finish)
		if !eventually(t, func() bool { return len(seen()) > 0 }) || !slices.Equal(seen(), []string{"gate"}) {
			t.Fatalf("gate did not take over alone: %v", seen())
		}
		time.Sleep(wait.Wait / 2)
		synctest.Wait()
		if got := seen(); !slices.Equal(got, []string{"gate"}) {
			t.Fatalf("ran under the gate: %v", got)
		}
		close(alone)
		waitDone(t, r, g.ID)
		waitDone(t, r, late.ID)
		if got := seen(); !slices.Equal(got, []string{"gate", "gate done", "late"}) {
			t.Fatalf("order %v", got)
		}
	})
}

func TestGateEndsWithItsJob(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		st, _, b := setup(t)
		r := NewRunner(st, b, 2)
		r.Register(Kind{Name: "gate", Handler: func(ctx context.Context, run *Run) (any, error) {
			_, err := run.Exclusive(ctx, OthersWait{Wait: time.Minute, Poll: 5 * time.Millisecond, Stuck: time.Hour})
			return nil, err
		}})
		r.Register(Kind{Name: "late", Handler: func(context.Context, *Run) (any, error) { return nil, nil }})
		start(t, r)
		g, err := r.Submit(ctx, Spec{Kind: "gate", LockKey: "runtimes"})
		if err != nil {
			t.Fatal(err)
		}
		if j := waitDone(t, r, g.ID); j.Status != StatusSucceeded {
			t.Fatalf("gate job %s %s", j.Status, j.Error)
		}
		late, err := r.Submit(ctx, Spec{Kind: "late", LockKey: "b"})
		if err != nil {
			t.Fatal(err)
		}
		if j := waitDone(t, r, late.ID); j.Status != StatusSucceeded {
			t.Fatalf("a job after a finished gate job: %s %s", j.Status, j.Error)
		}
	})
}

func TestWaitOthersYieldsToTheGate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		st, _, b := setup(t)
		r := NewRunner(st, b, 3)
		wait := OthersWait{Wait: time.Minute, Poll: 5 * time.Millisecond, Stuck: time.Hour}
		r.Register(Kind{Name: "waiter", Handler: func(ctx context.Context, run *Run) (any, error) {
			return nil, r.WaitOthers(ctx, run, wait)
		}})
		busy := make(chan struct{})
		r.Register(Kind{Name: "busy", Handler: func(ctx context.Context, _ *Run) (any, error) {
			return nil, await(ctx, busy)
		}})
		r.Register(Kind{Name: "gate", Handler: func(ctx context.Context, run *Run) (any, error) {
			release, err := run.Exclusive(ctx, wait)
			if err != nil {
				return nil, err
			}
			release()
			return nil, nil
		}})
		start(t, r)
		if _, err := r.Submit(ctx, Spec{Kind: "busy", LockKey: "a"}); err != nil {
			t.Fatal(err)
		}
		w, err := r.Submit(ctx, Spec{Kind: "waiter", LockKey: "panel"})
		if err != nil {
			t.Fatal(err)
		}
		waitRunning(t, r, w.ID)
		g, err := r.Submit(ctx, Spec{Kind: "gate", LockKey: "runtimes"})
		if err != nil {
			t.Fatal(err)
		}
		if j := waitDone(t, r, w.ID); j.Status != StatusFailed || !strings.Contains(j.Error, ErrGated.Error()) {
			t.Fatalf("waiter %s %q", j.Status, j.Error)
		}
		close(busy)
		if j := waitDone(t, r, g.ID); j.Status != StatusSucceeded {
			t.Fatalf("gate job %s %s", j.Status, j.Error)
		}
	})
}

func TestStaleQueuedRowNeverTakesTheLock(t *testing.T) {
	_, r, _ := setup(t)
	ctx := t.Context()
	ran := 0
	r.Register(Kind{Name: "quick", Handler: func(context.Context, *Run) (any, error) {
		ran++
		return nil, nil
	}})
	j, err := r.Submit(ctx, Spec{Kind: "quick", LockKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	stale, err := r.queued(ctx)
	if err != nil || len(stale) != 1 {
		t.Fatalf("queued %d %v", len(stale), err)
	}
	r.schedule(ctx)
	if got := pollDone(t, r, j.ID); got.Status != StatusSucceeded {
		t.Fatalf("job %s", got.Status)
	}
	for deadline := time.Now().Add(5 * time.Second); r.Held("k"); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the job keeps its lock")
		}
	}
	r.dispatch(ctx, stale)
	if r.Held("k") {
		t.Fatal("a queued row read before the job ran took its lock again")
	}
	r.Wait()
	if ran != 1 {
		t.Fatalf("handler ran %d times", ran)
	}
	canceled, err := r.Submit(ctx, Spec{Kind: "quick", LockKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	stale, err = r.queued(ctx)
	if err != nil || len(stale) != 1 {
		t.Fatalf("queued %d %v", len(stale), err)
	}
	if err := r.Cancel(ctx, canceled.ID); err != nil {
		t.Fatal(err)
	}
	r.dispatch(ctx, stale)
	if r.Held("k") {
		t.Fatal("a queued row read before the job was canceled took its lock")
	}
	r.Wait()
	if ran != 1 {
		t.Fatalf("handler ran %d times", ran)
	}
	r.schedule(ctx)
	r.schedule(ctx)
	if len(r.ended) != 0 {
		t.Fatalf("ended jobs kept after the next pass: %v", r.ended)
	}
}
