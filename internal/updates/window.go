package updates

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/osupdates"
	"github.com/ingrest-dev/ingrest/internal/postgres"
	"github.com/ingrest-dev/ingrest/internal/relchan"
	"github.com/ingrest-dev/ingrest/internal/runtimes"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/systasks"
	"github.com/ingrest-dev/ingrest/internal/updlog"
	"github.com/ingrest-dev/ingrest/internal/updpolicy"
)

const (
	WindowTaskKey = "updates.window"
	runKey        = "updates.window.run"

	StepComponents = "components"
	StepPostgres   = "postgres"
	StepPooler     = "pooler"
	StepContainers = "containers"
	StepEdge       = "edge"
	StepDocker     = "docker"
	StepOS         = "os"
	StepPanel      = "panel"
)

type WindowStep struct {
	Name   string   `json:"name" enum:"components,postgres,pooler,containers,edge,docker,os,panel"`
	Jobs   []string `json:"jobs,omitempty"`
	Failed int      `json:"failed,omitempty" doc:"Jobs of the step that did not succeed"`
	Error  string   `json:"error,omitempty" doc:"The step could not start"`
}

type WindowRun struct {
	Window   time.Time    `json:"window" doc:"Start of the window this run belongs to"`
	From     int          `json:"from,omitempty" doc:"Step the run started from: a run that did not finish in its window lets the next one start after the step it ended on"`
	Step     int          `json:"step" doc:"Number of steps done; the next step is (from + step) modulo the step count"`
	Pending  []string     `json:"pending,omitempty" doc:"Jobs the run waits for before the next step"`
	Steps    []WindowStep `json:"steps"`
	Finished *time.Time   `json:"finished,omitempty"`
}

type windowStep struct {
	name  string
	start func(ctx context.Context, p updpolicy.UpdatePolicy) ([]string, error)
}

type windowRunner struct {
	st    *store.Store
	steps []windowStep
	done  func(ctx context.Context, id string) (bool, bool)
	mu    sync.Mutex
}

func (r *windowRunner) load(ctx context.Context) (WindowRun, error) {
	var run WindowRun
	if _, err := store.LoadJSON(ctx, r.st.Q, runKey, &run); errors.Is(err, store.ErrDamaged) {
		slog.Warn("maintenance window run state is unreadable, starting over", "key", runKey)
		run = WindowRun{}
	} else if err != nil {
		return WindowRun{}, err
	}
	if run.Steps == nil {
		run.Steps = []WindowStep{}
	}
	return run, nil
}

func (r *windowRunner) save(ctx context.Context, run WindowRun) error {
	return store.SaveJSON(context.WithoutCancel(ctx), r.st.Q, runKey, run)
}

func (r *windowRunner) tick(ctx context.Context, p updpolicy.UpdatePolicy, now time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	run, err := r.load(ctx)
	if err != nil {
		return err
	}
	start, in := p.Win().Current(now)
	if len(run.Pending) > 0 {
		failed, running := 0, 0
		for _, id := range run.Pending {
			finished, ok := r.done(ctx, id)
			switch {
			case !finished:
				running++
			case !ok:
				failed++
			}
		}
		if running > 0 && in && run.Window.Equal(start) {
			return nil
		}
		if n := len(run.Steps); n > 0 {
			run.Steps[n-1].Failed = failed + running
			if running > 0 {
				run.Steps[n-1].Error = fmt.Sprintf("%d jobs still running when the window ended", running)
			}
		}
		run.Pending, run.Step = nil, run.Step+1
		if err := r.save(ctx, run); err != nil {
			return err
		}
	}
	if run.Step >= len(r.steps) && run.Finished == nil && !run.Window.IsZero() {
		at := now.UTC()
		run.Finished = &at
		if err := r.save(ctx, run); err != nil {
			return err
		}
	}
	if !in {
		return nil
	}
	if !run.Window.Equal(start) {
		from := 0
		if !run.Window.IsZero() && run.Step < len(r.steps) {
			from = (run.From + run.Step) % len(r.steps)
		}
		run = WindowRun{Window: start, From: from, Steps: []WindowStep{}}
	}
	if run.Finished != nil {
		return nil
	}
	for run.Step < len(r.steps) {
		s := r.steps[(run.From+run.Step)%len(r.steps)]
		ids, err := s.start(ctx, p)
		if err != nil && len(ids) == 0 && ctx.Err() != nil {
			return ctx.Err()
		}
		res := WindowStep{Name: s.name, Jobs: ids}
		if err != nil {
			res.Error = err.Error()
			slog.Warn("maintenance window step", "step", s.name, "err", err)
		}
		run.Steps = append(run.Steps, res)
		if len(ids) > 0 {
			run.Pending = ids
			return r.save(ctx, run)
		}
		run.Step++
	}
	at := now.UTC()
	run.Finished = &at
	return r.save(ctx, run)
}

