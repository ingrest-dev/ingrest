package egress

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/ingrest-dev/ingrest/internal/racetest"
)

func (m *egMachine) resync(t *rapid.T) {
	t.Helper()
	ctx := m.t.Context()
	list, err := m.w.s.Rules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	m.rules = map[string]egRule{}
	for _, r := range list {
		m.rules[r.ID] = egRule{workload: r.Workload, name: r.Name, action: r.Action, note: r.Note, answers: r.Answers, enabled: r.Enabled}
	}
	pols, err := m.w.s.Policies(ctx)
	if err != nil {
		t.Fatal(err)
	}
	m.policies = map[string]egPolicy{}
	for _, p := range pols {
		m.policies[p.Workload] = egPolicy{mode: p.Mode, domains: p.Domains, cidrs: p.CIDRs}
	}
	st, err := m.w.s.load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	m.upstreams = slices.Clone(st.DNSConfig.Upstreams)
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

func expect(err error, bad bool, ok ...error) error {
	if bad && err == nil {
		return errors.New("invalid input accepted")
	}
	return allowed(err, ok...)
}

func (m *egMachine) drawConcurrent(t *rapid.T) (string, func() error) {
	ctx := m.t.Context()
	ops := []string{"createRule", "savePolicy", "deletePolicy", "saveDNS"}
	ids := slices.Sorted(maps.Keys(m.rules))
	if len(ids) > 0 {
		ops = append(ops, "updateRule", "toggleRule", "deleteRule")
	}
	soft := []error{ErrInvalid, ErrNotFound}
	op := rapid.SampledFrom(ops).Draw(t, "op")
	switch op {
	case "createRule":
		in, ok := m.drawRule(t)
		return op, func() error {
			_, err := m.w.s.CreateRule(ctx, in)
			return expect(err, !ok, soft...)
		}
	case "updateRule":
		id := rapid.SampledFrom(ids).Draw(t, "rule")
		in, ok := m.drawRule(t)
		return op, func() error {
			_, err := m.w.s.UpdateRule(ctx, id, in)
			return expect(err, !ok, soft...)
		}
	case "toggleRule":
		id := rapid.SampledFrom(ids).Draw(t, "rule")
		r := m.rules[id]
		in := OutboundRuleInput{Workload: r.workload, Name: r.name, Action: r.action, Answers: slices.Clone(r.answers), Note: r.note, Enabled: !r.enabled}
		return op, func() error {
			_, err := m.w.s.UpdateRule(ctx, id, in)
			return allowed(err, ErrNotFound)
		}
	case "deleteRule":
		id := rapid.SampledFrom(ids).Draw(t, "rule")
		return op, func() error { return allowed(m.w.s.DeleteRule(ctx, id), ErrNotFound) }
	case "savePolicy":
		workload := rapid.SampledFrom([]string{"container:web", "stack:shop", "rootless:alice", "host"}).Draw(t, "workload")
		in := OutboundPolicyInput{Mode: rapid.SampledFrom([]string{ModeOff, ModeReport, ModeEnforce, "loud"}).Draw(t, "mode"), Domains: []string{}, CIDRs: []string{}}
		if rapid.Bool().Draw(t, "domain") {
			in.Domains = append(in.Domains, rapid.SampledFrom([]string{"ok.test", " API.example ", "bad domain"}).Draw(t, "domain value"))
		}
		if rapid.Bool().Draw(t, "cidr") {
			in.CIDRs = append(in.CIDRs, rapid.SampledFrom([]string{"203.0.113.0/24", " 2001:db8::5 ", "nope"}).Draw(t, "cidr value"))
		}
		bad := in.Mode == "loud" || workload != "container:web" && workload != "stack:shop" ||
			slices.Contains(in.Domains, "bad domain") || slices.Contains(in.CIDRs, "nope")
		return op, func() error {
			_, err := m.w.s.SavePolicy(ctx, workload, in)
			return expect(err, bad, soft...)
		}
	case "deletePolicy":
		workload := rapid.SampledFrom([]string{"container:web", "stack:shop"}).Draw(t, "workload")
		return op, func() error { return allowed(m.w.s.DeletePolicy(ctx, workload), ErrNotFound) }
	default:
		d := defaults().DNSConfig
		up := rapid.SampledFrom([]string{"192.168.1.1", "tls://dns.example.com", "9.9.9.9", "ftp://dns.example.com"}).Draw(t, "upstream")
		d.Upstreams = []string{up}
		return op, func() error {
			_, err := m.w.s.SaveDNS(ctx, d)
			return expect(err, strings.HasPrefix(up, "ftp://"), soft...)
		}
	}
}

func TestEgressConcurrentEdits(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		m := newEgMachine(t)
		for step := range rapid.IntRange(2, 6).Draw(rt, "batches") {
			if rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("restart %d", step)) == 0 {
				m.w.restartPanel(m.t)
			}
			m.resync(rt)
			n := rapid.IntRange(2, 4).Draw(rt, fmt.Sprintf("batch %d", step))
			names := make([]string, n)
			fns := make([]func(), n)
			errs := make([]error, n)
			for i := range n {
				var op func() error
				names[i], op = m.drawConcurrent(rt)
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
