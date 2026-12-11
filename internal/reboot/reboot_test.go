package reboot

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/alerts"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

type timer struct {
	d time.Duration
	f func()
}

type rig struct {
	t         *testing.T
	s         *Service
	st        *store.Store
	mu        sync.Mutex
	now       time.Time
	boot      string
	required  bool
	busy      []string
	busyErr   error
	running   []string
	notices   []alerts.RebootNotice
	silenced  bool
	reboots   int
	rebootErr error
	timers    []timer
	recovered []string
}

func newRig(t *testing.T) *rig {
	t.Helper()
	st := storetest.Open(t)
	r := &rig{t: t, st: st, now: time.Date(2026, 11, 3, 4, 0, 0, 0, time.UTC), boot: "boot-1", required: true, running: []string{"kuma", "ingrest-pg-main"}}
	r.s = New(Deps{
		Store:    st,
		Required: func(context.Context) bool { r.mu.Lock(); defer r.mu.Unlock(); return r.required },
		Busy: func(context.Context, string) ([]string, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			return slices.Clone(r.busy), r.busyErr
		},
		Containers: func(context.Context) ([]string, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			return slices.Clone(r.running), nil
		},
		Unsafe:    func(context.Context) []string { return nil },
		Recovered: func(context.Context, time.Time) []string { return r.recovered },
		Notify: func(_ context.Context, n alerts.RebootNotice) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.notices = append(r.notices, n)
		},
		Silence:   func(context.Context, time.Time) error { r.silenced = true; return nil },
		Unsilence: func(context.Context) error { r.silenced = false; return nil },
		Reboot:    func() error { r.reboots++; return r.rebootErr },
		BootID:    func() string { return r.boot },
		Kernel:    func() string { return "6.12.0" },
	})
	r.s.now = func() time.Time { r.mu.Lock(); defer r.mu.Unlock(); return r.now }
	r.s.sleep = func(ctx context.Context, d time.Duration) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		r.mu.Lock()
		r.now = r.now.Add(d)
		r.mu.Unlock()
		return nil
	}
	r.s.after = func(d time.Duration, f func()) { r.timers = append(r.timers, timer{d, f}) }
	return r
}

