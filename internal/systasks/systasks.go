package systasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/crash"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	settingsKey = "systasks.paused"
	runsKey     = "systasks.runs"

	keepRunsFrom = 10 * time.Minute
)

var (
	ErrNotFound    = errors.New("system task not found")
	ErrNotPausable = errors.New("this system task cannot be paused")
	ErrRunning     = errors.New("the task is already running")
)

type Task struct {
	Key            string
	Every          time.Duration
	Interval       func() time.Duration
	First          time.Duration
	Align          func(now time.Time) time.Duration
	Pausable       bool
	Installs       bool
	RunNowInstalls bool
	Run            func(ctx context.Context, manual bool) error
	WorkAt         func(ctx context.Context) *time.Time
}

func (t Task) after(now time.Time) time.Duration {
	if t.Align != nil {
		return t.Align(now)
	}
	return t.every()
}

func (t Task) every() time.Duration {
	if t.Interval != nil {
		if d := t.Interval(); d > 0 {
			return d
		}
	}
	return t.Every
}

type SystemTask struct {
	Key          string     `json:"key"`
	EverySeconds int64      `json:"every_seconds"`
	Pausable     bool       `json:"pausable"`
	Paused       bool       `json:"paused"`
	Running      bool       `json:"running"`
	Queued       bool       `json:"queued,omitempty" doc:"A manual run is requested and has not started yet"`
	LastRun      *time.Time `json:"last_run,omitempty"`
	LastDuration int64      `json:"last_duration_ms,omitempty"`
	LastError    string     `json:"last_error,omitempty"`
	NextRun      *time.Time `json:"next_run,omitempty"`
	WorkAt       *time.Time `json:"work_at,omitempty" doc:"When the task next does real work (a renewal, a download, a release check); runs before that only check whether it is due"`
}

type entry struct {
	task    Task
	wake    chan struct{}
	resched chan struct{}
	running bool
	queued  bool
	last    *time.Time
	dur     time.Duration
	err     string
	next    *time.Time
}

type storedRun struct {
	At  time.Time `json:"at"`
	Ms  int64     `json:"ms,omitempty"`
	Err string    `json:"err,omitempty"`
}

type Service struct {
	st       *store.Store
	now      func() time.Time
	onChange func()
	mu       sync.Mutex
	saveMu   sync.Mutex
	tasks    map[string]*entry
	paused   map[string]bool
	runs     map[string]storedRun
	loaded   bool
}

func New(st *store.Store, onChange func()) *Service {
	return &Service{st: st, now: time.Now, onChange: onChange, tasks: map[string]*entry{}, paused: map[string]bool{}, runs: map[string]storedRun{}}
}

func (s *Service) changed() {
	if s.onChange != nil {
		s.onChange()
	}
}

func (s *Service) load(ctx context.Context) {
	if s.loaded || s.st == nil {
		return
	}
	if _, err := store.LoadJSON(ctx, s.st.Q, runsKey, &s.runs); err != nil {
		slog.Warn("system task runs", "err", err)
		if !errors.Is(err, store.ErrDamaged) {
			return
		}
	}
	if s.runs == nil {
		s.runs = map[string]storedRun{}
	}
	var keys []string
	if _, err := store.LoadJSON(ctx, s.st.Q, settingsKey, &keys); err != nil {
		slog.Warn("system task settings", "err", err)
		if !errors.Is(err, store.ErrDamaged) {
			return
		}
	}
	for _, k := range keys {
		s.paused[k] = true
	}
	s.loaded = true
}

func (s *Service) startDelay(e *entry) time.Duration {
	t := e.task
	if t.Align != nil || t.First <= 0 || e.last == nil {
		return t.First
	}
	every := t.every()
	return max(t.First, min(e.last.Add(every).Sub(s.now()), every))
}

func (s *Service) saveRuns(ctx context.Context) {
	if s.st == nil {
		return
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	s.mu.Lock()
	raw, _ := json.Marshal(s.runs)
	s.mu.Unlock()
	if err := s.st.Q.SetSetting(context.WithoutCancel(ctx), db.SetSettingParams{Key: runsKey, Value: string(raw), UpdatedAt: store.Now()}); err != nil {
		slog.Warn("save system task runs", "err", err)
	}
}

func (s *Service) Loop(ctx context.Context, t Task) {
	e := &entry{task: t, wake: make(chan struct{}, 1), resched: make(chan struct{}, 1)}
	s.mu.Lock()
	s.load(ctx)
	if r, ok := s.runs[t.Key]; ok && !r.At.IsZero() {
		at := r.At
		e.last, e.dur, e.err = &at, time.Duration(r.Ms)*time.Millisecond, r.Err
	}
	s.tasks[t.Key] = e
	first := s.startDelay(e)
	s.mu.Unlock()
	timer := time.NewTimer(s.schedule(e, first))
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			s.exec(ctx, e, false)
		case <-e.wake:
			s.exec(ctx, e, true)
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		case <-e.resched:
			timer.Stop()
			timer.Reset(s.schedule(e, s.remaining(e)))
			continue
		}
		timer.Reset(s.schedule(e, t.after(s.now())))
	}
}

