package egress

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/ingrest-dev/ingrest/internal/resolver"
)

type egRule struct {
	workload, name, action, note string
	answers                      []string
	enabled                      bool
}

type egPolicy struct {
	mode           string
	domains, cidrs []string
}

type egMachine struct {
	t         *testing.T
	w         *world
	rules     map[string]egRule
	policies  map[string]egPolicy
	upstreams []string
	failing   bool
	dirty     bool
}

func newEgMachine(t *testing.T) *egMachine {
	w := newWorld(t)
	w.state(t, dnsOn)
	if err := w.s.pushConfig(t.Context()); err != nil {
		t.Fatal(err)
	}
	return &egMachine{t: t, w: w, rules: map[string]egRule{}, policies: map[string]egPolicy{}, upstreams: []string{"192.168.1.1"}}
}

func (m *egMachine) fail(t *rapid.T) {
	m.failing = rapid.IntRange(0, 4).Draw(t, "fail") == 0
	m.w.reloadErr = m.failing && rapid.Bool().Draw(t, "reload fails")
	nftFails := m.failing && !m.w.reloadErr
	m.w.h.fail = func(call string) error {
		if nftFails && strings.HasPrefix(call, "nft ") {
			return errHost
		}
		return nil
	}
}

func (m *egMachine) heal() {
	m.failing, m.w.reloadErr = false, false
	m.w.h.fail = nil
}

func (m *egMachine) drawRule(t *rapid.T) (OutboundRuleInput, bool) {
	in := OutboundRuleInput{
		Workload: rapid.SampledFrom([]string{"", "container:web", "stack:shop", "rootless:alice", "container:a\x00b"}).Draw(t, "workload"),
		Name:     rapid.SampledFrom([]string{"ads.example", "*.tracker.example", "Example.COM.", "-bad.example", "a_b.example"}).Draw(t, "name"),
		Action:   rapid.SampledFrom([]string{"block", "override", "allow"}).Draw(t, "action"),
		Note:     rapid.SampledFrom([]string{"", "pin\x1b[2J", "заметка"}).Draw(t, "note"),
		Enabled:  rapid.Bool().Draw(t, "enabled"),
	}
	if in.Action == "override" {
		in.Answers = []string{rapid.SampledFrom([]string{"192.0.2.1", " 2001:db8::1 ", "fe80::1%eth0", ""}).Draw(t, "answer")}
	}
	ok := in.Workload != "container:a\x00b" && in.Name != "-bad.example" && in.Action != "allow"
	if in.Action == "override" && (in.Answers[0] == "" || strings.Contains(in.Answers[0], "%")) {
		ok = false
	}
	return in, ok
}

func expected(in OutboundRuleInput) egRule {
	n := in
	n.Answers = slices.Clone(in.Answers)
	if err := n.normalize(); err != nil {
		panic(err)
	}
	return egRule{workload: n.Workload, name: n.Name, action: n.Action, note: n.Note, answers: n.Answers, enabled: n.Enabled}
}

func (m *egMachine) ruleID(t *rapid.T) string {
	if len(m.rules) == 0 {
		t.Skip("no rules")
	}
	return rapid.SampledFrom(slices.Sorted(maps.Keys(m.rules))).Draw(t, "rule")
}

func (m *egMachine) result(t *rapid.T, what string, ok bool, err error) bool {
	t.Helper()
	defer m.heal()
	switch {
	case !ok:
		if err == nil {
			t.Fatalf("%s accepted", what)
		}
		return false
	case m.failing:
		m.dirty = m.dirty || err != nil
		return err == nil
	case err != nil:
		t.Fatalf("%s: %v", what, err)
	}
	return true
}

