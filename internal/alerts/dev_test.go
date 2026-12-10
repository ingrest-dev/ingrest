package alerts

import (
	"net/http/httptest"
	"testing"
	"time"
)

func TestDevSettingsSequence(t *testing.T) {
	h := &hook{}
	srv := httptest.NewServer(h)
	defer srv.Close()
	now := time.Date(2026, 12, 11, 3, 0, 0, 0, time.UTC)
	var on []string
	s := newTestService(t, Deps{DevSettings: func() []string { return on }})
	s.now = func() time.Time { return now }
	ctx := t.Context()
	ch, _ := s.CreateChannel(ctx, hookInput(srv.URL))
	if _, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindDevSettings, Severity: SeverityCrit, Channels: []string{ch.ID}}); err != nil {
		t.Fatal(err)
	}
	step := func(name, wantDetail string, wantSent int) {
		t.Helper()
		now = now.Add(time.Minute)
		s.Evaluate(ctx)
		f, _, _ := s.Incidents(ctx, 20)
		switch {
		case wantDetail == "" && len(f) != 0:
			t.Fatalf("%s: firing %+v", name, f)
		case wantDetail != "" && (len(f) != 1 || f[0].Title != "Test settings are on" || f[0].Detail != wantDetail):
			t.Fatalf("%s: firing %+v, want %q", name, f, wantDetail)
		}
		if got := h.events(); len(got) != wantSent {
			t.Fatalf("%s: sent %d, want %d", name, len(got), wantSent)
		}
	}
	timers := "dev.firewall_confirm, dev.outbound_flush in /opt/ingrest/etc/config.yaml: they weaken sign-in limits or timers and are only for tests; remove them and restart the panel"
	step("no test settings", "", 0)
	on = []string{"firewall_confirm", "outbound_flush"}
	step("timers on", timers, 1)
	step("still on", timers, 1)
	on = nil
	step("removed", "", 2)
	on = []string{"insecure_skip_2fa"}
	step("second factor off", "dev.insecure_skip_2fa in /opt/ingrest/etc/config.yaml: they weaken sign-in limits or timers and are only for tests; remove them and restart the panel", 3)
}
