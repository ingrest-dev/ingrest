package shield

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/sites"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

type shRule struct {
	id       string
	disabled bool
	orphaned bool
	sites    []string
}

type shMachine struct {
	ctx     context.Context
	sites   *sites.Service
	sh      *Service
	conf    string
	siteIDs map[string]string
	names   []string
	modes   map[string]string
	rules   []shRule
	presets map[string][]string
	finger  bool
	attack  bool
	trusted atomic.Bool
	bots    string
	n       int
}

func newShMachine(t *testing.T) *shMachine {
	root := t.TempDir()
	st := storetest.OpenAt(t, filepath.Join(root, "db"))
	run := filepath.Join(root, "run")
	paths := edge.Paths{
		Conf: filepath.Join(root, "conf"), Certs: filepath.Join(root, "certs"), ACME: filepath.Join(root, "acme"),
		Sites: filepath.Join(root, "sites"), GeoIP: filepath.Join(root, "geoip"), Logs: filepath.Join(root, "logs"),
		Cache: filepath.Join(root, "cache"), Run: run, Upstreams: filepath.Join(run, "upstreams"), Listen: filepath.Join(run, "listen"),
		APISocket: filepath.Join(run, "api", "api.sock"),
	}
	svc := sites.NewService(st, edge.NewManager(paths, st, nil, edge.OSHost{}), noCerts{})
	m := &shMachine{ctx: t.Context(), sites: svc, conf: paths.Conf, siteIDs: map[string]string{}, modes: map[string]string{}, presets: map[string][]string{}}
	m.trusted.Store(true)
	m.bots = filepath.Join(root, "bots.json")
	if err := os.WriteFile(m.bots, []byte(`{"providers":{},"trusted":["66.249.64.0/27","2001:db8:b07::/48"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	m.sh = NewService(st, Deps{
		Sites:       svc,
		Allowlist:   func(context.Context) ([]string, error) { return []string{"192.0.2.10"}, nil },
		GeoIP:       func(context.Context) (string, string) { return "/geo/country.mmdb", "" },
		Now:         func() time.Time { return time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC) },
		BotsFile:    m.bots,
		TrustedBots: func(context.Context) bool { return m.trusted.Load() },
	})
	svc.SetGuard(m.sh.SitesGuard)
	for _, name := range []string{"app", "shop"} {
		if err := m.createSite(name); err != nil {
			t.Fatal(err)
		}
	}
	return m
}

func (m *shMachine) createSite(name string) error {
	res, err := m.sites.Create(m.ctx, sites.Site{Name: name, Type: sites.TypeProxy, Enabled: true, Spec: sites.Spec{
		Domains:   []string{name + ".example.com"},
		Upstreams: []sites.Upstream{{Name: "app", Servers: []sites.Server{{Address: "127.0.0.1:8080"}}}},
		Proxy:     &sites.Proxy{Upstream: "app"},
	}}, sudo)
	if err != nil {
		return err
	}
	m.siteIDs[name] = res.Site.ID
	m.names = append(m.names, name)
	return nil
}

func (m *shMachine) ids() []string {
	out := make([]string, 0, len(m.names))
	for _, n := range m.names {
		out = append(out, m.siteIDs[n])
	}
	return out
}

func (m *shMachine) snapshot(t *rapid.T) string {
	cfg, err := m.sh.Config(m.ctx)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(cfg)
	h := sha256.New()
	h.Write(raw)
	dir := filepath.Join(m.conf, "current")
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, _ := os.ReadFile(path)
		fmt.Fprintf(h, "%s\x00%s\x00", strings.TrimPrefix(path, dir), b)
		return nil
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (m *shMachine) read(t *rapid.T, rel string) string {
	b, err := os.ReadFile(filepath.Join(m.conf, "current", rel))
	if errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (m *shMachine) opts(t *rapid.T) Options {
	return Options{Actor: "test", Sudo: true, DryRun: rapid.IntRange(0, 4).Draw(t, "dry run") == 0}
}

func (m *shMachine) do(t *rapid.T, opts Options, ok bool, what string, fn func() (*Result, error)) *Result {
	t.Helper()
	before := m.snapshot(t)
	res, err := fn()
	if !ok {
		if err == nil {
			t.Fatalf("%s accepted", what)
		}
		if m.snapshot(t) != before {
			t.Fatalf("refused %s (%v) changed state", what, err)
		}
		return nil
	}
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if opts.DryRun && m.snapshot(t) != before {
		t.Fatalf("dry run of %s changed state", what)
	}
	return res
}

func (m *shMachine) drawRule(t *rapid.T) (ShieldRule, bool) {
	m.n++
	r := ShieldRule{Name: rapid.SampledFrom([]string{"r", "правило", "  spaced "}).Draw(t, "name") + fmt.Sprint(m.n)}
	ok := true
	switch rapid.IntRange(0, 7).Draw(t, "template") {
	case 0:
		r.Action, r.Conditions = ActionBlock, []ShieldCondition{{Field: "path", Op: "starts", Values: []string{"/admin", "/wp-login.php"}}}
		r.Ban = rapid.Bool().Draw(t, "ban")
	case 1:
		key := rapid.SampledFrom([]string{"", "ip", "ip_path", "header", "ja4"}).Draw(t, "key")
		r.Action, r.Conditions = ActionLimit, []ShieldCondition{{Field: "path", Op: "starts", Values: []string{"/api"}}}
		r.Limit = &ShieldLimit{Requests: rapid.SampledFrom([]int{1, 10, 600}).Draw(t, "requests"), Per: rapid.SampledFrom([]string{"second", "minute"}).Draw(t, "per"), Key: key}
		if key == "header" {
			r.Limit.Header = "X-Api-Key"
		}
	case 2:
		r.Action, r.Conditions = ActionChallenge, []ShieldCondition{{Field: "country", Op: "in", Values: []string{"XA", "XB"}}}
	case 3:
		r.Action, r.Conditions = ActionAllow, []ShieldCondition{{Field: "ip", Op: "in", Values: []string{"192.0.2.0/24", "2001:db8::/32"}}}
	case 4:
		r.Action, r.Conditions = ActionBlock, []ShieldCondition{{Field: "asn", Op: "in", Values: []string{"64496"}}}
	case 5:
		r.Action, r.Conditions = ActionBlock, []ShieldCondition{{Field: "tls", Op: "in", Values: []string{"python"}}, {Field: "method", Op: "in", Values: []string{"POST"}}}
	case 6:
		r.Action, r.Conditions = ActionLimit, []ShieldCondition{{Field: "path", Op: "eq", Values: []string{"/login"}}}
		ok = false
	case 7:
		r.Action, r.Conditions = ActionBlock, []ShieldCondition{{Field: "user_agent", Op: "matches", Values: []string{"(curl"}}}
		ok = false
	}
	r.LogOnly = rapid.IntRange(0, 3).Draw(t, "log only") == 0
	r.Disabled = rapid.IntRange(0, 3).Draw(t, "disabled") == 0
	for _, id := range m.ids() {
		if rapid.IntRange(0, 2).Draw(t, "scoped "+id) == 0 {
			r.Sites = append(r.Sites, id)
		}
	}
	if rapid.IntRange(0, 9).Draw(t, "unknown site") == 0 {
		r.Sites = append(r.Sites, "01a16e00-0000-7000-8000-00000000dead")
		ok = false
	}
	return r, ok
}

func (m *shMachine) ruleIndex(t *rapid.T) int {
	if len(m.rules) == 0 {
		t.Skip("no rules")
	}
	return rapid.IntRange(0, len(m.rules)-1).Draw(t, "rule")
}

func (m *shMachine) actions() map[string]func(*rapid.T) {
	return map[string]func(*rapid.T){
		"createRule": func(t *rapid.T) {
			r, ok := m.drawRule(t)
			opts := m.opts(t)
			res := m.do(t, opts, ok, "create rule", func() (*Result, error) { return m.sh.CreateRule(m.ctx, opts, r) })
			if res != nil && !opts.DryRun {
				sorted := slices.Clone(r.Sites)
				slices.Sort(sorted)
				m.rules = append(m.rules, shRule{id: res.Rule.ID, disabled: r.Disabled, sites: sorted})
			}
		},
		"updateRule": func(t *rapid.T) {
			i := m.ruleIndex(t)
			r, ok := m.drawRule(t)
			ok = ok && (!m.rules[i].orphaned || len(r.Sites) > 0 || r.Disabled)
			opts := m.opts(t)
			res := m.do(t, opts, ok, "update rule", func() (*Result, error) { return m.sh.UpdateRule(m.ctx, opts, m.rules[i].id, r) })
			if res != nil && !opts.DryRun {
				sorted := slices.Clone(r.Sites)
				slices.Sort(sorted)
				orphaned := m.rules[i].orphaned && len(sorted) == 0
				m.rules[i] = shRule{id: m.rules[i].id, disabled: r.Disabled || orphaned, orphaned: orphaned, sites: sorted}
			}
		},
		"toggleRule": func(t *rapid.T) {
			i := m.ruleIndex(t)
			on := rapid.Bool().Draw(t, "on")
			opts := m.opts(t)
			ok := !on || !m.rules[i].orphaned
			res := m.do(t, opts, ok, "toggle rule", func() (*Result, error) { return m.sh.SetRuleEnabled(m.ctx, opts, m.rules[i].id, on) })
			if res != nil && !opts.DryRun {
				m.rules[i].disabled = !on
			}
		},
		"deleteRule": func(t *rapid.T) {
			i := m.ruleIndex(t)
			opts := m.opts(t)
			if m.do(t, opts, true, "delete rule", func() (*Result, error) { return m.sh.DeleteRule(m.ctx, opts, m.rules[i].id) }) != nil && !opts.DryRun {
				m.rules = slices.Delete(m.rules, i, i+1)
			}
		},
		"orderRules": func(t *rapid.T) {
			cfg, err := m.sh.Config(m.ctx)
			if err != nil {
				t.Fatal(err)
			}
			if len(cfg.Rules) < 2 {
				t.Skip("one rule")
			}
			ids := make([]string, 0, len(cfg.Rules))
			for _, r := range cfg.Rules {
				ids = append(ids, r.ID)
			}
			perm := rapid.Permutation(ids).Draw(t, "order")
			ok := true
			if rapid.IntRange(0, 5).Draw(t, "broken order") == 0 {
				perm[0] = perm[1]
				ok = false
			}
			opts := m.opts(t)
			if m.do(t, opts, ok, "order rules", func() (*Result, error) { return m.sh.OrderRules(m.ctx, opts, perm) }) != nil && !opts.DryRun {
				pos := map[string]int{}
				for i, id := range perm {
					pos[id] = i
				}
				slices.SortStableFunc(m.rules, func(a, b shRule) int { return pos[a.id] - pos[b.id] })
			}
		},
		"siteMode": func(t *rapid.T) {
			if len(m.names) == 0 {
				t.Skip("no sites")
			}
			id := m.siteIDs[rapid.SampledFrom(m.names).Draw(t, "site")]
			mode := rapid.SampledFrom([]string{ModeOff, ModeOn, ModeLog, ModeChallenge, "loud"}).Draw(t, "mode")
			opts := m.opts(t)
			if m.do(t, opts, mode != "loud", "site mode "+mode, func() (*Result, error) { return m.sh.SetSiteMode(m.ctx, opts, id, mode) }) != nil && !opts.DryRun {
				if mode == ModeOff {
					delete(m.modes, id)
				} else {
					m.modes[id] = mode
				}
			}
		},
		"preset": func(t *rapid.T) {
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
			ok := !on || scope.All || len(scope.Sites) > 0
			if m.do(t, opts, ok, "preset "+key, func() (*Result, error) { return m.sh.SetPreset(m.ctx, opts, key, on, scope) }) != nil && !opts.DryRun {
				delete(m.presets, key)
				if on {
					sorted := slices.Clone(scope.Sites)
					slices.Sort(sorted)
					m.presets[key] = append([]string{}, sorted...)
				}
			}
		},
		"challenge": func(t *rapid.T) {
			c := Challenge{Bits: rapid.SampledFrom([]int{9, 10, 17, 24}).Draw(t, "bits"), TTL: rapid.SampledFrom([]int{300, 86400, 299}).Draw(t, "ttl")}
			opts := m.opts(t)
			m.do(t, opts, c.Bits >= 10 && c.TTL >= 300, "challenge", func() (*Result, error) { return m.sh.SetChallenge(m.ctx, opts, c) })
		},
		"fingerprints": func(t *rapid.T) {
			on := rapid.Bool().Draw(t, "on")
			opts := m.opts(t)
			if m.do(t, opts, true, "fingerprints", func() (*Result, error) { return m.sh.SetFingerprints(m.ctx, opts, on) }) != nil && !opts.DryRun {
				m.finger = on
			}
		},
		"trustedBots": func(t *rapid.T) {
			m.trusted.Store(!m.trusted.Load())
			if err := m.sh.TrustedBotsChanged(m.ctx); err != nil {
				t.Fatalf("trusted bots switch: %v", err)
			}
			if _, err := m.sh.mutate(m.ctx, Options{Actor: "test"}, "edge refresh", func(*Config) (*ShieldRule, error) { return nil, nil }); err != nil {
				t.Fatalf("render after the switch: %v", err)
			}
		},
		"attack": func(t *rapid.T) {
			minutes := rapid.SampledFrom([]int{0, 30, 1441}).Draw(t, "minutes")
			opts := m.opts(t)
			if m.do(t, opts, minutes <= 1440, "attack", func() (*Result, error) { return m.sh.SetAttack(m.ctx, opts, minutes) }) != nil && !opts.DryRun {
				m.attack = minutes > 0
			}
		},
		"createSite": func(t *rapid.T) {
			var free []string
			for _, n := range []string{"app", "shop", "blog", "docs-site"} {
				if _, ok := m.siteIDs[n]; !ok {
					free = append(free, n)
				}
			}
			if len(free) == 0 {
				t.Skip("all sites exist")
			}
			if err := m.createSite(rapid.SampledFrom(free).Draw(t, "new site")); err != nil {
				t.Fatal(err)
			}
		},
		"deleteSite": func(t *rapid.T) {
			if len(m.names) == 0 {
				t.Skip("no sites")
			}
			name := rapid.SampledFrom(m.names).Draw(t, "site")
			id := m.siteIDs[name]
			if _, err := m.sites.Delete(m.ctx, id, sudo); err != nil {
				t.Fatal(err)
			}
			delete(m.siteIDs, name)
			m.names = slices.DeleteFunc(m.names, func(n string) bool { return n == name })
			delete(m.modes, id)
			for i := range m.rules {
				r := &m.rules[i]
				if len(r.sites) > 0 {
					r.sites = slices.DeleteFunc(r.sites, func(s string) bool { return s == id })
					if len(r.sites) == 0 {
						r.disabled, r.orphaned = true, true
					}
				}
			}
			for key, scope := range m.presets {
				if len(scope) > 0 {
					m.presets[key] = slices.DeleteFunc(scope, func(s string) bool { return s == id })
				}
			}
		},
		"": func(t *rapid.T) { m.check(t) },
	}
}

func (m *shMachine) check(t *rapid.T) {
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
	again, _ := clone(eff)
	err = validateConfig(&again, list)
	a, _ := json.Marshal(again)
	b, _ := json.Marshal(eff)
	if err != nil || string(a) != string(b) {
		t.Fatalf("validation is not stable: %v\n%+v\n%+v", err, eff, again)
	}

	var user []shRule
	managed := map[string][]string{}
	for _, r := range eff.Rules {
		if r.Managed != "" {
			key := PresetOf(r.Managed)
			if prev, ok := managed[key]; ok && !slices.Equal(prev, r.Sites) {
				t.Fatalf("preset %s rules disagree on sites: %v %v", key, prev, r.Sites)
			}
			managed[key] = append([]string{}, r.Sites...)
			continue
		}
		user = append(user, shRule{id: r.ID, disabled: r.Disabled, orphaned: r.Orphaned, sites: r.Sites})
	}
	norm := func(rs []shRule) []shRule {
		if len(rs) == 0 {
			return nil
		}
		out := slices.Clone(rs)
		for i := range out {
			if len(out[i].sites) == 0 {
				out[i].sites = nil
			}
		}
		return out
	}
	if !reflect.DeepEqual(norm(user), norm(m.rules)) {
		t.Fatalf("rules %+v, want %+v", user, m.rules)
	}
	wantPresets := map[string][]string{}
	for k, v := range m.presets {
		wantPresets[k] = append([]string{}, v...)
	}
	if !reflect.DeepEqual(managed, wantPresets) {
		t.Fatalf("preset rules %v, want %v", managed, wantPresets)
	}
	modes := map[string]string{}
	maps := eff.Sites
	for k, v := range maps {
		modes[k] = v
	}
	if !reflect.DeepEqual(modes, m.modes) {
		t.Fatalf("site modes %v, want %v", modes, m.modes)
	}
	if eff.Fingerprints != m.finger || (eff.Attack != nil) != m.attack {
		t.Fatalf("fingerprints %v, attack %v", eff.Fingerprints, eff.Attack)
	}

	res, err := m.sh.mutate(m.ctx, Options{Actor: "test", DryRun: true}, "check", func(*Config) (*ShieldRule, error) { return nil, nil })
	if err != nil {
		t.Fatalf("re-render: %v", err)
	}
	if res.Changed {
		t.Fatalf("files on disk differ from a fresh render:\n%s", res.Diff)
	}

	guard := m.read(t, sites.GuardFile)
	g := NewGuard(eff, Env{Country: "/geo/country.mmdb", Now: m.sh.deps.Now(), TrustedBots: m.trusted.Load(), Bots: LoadBots(m.bots)})
	if !m.trusted.Load() && strings.Contains(guard, "$sh_tbot") || strings.Contains(guard, "map $ingrest_country $sh_r") && m.trusted.Load() || strings.Contains(guard, "map $sh_country $sh_r") && !m.trusted.Load() {
		t.Fatalf("switch %v, conditions read the wrong country:\n%s", m.trusted.Load(), guard)
	}
	modeOf := func(id string) string {
		if m.attack {
			return ModeChallenge
		}
		return m.modes[id]
	}
	for _, r := range eff.Rules {
		want := false
		if !r.Disabled && g.Inactive(r) == "" {
			for _, s := range list {
				if modeOf(s.ID) != "" && (len(r.Sites) == 0 || slices.Contains(r.Sites, s.ID)) {
					want = true
				}
			}
		}
		if got := strings.Contains(guard, r.ID+":"); got != want {
			t.Fatalf("rule %s %+v rendered %v, want %v\n%s", r.Name, r, got, want, guard)
		}
	}
	for _, s := range list {
		conf := m.read(t, filepath.Join("http.d", s.Name+".conf"))
		for _, z := range zoneRe.FindAllStringSubmatch(conf, -1) {
			if !strings.Contains(guard, "zone="+z[1]+":") {
				t.Fatalf("site %s uses zone %s with no declaration", s.Name, z[1])
			}
		}
		mode := modeOf(s.ID)
		applies := false
		for _, r := range eff.Rules {
			if !r.Disabled && g.Inactive(r) == "" && (len(r.Sites) == 0 || slices.Contains(r.Sites, s.ID)) {
				applies = true
			}
		}
		want := mode != "" && (applies || mode == ModeChallenge)
		if want && mode == ModeChallenge {
			keys, lines, fallback := siteMap(t, guard, s.Name)
			rules := strings.Repeat("0", strings.Count(keys, "$sh_r"))
			if m.trusted.Load() {
				if v := mapValue(t, lines, fallback, "01"+rules); v != "" {
					t.Fatalf("site %s challenges a trusted bot: %q", s.Name, v)
				}
				rules = "0" + rules
			}
			if v := mapValue(t, lines, fallback, "0"+rules); v != "challenge:challenge" {
				t.Fatalf("site %s skips the challenge for a visitor: %q", s.Name, v)
			}
		}
		if got := strings.Contains(conf, "set $shield "+siteVar(s.Name)+";"); got != want {
			var lines []string
			for l := range strings.Lines(conf) {
				if strings.Contains(l, "shield") || strings.Contains(l, "sh_") {
					lines = append(lines, l)
				}
			}
			t.Fatalf("site %s mode %q rules apply %v: shield var %v\n%s", s.Name, mode, applies, got, strings.Join(lines, ""))
		}
	}
}

func TestShieldRandomEdits(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		m := newShMachine(t)
		rt.Repeat(m.actions())
	})
}
