package app

import (
	"context"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/agent"
	"github.com/ingrest-dev/ingrest/internal/panel"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/updates"
	"github.com/ingrest-dev/ingrest/internal/updpolicy"
	"github.com/ingrest-dev/ingrest/internal/version"
)

func TestPausedTaskKeepsNodeFromWaiting(t *testing.T) {
	old := version.Version
	version.Version = "0.3.0"
	t.Cleanup(func() { version.Version = old })
	a, _ := newTestApp(t)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	go a.Sys.Loop(ctx, a.Updates.WindowTask())
	go a.Sys.Loop(ctx, a.Panel.UpdateTask())
	for len(a.Sys.List(ctx)) < 2 {
		time.Sleep(5 * time.Millisecond)
	}
	rel := panel.Release{Version: "0.3.1", Channel: "stable", Assets: map[string]panel.ReleaseAsset{panel.Platform(): {URL: "http://127.0.0.1:1/bin"}}}
	if err := store.SaveJSON(ctx, a.Store.Q, "panel.update.state", map[string]any{"checked_at": time.Now().UTC(), "latest": rel}); err != nil {
		t.Fatal(err)
	}
	when := func(v string) func() error {
		return func() error {
			p, err := updpolicy.Load(ctx, a.Store)
			if err != nil {
				return err
			}
			p.Panel = updpolicy.KindPolicy{What: "minor", When: v}
			return updpolicy.Save(ctx, a.Store, p)
		}
	}
	pause := func(key string, paused bool) func() error {
		return func() error {
			_, err := a.Sys.SetPaused(ctx, key, paused)
			return err
		}
	}
	notify := agent.PanelPolicy{When: "notify"}
	window := agent.PanelPolicy{When: "window", Pending: "0.3.1"}
	now := agent.PanelPolicy{When: "now", Pending: "0.3.1"}
	for _, s := range []struct {
		name string
		act  func() error
		want agent.PanelPolicy
	}{
		{"notify", when("notify"), notify},
		{"in the window", when("window"), window},
		{"window paused", pause(updates.WindowTaskKey, true), notify},
		{"at once, the window stays paused", when("now"), now},
		{"at once, the check paused too", pause(panel.UpdateTaskKey, true), notify},
		{"window resumed, still at once", pause(updates.WindowTaskKey, false), notify},
		{"back to the window, only the check paused", when("window"), window},
		{"check resumed", pause(panel.UpdateTaskKey, false), window},
		{"at once again", when("now"), now},
	} {
		if err := s.act(); err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		if got, err := a.panelPolicy(ctx); err != nil || got != s.want {
			t.Fatalf("%s: %+v %v, want %+v", s.name, got, err, s.want)
		}
	}
}