func (r *rig) addRun(id string) {
	r.t.Helper()
	ctx := r.t.Context()
	if err := r.st.Q.InsertCronJob(ctx, db.InsertCronJobParams{ID: "job", NodeID: store.LocalNode, Name: "reboot", Spec: `{"kind":"reboot"}`, Enabled: 1, CreatedAt: store.Now(), UpdatedAt: store.Now()}); err != nil && !strings.Contains(err.Error(), "UNIQUE") {
		r.t.Fatal(err)
	}
	if err := r.st.Q.InsertCronRun(ctx, db.InsertCronRunParams{ID: id, JobID: "job", Trigger: "manual", Actor: "admin", Status: "running", StartedAt: store.Now()}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) step() {
	next := r.timers[0]
	r.timers = r.timers[1:]
	r.mu.Lock()
	r.now = r.now.Add(next.d)
	r.mu.Unlock()
	next.f()
}

func (r *rig) fire() {
	for len(r.timers) > 0 {
		next := r.timers[0]
		r.timers = r.timers[1:]
		r.mu.Lock()
		r.now = r.now.Add(next.d)
		r.mu.Unlock()
		next.f()
	}
}

func (r *rig) stages() string {
	var out []string
	for _, n := range r.notices {
		out = append(out, n.Stage)
	}
	return strings.Join(out, ",")
}

func (r *rig) pending() bool {
	_, ok := r.s.load(r.t.Context())
	return ok
}

func (r *rig) check(step, stages string, reboots int, pending, silenced bool) {
	r.t.Helper()
	if got := r.stages(); got != stages {
		r.t.Fatalf("%s: notices %q, want %q", step, got, stages)
	}
	if r.reboots != reboots {
		r.t.Fatalf("%s: %d reboots, want %d", step, r.reboots, reboots)
	}
	if r.pending() != pending {
		r.t.Fatalf("%s: pending record %v, want %v", step, !pending, pending)
	}
	if r.silenced != silenced {
		r.t.Fatalf("%s: silenced %v, want %v", step, r.silenced, silenced)
	}
}

func (r *rig) output(id string) string {
	run, err := r.st.Q.GetCronRun(r.t.Context(), id)
	if err != nil {
		r.t.Fatal(err)
	}
	return run.Output
}

func TestRebootSequence(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	var out strings.Builder
	r.addRun("run1")

	r.required = false
	after, err := r.s.Run(ctx, Params{RunID: "run1", JobID: "job", OnlyRequired: true, Lead: 15}, &out)
	if err != nil || after != nil || !strings.Contains(out.String(), "No reboot is required") {
		t.Fatalf("not required: %v %q", err, out.String())
	}
	r.check("not required", "", 0, false, false)

	r.required = true
	r.busy = []string{"backup daily"}
	start := r.now
	if _, err := r.s.Run(ctx, Params{RunID: "run1", JobID: "job", OnlyRequired: true, Lead: 15}, &out); err == nil || !strings.Contains(err.Error(), "backup daily") {
		t.Fatalf("busy: %v", err)
	}
	if waited := r.now.Sub(start); waited < 25*time.Minute || waited > 26*time.Minute {
		t.Fatalf("busy wait took %s", waited)
	}
	r.check("busy", "planned,skipped", 0, false, false)

	r.busy, r.busyErr = nil, errors.New("database is locked")
	if _, err := r.s.Run(ctx, Params{RunID: "run1", JobID: "job"}, &out); err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Fatalf("busy check error: %v", err)
	}
	r.check("busy check failed", "planned,skipped,planned,skipped", 0, false, false)

	r.busyErr = nil
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := r.s.Run(canceled, Params{RunID: "run1", JobID: "job", Lead: 5}, &out); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	r.check("canceled in lead time", "planned,skipped,planned,skipped,planned", 0, false, false)

	r.notices = nil
	r.addRun("run2")
	out.Reset()
	after, err = r.s.Run(ctx, Params{RunID: "run2", JobID: "job", Lead: 0}, &out)
	if err != nil || after == nil {
		t.Fatalf("run: %v", err)
	}
	r.check("before the run is finished", "planned", 0, true, true)
	after(true)
	r.step()
	r.check("rebooted", "planned", 1, true, true)

	r.boot = "boot-2"
	r.running = []string{"ingrest-pg-main"}
	r.recovered = []string{"main"}
	r.now = r.now.Add(3 * time.Minute)
	r.s.Resume(ctx)
	r.check("report", "planned,report", 1, false, false)
	rep := r.notices[1]
	if !slices.Equal(rep.Missing, []string{"kuma"}) || rep.Kernel != "6.12.0" || rep.JobID != "job" || rep.Downtime != 3*time.Minute+rebootDelay {
		t.Fatalf("report %+v", rep)
	}
	if o := r.output("run2"); !strings.Contains(o, "Not running: kuma") || !strings.Contains(o, "crash recovery: main") {
		t.Fatalf("run output %q", o)
	}

	r.s.Resume(ctx)
	r.check("second boot of the same record", "planned,report", 1, false, false)
}

func TestRebootThatDidNotHappen(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	var out strings.Builder
	r.addRun("run1")
	after, err := r.s.Run(ctx, Params{RunID: "run1", JobID: "job"}, &out)
	if err != nil {
		t.Fatal(err)
	}
	after(true)
	r.step()
	r.check("reboot called", "planned", 1, true, true)
	r.s.Resume(ctx)
	r.check("panel restart right after the call", "planned", 1, true, true)
	r.now = r.now.Add(FailAfter)
	r.fire()
	r.check("no reboot in time", "planned,failed", 1, false, false)
	if !strings.Contains(r.output("run1"), "did not reboot") {
		t.Fatalf("output %q", r.output("run1"))
	}

	r.notices = nil
	r.addRun("run2")
	r.rebootErr = errors.New("the panel does not run under systemd")
	after, err = r.s.Run(ctx, Params{RunID: "run2", JobID: "job"}, &out)
	if err != nil {
		t.Fatal(err)
	}
	after(true)
	r.fire()
	r.check("reboot refused", "planned,failed", 2, false, false)
	if r.notices[1].Reason != "systemctl reboot: the panel does not run under systemd" {
		t.Fatalf("reason %q", r.notices[1].Reason)
	}
}

