package shield

import (
	"errors"
	"fmt"
	"maps"
	"testing"

	"pgregory.net/rapid"

	"github.com/ingrest-dev/ingrest/internal/racetest"
	"github.com/ingrest-dev/ingrest/internal/sites"
)

func (m *shMachine) resync(t *rapid.T) {
	t.Helper()
	cfg, err := m.sh.Config(m.ctx)
	if err != nil {
		t.Fatal(err)
	}
	list, err := m.sites.List(m.ctx)
	if err != nil {
		t.Fatal(err)
	}
	eff, err := clone(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateConfig(&eff, list); err != nil {
		t.Fatalf("saved config is refused on the next save: %v", err)
	}
	m.siteIDs, m.names = map[string]string{}, nil
	for _, s := range list {
		m.siteIDs[s.Name] = s.ID
		m.names = append(m.names, s.Name)
	}
	m.rules, m.presets = nil, map[string][]string{}
	for _, r := range eff.Rules {
		if r.Managed != "" {
			m.presets[PresetOf(r.Managed)] = append([]string{}, r.Sites...)
			continue
		}
		m.rules = append(m.rules, shRule{id: r.ID, disabled: r.Disabled, orphaned: r.Orphaned, sites: r.Sites})
	}
	m.modes = maps.Clone(eff.Sites)
	if m.modes == nil {
		m.modes = map[string]string{}
	}
	m.finger, m.attack = eff.Fingerprints, eff.Attack != nil
}

func expect(err error, bad bool, ok ...error) error {
	if bad && err == nil {
		return errors.New("invalid input accepted")
	}
	return allowed(err, ok...)
}

func allowed(err error, ok ...error) error {
	if err == nil {
		return nil
	}
	for _, e := range ok {
		if errors.Is(err, e) {
			return nil
		}
	}
	return err
}

func (m *shMachine) drawConcurrent(t *rapid.T, taken map[string]bool) (string, func() error) {
	ops := []string{"createRule", "preset", "challenge", "fingerprints", "attack", "trustedBots"}
	if len(m.rules) > 0 {
		ops = append(ops, "updateRule", "toggleRule", "deleteRule")
	}
	if len(m.rules) > 1 {
		ops = append(ops, "orderRules")
	}
	var free []string
	for _, n := range []string{"app", "shop", "blog", "docs-site"} {
		if _, ok := m.siteIDs[n]; !ok && !taken[n] {
			free = append(free, n)
		}
	}
	if len(free) > 0 {
		ops = append(ops, "createSite")
	}
	if len(m.names) > 0 {
		ops = append(ops, "deleteSite", "siteMode")
	}
	soft := []error{ErrInvalid, ErrNotFound}
	ruleID := func() string { return m.rules[rapid.IntRange(0, len(m.rules)-1).Draw(t, "rule")].id }
	op := rapid.SampledFrom(ops).Draw(t, "op")
	switch op {
	case "createRule":
		r, ok := m.drawRule(t)
		opts := m.opts(t)
		return op, func() error {
			_, err := m.sh.CreateRule(m.ctx, opts, r)
			return expect(err, !ok, soft...)
		}
	case "updateRule":
		id := ruleID()
		r, ok := m.drawRule(t)
		opts := m.opts(t)
		return op, func() error {
			_, err := m.sh.UpdateRule(m.ctx, opts, id, r)
			return expect(err, !ok, soft...)
		}
	case "toggleRule":
		id, on, opts := ruleID(), rapid.Bool().Draw(t, "on"), m.opts(t)
		return op, func() error {
			_, err := m.sh.SetRuleEnabled(m.ctx, opts, id, on)
			return allowed(err, soft...)
		}
	case "deleteRule":
		id, opts := ruleID(), m.opts(t)
		return op, func() error {
			_, err := m.sh.DeleteRule(m.ctx, opts, id)
			return allowed(err, soft...)
		}
	case "orderRules":
		cfg, err := m.sh.Config(m.ctx)
		if err != nil {
			t.Fatal(err)
		}
		ids := make([]string, 0, len(cfg.Rules))
		for _, r := range cfg.Rules {
			ids = append(ids, r.ID)
		}
		perm, opts := rapid.Permutation(ids).Draw(t, "order"), m.opts(t)
		return op, func() error {
			_, err := m.sh.OrderRules(m.ctx, opts, perm)
			return allowed(err, soft...)
		}
	case "siteMode":
		id := m.siteIDs[rapid.SampledFrom(m.names).Draw(t, "site")]
		mode := rapid.SampledFrom([]string{ModeOff, ModeOn, ModeLog, ModeChallenge, "loud"}).Draw(t, "mode")
		opts := m.opts(t)
		return op, func() error {
			_, err := m.sh.SetSiteMode(m.ctx, opts, id, mode)
			return expect(err, mode == "loud", soft...)
		}
	case "preset":
		key := rapid.SampledFrom([]string{"generic", "wordpress-probes", "api"}).Draw(t, "preset")
		on := rapid.Bool().Draw(t, "on")
		var scope PresetScope
		if rapid.Bool().Draw(t, "all sites") {
			scope.All = true
		} else {
			for _, id := range m.ids() {
				if rapid.Bool().Draw(t, "preset site "+id) {
					scope.Sites = append(scope.Sites, id)
				}
			}
		}
		opts := m.opts(t)
		return op, func() error {
			_, err := m.sh.SetPreset(m.ctx, opts, key, on, scope)
			return expect(err, on && !scope.All && len(scope.Sites) == 0, soft...)
		}
	case "challenge":
		c := Challenge{Bits: rapid.SampledFrom([]int{9, 10, 17, 24}).Draw(t, "bits"), TTL: rapid.SampledFrom([]int{300, 86400, 299}).Draw(t, "ttl")}
		opts := m.opts(t)
		return op, func() error {
			_, err := m.sh.SetChallenge(m.ctx, opts, c)
			return expect(err, c.Bits < 10 || c.TTL < 300, soft...)
		}
	case "fingerprints":
		on, opts := rapid.Bool().Draw(t, "on"), m.opts(t)
		return op, func() error {
			_, err := m.sh.SetFingerprints(m.ctx, opts, on)
			return err
		}
	case "attack":
		minutes := rapid.SampledFrom([]int{0, 30, 1441}).Draw(t, "minutes")
		opts := m.opts(t)
		return op, func() error {
			_, err := m.sh.SetAttack(m.ctx, opts, minutes)
			return expect(err, minutes > 1440, soft...)
		}
	case "trustedBots":
		return op, func() error {
			m.trusted.Store(!m.trusted.Load())
			return m.refresh()
		}
	case "createSite":
		name := rapid.SampledFrom(free).Draw(t, "new site")
		taken[name] = true
		return op, func() error {
			_, err := m.sites.Create(m.ctx, sites.Site{Name: name, Type: sites.TypeProxy, Enabled: true, Spec: sites.Spec{
				Domains:   []string{name + ".example.com"},
				Upstreams: []sites.Upstream{{Name: "app", Servers: []sites.Server{{Address: "127.0.0.1:8080"}}}},
				Proxy:     &sites.Proxy{Upstream: "app"},
			}}, sudo)
			return err
		}
	default:
		id := m.siteIDs[rapid.SampledFrom(m.names).Draw(t, "site")]
		return op, func() error {
			_, err := m.sites.Delete(m.ctx, id, sudo)
			return allowed(err, sites.ErrNotFound)
		}
	}
}

func TestShieldConcurrentEdits(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		m := newShMachine(t)
		for step := range rapid.IntRange(2, 4).Draw(rt, "batches") {
			m.resync(rt)
			n := rapid.IntRange(2, 4).Draw(rt, fmt.Sprintf("batch %d", step))
			taken := map[string]bool{}
			names := make([]string, n)
			fns := make([]func(), n)
			errs := make([]error, n)
			for i := range n {
				var op func() error
				names[i], op = m.drawConcurrent(rt, taken)
				fns[i] = func() { errs[i] = op() }
			}
			racetest.Together(fns...)
			for i, err := range errs {
				if err != nil {
					rt.Fatalf("%s in batch %v: %v", names[i], names, err)
				}
			}
			m.resync(rt)
			m.check(rt)
		}
	})
}
