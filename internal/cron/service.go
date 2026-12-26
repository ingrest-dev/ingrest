package cron

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/envvars"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

type Exec interface {
	RunCommand(ctx context.Context, runtime, id, user string, cmd, env []string, out io.Writer) (int, error)
}

type Backups interface {
	SetName(ctx context.Context, id string) (string, error)
	RunAndWait(ctx context.Context, setID, actor string, out io.Writer) error
	ScheduleHeld(ctx context.Context) string
}

type Deps struct {
	Store      *store.Store
	Box        *secrets.Box
	Containers Exec
	Backups    Backups
	Cleanup    func(ctx context.Context, tasks []string, out io.Writer) error
	Reboot     func(ctx context.Context, run RebootRun, out io.Writer) (func(ok bool), error)
	AIReport   AIReport
	Edited     func()
	OnChange   func(op, target string)
}

type AIReport interface {
	Check(ctx context.Context, sp CronSpec) error
	Run(ctx context.Context, sp CronSpec, out io.Writer) error
}

type RebootRun struct {
	RunID    string
	JobID    string
	Required bool
	Lead     int
}

type active struct {
	ctx      context.Context
	started  time.Time
	jobID    string
	name     string
	cancel   context.CancelFunc
	out      *textx.TailWriter
	secrets  []string
	canceled bool
	finished bool
}

type Service struct {
	deps   Deps
	now    func() time.Time
	mu     sync.Mutex
	runs   map[string]*active
	base   context.Context
	wake   chan struct{}
	wg     sync.WaitGroup
	editMu sync.Mutex
}

func NewService(deps Deps) *Service {
	return &Service{deps: deps, now: time.Now, runs: map[string]*active{}, base: context.Background(), wake: make(chan struct{}, 1)}
}

func (s *Service) changed(op, target string) {
	if s.deps.OnChange != nil {
		s.deps.OnChange(op, target)
	}
}

func (s *Service) edited() {
	if s.deps.Edited != nil {
		s.deps.Edited()
	}
}

func (s *Service) RebootScheduled(ctx context.Context) bool {
	rows, err := s.deps.Store.Q.ListCronJobs(ctx, store.LocalNode)
	if err != nil {
		return false
	}
	for _, r := range rows {
		if sp, err := spec(r); err == nil && sp.Kind == "reboot" && r.Enabled == 1 {
			return true
		}
	}
	return false
}

func (s *Service) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) row(ctx context.Context, id string) (db.CronJob, error) {
	r, err := s.deps.Store.Q.GetCronJob(ctx, id)
	return store.LocalRow(r, r.NodeID, err, ErrNotFound)
}

func spec(r db.CronJob) (CronSpec, error) {
	var sp CronSpec
	err := json.Unmarshal([]byte(r.Spec), &sp)
	return sp, err
}

func (s *Service) env(r db.CronJob) ([]envvars.Entry, error) {
	return secrets.OpenList[envvars.Entry](s.deps.Box, r.Env, "cron-env:"+r.ID)
}

func (s *Service) sealEnv(id string, env []envvars.Entry) ([]byte, error) {
	return secrets.SealList(s.deps.Box, env, "cron-env:"+id)
}

func (s *Service) runningCount(jobID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, a := range s.runs {
		if a.jobID == jobID {
			n++
		}
	}
	return n
}

