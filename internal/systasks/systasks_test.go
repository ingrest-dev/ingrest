package systasks

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timeout")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestLoop(t *testing.T) {
	st := storetest.Open(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := New(st, nil)
	var auto, manual atomic.Int32
	run := func(_ context.Context, m bool) error {
		if m {
			manual.Add(1)
			return errors.New("boom")
		}
		auto.Add(1)
		return nil
	}
	go s.Loop(ctx, Task{Key: "a", Every: time.Hour, Pausable: true, Run: run})
	go s.Loop(ctx, Task{Key: "b", Every: time.Hour, First: time.Hour, Run: run})
	waitFor(t, func() bool { return auto.Load() == 1 && len(s.List(ctx)) == 2 })

	if _, err := s.SetPaused(ctx, "b", true); !errors.Is(err, ErrNotPausable) {
		t.Fatalf("pause b %v", err)
	}
	if _, err := s.SetPaused(ctx, "a", true); err != nil {
		t.Fatal(err)
	}
	if err := s.RunNow("a"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { l := s.List(ctx); return manual.Load() == 1 && l[0].LastError == "boom" && !l[0].Running })
	l := s.List(ctx)
	if !l[0].Paused || l[0].NextRun != nil || l[1].LastRun != nil || l[1].NextRun == nil {
		t.Fatalf("list %+v", l)
	}
	if err := s.RunNow("x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown %v", err)
	}

	s2 := New(st, nil)
	go s2.Loop(ctx, Task{Key: "a", Every: time.Hour, Pausable: true, Run: run})
	waitFor(t, func() bool { return len(s2.List(ctx)) == 1 })
	if !s2.List(ctx)[0].Paused || auto.Load() != 1 {
		t.Fatalf("paused state not restored, auto %d", auto.Load())
	}
}

func TestReschedule(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := New(nil, nil)
	var every atomic.Int64
	every.Store(int64(time.Hour))
	var runs atomic.Int32
	go s.Loop(ctx, Task{Key: "v", Every: time.Hour, Interval: func() time.Duration { return time.Duration(every.Load()) }, Run: func(context.Context, bool) error {
		runs.Add(1)
		return nil
	}})
	waitFor(t, func() bool {
		l := s.List(ctx)
		return runs.Load() == 1 && len(l) == 1 && !l[0].Running && l[0].NextRun != nil
	})
	if l := s.List(ctx); l[0].EverySeconds != 3600 {
		t.Fatalf("every %d", l[0].EverySeconds)
	}
	every.Store(int64(50 * time.Millisecond))
	s.Reschedule("v")
	waitFor(t, func() bool { return runs.Load() >= 3 })
	if l := s.List(ctx); l[0].EverySeconds != 0 {
		t.Fatalf("every %d", l[0].EverySeconds)
	}
}

func TestQuietRuns(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var changes, runs atomic.Int32
	s := New(nil, func() { changes.Add(1) })
	go s.Loop(ctx, Task{Key: "q", Every: 10 * time.Millisecond, Run: func(context.Context, bool) error {
		runs.Add(1)
		return nil
	}})
	waitFor(t, func() bool { return runs.Load() >= 5 })
	if n := changes.Load(); n != 1 {
		t.Fatalf("%d changes for unchanged quick runs", n)
	}
}

