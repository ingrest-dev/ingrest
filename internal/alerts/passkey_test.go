package alerts

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"
	"time"
)

func TestPasskeyFallbackSequence(t *testing.T) {
	h := &hook{}
	srv := httptest.NewServer(h)
	defer srv.Close()
	now := time.Date(2026, 11, 21, 3, 0, 0, 0, time.UTC)
	on := false
	var failure error
	s := newTestService(t, Deps{PasskeyFallback: func(context.Context) (bool, error) { return on, failure }})
	s.now = func() time.Time { return now }
	ctx := t.Context()
	ch, _ := s.CreateChannel(ctx, hookInput(srv.URL))
	if _, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindPasskeyOff, Severity: SeverityCrit, Channels: []string{ch.ID}}); err != nil {
		t.Fatal(err)
	}
	firing := func() []AlertIncident {
		f, _, _ := s.Incidents(ctx, 20)
		return f
	}
	step := func(name string, wantFiring int, wantSent int) {
		t.Helper()
		now = now.Add(time.Minute)
		s.Evaluate(ctx)
		if got := firing(); len(got) != wantFiring {
			t.Fatalf("%s: firing %v", name, got)
		}
		if got := h.events(); len(got) != wantSent {
			t.Fatalf("%s: sent %v", name, got)
		}
	}
	step("passkeys work", 0, 0)
	on = true
	step("domain gone", 1, 1)
	if f := firing()[0]; f.Title != "Passkeys stopped working: the password alone signs in again" || f.Link != "/settings#security" {
		t.Fatalf("incident %+v", f)
	}
	step("still gone", 1, 1)
	failure = errors.New("db busy")
	step("read failed", 1, 1)
	failure = nil
	on = false
	step("domain back", 0, 2)
	on = true
	step("gone again", 1, 3)
}