func (s *Service) steps() []windowStep {
	return []windowStep{
		{StepComponents, func(ctx context.Context, p updpolicy.UpdatePolicy) ([]string, error) {
			return s.componentUpdates(ctx, p, updpolicy.WhenWindow, updpolicy.WhenNow)
		}},
		{StepPostgres, func(ctx context.Context, p updpolicy.UpdatePolicy) ([]string, error) {
			return s.instanceUpgrades(ctx, p, updlog.KindPostgres)
		}},
		{StepPooler, func(ctx context.Context, p updpolicy.UpdatePolicy) ([]string, error) {
			return s.instanceUpgrades(ctx, p, updlog.KindPooler)
		}},
		{StepContainers, func(ctx context.Context, _ updpolicy.UpdatePolicy) ([]string, error) {
			if s.d.Containers == nil {
				return nil, nil
			}
			return s.d.Containers.WindowUpdates(ctx, s.d.Runner)
		}},
		{StepEdge, func(ctx context.Context, p updpolicy.UpdatePolicy) ([]string, error) {
			if s.d.Edge == nil || p.Deps.When != updpolicy.WhenWindow {
				return nil, nil
			}
			image, err := s.d.Edge.ImageInstallable(ctx, p.Deps)
			if err != nil || image == "" {
				return nil, err
			}
			return s.submit(ctx, edge.UpdateSpec("system", image))
		}},
		{StepDocker, func(ctx context.Context, p updpolicy.UpdatePolicy) ([]string, error) {
			if s.d.Runtimes == nil || p.Docker.When != updpolicy.WhenWindow {
				return nil, nil
			}
			st, err := s.d.Runtimes.Status(ctx)
			if err != nil {
				return nil, err
			}
			i := slices.IndexFunc(st.Items, func(r runtimes.RuntimeInstall) bool { return r.Kind == runtimes.Docker })
			if i < 0 || st.Items[i].Action != runtimes.ActionUpdate || !p.Docker.Takes(st.Items[i].Version, st.Items[i].Latest, false) {
				return nil, nil
			}
			return s.submit(ctx, jobs.Spec{Kind: runtimes.JobInstall, Target: string(runtimes.Docker), LockKey: "runtimes", Actor: "system", Params: runtimes.InstallParams{Want: st.Items[i].Latest}})
		}},
		{StepOS, func(ctx context.Context, p updpolicy.UpdatePolicy) ([]string, error) {
			if s.d.OS == nil || p.OS.When != updpolicy.WhenWindow {
				return nil, nil
			}
			st, err := s.d.OS.AutoStatus(ctx)
			if err != nil {
				return nil, err
			}
			if !st.Active || !st.Settings.Window {
				return nil, errors.New("unattended-upgrades is not set up for the window: save the policy again")
			}
			return s.submit(ctx, jobs.Spec{Kind: osupdates.JobAutoRun, Target: "auto-updates", LockKey: "osupdates.auto", Actor: "system"})
		}},
		{StepPanel, func(ctx context.Context, p updpolicy.UpdatePolicy) ([]string, error) {
			if s.d.Panel == nil || p.Panel.When != updpolicy.WhenWindow {
				return nil, nil
			}
			st, err := s.d.Panel.UpdateStatus(ctx)
			if err != nil {
				return nil, err
			}
			if relchan.Due(st.CheckedAt, time.Now()) {
				if st, err = s.d.Panel.CheckUpdate(ctx); err != nil {
					return nil, err
				}
			}
			if !s.d.Panel.Installable(st, p.Panel) {
				return nil, nil
			}
			id, err := s.d.Panel.SubmitUpdate(ctx, "system", st.Latest.Version)
			if err != nil {
				return nil, err
			}
			return []string{id}, nil
		}},
	}
}