func (m *egMachine) actions() map[string]func(*rapid.T) {
	ctx := m.t.Context()
	return map[string]func(*rapid.T){
		"createRule": func(t *rapid.T) {
			in, ok := m.drawRule(t)
			m.fail(t)
			r, err := m.w.s.CreateRule(ctx, in)
			if m.result(t, "create rule", ok, err) {
				m.rules[r.ID] = expected(in)
			}
		},
		"updateRule": func(t *rapid.T) {
			id := m.ruleID(t)
			in, ok := m.drawRule(t)
			m.fail(t)
			_, err := m.w.s.UpdateRule(ctx, id, in)
			if m.result(t, "update rule", ok, err) {
				m.rules[id] = expected(in)
			}
		},
		"toggleRule": func(t *rapid.T) {
			id := m.ruleID(t)
			r := m.rules[id]
			in := OutboundRuleInput{Workload: r.workload, Name: r.name, Action: r.action, Answers: slices.Clone(r.answers), Note: r.note, Enabled: !r.enabled}
			m.fail(t)
			_, err := m.w.s.UpdateRule(ctx, id, in)
			if m.result(t, "toggle rule", true, err) {
				r.enabled = !r.enabled
				m.rules[id] = r
			}
		},
		"deleteRule": func(t *rapid.T) {
			id := m.ruleID(t)
			m.fail(t)
			if m.result(t, "delete rule", true, m.w.s.DeleteRule(ctx, id)) {
				delete(m.rules, id)
			}
		},
		"savePolicy": func(t *rapid.T) {
			workload := rapid.SampledFrom([]string{"container:web", "stack:shop", "rootless:alice", "host"}).Draw(t, "workload")
			in := OutboundPolicyInput{Mode: rapid.SampledFrom([]string{ModeOff, ModeReport, ModeEnforce, "loud"}).Draw(t, "mode"), Domains: []string{}, CIDRs: []string{}}
			if rapid.Bool().Draw(t, "domain") {
				in.Domains = append(in.Domains, rapid.SampledFrom([]string{"ok.test", " API.example ", "bad domain"}).Draw(t, "domain value"))
			}
			if rapid.Bool().Draw(t, "cidr") {
				in.CIDRs = append(in.CIDRs, rapid.SampledFrom([]string{"203.0.113.0/24", " 2001:db8::5 ", "nope"}).Draw(t, "cidr value"))
			}
			ok := in.Mode != "loud" && (workload == "container:web" || workload == "stack:shop") &&
				!slices.Contains(in.Domains, "bad domain") && !slices.Contains(in.CIDRs, "nope")
			want := egPolicy{mode: in.Mode, domains: []string{}, cidrs: []string{}}
			for _, d := range in.Domains {
				want.domains = append(want.domains, strings.ToLower(strings.TrimSpace(d)))
			}
			for _, c := range in.CIDRs {
				want.cidrs = append(want.cidrs, strings.TrimSpace(c))
			}
			m.fail(t)
			_, err := m.w.s.SavePolicy(ctx, workload, in)
			if m.result(t, "save policy", ok, err) {
				m.policies[workload] = want
			}
		},
		"deletePolicy": func(t *rapid.T) {
			workload := rapid.SampledFrom([]string{"container:web", "stack:shop"}).Draw(t, "workload")
			_, had := m.policies[workload]
			m.fail(t)
			err := m.w.s.DeletePolicy(ctx, workload)
			if !had {
				m.heal()
				if !errors.Is(err, ErrNotFound) {
					t.Fatalf("delete of a missing policy: %v", err)
				}
				return
			}
			if m.result(t, "delete policy", true, err) {
				delete(m.policies, workload)
			}
		},
		"saveDNS": func(t *rapid.T) {
			d := defaults().DNSConfig
			up := rapid.SampledFrom([]string{"192.168.1.1", "tls://dns.example.com", "9.9.9.9", "ftp://dns.example.com"}).Draw(t, "upstream")
			d.Upstreams = []string{up}
			ok := up != "ftp://dns.example.com"
			m.fail(t)
			if m.w.h.fail != nil && !m.w.reloadErr {
				m.heal()
			}
			_, err := m.w.s.SaveDNS(ctx, d)
			if m.result(t, "save dns", ok, err) {
				m.upstreams = []string{up}
			}
		},
		"restart": func(t *rapid.T) {
			m.w.restartPanel(m.t)
		},
		"": func(t *rapid.T) { m.check(t) },
	}
}

