package updates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/components"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/postgres"
	"github.com/ingrest-dev/ingrest/internal/relchan"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/updlog"
	"github.com/ingrest-dev/ingrest/internal/updpolicy"
)

type fakeWindowJobs struct {
	state map[string]string
}

func (f *fakeWindowJobs) done(_ context.Context, id string) (bool, bool) {
	switch f.state[id] {
	case "running":
		return false, false
	case "failed":
		return true, false
	}
	return true, true
}

func TestWindowRunsStepsInOrderOncePerWindow(t *testing.T) {
	st := newStore(t)
	jobs := &fakeWindowJobs{state: map[string]string{}}
	var started []string
	plan := map[string][]string{StepContainers: {"c1", "c2"}, StepOS: {"o1"}, StepPanel: {"p1"}}
	fail := map[string]bool{StepDocker: true}
	mk := func(name string) windowStep {
		return windowStep{name, func(context.Context, updpolicy.UpdatePolicy) ([]string, error) {
			started = append(started, name)
			if fail[name] {
				return nil, errors.New("boom")
			}
			for _, id := range plan[name] {
				jobs.state[id] = "running"
			}
			return plan[name], nil
		}}
	}
	runner := func() *windowRunner {
		return &windowRunner{st: st, done: jobs.done, steps: []windowStep{mk(StepContainers), mk(StepEdge), mk(StepDocker), mk(StepOS), mk(StepPanel)}}
	}
	r := runner()
	pol := updpolicy.UpdatePolicy{Window: "04:00"}
	day := func(d, h, m int) time.Time { return time.Date(2026, 11, d, h, m, 0, 0, time.Local) }
	steps := []struct {
		name    string
		now     time.Time
		act     func()
		started []string
		pending []string
		done    bool
	}{
		{"before the window", day(21, 3, 59), nil, nil, nil, false},
		{"window opens", day(21, 4, 0), nil, []string{"containers"}, []string{"c1", "c2"}, false},
		{"containers still running", day(21, 4, 1), nil, []string{"containers"}, []string{"c1", "c2"}, false},
		{"one container failed", day(21, 4, 5), func() { jobs.state["c1"] = "ok"; jobs.state["c2"] = "failed" }, []string{"containers", "edge", "docker", "os"}, []string{"o1"}, false},
		{"panel restarts mid window", day(21, 4, 6), func() { r = runner() }, []string{"containers", "edge", "docker", "os"}, []string{"o1"}, false},
		{"os done, panel update starts", day(21, 4, 20), func() { jobs.state["o1"] = "ok" }, []string{"containers", "edge", "docker", "os", "panel"}, []string{"p1"}, false},
		{"new panel after its update", day(21, 5, 2), func() { r = runner(); jobs.state["p1"] = "ok" }, []string{"containers", "edge", "docker", "os", "panel"}, nil, true},
		{"same window again", day(21, 4, 59), nil, []string{"containers", "edge", "docker", "os", "panel"}, nil, true},
		{"next day", day(22, 4, 30), nil, []string{"containers", "edge", "docker", "os", "panel", "containers"}, []string{"c1", "c2"}, false},
	}
	for _, s := range steps {
		if s.act != nil {
			s.act()
		}
		if err := r.tick(t.Context(), pol, s.now); err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		run, err := r.load(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(started, s.started) || !slices.Equal(run.Pending, s.pending) || (run.Finished != nil) != s.done {
			t.Fatalf("%s: started %v pending %v finished %v", s.name, started, run.Pending, run.Finished)
		}
		names := make([]string, 0, len(run.Steps))
		for _, w := range run.Steps {
			names = append(names, w.Name)
		}
		if len(started) > 0 && !slices.Equal(names, started[len(started)-len(names):]) {
			t.Fatalf("%s: recorded steps %v", s.name, names)
		}
		if s.name == "new panel after its update" {
			got := fmt.Sprint(run.Steps)
			if run.Steps[0].Failed != 1 || run.Steps[2].Error != "boom" || run.Steps[4].Failed != 0 {
				t.Fatalf("results %s", got)
			}
		}
	}
}

func TestWindowStepsFollowPolicy(t *testing.T) {
	hist := newHistory(t)
	running := "docker.io/library/postgres:18.6-alpine3.24@sha256:" + strings.Repeat("a", 64)
	pg := &fakePG{
		list: []postgres.PgInstance{
			{ID: "a", Name: "main", Kind: "managed", Major: 18, State: "running", Image: running, Upgrade: "18.7", Components: &postgres.PgComponents{Pooler: "running"}},
			{ID: "b", Name: "idle", Kind: "managed", Major: 18, State: "exited", Image: running, Upgrade: "18.7"},
			{ID: "c", Name: "fenced", Kind: "managed", Major: 18, State: "running", Image: running, Upgrade: "18.7"},
		},
		pooler: postgres.PgPooler{Enabled: true, Image: "ghcr.io/cloudnative-pg/pgbouncer:1.25.0-1-trixie", Upgrade: true},
		fenced: map[string]bool{"c": true},
	}
	comps := &fakeComponents{candidates: []components.Candidate{
		{Name: "trivy", Current: "0.76.2", Next: "0.77.0"},
		{Name: "tetragon", Current: "1.8.0", Next: "1.8.1"},
		{Name: "restic", Current: "0.19.1", Next: "0.20.0", Tool: true},
	}, secure: map[string]bool{}}
	j := &fakeJobs{}
	s := New(Deps{Store: newStore(t), History: hist, Jobs: j, Postgres: pg, Components: comps, Runner: jobs.NewRunner(newStore(t), events.NewBroker(), 1)})
	steps := map[string]windowStep{}
	for _, w := range s.steps() {
		steps[w.name] = w
	}
	if names := slices.Collect(func(yield func(string) bool) {
		for _, w := range s.steps() {
			if !yield(w.name) {
				return
			}
		}
	}); !slices.Equal(names[:3], []string{StepComponents, StepPostgres, StepPooler}) {
		t.Fatalf("step order %v", names)
	}
	notify := updpolicy.KindPolicy{What: relchan.WhatAll, When: updpolicy.WhenNotify}
	window := updpolicy.KindPolicy{What: relchan.WhatAll, When: updpolicy.WhenWindow}
	now := updpolicy.KindPolicy{What: relchan.WhatAll, When: updpolicy.WhenNow}
	secNow := updpolicy.KindPolicy{What: relchan.WhatSecurity, When: updpolicy.WhenNow}
	secWindow := updpolicy.KindPolicy{What: relchan.WhatSecurity, When: updpolicy.WhenWindow}
	type want struct{ window, pg, pooler, now []string }
	cases := []struct {
		name  string
		deps  updpolicy.KindPolicy
		tools updpolicy.KindPolicy
		act   func()
		want  want
	}{
		{"all notify", notify, notify, nil, want{}},
		{"deps in the window", window, notify, nil, want{window: []string{"trivy:system", "tetragon:system"}, pg: []string{"a:system"}, pooler: []string{"a:system"}}},
		{"tools now, not a security release", window, secNow, nil, want{window: []string{"trivy:system", "tetragon:system"}, pg: []string{"a:system"}, pooler: []string{"a:system"}}},
		{"tools now, security release", window, secNow, func() { comps.candidates[2].Security = true }, want{window: []string{"trivy:system", "tetragon:system", "restic:system"}, pg: []string{"a:system"}, pooler: []string{"a:system"}, now: []string{"restic:system"}}},
		{"trivy update running", window, secNow, func() { j.running = []*jobs.Job{{ID: "jt", Kind: components.JobUpdate, Target: "trivy"}} }, want{window: []string{"tetragon:system", "restic:system"}, pg: []string{"a:system"}, pooler: []string{"a:system"}, now: []string{"restic:system"}}},
		{"postgres upgrade failed for this build", window, secNow, func() {
			want, _ := postgres.CurrentImage(18)
			hist.Record(t.Context(), updlog.UpdateEntry{Kind: updlog.KindPostgres, Object: "main", From: "18.6", To: postgres.ImageLabel(want), Result: updlog.ResultFail, Error: "not ready", JobID: "jf"})
		}, want{window: []string{"tetragon:system", "restic:system"}, pooler: []string{"a:system"}, now: []string{"restic:system"}}},
		{"deps now: databases still wait for the window", now, notify, func() {
			j.running = nil
			hist.Record(t.Context(), updlog.UpdateEntry{Kind: updlog.KindPostgres, Object: "main", From: "18.6", To: "18.7", Result: updlog.ResultOK})
		}, want{window: []string{"trivy:system", "tetragon:system"}, pg: []string{"a:system"}, pooler: []string{"a:system"}, now: []string{"trivy:system", "tetragon:system"}}},
		{"deps security only", secWindow, notify, func() { comps.secure["pgbouncer"] = true }, want{pooler: []string{"a:system"}}},
	}
	for _, c := range cases {
		if c.act != nil {
			c.act()
		}
		p := updpolicy.UpdatePolicy{Window: "04:00", Deps: c.deps, Tools: c.tools}
		run := func(name string, got *[]string) []string {
			t.Helper()
			*got = nil
			ids, err := steps[name].start(t.Context(), p)
			if err != nil {
				t.Fatalf("%s: step %s: %v", c.name, name, err)
			}
			if len(ids) != len(*got) {
				t.Fatalf("%s: step %s returned %v for %v", c.name, name, ids, *got)
			}
			return slices.Clone(*got)
		}
		if got := run(StepComponents, &comps.submitted); !slices.Equal(got, c.want.window) {
			t.Fatalf("%s: window components %v, want %v", c.name, got, c.want.window)
		}
		if got := run(StepPostgres, &pg.upgrades); !slices.Equal(got, c.want.pg) {
			t.Fatalf("%s: window postgres %v, want %v", c.name, got, c.want.pg)
		}
		if got := run(StepPooler, &pg.poolerUps); !slices.Equal(got, c.want.pooler) {
			t.Fatalf("%s: window pooler %v, want %v", c.name, got, c.want.pooler)
		}
		if err := s.d.Store.Q.SetSetting(t.Context(), db.SetSettingParams{Key: updpolicy.Key, Value: mustJSON(t, p), UpdatedAt: store.Now()}); err != nil {
			t.Fatal(err)
		}
		comps.submitted, pg.upgrades, pg.poolerUps = nil, nil, nil
		s.ComponentsNow(t.Context())
		if !slices.Equal(comps.submitted, c.want.now) || len(pg.upgrades) != 0 || len(pg.poolerUps) != 0 {
			t.Fatalf("%s: now components %v, postgres %v, pooler %v; want %v", c.name, comps.submitted, pg.upgrades, pg.poolerUps, c.want.now)
		}
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestWindowStuckJobsNeverBlockLaterWindows(t *testing.T) {
	st := newStore(t)
	jobs := &fakeWindowJobs{state: map[string]string{}}
	var started []string
	plan := map[string][]string{StepComponents: {"k1"}, StepOS: {"o1"}}
	cancelAt := ""
	var cancel context.CancelFunc
	mk := func(name string) windowStep {
		return windowStep{name, func(ctx context.Context, _ updpolicy.UpdatePolicy) ([]string, error) {
			if name == cancelAt {
				cancel()
				return nil, ctx.Err()
			}
			started = append(started, name)
			for _, id := range plan[name] {
				if jobs.state[id] == "" {
					jobs.state[id] = "running"
				}
			}
			return plan[name], nil
		}}
	}
	r := &windowRunner{st: st, done: jobs.done, steps: []windowStep{mk(StepComponents), mk(StepEdge), mk(StepOS), mk(StepPanel)}}
	pol := updpolicy.UpdatePolicy{Window: "04:00"}
	day := func(d, h, m int) time.Time { return time.Date(2026, 11, d, h, m, 0, 0, time.Local) }
	tick := func(ctx context.Context, now time.Time) WindowRun {
		t.Helper()
		_ = r.tick(ctx, pol, now)
		run, err := r.load(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return run
	}
	expect := func(step string, run WindowRun, want []string, pending []string) {
		t.Helper()
		if !slices.Equal(started, want) || !slices.Equal(run.Pending, pending) {
			t.Fatalf("%s: started %v pending %v", step, started, run.Pending)
		}
	}

	run := tick(t.Context(), day(21, 4, 0))
	expect("window opens", run, []string{"components"}, []string{"k1"})
	run = tick(t.Context(), day(21, 12, 0))
	expect("components hang past the window", run, []string{"components"}, nil)
	if run.Steps[0].Failed != 1 || !strings.Contains(run.Steps[0].Error, "still running") {
		t.Fatalf("hung step not reported: %+v", run.Steps)
	}
	run = tick(t.Context(), day(22, 4, 0))
	expect("next window starts after the hung step", run, []string{"components", "edge", "os"}, []string{"o1"})
	jobs.state["o1"] = "ok"
	run = tick(t.Context(), day(22, 4, 10))
	expect("then panel and components", run, []string{"components", "edge", "os", "panel", "components"}, []string{"k1"})
	jobs.state["k1"] = "ok"
	run = tick(t.Context(), day(22, 4, 20))
	if run.Finished == nil || len(run.Steps) != 4 {
		t.Fatalf("run did not finish after every step once: %+v", run)
	}
	run = tick(t.Context(), day(23, 4, 0))
	expect("a finished run starts from the first step", run, []string{"components", "edge", "os", "panel", "components", "components"}, []string{"k1"})

	jobs.state["k1"] = "ok"
	cancelAt = "os"
	var ctx context.Context
	ctx, cancel = context.WithCancel(t.Context())
	t.Cleanup(cancel)
	run = tick(ctx, day(23, 4, 5))
	if run.Finished != nil {
		t.Fatalf("a canceled tick ended the run: %+v", run)
	}
	cancelAt = ""
	run = tick(t.Context(), day(23, 4, 6))
	if !slices.Contains(started[6:], "os") {
		t.Fatalf("os step lost after a canceled tick: %v", started)
	}
}