func (s *Service) view(ctx context.Context, r db.CronJob) (*CronJob, error) {
	sp, err := spec(r)
	if err != nil {
		return nil, err
	}
	env, err := s.env(r)
	if err != nil {
		return nil, err
	}
	j := &CronJob{ID: r.ID, Name: r.Name, Enabled: r.Enabled == 1, Spec: sp, Env: envvars.Items(env), Recent: []string{}, Running: s.runningCount(r.ID), CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
	if j.Enabled {
		if sched, err := parseSchedule(sp.Schedule); err == nil {
			if n := sched.Next(s.now()); !n.IsZero() {
				j.NextRun = &n
			}
		}
	}
	rows, err := s.deps.Store.Q.ListCronRuns(ctx, db.ListCronRunsParams{JobID: r.ID, Limit: 11})
	if err != nil {
		return nil, err
	}
	if len(rows) > 0 {
		j.LastRun = runView(rows[0])
	}
	for _, row := range rows {
		if row.Status != "running" && len(j.Recent) < 10 {
			j.Recent = append(j.Recent, row.Status)
		}
	}
	slices.Reverse(j.Recent)
	return j, nil
}

func runView(r db.ListCronRunsRow) *CronRun {
	v := &CronRun{ID: r.ID, JobID: r.JobID, Trigger: r.Trigger, Actor: r.Actor, Status: r.Status, StartedAt: r.StartedAt, Error: r.Error}
	if r.ScheduledAt.Valid {
		t := r.ScheduledAt.Time
		v.ScheduledAt = &t
	}
	if r.FinishedAt.Valid {
		t := r.FinishedAt.Time
		v.FinishedAt = &t
		v.Duration = float64(r.DurationMs) / 1000
	} else {
		v.Duration = time.Since(r.StartedAt).Seconds()
	}
	if r.ExitCode.Valid {
		c := int(r.ExitCode.Int64)
		v.ExitCode = &c
	}
	return v
}

func (s *Service) List(ctx context.Context) ([]CronJob, error) {
	rows, err := s.deps.Store.Q.ListCronJobs(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	out := make([]CronJob, 0, len(rows))
	for _, r := range rows {
		j, err := s.view(ctx, r)
		if err != nil {
			return nil, err
		}
		out = append(out, *j)
	}
	return out, nil
}

func (s *Service) Get(ctx context.Context, id string) (*CronJob, error) {
	r, err := s.row(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.view(ctx, r)
}

func unique(err error) error {
	if store.IsUniqueViolation(err) {
		return ErrNameTaken
	}
	return err
}

func (s *Service) check(ctx context.Context, id string, sp CronSpec) error {
	if sp.Kind == "reboot" {
		if s.deps.Reboot == nil {
			return invalid("spec.kind", "reboots are not available")
		}
		rows, err := s.deps.Store.Q.ListCronJobs(ctx, store.LocalNode)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if other, err := spec(r); err == nil && other.Kind == "reboot" && r.ID != id {
				return ErrReboot
			}
		}
		return nil
	}
	if sp.Kind == "ai" {
		if s.deps.AIReport == nil {
			return invalid("spec.kind", "AI reports are not available")
		}
		return s.deps.AIReport.Check(ctx, sp)
	}
	if sp.Kind != "backup" {
		return nil
	}
	if s.deps.Backups == nil {
		return invalid("spec.kind", "backups are not available")
	}
	if _, err := s.deps.Backups.SetName(ctx, sp.BackupSet); err != nil {
		return invalid("spec.backup_set", "no such backup set")
	}
	return nil
}

func (s *Service) Create(ctx context.Context, in CronInput) (*CronJob, error) {
	s.editMu.Lock()
	defer s.editMu.Unlock()
	if err := normalize(&in); err != nil {
		return nil, err
	}
	if err := s.check(ctx, "", in.Spec); err != nil {
		return nil, err
	}
	env, err := envvars.Merge(nil, in.Env, invalid)
	if err != nil {
		return nil, err
	}
	id := uuid.Must(uuid.NewV7()).String()
	sealed, err := s.sealEnv(id, env)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(in.Spec)
	if err != nil {
		return nil, err
	}
	now := store.Now()
	enabled := int64(1)
	if in.Enabled != nil && !*in.Enabled {
		enabled = 0
	}
	if err := unique(s.deps.Store.Q.InsertCronJob(ctx, db.InsertCronJobParams{ID: id, NodeID: store.LocalNode, Name: in.Name, Spec: string(raw), Env: sealed, Enabled: enabled, CreatedAt: now, UpdatedAt: now})); err != nil {
		return nil, err
	}
	s.poke()
	s.edited()
	return s.Get(ctx, id)
}

func (s *Service) Update(ctx context.Context, id string, in CronInput) (*CronJob, error) {
	s.editMu.Lock()
	defer s.editMu.Unlock()
	r, err := s.row(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := normalize(&in); err != nil {
		return nil, err
	}
	if err := s.check(ctx, id, in.Spec); err != nil {
		return nil, err
	}
	old, err := s.env(r)
	if err != nil {
		return nil, err
	}
	env, err := envvars.Merge(old, in.Env, invalid)
	if err != nil {
		return nil, err
	}
	sealed, err := s.sealEnv(id, env)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(in.Spec)
	if err != nil {
		return nil, err
	}
	enabled := r.Enabled
	if in.Enabled != nil {
		enabled = boolInt(*in.Enabled)
	}
	if err := unique(s.deps.Store.Q.UpdateCronJob(ctx, db.UpdateCronJobParams{Name: in.Name, Spec: string(raw), Env: sealed, Enabled: enabled, UpdatedAt: store.Now(), ID: id})); err != nil {
		return nil, err
	}
	s.poke()
	s.edited()
	return s.Get(ctx, id)
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func (s *Service) SetEnabled(ctx context.Context, id string, enabled bool) (*CronJob, error) {
	if _, err := s.row(ctx, id); err != nil {
		return nil, err
	}
	if err := s.deps.Store.Q.SetCronJobEnabled(ctx, db.SetCronJobEnabledParams{Enabled: boolInt(enabled), UpdatedAt: store.Now(), ID: id}); err != nil {
		return nil, err
	}
	s.poke()
	s.edited()
	return s.Get(ctx, id)
}

func (s *Service) Delete(ctx context.Context, id string) (string, error) {
	r, err := s.row(ctx, id)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	for _, a := range s.runs {
		if a.jobID == id {
			a.canceled = true
			a.cancel()
		}
	}
	s.mu.Unlock()
	if err := s.deps.Store.Q.DeleteCronJob(ctx, id); err != nil {
		return "", err
	}
	s.poke()
	s.edited()
	return r.Name, nil
}

func (s *Service) Runs(ctx context.Context, jobID string, limit int) ([]CronRun, error) {
	if _, err := s.row(ctx, jobID); err != nil {
		return nil, err
	}
	rows, err := s.deps.Store.Q.ListCronRuns(ctx, db.ListCronRunsParams{JobID: jobID, Limit: int64(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]CronRun, 0, len(rows))
	for _, r := range rows {
		out = append(out, *runView(r))
	}
	return out, nil
}

func (s *Service) RunDetail(ctx context.Context, id string) (*CronRun, string, error) {
	r, err := s.deps.Store.Q.GetCronRun(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", ErrNotFound
	}
	if err != nil {
		return nil, "", err
	}
	j, err := s.row(ctx, r.JobID)
	if err != nil {
		return nil, "", err
	}
	v := runView(db.ListCronRunsRow{ID: r.ID, JobID: r.JobID, Trigger: r.Trigger, Actor: r.Actor, Status: r.Status, ScheduledAt: r.ScheduledAt, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt, DurationMs: r.DurationMs, ExitCode: r.ExitCode, Error: r.Error})
	out := r.Output
	s.mu.Lock()
	if a := s.runs[id]; a != nil && r.Status == "running" {
		out = textx.Hide(a.out.String(), a.secrets...)
	}
	s.mu.Unlock()
	v.Output = &out
	return v, j.Name, nil
}

func (s *Service) Cancel(ctx context.Context, id string) (string, error) {
	_, name, err := s.RunDetail(ctx, id)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.runs[id]
	if a == nil || a.finished {
		return "", ErrFinished
	}
	a.canceled = true
	a.cancel()
	return name, nil
}

func (s *Service) Trigger(ctx context.Context, id, actor string) (string, string, error) {
	r, err := s.row(ctx, id)
	if err != nil {
		return "", "", err
	}
	runID, err := s.start(ctx, r, "manual", actor, nil)
	return runID, r.Name, err
}

func (s *Service) start(ctx context.Context, r db.CronJob, trigger, actor string, scheduled *time.Time) (string, error) {
	sp, err := spec(r)
	if err != nil {
		return "", err
	}
	env, err := s.env(r)
	if err != nil {
		return "", err
	}
	runID := uuid.Must(uuid.NewV7()).String()
	now := time.Now().UTC()
	sched := sql.NullTime{}
	if scheduled != nil {
		sched = sql.NullTime{Time: scheduled.UTC(), Valid: true}
	}
	if why := s.held(ctx, sp, trigger); why != "" {
		err := s.deps.Store.Q.InsertFinishedCronRun(ctx, db.InsertFinishedCronRunParams{ID: runID, JobID: r.ID, Trigger: trigger, Actor: actor, Status: "skipped", ScheduledAt: sched, StartedAt: now, FinishedAt: sql.NullTime{Time: now, Valid: true}, Error: why})
		s.changed("skipCronRun", r.Name)
		return runID, err
	}
	s.mu.Lock()
	busy := false
	for _, a := range s.runs {
		busy = busy || a.jobID == r.ID
	}
	if busy && sp.Overlap != "parallel" {
		s.mu.Unlock()
		if trigger == "manual" {
			return "", ErrRunning
		}
		err := s.deps.Store.Q.InsertFinishedCronRun(ctx, db.InsertFinishedCronRunParams{ID: runID, JobID: r.ID, Trigger: trigger, Actor: actor, Status: "skipped", ScheduledAt: sched, StartedAt: now, FinishedAt: sql.NullTime{Time: now, Valid: true}, Error: "the previous run was still active"})
		s.changed("skipCronRun", r.Name)
		return runID, err
	}
	if err := s.deps.Store.Q.InsertCronRun(ctx, db.InsertCronRunParams{ID: runID, JobID: r.ID, Trigger: trigger, Actor: actor, Status: "running", ScheduledAt: sched, StartedAt: now}); err != nil {
		s.mu.Unlock()
		return "", err
	}
	rctx, cancel := context.WithTimeout(s.base, time.Duration(sp.Timeout)*time.Second)
	a := &active{ctx: rctx, started: time.Now(), jobID: r.ID, name: r.Name, cancel: cancel, out: &textx.TailWriter{Max: tailSize}}
	for _, e := range env {
		if e.Secret && len(e.Value) >= 3 {
			a.secrets = append(a.secrets, e.Value)
		}
	}
	s.runs[runID] = a
	s.wg.Add(1)
	s.mu.Unlock()
	s.changed("startCronRun", r.Name)
	go s.execute(runID, r, sp, env, a)
	return runID, nil
}

func (s *Service) held(ctx context.Context, sp CronSpec, trigger string) string {
	if sp.Kind != "backup" || trigger == "manual" || s.deps.Backups == nil {
		return ""
	}
	return s.deps.Backups.ScheduleHeld(ctx)
}

func (s *Service) execute(runID string, r db.CronJob, sp CronSpec, env []envvars.Entry, a *active) {
	ctx := a.ctx
	defer s.wg.Done()
	defer a.cancel()
	var after func(ok bool)
	var code int
	var err error
	if sp.Kind == "reboot" {
		code = 0
		if s.deps.Reboot == nil {
			err = errors.New("reboots are not available")
		} else {
			after, err = s.deps.Reboot(ctx, RebootRun{RunID: runID, JobID: r.ID, Required: sp.Required, Lead: sp.Lead}, a.out)
		}
	} else {
		code, err = s.dispatch(ctx, sp, env, a.out)
	}
	status, msg := "succeeded", ""
	s.mu.Lock()
	canceled := a.canceled
	a.finished = true
	s.mu.Unlock()
	interrupted := ctx.Err()
	if err == nil && code == 0 && sp.Kind != "reboot" {
		interrupted = nil
	}
	switch {
	case canceled:
		status, msg = "canceled", "canceled"
	case errors.Is(interrupted, context.DeadlineExceeded):
		status, msg = "timeout", "timed out after "+(time.Duration(sp.Timeout)*time.Second).String()
	case interrupted != nil:
		status, msg = "failed", "interrupted by a panel shutdown"
	case err != nil:
		status, msg = "failed", err.Error()
	case code != 0:
		status, msg = "failed", "exit status "+itoa(code)
	}
	exit := sql.NullInt64{}
	if sp.Kind != "http" && sp.Kind != "reboot" && code >= 0 && !canceled && interrupted == nil && (err == nil || code != 0) {
		exit = sql.NullInt64{Int64: int64(code), Valid: true}
	}
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	store.LogErr("finish cron run", s.deps.Store.Q.FinishCronRun(fctx, db.FinishCronRunParams{Status: status, FinishedAt: sql.NullTime{Time: time.Now().UTC(), Valid: true}, DurationMs: time.Since(a.started).Milliseconds(), ExitCode: exit, Output: textx.Hide(a.out.String(), a.secrets...), Error: textx.Hide(msg, a.secrets...), ID: runID}))
	_ = s.deps.Store.Q.PruneCronRuns(fctx, db.PruneCronRunsParams{JobID: r.ID, Keep: keepRuns})
	s.mu.Lock()
	delete(s.runs, runID)
	s.mu.Unlock()
	s.changed("finishCronRun", r.Name)
	if after != nil {
		after(status == "succeeded")
	}
}

func (s *Service) Active(except string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for id, a := range s.runs {
		if id != except {
			out = append(out, "cron job "+a.name)
		}
	}
	slices.Sort(out)
	return out
}

func (s *Service) Run(ctx context.Context) {
	s.mu.Lock()
	s.base = ctx
	s.mu.Unlock()
	if err := s.deps.Store.Q.FailRunningCronRuns(ctx, sql.NullTime{Time: time.Now().UTC(), Valid: true}); err != nil && ctx.Err() == nil {
		logErr("fail stale cron runs", err)
	}
	s.missed(ctx)
	type entry struct {
		key string
		at  time.Time
	}
	next := map[string]entry{}
	for {
		rows, err := s.deps.Store.Q.ListCronJobs(ctx, store.LocalNode)
		if err != nil && ctx.Err() == nil {
			logErr("list cron jobs", err)
		}
		now := s.now()
		wait := 30 * time.Second
		seen := map[string]bool{}
		for _, r := range rows {
			if r.Enabled != 1 {
				continue
			}
			sp, err := spec(r)
			if err != nil {
				continue
			}
			sched, err := parseSchedule(sp.Schedule)
			if err != nil {
				continue
			}
			seen[r.ID] = true
			key := sp.Schedule + "|" + r.UpdatedAt.String()
			e, ok := next[r.ID]
			if !ok || e.key != key {
				e = entry{key: key, at: sched.Next(now)}
			}
			if !e.at.After(now) {
				at := e.at
				if _, err := s.start(ctx, r, "schedule", "", &at); err != nil && ctx.Err() == nil {
					logErr("start cron job "+r.Name, err)
				}
				e.at = sched.Next(now)
			}
			next[r.ID] = e
			if d := e.at.Sub(now); d < wait {
				wait = max(d, 10*time.Millisecond)
			}
		}
		for id := range next {
			if !seen[id] {
				delete(next, id)
			}
		}
		select {
		case <-ctx.Done():
			s.wg.Wait()
			return
		case <-s.wake:
		case <-time.After(wait):
		}
	}
}

func (s *Service) missed(ctx context.Context) {
	rows, err := s.deps.Store.Q.ListCronJobs(ctx, store.LocalNode)
	if err != nil {
		return
	}
	now := s.now()
	for _, r := range rows {
		if r.Enabled != 1 {
			continue
		}
		sp, err := spec(r)
		if err != nil {
			continue
		}
		sched, err := parseSchedule(sp.Schedule)
		if err != nil {
			continue
		}
		base := r.UpdatedAt
		if last, err := s.deps.Store.Q.LastCronRun(ctx, r.ID); err == nil {
			t := last.StartedAt
			if last.ScheduledAt.Valid && last.ScheduledAt.Time.After(t) {
				t = last.ScheduledAt.Time
			}
			if t.After(base) {
				base = t
			}
		}
		at := sched.Next(base.In(time.Local))
		if at.IsZero() || !at.Before(now.Add(-time.Minute)) {
			continue
		}
		t := now.UTC()
		id := uuid.Must(uuid.NewV7()).String()
		store.LogErr("finish cron run", s.deps.Store.Q.InsertFinishedCronRun(ctx, db.InsertFinishedCronRunParams{ID: id, JobID: r.ID, Trigger: "schedule", Status: "missed", ScheduledAt: sql.NullTime{Time: at.UTC(), Valid: true}, StartedAt: t, FinishedAt: sql.NullTime{Time: t, Valid: true}, Error: "the panel was not running at the scheduled time"}))
	}
}

func Timezone() string {
	if tz := os.Getenv("TZ"); tz != "" {
		return strings.TrimPrefix(tz, ":")
	}
	if l, err := filepath.EvalSymlinks("/etc/localtime"); err == nil {
		if _, name, ok := strings.Cut(l, "zoneinfo/"); ok {
			return name
		}
	}
	if b, err := os.ReadFile("/etc/timezone"); err == nil && strings.TrimSpace(string(b)) != "" {
		return strings.TrimSpace(string(b))
	}
	name, _ := time.Now().Zone()
	return name
}