func (m *egMachine) check(t *rapid.T) {
	t.Helper()
	ctx := m.t.Context()
	if m.dirty {
		st, err := m.w.s.load(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !m.w.s.tables.ready() || m.w.s.enforcing(ctx) {
			m.w.s.refreshTables(ctx, st)
		}
		m.dirty = false
	}
	list, err := m.w.s.Rules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]egRule{}
	for _, r := range list {
		got[r.ID] = egRule{workload: r.Workload, name: r.Name, action: r.Action, note: r.Note, answers: r.Answers, enabled: r.Enabled}
	}
	if !reflect.DeepEqual(got, m.rules) {
		t.Fatalf("rules %+v, want %+v", got, m.rules)
	}
	pols, err := m.w.s.Policies(ctx)
	if err != nil {
		t.Fatal(err)
	}
	gotPol := map[string]egPolicy{}
	for _, p := range pols {
		gotPol[p.Workload] = egPolicy{mode: p.Mode, domains: p.Domains, cidrs: p.CIDRs}
	}
	if !reflect.DeepEqual(gotPol, m.policies) {
		t.Fatalf("policies %+v, want %+v", gotPol, m.policies)
	}
	st, err := m.w.s.load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(st.DNSConfig.Upstreams, m.upstreams) {
		t.Fatalf("upstreams %v, want %v", st.DNSConfig.Upstreams, m.upstreams)
	}

	raw, err := os.ReadFile(m.w.s.configPath())
	if err != nil {
		t.Fatal(err)
	}
	var cfg resolver.Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	if string(raw) != m.w.loaded {
		if err := m.w.s.pushConfig(ctx); err != nil {
			t.Fatalf("retry of the resolver reload: %v", err)
		}
		if b, _ := os.ReadFile(m.w.s.configPath()); string(b) != m.w.loaded {
			t.Fatal("the resolver never got the saved config")
		}
	}
	wantRules := map[string]resolver.Rule{}
	for id, r := range m.rules {
		if r.enabled {
			wantRules[id] = resolver.Rule{ID: id, Workload: r.workload, Name: r.name, Action: r.action, Answers: slices.Clip(append([]string{}, r.answers...))}
		}
	}
	gotRules := map[string]resolver.Rule{}
	for _, r := range cfg.Rules {
		r.Answers = slices.Clip(append([]string{}, r.Answers...))
		gotRules[r.ID] = r
	}
	if !reflect.DeepEqual(gotRules, wantRules) {
		t.Fatalf("resolver rules %+v, want %+v", gotRules, wantRules)
	}
	for _, r := range cfg.Rules {
		if resolver.Match(cfg.Rules, r.Workload, strings.TrimPrefix(r.Name, "*.")+".") == nil {
			t.Fatalf("resolver rule %+v matches nothing", r)
		}
	}
	if !slices.Equal(cfg.Upstreams, m.upstreams) {
		t.Fatalf("resolver upstreams %v, want %v", cfg.Upstreams, m.upstreams)
	}
	enforce := map[string]bool{}
	for w, p := range m.policies {
		if p.mode == ModeEnforce {
			enforce[w] = true
			if e, ok := cfg.Enforce[w]; !ok || !slices.Equal(e.Domain, p.domains) {
				t.Fatalf("resolver enforces %s as %+v, want %v", w, e, p.domains)
			}
		}
	}
	if len(cfg.Enforce) != len(enforce) {
		t.Fatalf("resolver enforces %v, want %v", slices.Sorted(maps.Keys(cfg.Enforce)), slices.Sorted(maps.Keys(enforce)))
	}
	boot := m.w.h.files[m.w.s.nftPath()]
	for w := range enforce {
		if !strings.Contains(boot, setName(w)) {
			t.Fatalf("boot script misses the set of %s:\n%s", w, boot)
		}
	}
	for w, p := range m.policies {
		if p.mode != ModeEnforce && strings.Contains(boot, "add rule") && strings.Contains(boot, setName(w)+"4 drop") {
			t.Fatalf("boot script drops for %s in mode %s:\n%s", w, p.mode, boot)
		}
	}
}

func TestEgressRandomEdits(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		m := newEgMachine(t)
		rt.Repeat(m.actions())
	})
}