func (s *Service) remaining(e *entry) time.Duration {
	s.mu.Lock()
	last := e.last
	s.mu.Unlock()
	if last == nil {
		return e.task.First
	}
	if e.task.Align != nil {
		return e.task.Align(s.now())
	}
	return max(last.Add(e.task.every()).Sub(s.now()), time.Second)
}

func (s *Service) Reschedule(key string) {
	s.mu.Lock()
	e, ok := s.tasks[key]
	s.mu.Unlock()
	if !ok {
		return
	}
	select {
	case e.resched <- struct{}{}:
	default:
	}
}

func (s *Service) schedule(e *entry, d time.Duration) time.Duration {
	s.mu.Lock()
	next := s.now().Add(d)
	e.next = &next
	s.mu.Unlock()
	return d
}

func runTask(ctx context.Context, t Task, manual bool) (err error) {
	defer crash.Recover("loop:"+t.Key, func(r any) { err = fmt.Errorf("internal error: %v", r) })
	return t.Run(ctx, manual)
}

func (s *Service) exec(ctx context.Context, e *entry, manual bool) {
	s.mu.Lock()
	if !manual && s.paused[e.task.Key] {
		s.mu.Unlock()
		return
	}
	e.running = true
	if manual {
		e.queued = false
	}
	started := s.now()
	first, prevErr := e.last == nil, e.err
	s.mu.Unlock()
	announce := time.AfterFunc(time.Second, s.changed)
	err := runTask(ctx, e.task, manual)
	if err != nil && ctx.Err() == nil {
		slog.Error("system task", "task", e.task.Key, "err", err)
	}
	s.mu.Lock()
	e.running = false
	e.last = &started
	e.dur = s.now().Sub(started)
	e.err = ""
	if err != nil {
		e.err = err.Error()
	}
	quiet := !manual && !first && e.err == prevErr
	_, stored := s.runs[e.task.Key]
	keep := e.task.every() >= keepRunsFrom
	if keep {
		s.runs[e.task.Key] = storedRun{At: started, Ms: e.dur.Milliseconds(), Err: e.err}
	} else {
		delete(s.runs, e.task.Key)
	}
	s.mu.Unlock()
	if keep || stored {
		s.saveRuns(ctx)
	}
	if announce.Stop() && quiet {
		return
	}
	s.changed()
}

func (s *Service) List(ctx context.Context) []SystemTask {
	s.mu.Lock()
	s.load(ctx)
	out := make([]SystemTask, 0, len(s.tasks))
	work := make([]func(context.Context) *time.Time, 0, len(s.tasks))
	for _, e := range s.tasks {
		v, w := s.view(e)
		out, work = append(out, v), append(work, w)
	}
	s.mu.Unlock()
	for i, w := range work {
		if w != nil {
			out[i].WorkAt = w(ctx)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

func (s *Service) view(e *entry) (SystemTask, func(context.Context) *time.Time) {
	v := SystemTask{
		Key: e.task.Key, EverySeconds: int64(e.task.every() / time.Second), Pausable: e.task.Pausable,
		Paused: s.paused[e.task.Key], Running: e.running, Queued: e.queued, LastRun: e.last, LastError: e.err,
	}
	if e.last != nil {
		v.LastDuration = e.dur.Milliseconds()
	}
	if !v.Paused && !e.running {
		v.NextRun = e.next
	}
	if v.Paused {
		return v, nil
	}
	return v, e.task.WorkAt
}

func (s *Service) Installs(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.tasks[key]
	return ok && e.task.Installs
}

func (s *Service) RunNowInstalls(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.tasks[key]
	return ok && e.task.RunNowInstalls
}

func (s *Service) Paused(ctx context.Context, key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load(ctx)
	return s.paused[key]
}

func (s *Service) SetPaused(ctx context.Context, key string, paused bool) (SystemTask, error) {
	v, work, err := s.setPaused(ctx, key, paused)
	if err == nil && work != nil {
		v.WorkAt = work(ctx)
	}
	return v, err
}

func (s *Service) setPaused(ctx context.Context, key string, paused bool) (SystemTask, func(context.Context) *time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load(ctx)
	e, ok := s.tasks[key]
	if !ok {
		return SystemTask{}, nil, ErrNotFound
	}
	if paused && !e.task.Pausable {
		return SystemTask{}, nil, ErrNotPausable
	}
	keys := make([]string, 0, len(s.paused)+1)
	for k, v := range s.paused {
		if v && k != key {
			keys = append(keys, k)
		}
	}
	if paused {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	if err := store.SaveJSON(ctx, s.st.Q, settingsKey, keys); err != nil {
		return SystemTask{}, nil, err
	}
	if paused {
		s.paused[key] = true
	} else {
		delete(s.paused, key)
	}
	v, work := s.view(e)
	return v, work, nil
}

func (s *Service) RunNow(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.tasks[key]
	switch {
	case !ok:
		return ErrNotFound
	case e.running:
		return ErrRunning
	}
	select {
	case e.wake <- struct{}{}:
		e.queued = true
		return nil
	default:
		return ErrRunning
	}
}
