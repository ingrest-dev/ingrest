package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/crash"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type Status string

const (
	StatusQueued    Status = "queued"
	StatusRunning   Status = "running"
	StatusSucceeded Status = "succeeded"
	StatusFailed    Status = "failed"
	StatusCanceled  Status = "canceled"

	TopicJobs   = "jobs"
	maxLineSize = 8 << 10
)

var (
	ErrUnknownKind = errors.New("unknown job kind")
	ErrNotFound    = errors.New("job not found")
	ErrFinished    = errors.New("job already finished")
)

type Handler func(ctx context.Context, run *Run) (any, error)

type Kind struct {
	Name      string
	Resumable bool
	Protected bool
	Handler   Handler
	Canceled  func(ctx context.Context, j *Job)
}

type Spec struct {
	Kind    string
	NodeID  string
	Target  string
	LockKey string
	Params  any
	Actor   string
}

type Job struct {
	ID         string          `json:"id"`
	NodeID     string          `json:"node_id"`
	Kind       string          `json:"kind"`
	Target     string          `json:"target"`
	Status     Status          `json:"status"`
	Params     json.RawMessage `json:"-"`
	Result     json.RawMessage `json:"-"`
	Error      string          `json:"error,omitempty"`
	Progress   int             `json:"progress"`
	Actor      string          `json:"actor"`
	CreatedAt  time.Time       `json:"created_at"`
	StartedAt  *time.Time      `json:"started_at,omitempty"`
	FinishedAt *time.Time      `json:"finished_at,omitempty"`
}

func (j *Job) Done() bool {
	return j.Status == StatusSucceeded || j.Status == StatusFailed || j.Status == StatusCanceled
}

type LogLine struct {
	Seq  int64     `json:"seq"`
	At   time.Time `json:"at"`
	Line string    `json:"line"`
}

const holdPoll = 200 * time.Millisecond

type Runner struct {
	st      *store.Store
	broker  *events.Broker
	mu      sync.Mutex
	kinds   map[string]Kind
	locks   map[string]bool
	ending  map[string]bool
	cancels map[string]context.CancelFunc
	started map[string]time.Time
	running int
	limit   int
	wake    chan struct{}
	wg      sync.WaitGroup
	gate    string
	epoch   uint64
	ended   map[string]uint64
}

func NewRunner(st *store.Store, broker *events.Broker, concurrency int) *Runner {
	return &Runner{
		st:      st,
		broker:  broker,
		kinds:   map[string]Kind{},
		locks:   map[string]bool{},
		ending:  map[string]bool{},
		cancels: map[string]context.CancelFunc{},
		started: map[string]time.Time{},
		ended:   map[string]uint64{},
		limit:   concurrency,
		wake:    make(chan struct{}, 1),
	}
}

func (r *Runner) Register(k Kind) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.kinds[k.Name] = k
}

func (r *Runner) KindNames() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Sorted(maps.Keys(r.kinds))
}

func Topic(id string) string { return "job:" + id }

func (r *Runner) Accept(ctx context.Context, spec Spec) (*api.Accepted, error) {
	j, err := r.Submit(ctx, spec)
	if err != nil {
		return nil, err
	}
	audit.Detail(ctx, "job", j.ID)
	return api.NewAccepted(j.ID, string(j.Status)), nil
}

func (r *Runner) Submit(ctx context.Context, spec Spec) (*Job, error) {
	r.mu.Lock()
	_, ok := r.kinds[spec.Kind]
	r.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnknownKind, spec.Kind)
	}
	if spec.NodeID == "" {
		spec.NodeID = store.LocalNode
	}
	if spec.LockKey == "" {
		spec.LockKey = spec.Kind + ":" + spec.Target
	}
	params, err := json.Marshal(spec.Params)
	if err != nil {
		return nil, err
	}
	id := uuid.Must(uuid.NewV7()).String()
	created := store.Now()
	err = r.st.Q.CreateJob(ctx, db.CreateJobParams{
		ID: id, NodeID: spec.NodeID, Kind: spec.Kind, Target: spec.Target, LockKey: spec.LockKey,
		Status: string(StatusQueued), Params: string(params), Actor: spec.Actor, CreatedAt: created,
	})
	if err != nil {
		return nil, err
	}
	j, err := r.Get(ctx, id)
	if err != nil {
		slog.Warn("read created job", "job", id, "err", err)
		j = &Job{ID: id, NodeID: spec.NodeID, Kind: spec.Kind, Target: spec.Target, Status: StatusQueued, Params: params, Actor: spec.Actor, CreatedAt: created}
	}
	r.publishStatus(j)
	r.poke()
	return j, nil
}

