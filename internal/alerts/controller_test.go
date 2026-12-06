package alerts

import (
	"context"
	"errors"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

func TestControllerOutdatedSequence(t *testing.T) {
	h := &hook{}
	srv := httptest.NewServer(h)
	defer srv.Close()
	now := time.Date(2026, 12, 6, 3, 0, 0, 0, time.UTC)
	var list []ControllerTarget
	var failure error
	s := newTestService(t, Deps{Controllers: func(context.Context) ([]ControllerTarget, error) { return list, failure }})
	s.now = func() time.Time { return now }
	ctx := t.Context()
	ch, _ := s.CreateChannel(ctx, hookInput(srv.URL))
	if _, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindCtlOutdated, Severity: SeverityWarning, Channels: []string{ch.ID}}); err != nil {
		t.Fatal(err)
	}
	old := ControllerTarget{ID: "c1", Name: "main", Node: "0.3.0"}
	other := ControllerTarget{ID: "c2", Name: "backup", Version: "0.2.9", Node: "0.3.0"}
	step := func(name string, wantTitles []string, wantSent int) {
		t.Helper()
		now = now.Add(time.Minute)
		s.Evaluate(ctx)
		f, _, _ := s.Incidents(ctx, 20)
		var titles []string
		for _, i := range f {
			titles = append(titles, i.Title)
			if i.Link != "/nodes" {
				t.Fatalf("%s: link %q", name, i.Link)
			}
		}
		slices.Sort(titles)
		if !slices.Equal(titles, wantTitles) {
			t.Fatalf("%s: firing %q, want %q", name, titles, wantTitles)
		}
		if got := h.events(); len(got) != wantSent {
			t.Fatalf("%s: sent %d", name, len(got))
		}
	}
	step("controllers up to date", nil, 0)
	list = []ControllerTarget{old}
	step("a release before levels", []string{"Controller main is older than this server"}, 1)
	f, _, _ := s.Incidents(ctx, 20)
	if f[0].Detail != "It runs an older release, this server Ingrest 0.3.0: changes forwarded through it are refused until the controller is updated" {
		t.Fatalf("detail %q", f[0].Detail)
	}
	list = []ControllerTarget{old, other}
	step("a second one", []string{"Controller backup is older than this server", "Controller main is older than this server"}, 2)
	failure = errors.New("db busy")
	step("read failed", []string{"Controller backup is older than this server", "Controller main is older than this server"}, 2)
	failure = nil
	list = []ControllerTarget{other}
	step("main updated", []string{"Controller backup is older than this server"}, 3)
	list = nil
	step("all updated", nil, 4)
	list = []ControllerTarget{old}
	step("main rolled back", []string{"Controller main is older than this server"}, 5)
}
