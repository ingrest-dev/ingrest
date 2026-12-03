package jobs

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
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

func waitDone(t *testing.T, r *Runner, id string) *Job {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		j, err := r.Get(context.Background(), id)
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

func TestRunner(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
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
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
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
	time.Sleep(50 * time.Millisecond)
	if err := r.Cancel(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	if got := waitDone(t, r, j.ID); got.Status != StatusCanceled {
		t.Fatalf("cancel job: %+v", got)
	}

	if _, err := r.Submit(ctx, Spec{Kind: "nope"}); !errors.Is(err, ErrUnknownKind) {
		t.Fatalf("unknown kind: %v", err)
	}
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
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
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
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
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
	deadline := time.Now().Add(time.Second)
	for running != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
		r.mu.Lock()
		running = r.running
		r.mu.Unlock()
	}
	if running != 0 {
		t.Fatalf("running %d after the jobs ended", running)
	}
}

func TestCanceledHookRunsForQueuedJobOnly(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st, _, b := setup(t)
	r := NewRunner(st, b, 1)
	calls := make(chan string, 4)
	r.Register(Kind{Name: "hold", Handler: func(ctx context.Context, _ *Run) (any, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}, Canceled: func(_ context.Context, j *Job) { calls <- j.ID }})
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	first, err := r.Submit(ctx, Spec{Kind: "hold"})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if j, _ := r.Get(ctx, first.ID); j != nil && j.Status == StatusRunning {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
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
}

func TestCanceledJobStaysCanceledWhateverItReturns(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st, _, b := setup(t)
	r := NewRunner(st, b, 1)
	started := make(chan struct{})
	r.Register(Kind{Name: "tool", Handler: func(ctx context.Context, _ *Run) (any, error) {
		close(started)
		<-ctx.Done()
		return nil, errors.New("docker compose up exited with code -1")
	}})
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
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
	if err := r.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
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
		j := waitDone(t, r, id)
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
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st, _, b := setup(t)
	r := NewRunner(st, b, 3)
	finish := make(chan struct{})
	busy := make(chan struct{})
	r.Register(Kind{Name: "busy", Handler: func(ctx context.Context, _ *Run) (any, error) {
		close(busy)
		<-finish
		return nil, nil
	}})
	var mu sync.Mutex
	var order []string
	note := func(s string) {
		mu.Lock()
		order = append(order, s)
		mu.Unlock()
	}
	alone := make(chan struct{})
	r.Register(Kind{Name: "gate", Handler: func(ctx context.Context, run *Run) (any, error) {
		release, err := run.Exclusive(ctx, OthersWait{Wait: time.Minute, Poll: 5 * time.Millisecond, Stuck: time.Hour})
		if err != nil {
			return nil, err
		}
		note("gate")
		<-alone
		note("gate done")
		release()
		return nil, nil
	}})
	r.Register(Kind{Name: "late", Handler: func(context.Context, *Run) (any, error) {
		note("late")
		return nil, nil
	}})
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Submit(ctx, Spec{Kind: "busy", LockKey: "a"}); err != nil {
		t.Fatal(err)
	}
	<-busy
	g, err := r.Submit(ctx, Spec{Kind: "gate", LockKey: "runtimes"})
	if err != nil {
		t.Fatal(err)
	}
	for !r.Held("runtimes") {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	late, err := r.Submit(ctx, Spec{Kind: "late", LockKey: "b"})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	if len(order) != 0 {
		t.Fatalf("ran beside a running job or under the gate: %v", order)
	}
	mu.Unlock()
	close(finish)
	for {
		mu.Lock()
		n := len(order)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	close(alone)
	waitDone(t, r, g.ID)
	waitDone(t, r, late.ID)
	mu.Lock()
	defer mu.Unlock()
	if len(order) != 3 || order[0] != "gate" || order[1] != "gate done" || order[2] != "late" {
		t.Fatalf("order %v", order)
	}
}

func TestGateEndsWithItsJob(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st, _, b := setup(t)
	r := NewRunner(st, b, 2)
	r.Register(Kind{Name: "gate", Handler: func(ctx context.Context, run *Run) (any, error) {
		_, err := run.Exclusive(ctx, OthersWait{Wait: time.Minute, Poll: 5 * time.Millisecond, Stuck: time.Hour})
		return nil, err
	}})
	r.Register(Kind{Name: "late", Handler: func(context.Context, *Run) (any, error) { return nil, nil }})
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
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
}

func TestWaitOthersYieldsToTheGate(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st, _, b := setup(t)
	r := NewRunner(st, b, 3)
	wait := OthersWait{Wait: time.Minute, Poll: 5 * time.Millisecond, Stuck: time.Hour}
	waiting := make(chan struct{})
	r.Register(Kind{Name: "waiter", Handler: func(ctx context.Context, run *Run) (any, error) {
		close(waiting)
		return nil, r.WaitOthers(ctx, run, wait)
	}})
	busy := make(chan struct{})
	r.Register(Kind{Name: "busy", Handler: func(context.Context, *Run) (any, error) {
		<-busy
		return nil, nil
	}})
	r.Register(Kind{Name: "gate", Handler: func(ctx context.Context, run *Run) (any, error) {
		release, err := run.Exclusive(ctx, wait)
		if err != nil {
			return nil, err
		}
		release()
		return nil, nil
	}})
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Submit(ctx, Spec{Kind: "busy", LockKey: "a"}); err != nil {
		t.Fatal(err)
	}
	w, err := r.Submit(ctx, Spec{Kind: "waiter", LockKey: "panel"})
	if err != nil {
		t.Fatal(err)
	}
	<-waiting
	time.Sleep(20 * time.Millisecond)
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
}