func (s *Service) componentUpdates(ctx context.Context, p updpolicy.UpdatePolicy, whens ...string) ([]string, error) {
	if s.d.Components == nil || s.d.Runner == nil {
		return nil, nil
	}
	list, err := s.d.Components.Candidates(ctx)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	t, _, err := s.tracker(ctx)
	if err != nil {
		return nil, err
	}
	var ids []string
	var errs []error
	for _, c := range list {
		k := p.Deps
		if c.Tool {
			k = p.Tools
		}
		if !slices.Contains(whens, k.When) || !k.Takes(c.Current, c.Next, c.Security) {
			continue
		}
		if _, busy := t.running[objectKey{updlog.KindComponent, c.Name}]; busy {
			continue
		}
		id, err := s.d.Components.SubmitUpdate(ctx, s.d.Runner, c.Name, c.Key, "system")
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", c.Name, err))
			continue
		}
		ids = append(ids, id)
	}
	return ids, errors.Join(errs...)
}

func (s *Service) ComponentsNow(ctx context.Context) {
	p, err := s.Policy(ctx)
	if err != nil {
		slog.Warn("update policy", "err", err)
		return
	}
	if _, err := s.componentUpdates(ctx, p, updpolicy.WhenNow); err != nil {
		slog.Error("start component updates", "err", err)
	}
}

func (s *Service) instanceUpgrades(ctx context.Context, p updpolicy.UpdatePolicy, kind string) ([]string, error) {
	if s.d.Postgres == nil || p.Deps.When == updpolicy.WhenNotify {
		return nil, nil
	}
	list, err := s.d.Postgres.List(ctx)
	if err != nil {
		return nil, err
	}
	running := map[string]bool{}
	for _, inst := range list {
		running[inst.ID] = inst.State == "running"
	}
	t, _, err := s.tracker(ctx)
	if err != nil {
		return nil, err
	}
	var ids []string
	var errs []error
	for _, it := range s.postgresItems(ctx, t) {
		if it.Kind != kind || it.State != StateAvailable || !running[it.ID] || !p.Deps.Takes(it.Current, it.Available, it.Security) {
			continue
		}
		submit := s.d.Postgres.SubmitUpgrade
		if kind == updlog.KindPooler {
			submit = s.d.Postgres.SubmitPoolerUpgrade
		}
		id, err := submit(ctx, it.ID, "system")
		switch {
		case errors.Is(err, postgres.ErrFenced):
		case errors.Is(err, postgres.ErrJobActive):
			slog.Info("maintenance window skips an instance busy with another job", "instance", it.Name, "kind", kind)
		case err != nil:
			errs = append(errs, fmt.Errorf("%s: %w", it.Name, err))
		case id != "":
			ids = append(ids, id)
		}
	}
	return ids, errors.Join(errs...)
}

func (s *Service) submit(ctx context.Context, spec jobs.Spec) ([]string, error) {
	if s.d.Runner == nil {
		return nil, errors.New("no job runner")
	}
	j, err := s.d.Runner.Submit(ctx, spec)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", spec.Kind, err)
	}
	return []string{j.ID}, nil
}

func (s *Service) jobDone(ctx context.Context, id string) (bool, bool) {
	j, err := s.d.Jobs.Get(ctx, id)
	if err != nil {
		return true, false
	}
	switch j.Status {
	case jobs.StatusQueued, jobs.StatusRunning:
		return false, false
	}
	return true, j.Status == jobs.StatusSucceeded
}

func (s *Service) Policy(ctx context.Context) (updpolicy.UpdatePolicy, error) {
	return updpolicy.Load(ctx, s.d.Store)
}

func (s *Service) LastRun(ctx context.Context) (*WindowRun, error) {
	run, err := s.window.load(ctx)
	if err != nil || run.Window.IsZero() {
		return nil, err
	}
	return &run, nil
}

func (s *Service) WindowTask() systasks.Task {
	return systasks.Task{Key: WindowTaskKey, Every: time.Minute, First: time.Minute, Pausable: true, Installs: true, RunNowInstalls: true, Run: func(ctx context.Context, _ bool) error {
		p, err := s.Policy(ctx)
		if err != nil {
			return err
		}
		return s.window.tick(ctx, p, time.Now())
	}, WorkAt: func(ctx context.Context) *time.Time {
		p, err := s.Policy(ctx)
		if err != nil {
			return nil
		}
		next := p.Win().Next(time.Now())
		return &next
	}}
}

