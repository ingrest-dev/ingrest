package backups

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestRestoreHoldPausesSchedules(t *testing.T) {
	r, runner, ctx := newRunnerRig(t)
	set, err := r.s.Set(ctx, r.set)
	if err != nil {
		t.Fatal(err)
	}
	spec := set.Spec
	spec.Schedule = "@hourly"
	spec.Check = true
	if _, err := r.s.UpdateSet(ctx, r.set, BackupSetInput{Name: set.Name, Spec: spec}); err != nil {
		t.Fatal(err)
	}
	active := func() []string {
		runs, err := r.s.deps.Store.Q.ActiveBackupRuns(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, a := range runs {
			out = append(out, a.Kind+"/"+a.Trigger)
		}
		return out
	}
	stopAll := func() {
		runs, _ := r.s.deps.Store.Q.ActiveBackupRuns(ctx)
		for _, a := range runs {
			_ = runner.Cancel(ctx, a.JobID)
		}
	}
	health := func() Health {
		hs, err := r.s.Health(ctx)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(hs, func(h Health) bool { return h.ID == r.set })
		if i < 0 {
			t.Fatal("set missing from health")
		}
		return hs[i]
	}
	held := func(h Health) bool {
		return slices.ContainsFunc(h.Failures, func(f HealthFailure) bool { return f.Kind == "held" })
	}

	taken := time.Now().Add(-48 * time.Hour).UTC().Truncate(time.Second)
	items := []BackupItem{{Key: SourcePanel, Kind: SourcePanel, Label: "Ingrest"}, {Key: "path:/srv/data", Kind: SourcePath, Label: "/srv/data"}}
	hold := RestoreHold{SetID: r.set, Set: "set", Snapshot: "01234567", Taken: taken, Actor: "cli", Items: holdItems(items)}
	if err := markRestored(ctx, filepath.Join(r.s.deps.Data, "..", "db"), hold); err != nil {
		t.Fatal(err)
	}
	got := r.s.RestoreHold(ctx)
	if got == nil || got.SetID != r.set || got.Snapshot != "01234567" || !got.Taken.Equal(taken) || got.At.IsZero() || got.Actor != "cli" {
		t.Fatalf("hold %+v", got)
	}
	if len(got.Items) != 1 || got.Items[0].Key != "path:/srv/data" {
		t.Fatalf("hold items %+v", got.Items)
	}

	r.s.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	r.s.tick(ctx)
	if a := active(); slices.Contains(a, "backup/schedule") {
		t.Fatalf("scheduled run started under the hold: %v", a)
	}
	stopAll()
	cronCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := r.s.RunScheduled(cronCtx, r.set, io.Discard); !errors.Is(err, ErrRestoreHeld) {
		t.Fatalf("cron backup under the hold: %v", err)
	}
	if a := active(); len(a) != 0 {
		t.Fatalf("cron backup started under the hold: %v", a)
	}
	if h := health(); h.Scheduled || held(h) {
		t.Fatalf("health right after the restore %+v", h)
	}
	nextRun := func() *time.Time {
		v, err := r.s.Set(ctx, r.set)
		if err != nil {
			t.Fatal(err)
		}
		return v.NextRun
	}
	if next := nextRun(); next != nil {
		t.Fatalf("next run %v shown under the hold", next)
	}
	r.s.now = func() time.Time { return time.Now().Add(25 * time.Hour) }
	if h := health(); !held(h) {
		t.Fatalf("a hold older than a day raises no failure: %+v", h)
	}

	if _, _, err := r.s.Start(ctx, r.set, "backup", "manual", "", nil, false); err != nil {
		t.Fatalf("manual run under the hold: %v", err)
	}
	if a := active(); !slices.Equal(a, []string{"backup/manual"}) {
		t.Fatalf("manual run %v", a)
	}
	stopAll()

	prev, err := r.s.ResumeSchedules(ctx)
	if err != nil || prev == nil || prev.SetID != r.set {
		t.Fatalf("resume %+v %v", prev, err)
	}
	if r.s.RestoreHold(ctx) != nil {
		t.Fatal("hold kept after resume")
	}
	if h := health(); !h.Scheduled || held(h) {
		t.Fatalf("health after resume %+v", h)
	}
	if nextRun() == nil {
		t.Fatal("no next run after resume")
	}
	r.s.tick(ctx)
	if a := active(); len(a) != 1 || a[0] != "backup/schedule" {
		t.Fatalf("schedule after resume %v", a)
	}
	stopAll()
	if again, err := r.s.ResumeSchedules(ctx); err != nil || again != nil {
		t.Fatalf("second resume %+v %v", again, err)
	}
}

func TestRestoreHoldUnreadableStillAlerts(t *testing.T) {
	r, _, ctx := newRunnerRig(t)
	set, err := r.s.Set(ctx, r.set)
	if err != nil {
		t.Fatal(err)
	}
	spec := set.Spec
	spec.Schedule = "@hourly"
	if _, err := r.s.UpdateSet(ctx, r.set, BackupSetInput{Name: set.Name, Spec: spec}); err != nil {
		t.Fatal(err)
	}
	if err := r.s.deps.Store.Q.SetSetting(ctx, db.SetSettingParams{Key: restoreHoldSetting, Value: "{", UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if r.s.RestoreHold(ctx) == nil {
		t.Fatal("an unreadable hold lets schedules run")
	}
	hs, err := r.s.Health(ctx)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(hs, func(h Health) bool { return h.ID == r.set })
	if i < 0 || !slices.ContainsFunc(hs[i].Failures, func(f HealthFailure) bool { return f.Kind == "held" }) {
		t.Fatalf("unreadable hold raises no failure: %+v", hs)
	}
	if prev, err := r.s.ResumeSchedules(ctx); err != nil || prev == nil || r.s.RestoreHold(ctx) != nil {
		t.Fatalf("resume of an unreadable hold %+v %v", prev, err)
	}
}