func (r *Runner) Get(ctx context.Context, id string) (*Job, error) {
	row, err := r.st.Q.GetJob(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return fromRow(row), nil
}

type ListFilter struct {
	Before string
	Kind   string
	Target string
	Status string
	Limit  int
}

func (r *Runner) List(ctx context.Context, f ListFilter) ([]*Job, error) {
	if f.Before == "" {
		f.Before = "~"
	}
	rows, err := r.st.Q.ListJobs(ctx, db.ListJobsParams{
		Before: f.Before, Kind: f.Kind, Target: f.Target, Status: f.Status, MaxRows: int64(f.Limit),
	})
	if err != nil {
		return nil, err
	}
	out := make([]*Job, 0, len(rows))
	for _, row := range rows {
		out = append(out, fromRow(row))
	}
	return out, nil
}

func (r *Runner) Logs(ctx context.Context, id string, after int64, limit int) ([]LogLine, error) {
	rows, err := r.st.Q.ListJobLogs(ctx, db.ListJobLogsParams{JobID: id, Seq: after, Limit: int64(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]LogLine, 0, len(rows))
	for _, row := range rows {
		out = append(out, LogLine{Seq: row.Seq, At: row.CreatedAt, Line: row.Line})
	}
	return out, nil
}

func (r *Runner) Protected(ctx context.Context, id string) (bool, error) {
	j, err := r.Get(ctx, id)
	if err != nil {
		return false, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.kinds[j.Kind].Protected, nil
}

func (r *Runner) Cancel(ctx context.Context, id string) error {
	j, err := r.Get(ctx, id)
	if err != nil {
		return err
	}
	if j.Done() {
		return ErrFinished
	}
	const msg = "canceled before start"
	now := store.Now()
	r.mu.Lock()
	cancel, running := r.cancels[id]
	var n int64
	if !running {
		n, err = r.st.Q.CancelQueuedJob(ctx, db.CancelQueuedJobParams{Error: msg, FinishedAt: store.NullTime(now), ID: id})
		if err == nil && n > 0 {
			r.ended[id] = r.epoch
		}
	}
	k := r.kinds[j.Kind]
	r.mu.Unlock()
	if running {
		cancel()
		return nil
	}
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrFinished
	}
	j.Status, j.Error, j.FinishedAt = StatusCanceled, msg, &now
	r.publishStatus(j)
	if k.Canceled != nil {
		k.Canceled(ctx, j)
	}
	return nil
}

func (r *Runner) Start(ctx context.Context) error {
	if err := r.recoverInterrupted(ctx); err != nil {
		return err
	}
	r.wg.Go(func() { r.loop(ctx) })
	return nil
}

type panelKey struct{}

func WithPanelStop(panel context.Context) context.Context {
	return context.WithValue(panel, panelKey{}, panel.Done())
}

func PanelStopping(ctx context.Context) bool {
	panel, ok := ctx.Value(panelKey{}).(<-chan struct{})
	if !ok {
		return false
	}
	select {
	case <-panel:
		return true
	default:
		return false
	}
}

func Outlive(ctx context.Context, limit, stopping time.Duration) (context.Context, context.CancelFunc) {
	panel, ok := ctx.Value(panelKey{}).(<-chan struct{})
	if !ok {
		panel = ctx.Done()
	}
	out, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
	go func() {
		select {
		case <-out.Done():
			return
		case <-panel:
		}
		select {
		case <-out.Done():
		case <-time.After(stopping):
			cancel()
		}
	}()
	return out, cancel
}

func (r *Runner) Wait() { r.wg.Wait() }

func (r *Runner) TryHold(key string) (func(), bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.locks[key] {
		return nil, false
	}
	r.locks[key] = true
	var once sync.Once
	return func() {
		once.Do(func() {
			r.mu.Lock()
			delete(r.locks, key)
			r.mu.Unlock()
			r.poke()
		})
	}, true
}

func (r *Runner) Hold(ctx context.Context, key string) (func(), error) {
	t := time.NewTicker(holdPoll)
	defer t.Stop()
	for {
		if release, ok := r.TryHold(key); ok {
			return release, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-t.C:
		}
	}
}

func (r *Runner) Active(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.cancels[id]
	return ok
}

func (r *Runner) Running(except string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := len(r.cancels)
	if _, ok := r.cancels[except]; ok {
		n--
	}
	return n
}

func (r *Runner) RunningSince(except string, since time.Time) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for id, at := range r.started {
		if id != except && at.After(since) {
			n++
		}
	}
	return n
}

type OthersWait struct {
	Wait, Poll, Stuck time.Duration
	Before, Refused   string
}

func (r *Runner) WaitOthers(ctx context.Context, run *Run, w OthersWait) error {
	n, gated := r.others(run.ID())
	if gated {
		return ErrGated
	}
	if n == 0 {
		return nil
	}
	run.Logf("waiting for %d running jobs to finish %s", n, w.Before)
	return run.Parked(func() error {
		deadline := time.Now().Add(w.Wait)
		t := time.NewTicker(w.Poll)
		defer t.Stop()
		for {
			n, gated := r.others(run.ID())
			if gated {
				return ErrGated
			}
			if n == 0 {
				return nil
			}
			if time.Now().After(deadline) {
				if r.RunningSince(run.ID(), time.Now().Add(-w.Stuck)) == 0 {
					run.Logf("%d jobs have run for over %s and count as stuck; not waiting for them", n, w.Stuck)
					return nil
				}
				return fmt.Errorf("%d jobs still running after %s; %s", n, w.Wait, w.Refused)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-t.C:
			}
		}
	})
}

func (r *Runner) others(id string) (int, bool) {
	r.mu.Lock()
	gated := r.gate != "" && r.gate != id
	r.mu.Unlock()
	return r.Running(id), gated
}

var ErrGated = errors.New("another job is waiting for every other job to finish")

func (run *Run) Exclusive(ctx context.Context, w OthersWait) (func(), error) {
	r := run.runner
	r.mu.Lock()
	if r.gate != "" && r.gate != run.ID() {
		r.mu.Unlock()
		return nil, ErrGated
	}
	r.gate = run.ID()
	r.mu.Unlock()
	release := sync.OnceFunc(func() {
		r.mu.Lock()
		if r.gate == run.ID() {
			r.gate = ""
		}
		r.mu.Unlock()
		r.poke()
	})
	if err := r.WaitOthers(ctx, run, w); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

func (r *Runner) Held(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.locks[key] && !r.ending[key]
}

func (run *Run) Parked(wait func() error) error {
	r := run.runner
	r.mu.Lock()
	r.running--
	r.mu.Unlock()
	r.poke()
	defer func() {
		r.mu.Lock()
		r.running++
		r.mu.Unlock()
	}()
	return wait()
}

func (r *Runner) recoverInterrupted(ctx context.Context) error {
	rows, err := r.st.Q.ListJobsByStatus(ctx, string(StatusRunning))
	if err != nil {
		return err
	}
	for _, row := range rows {
		j := fromRow(row)
		r.mu.Lock()
		k, ok := r.kinds[j.Kind]
		r.mu.Unlock()
		if ok && k.Resumable {
			if err := r.st.Q.RequeueJob(ctx, j.ID); err != nil {
				return err
			}
			continue
		}
		if err := r.finish(ctx, j, StatusFailed, nil, "interrupted by panel restart"); err != nil {
			return err
		}
	}
	return nil
}

func (r *Runner) poke() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *Runner) loop(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		r.schedule(ctx)
		select {
		case <-ctx.Done():
			return
		case <-r.wake:
		case <-t.C:
		}
	}
}