type PolicyView struct {
	Policy      updpolicy.UpdatePolicy `json:"policy"`
	Stored      bool                   `json:"stored" doc:"The policy was saved; otherwise it is derived from the older panel and OS settings"`
	NextWindow  time.Time              `json:"next_window"`
	WindowEnd   string                 `json:"window_end"`
	LastRun     *WindowRun             `json:"last_run,omitempty"`
	OSSupported bool                   `json:"os_supported" doc:"Automatic OS updates work on this system"`
	OSExternal  bool                   `json:"os_external" doc:"unattended-upgrades runs with a configuration the panel did not write"`
	OSPending   bool                   `json:"os_pending" doc:"The unattended-upgrades configuration does not match the policy: saving the policy rewrites it"`
	AutoNodes   int                    `json:"auto_nodes,omitempty" doc:"Connected nodes that install panel updates on their own; they never go ahead of this server, so with notify here they wait for a manual update"`
}

func (s *Service) PolicyView(ctx context.Context) (*PolicyView, error) {
	p, err := s.Policy(ctx)
	if err != nil {
		return nil, err
	}
	_, err = s.d.Store.Q.GetSetting(ctx, updpolicy.Key)
	out := &PolicyView{Policy: p, Stored: err == nil, NextWindow: p.Win().Next(time.Now()), WindowEnd: p.Win().End(), AutoNodes: s.autoNodes()}
	if out.LastRun, err = s.LastRun(ctx); err != nil {
		return nil, err
	}
	if s.d.OS != nil {
		if st, err := s.d.OS.AutoStatus(ctx); err == nil {
			out.OSSupported, out.OSExternal = st.Supported, st.Active && !st.Managed
			out.OSPending = osPending(st, osSettings(p))
		}
	}
	return out, nil
}

func osSettings(p updpolicy.UpdatePolicy) osupdates.OSAutoSettings {
	return osupdates.OSAutoSettings{
		Enabled: p.OS.When != updpolicy.WhenNotify, Window: p.OS.When == updpolicy.WhenWindow, Scope: p.OS.What,
		Reboot: p.Reboot, RebootTime: p.Win().End(), RemoveUnused: p.RemoveUnused,
	}
}

func osPending(st *osupdates.OSAutoStatus, want osupdates.OSAutoSettings) bool {
	switch {
	case !st.Supported:
		return false
	case st.Changed:
		return true
	case !st.Managed:
		return want.Enabled
	}
	cur := st.Settings
	if cur.Enabled != want.Enabled || cur.Window != want.Window {
		return true
	}
	if !want.Enabled {
		return false
	}
	return !st.Active || osupdates.ScopeOf(cur.Scope) != osupdates.ScopeOf(want.Scope) || cur.Reboot != want.Reboot || cur.RemoveUnused != want.RemoveUnused || (want.Reboot && cur.RebootTime != want.RebootTime)
}

func (s *Service) SavePolicy(ctx context.Context, w io.Writer, p updpolicy.UpdatePolicy) error {
	if err := updpolicy.Validate(p); err != nil {
		return err
	}
	prev, err := s.Policy(ctx)
	if err != nil {
		return err
	}
	if s.d.OS != nil {
		st, err := s.d.OS.AutoStatus(ctx)
		if err != nil {
			return err
		}
		if !st.Supported && p.OS.When != updpolicy.WhenNotify {
			return &fielderr.Error{Field: "os.when", Msg: osupdates.ErrAutoUnsupported.Error()}
		}
		if osPending(st, osSettings(p)) {
			fmt.Fprintln(w, "applying the OS update settings")
			if err := s.d.OS.SaveAuto(ctx, w, osSettings(p)); err != nil {
				return fmt.Errorf("OS updates: %w", err)
			}
		}
	}
	if prev.Panel != p.Panel && s.d.PanelSettings != nil {
		us, err := s.d.PanelSettings.UpdateSettings(ctx)
		if err != nil {
			return err
		}
		us.Auto = updpolicy.PanelAuto(p.Panel)
		if err := s.d.PanelSettings.SaveUpdateSettings(ctx, us); err != nil {
			return err
		}
	}
	if err := updpolicy.Save(ctx, s.d.Store, p); err != nil {
		return err
	}
	fmt.Fprintf(w, "policy saved, next window %s\n", p.Win().Next(time.Now()).Format(time.RFC3339))
	if s.d.OnChange != nil {
		s.d.OnChange()
	}
	return nil
}
