package panel

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/minisign"
	"github.com/ingrest-dev/ingrest/internal/updpolicy"
)

func TestAutoUpdateWaitsForTheController(t *testing.T) {
	releaseBuild(t, "0.3.0")
	svc, _, _, cfg := newTest(t)
	pub, _, err := minisign.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Update.PublicKey = pub.String()
	runner := jobs.NewRunner(svc.d.Store, events.NewBroker(), 1)
	svc.d.Jobs = runner
	svc.RegisterJobs(runner)
	if err := svc.SaveUpdateSettings(t.Context(), UpdateSettings{Channel: "stable", Auto: "security"}); err != nil {
		t.Fatal(err)
	}
	var hold *PanelUpdateHold
	var holdErr error
	var asked []string
	svc.d.ControllerHold = func(_ context.Context, candidate string) (*PanelUpdateHold, error) {
		asked = append(asked, candidate)
		return hold, holdErr
	}
	now := time.Now().UTC()
	latest := func(v string) {
		rel := &Release{Version: v, Channel: "stable", Security: true, Assets: map[string]ReleaseAsset{Platform(): {URL: "http://127.0.0.1:1/bin"}}}
		if err := svc.saveJSON(t.Context(), updateStateKey, updateState{CheckedAt: &now, Latest: rel}); err != nil {
			t.Fatal(err)
		}
	}
	submitted := func() int {
		list, err := runner.List(t.Context(), jobs.ListFilter{Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	sec := updpolicy.KindPolicy{What: "security", When: updpolicy.WhenNow}
	main := &PanelUpdateHold{Controller: "main", Version: "0.3.0"}
	for _, step := range []struct {
		name    string
		latest  string
		hold    *PanelUpdateHold
		err     error
		asked   bool
		install bool
		jobs    int
	}{
		{"nothing newer", "0.3.0", main, nil, false, false, 0},
		{"controller on the installed version", "0.3.1", main, nil, true, false, 0},
		{"controller of a release before levels", "0.3.1", &PanelUpdateHold{Controller: "main"}, nil, true, false, 0},
		{"controller unreadable", "0.3.1", nil, errors.New("db busy"), true, false, 0},
		{"controller updated", "0.3.1", nil, nil, true, true, 1},
	} {
		latest(step.latest)
		hold, holdErr, asked = step.hold, step.err, nil
		st, err := svc.UpdateStatus(t.Context())
		if !errors.Is(err, step.err) {
			t.Fatalf("%s: status error %v", step.name, err)
		}
		if step.asked != (len(asked) > 0) || step.asked && asked[0] != step.latest {
			t.Fatalf("%s: asked about %v", step.name, asked)
		}
		if err == nil {
			want := step.hold
			if !step.asked {
				want = nil
			}
			if (st.HeldBy == nil) != (want == nil) || st.HeldBy != nil && *st.HeldBy != *want {
				t.Fatalf("%s: held by %+v", step.name, st.HeldBy)
			}
			if got := svc.Installable(st, sec); got != step.install {
				t.Fatalf("%s: installable %v", step.name, got)
			}
		}
		svc.autoUpdate(t.Context())
		if n := submitted(); n != step.jobs {
			t.Fatalf("%s: %d update jobs", step.name, n)
		}
	}
}