func (r *Runner) schedule(ctx context.Context) {
	rows, err := r.queued(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("list queued jobs", "err", err)
		}
		return
	}
	r.dispatch(ctx, rows)
}

func (r *Runner) queued(ctx context.Context) ([]db.Job, error) {
	r.mu.Lock()
	epoch := r.epoch
	r.epoch++
	for id, e := range r.ended {
		if e <= epoch {
			delete(r.ended, id)
		}
	}
	r.mu.Unlock()
	return r.st.Q.ListJobsByStatus(ctx, string(StatusQueued))
}

func (r *Runner) dispatch(ctx context.Context, rows []db.Job) {
	for _, row := range rows {
		r.mu.Lock()
		if r.running >= r.limit || r.gate != "" {
			r.mu.Unlock()
			return
		}
		k, ok := r.kinds[row.Kind]
		if _, ended := r.ended[row.ID]; !ok || ended || r.locks[row.LockKey] {
			r.mu.Unlock()
			continue
		}
		r.locks[row.LockKey] = true
		r.running++
		jctx, cancel := context.WithCancel(WithPanelStop(ctx))
		r.cancels[row.ID] = cancel
		r.started[row.ID] = time.Now()
		r.mu.Unlock()
		r.wg.Add(1)
		go r.execute(jctx, cancel, k, fromRow(row), row.LockKey)
	}
}

