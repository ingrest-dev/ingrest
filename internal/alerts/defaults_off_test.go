package alerts

import (
	"context"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestSiteDownOffByDefault(t *testing.T) {
	site := SiteTarget{ID: "s1", Name: "shop", Domains: []string{"shop.example.com"}}
	s := newTestService(t, Deps{
		Sites:     func(context.Context) ([]SiteTarget, error) { return []SiteTarget{site}, nil },
		ProbeHost: "probe.invalid",
	})
	ctx := t.Context()
	if err := s.seed(ctx); err != nil {
		t.Fatal(err)
	}
	rules, err := s.Rules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var id string
	for _, r := range rules {
		if r.Kind == KindSiteDown {
			id = r.ID
			if r.Enabled {
				t.Fatal("site_down seeded enabled")
			}
		}
	}
	if id == "" {
		t.Fatal("site_down not seeded")
	}
	probed := func(step string, want bool) {
		t.Helper()
		s.Evaluate(ctx)
		s.mu.Lock()
		_, got := s.probes[site.Name]
		s.mu.Unlock()
		if got != want {
			t.Fatalf("%s: probed %v, want %v", step, got, want)
		}
	}
	probed("fresh install", false)
	if _, err := s.SetRuleEnabled(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	probed("turned on", true)
	if _, err := s.SetRuleEnabled(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	reseed(t, s)
	for _, r := range mustRules(t, s) {
		if r.Kind == KindSiteDown && r.Enabled {
			t.Fatal("seed turned site_down back on")
		}
	}
	s.mu.Lock()
	clear(s.probes)
	s.mu.Unlock()
	probed("turned off again", false)
}

func mustRules(t *testing.T, s *Service) []AlertRule {
	t.Helper()
	rules, err := s.Rules(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return rules
}

func TestHostUnitsOffByDefault(t *testing.T) {
	calls := 0
	s := newTestService(t, Deps{FailedUnits: func(context.Context) ([]UnitTarget, error) {
		calls++
		return nil, nil
	}})
	ctx := t.Context()
	if err := s.seed(ctx); err != nil {
		t.Fatal(err)
	}
	var id string
	for _, r := range mustRules(t, s) {
		if r.Kind == KindHostUnits {
			id = r.ID
			if r.Enabled {
				t.Fatal("host_units seeded enabled")
			}
		}
	}
	if id == "" {
		t.Fatal("host_units not seeded")
	}
	runs := func(step string, want int) {
		t.Helper()
		s.Evaluate(ctx)
		if calls != want {
			t.Fatalf("%s: systemctl called %d times, want %d", step, calls, want)
		}
	}
	runs("fresh install", 0)
	if _, err := s.SetRuleEnabled(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	runs("turned on", 1)
	if _, err := s.SetRuleEnabled(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	reseed(t, s)
	for _, r := range mustRules(t, s) {
		if r.Kind == KindHostUnits && r.Enabled {
			t.Fatal("seed turned host_units back on")
		}
	}
	runs("turned off and seeded again", 1)
}

func reseed(t *testing.T, s *Service) {
	t.Helper()
	ctx := t.Context()
	before := len(mustRules(t, s))
	if err := s.deps.Store.Q.SetSetting(ctx, db.SetSettingParams{Key: seededKey, Value: "1", UpdatedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := s.seed(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.deps.Store.Q.GetSetting(ctx, seededKey); got != seedVersion {
		t.Fatalf("seed did not run: version %q", got)
	}
	if after := len(mustRules(t, s)); after != before {
		t.Fatalf("reseed changed rule count %d -> %d", before, after)
	}
}
