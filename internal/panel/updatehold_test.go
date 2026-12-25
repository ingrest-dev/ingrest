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
			pending := ""
			if step.asked {
				pending = step.latest
			}
			pendingIs(t, svc, step.name, "now", pending)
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

func pendingIs(t *testing.T, svc *Service, step, when, want string) {
	t.Helper()
	gotWhen, got, err := svc.PendingUpdate(t.Context())
	if err != nil || gotWhen != when || got != want {
		t.Fatalf("%s: pending %q %q %v, want %q %q", step, gotWhen, got, err, when, want)
	}
}

func TestPendingUpdateFollowsThePolicy(t *testing.T) {
	releaseBuild(t, "0.3.0")
	svc, _, _, _ := newTest(t)
	svc.d.ControllerHold = func(context.Context, string) (*PanelUpdateHold, error) {
		return &PanelUpdateHold{Controller: "main", Version: "0.3.0"}, nil
	}
	now := time.Now().UTC()
	latest := func(v string, security bool, failed string) {
		t.Helper()
		rel := &Release{Version: v, Channel: "stable", Security: security, Assets: map[string]ReleaseAsset{Platform(): {URL: "http://127.0.0.1:1/bin"}}}
		if err := svc.saveJSON(t.Context(), updateStateKey, updateState{CheckedAt: &now, Latest: rel, Error: failed}); err != nil {
			t.Fatal(err)
		}
	}
	policy := func(what, when string) {
		t.Helper()
		p, err := updpolicy.Load(t.Context(), svc.d.Store)
		if err != nil {
			t.Fatal(err)
		}
		p.Panel = updpolicy.KindPolicy{What: what, When: when}
		if err := updpolicy.Save(t.Context(), svc.d.Store, p); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range []struct {
		name string
		act  func()
		when string
		want string
	}{
		{"never checked", func() {}, "notify", ""},
		{"released, only notifies", func() { latest("0.3.1", false, "") }, "notify", ""},
		{"in the window", func() { policy("minor", "window") }, "window", "0.3.1"},
		{"security only, plain release", func() { policy("security", "now") }, "now", ""},
		{"security only, security release", func() { latest("0.3.2", true, "") }, "now", "0.3.2"},
		{"patch releases, a minor one", func() { policy("patch", "window"); latest("0.4.0", false, "") }, "window", ""},
		{"minor releases", func() { policy("minor", "window") }, "window", "0.4.0"},
		{"the check fails", func() { latest("0.4.0", false, "no route") }, "window", ""},
		{"checked again", func() { latest("0.4.0", false, "") }, "window", "0.4.0"},
		{"failed to install here", func() { svc.markFailed("0.4.0") }, "window", ""},
		{"the next release", func() { latest("0.4.1", false, "") }, "window", "0.4.1"},
		{"notify again", func() { policy("minor", "notify") }, "notify", ""},
		{"window, development build", func() { policy("minor", "window"); releaseBuild(t, "0.3.0-dev.2") }, "window", ""},
	} {
		s.act()
		pendingIs(t, svc, s.name, s.when, s.want)
	}
}