func (r *Runner) execute(ctx context.Context, cancel context.CancelFunc, k Kind, j *Job, lockKey string) {
	defer r.wg.Done()
	defer func() {
		cancel()
		r.mu.Lock()
		r.ended[j.ID] = r.epoch
		delete(r.locks, lockKey)
		delete(r.ending, lockKey)
		delete(r.cancels, j.ID)
		delete(r.started, j.ID)
		if r.gate == j.ID {
			r.gate = ""
		}
		r.running--
		r.mu.Unlock()
		r.poke()
	}()
	now := store.Now()
	n, err := r.st.Q.StartJob(context.WithoutCancel(ctx), db.StartJobParams{StartedAt: store.NullTime(now), ID: j.ID})
	if err != nil || n == 0 {
		return
	}
	j.Status, j.StartedAt = StatusRunning, &now
	r.publishStatus(j)
	seq, _ := r.st.Q.MaxJobLogSeq(context.WithoutCancel(ctx), j.ID)
	run := &Run{runner: r, job: j, seq: seq}
	result, err := r.safeRun(ctx, k.Handler, run)
	r.mu.Lock()
	r.ending[lockKey] = true
	r.mu.Unlock()
	bg := context.WithoutCancel(ctx)
	switch {
	case err == nil:
		_ = r.finish(bg, j, StatusSucceeded, result, "")
	case errors.Is(ctx.Err(), context.Canceled):
		if !errors.Is(err, context.Canceled) {
			run.Logf("error: %v", err)
		}
		_ = r.finish(bg, j, StatusCanceled, result, "canceled")
	default:
		run.Logf("error: %v", err)
		_ = r.finish(bg, j, StatusFailed, result, err.Error())
	}
}

func (r *Runner) safeRun(ctx context.Context, h Handler, run *Run) (res any, err error) {
	defer func() {
		if p := recover(); p != nil {
			crash.Report("job:"+run.job.Kind, p, debug.Stack())
			err = fmt.Errorf("internal error: %v", p)
		}
	}()
	return h(ctx, run)
}

func (r *Runner) finish(ctx context.Context, j *Job, status Status, result any, msg string) error {
	data := []byte("{}")
	if result != nil {
		if b, err := json.Marshal(result); err == nil {
			data = b
		}
	}
	progress := j.Progress
	if status == StatusSucceeded {
		progress = 100
	}
	now := store.Now()
	err := r.st.Q.FinishJob(ctx, db.FinishJobParams{
		Status: string(status), Result: string(data), Error: msg, Progress: int64(progress), FinishedAt: store.NullTime(now), ID: j.ID,
	})
	if err != nil {
		slog.Error("finish job", "job", j.ID, "err", err)
		return err
	}
	j.Status, j.Result, j.Error, j.Progress, j.FinishedAt = status, data, msg, progress, &now
	r.publishStatus(j)
	return nil
}

func (r *Runner) publishStatus(j *Job) {
	c := *j
	r.broker.Publish(TopicJobs, "status", &c)
	r.broker.Publish(Topic(j.ID), "status", &c)
}

type Run struct {
	runner *Runner
	job    *Job
	mu     sync.Mutex
	seq    int64
}

func (run *Run) ID() string { return run.job.ID }

func (run *Run) Target() string { return run.job.Target }

func (run *Run) Actor() string { return run.job.Actor }

func (run *Run) Params(v any) error { return json.Unmarshal(run.job.Params, v) }

func (run *Run) Logf(format string, args ...any) { run.Log(fmt.Sprintf(format, args...)) }

func (run *Run) Log(text string) {
	for _, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		if len(line) > maxLineSize {
			line = line[:maxLineSize]
		}
		run.mu.Lock()
		run.seq++
		seq := run.seq
		run.mu.Unlock()
		now := store.Now()
		err := run.runner.st.Q.AppendJobLog(context.Background(), db.AppendJobLogParams{JobID: run.job.ID, Seq: seq, CreatedAt: now, Line: line})
		if err != nil {
			slog.Error("append job log", "job", run.job.ID, "err", err)
		}
		run.runner.broker.Publish(Topic(run.job.ID), "log", LogLine{Seq: seq, At: now, Line: line})
	}
}

func (run *Run) Write(p []byte) (int, error) {
	run.Log(string(p))
	return len(p), nil
}

func (run *Run) Progress(pct int) {
	pct = max(0, min(100, pct))
	run.job.Progress = pct
	if err := run.runner.st.Q.SetJobProgress(context.Background(), db.SetJobProgressParams{Progress: int64(pct), ID: run.job.ID}); err != nil {
		slog.Error("set job progress", "job", run.job.ID, "err", err)
	}
	run.runner.publishStatus(run.job)
}

func fromRow(row db.Job) *Job {
	j := &Job{
		ID: row.ID, NodeID: row.NodeID, Kind: row.Kind, Target: row.Target, Status: Status(row.Status),
		Params: json.RawMessage(row.Params), Result: json.RawMessage(row.Result), Error: row.Error,
		Progress: int(row.Progress), Actor: row.Actor, CreatedAt: row.CreatedAt,
	}
	if row.StartedAt.Valid {
		j.StartedAt = &row.StartedAt.Time
	}
	if row.FinishedAt.Valid {
		j.FinishedAt = &row.FinishedAt.Time
	}
	return j
}