func TestWorkAtRunsOutsideTheLock(t *testing.T) {
	st := storetest.Open(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := New(st, nil)
	var calls, locked atomic.Int32
	at := time.Now().Add(time.Hour)
	work := func(context.Context) *time.Time {
		calls.Add(1)
		if !s.mu.TryLock() {
			locked.Add(1)
		} else {
			s.mu.Unlock()
		}
		return &at
	}
	go s.Loop(ctx, Task{Key: "a", Every: time.Hour, First: time.Hour, Pausable: true, Run: func(context.Context, bool) error { return nil }, WorkAt: work})
	waitFor(t, func() bool { return len(s.List(ctx)) == 1 })
	for i, step := range []struct {
		paused bool
		want   bool
	}{{true, false}, {false, true}, {true, false}, {false, true}} {
		v, err := s.SetPaused(ctx, "a", step.paused)
		if err != nil {
			t.Fatal(err)
		}
		if (v.WorkAt != nil) != step.want || (s.List(ctx)[0].WorkAt != nil) != step.want {
			t.Fatalf("step %d: paused %v, work_at %v", i, step.paused, v.WorkAt)
		}
	}
	if calls.Load() == 0 || locked.Load() != 0 {
		t.Fatalf("work_at calls %d, under the lock %d", calls.Load(), locked.Load())
	}
}

func TestAlignSchedulesEveryRun(t *testing.T) {
	st := storetest.Open(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := New(st, nil)
	var runs, aligned atomic.Int32
	align := func(time.Time) time.Duration {
		aligned.Add(1)
		return 7 * time.Hour
	}
	go s.Loop(ctx, Task{Key: "night", Every: 24 * time.Hour, First: time.Hour, Align: align, Run: func(context.Context, bool) error {
		runs.Add(1)
		return nil
	}})
	waitFor(t, func() bool { return len(s.List(ctx)) == 1 })
	for i := range 3 {
		if err := s.RunNow("night"); err != nil {
			t.Fatal(err)
		}
		waitFor(t, func() bool { return runs.Load() == int32(i+1) && aligned.Load() == int32(i+1) })
		l := s.List(ctx)
		if l[0].NextRun == nil || time.Until(*l[0].NextRun) < 6*time.Hour || l[0].EverySeconds != 24*3600 {
			t.Fatalf("run %d: %+v", i, l[0])
		}
	}
}

func TestRestartResumesSchedule(t *testing.T) {
	st := storetest.Open(t)
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	var runs atomic.Int32
	run := func(context.Context, bool) error { runs.Add(1); return nil }
	fail := func(context.Context, bool) error { runs.Add(1); return errors.New("down") }
	task := func(key string, first time.Duration, fn func(context.Context, bool) error) Task {
		return Task{Key: key, Every: 24 * time.Hour, First: first, Pausable: true, Run: fn}
	}
	boot := func(step string, at time.Time, tasks ...Task) (*Service, context.CancelFunc) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		s := New(st, nil)
		s.now = func() time.Time { return at }
		for _, tk := range tasks {
			go s.Loop(ctx, tk)
		}
		waitFor(t, func() bool {
			l := s.List(ctx)
			if len(l) != len(tasks) {
				return false
			}
			for _, v := range l {
				if v.NextRun == nil && !v.Paused {
					return false
				}
			}
			return true
		})
		return s, cancel
	}
	next := func(s *Service, key string) (time.Duration, SystemTask) {
		t.Helper()
		for _, v := range s.List(t.Context()) {
			if v.Key == key {
				if v.NextRun == nil {
					return -1, v
				}
				return v.NextRun.Sub(now), v
			}
		}
		t.Fatalf("no task %s", key)
		return 0, SystemTask{}
	}
	saved := func(keys ...string) func() bool {
		return func() bool {
			raw, err := st.Q.GetSetting(t.Context(), runsKey)
			var got map[string]storedRun
			if err != nil || json.Unmarshal([]byte(raw), &got) != nil {
				return false
			}
			for _, k := range keys {
				if _, ok := got[k]; !ok {
					return false
				}
			}
			return true
		}
	}

	_, stop := boot("fresh install", now, task("lists", 0, run), task("scan", 0, run), task("bots", 0, run))
	waitFor(t, func() bool { return runs.Load() == 3 })
	waitFor(t, saved("lists", "scan", "bots"))
	stop()

	s, stop := boot("never ran", now, task("never", 2*time.Minute, run))
	if d, _ := next(s, "never"); d != 2*time.Minute {
		t.Fatalf("never ran: next in %v", d)
	}
	stop()

	s, stop = boot("ran an hour ago", now.Add(time.Hour), task("lists", 2*time.Minute, run), task("scan", 0, run))
	if d, v := next(s, "lists"); d != 24*time.Hour || v.LastRun == nil || !v.LastRun.Equal(now) {
		t.Fatalf("recent run: next in %v, %+v", d, v)
	}
	waitFor(t, func() bool { return runs.Load() == 4 })
	waitFor(t, func() bool { d, _ := next(s, "scan"); return d == 25*time.Hour })
	stop()

	late := now.Add(30 * time.Hour)
	s, stop = boot("overdue", late, task("bots", 3*time.Minute, run))
	if d, _ := next(s, "bots"); d != 30*time.Hour+3*time.Minute {
		t.Fatalf("overdue: next in %v", d)
	}
	stop()

	s, stop = boot("clock moved back", now.Add(-48*time.Hour), task("bots", 3*time.Minute, run))
	if d, _ := next(s, "bots"); d != -48*time.Hour+24*time.Hour {
		t.Fatalf("clock back: next in %v", d)
	}
	if _, err := s.SetPaused(t.Context(), "bots", true); err != nil {
		t.Fatal(err)
	}
	stop()

	s, stop = boot("paused", now.Add(time.Hour), task("bots", 3*time.Minute, run))
	if d, v := next(s, "bots"); d != -1 || !v.Paused || v.LastRun == nil {
		t.Fatalf("paused: %v %+v", d, v)
	}
	stop()

	_, stop = boot("failing task", now, task("err", 0, fail))
	waitFor(t, func() bool { return runs.Load() == 5 })
	waitFor(t, saved("err"))
	stop()
	s, stop = boot("error survives restart", now.Add(time.Minute), task("err", time.Minute, fail))
	if d, v := next(s, "err"); d != 24*time.Hour || v.LastError != "down" {
		t.Fatalf("error restart: %v %+v", d, v)
	}
	stop()

	aligned := Task{Key: "night", Every: 24 * time.Hour, First: 5 * time.Hour, Align: func(time.Time) time.Duration { return 5 * time.Hour }, Run: run}
	s, stop = boot("aligned", now, aligned)
	if d, _ := next(s, "night"); d != 5*time.Hour {
		t.Fatalf("aligned: next in %v", d)
	}
	stop()
}

func TestShortTasksDoNotStoreRuns(t *testing.T) {
	st := storetest.Open(t)
	stale := `{"poll":{"at":"2026-01-01T00:00:00Z","ms":1,"err":"old"}}`
	if err := st.Q.SetSetting(t.Context(), db.SetSettingParams{Key: runsKey, Value: stale, UpdatedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := New(st, nil)
	var runs atomic.Int32
	run := func(context.Context, bool) error { runs.Add(1); return nil }
	go s.Loop(ctx, Task{Key: "poll", Every: time.Minute, Run: run})
	go s.Loop(ctx, Task{Key: "daily", Every: 24 * time.Hour, Run: run})
	waitFor(t, func() bool { return runs.Load() == 2 })
	waitFor(t, func() bool {
		raw, err := st.Q.GetSetting(ctx, runsKey)
		return err == nil && strings.Contains(raw, `"daily"`) && !strings.Contains(raw, `"poll"`)
	})
	raw, _ := st.Q.GetSetting(ctx, runsKey)
	if strings.Contains(raw, `"poll"`) {
		t.Fatalf("minute task stored: %s", raw)
	}
}

func TestManualRunQueued(t *testing.T) {
	ctx := t.Context()
	s := New(storetest.Open(t), nil)
	var runs atomic.Int32
	e := &entry{task: Task{Key: "q", Every: time.Hour, Run: func(context.Context, bool) error { runs.Add(1); return nil }}, wake: make(chan struct{}, 1)}
	s.tasks["q"] = e
	view := func() SystemTask { return s.List(ctx)[0] }
	if v := view(); v.Queued || v.Running {
		t.Fatalf("idle %+v", v)
	}
	if err := s.RunNow("q"); err != nil {
		t.Fatal(err)
	}
	if v := view(); !v.Queued || v.Running || v.LastRun != nil {
		t.Fatalf("requested %+v", v)
	}
	if err := s.RunNow("q"); !errors.Is(err, ErrRunning) {
		t.Fatalf("second request %v", err)
	}
	s.exec(ctx, e, false)
	if v := view(); !v.Queued || v.LastRun == nil {
		t.Fatalf("a scheduled run must not clear the request: %+v", v)
	}
	<-e.wake
	s.exec(ctx, e, true)
	if v := view(); v.Queued || v.Running || runs.Load() != 2 {
		t.Fatalf("after the manual run %+v, runs %d", v, runs.Load())
	}
	if err := s.RunNow("q"); err != nil {
		t.Fatal(err)
	}
}