func TestRebootWaitsForWorkToEnd(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	r.addRun("run1")
	r.busy = []string{"deploy app"}
	r.s.sleep = func(ctx context.Context, d time.Duration) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.now = r.now.Add(d)
		if r.now.Sub(time.Date(2026, 11, 3, 4, 0, 0, 0, time.UTC)) > time.Minute {
			r.busy = nil
		}
		return nil
	}
	var out strings.Builder
	after, err := r.s.Run(ctx, Params{RunID: "run1", JobID: "job"}, &out)
	if err != nil || after == nil || !strings.Contains(out.String(), "Waiting for: deploy app") {
		t.Fatalf("%v %q", err, out.String())
	}
}

func TestRebootRecordOutlivesPanelRestart(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	var out strings.Builder
	r.addRun("run1")
	if _, err := r.s.Run(ctx, Params{RunID: "run1", JobID: "job"}, &out); err != nil {
		t.Fatal(err)
	}
	r.check("panel stopped before the reboot call", "planned", 0, true, true)
	r.now = r.now.Add(2 * time.Minute)
	r.s.Resume(ctx)
	r.check("panel started on the same boot", "planned", 0, true, true)
	if len(r.timers) != 1 {
		t.Fatalf("%d timers after a resume on the same boot", len(r.timers))
	}
	r.now = r.now.Add(FailAfter)
	r.fire()
	r.check("no reboot reported", "planned,failed", 0, false, false)
}

func TestRebootAbortedAfterTheRun(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	var out strings.Builder
	r.addRun("run1")
	after, err := r.s.Run(ctx, Params{RunID: "run1", JobID: "job"}, &out)
	if err != nil {
		t.Fatal(err)
	}
	after(false)
	r.fire()
	r.check("run canceled after the record was saved", "planned,failed", 0, false, false)
	if !strings.Contains(r.output("run1"), "No reboot") {
		t.Fatalf("output %q", r.output("run1"))
	}
}

func TestRebootDevWaits(t *testing.T) {
	for _, c := range []struct {
		name           string
		unit, back     time.Duration
		wantAt, wantBk time.Duration
	}{
		{"production", 0, 0, 2 * time.Minute, ReturnWait},
		{"dev", 5 * time.Second, 30 * time.Second, 10 * time.Second, 30 * time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.s.SetWaits(c.unit, c.back)
			r.addRun("run1")
			start := r.now
			var out strings.Builder
			after, err := r.s.Run(t.Context(), Params{RunID: "run1", JobID: "job", Lead: 2}, &out)
			if err != nil || after == nil {
				t.Fatalf("run: %v", err)
			}
			plan := r.notices[0]
			if plan.At.Sub(start) != c.wantAt || r.now.Sub(start) != c.wantAt {
				t.Fatalf("reboot at +%s after +%s, want +%s", plan.At.Sub(start), r.now.Sub(start), c.wantAt)
			}
			if want := c.wantAt + BusyWait + c.wantBk + reportSlack; plan.ReportBy.Sub(start) != want {
				t.Fatalf("report by +%s, want +%s", plan.ReportBy.Sub(start), want)
			}
			after(true)
			r.step()
			r.boot = "boot-2"
			r.running = []string{"ingrest-pg-main"}
			back := r.now
			r.s.Resume(t.Context())
			if waited := r.now.Sub(back); waited < c.wantBk || waited > c.wantBk+settleEvery {
				t.Fatalf("settled for %s, want about %s", waited, c.wantBk)
			}
			if o := r.output("run1"); !strings.Contains(o, "Not running: kuma") {
				t.Fatalf("run output %q", o)
			}
		})
	}
}
