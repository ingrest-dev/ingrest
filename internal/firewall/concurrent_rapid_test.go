package firewall

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/ingrest-dev/ingrest/internal/racetest"
)

func (m *fwMachine) resync(t fwT) {
	t.Helper()
	c, p, err := m.s.load(m.ctx)
	if err != nil {
		t.Fatal(err)
	}
	m.confirmed, m.pending = c, nil
	if p != nil {
		cfg := p.Config
		m.pending, m.deadline = &cfg, p.Deadline
	}
	m.entries = map[string]fwEntry{}
	for _, set := range []string{SetAllow, SetBlock} {
		list, err := m.s.Entries(m.ctx, set)
		if err != nil {
			t.Fatal(err)
		}
		for i, e := range list {
			for _, o := range list[:i] {
				if prefixOf(o.CIDR).Overlaps(prefixOf(e.CIDR)) {
					t.Fatalf("%s holds overlapping entries %s and %s", set, o.CIDR, e.CIDR)
				}
			}
			fe := fwEntry{set: e.Set, cidr: e.CIDR, comment: e.Comment}
			if e.ExpiresAt != nil {
				fe.expires = *e.ExpiresAt
			}
			m.entries[e.ID] = fe
		}
	}
}

func (m *fwMachine) draftEdits() []string {
	out := []string{"toggle", "geo", "access", "trustedBots"}
	add := func(ok bool, names ...string) {
		if ok {
			out = append(out, names...)
		}
	}
	add(len(m.draft.Rules) < 6, "addRule")
	add(len(m.draft.Rules) > 0, "editRule", "toggleRule", "dropRule")
	add(len(m.draft.Rules) > 1, "moveRule")
	add(len(m.draft.Forwards) < 4, "addForward")
	add(len(m.draft.Forwards) > 0, "toggleForward", "dropForward")
	add(len(m.draft.Outbound) < 4, "addOutbound")
	add(len(m.draft.Outbound) > 0, "dropOutbound")
	return out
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

func (m *fwMachine) drawConcurrent(t *rapid.T, acts map[string]func(*rapid.T)) (string, func() error) {
	ops := []string{"apply", "dryRun", "confirm", "revert", "addEntry", "trace", "read"}
	ids := slices.Sorted(func(yield func(string) bool) {
		for id := range m.entries {
			if !yield(id) {
				return
			}
		}
	})
	if len(ids) > 0 {
		ops = append(ops, "editEntry", "deleteEntry")
	}
	switch op := rapid.SampledFrom(ops).Draw(t, "op"); op {
	case "apply", "dryRun":
		m.draft = cloneJSON(t, m.effective())
		for range rapid.IntRange(1, 3).Draw(t, "edits") {
			acts[rapid.SampledFrom(m.draftEdits()).Draw(t, "edit")](t)
		}
		cfg := cloneJSON(t, m.draft)
		norm := cloneJSON(t, cfg)
		valid := normalize(&norm) == nil
		return op, func() error {
			_, err := m.s.Apply(m.ctx, cfg, op == "dryRun")
			if valid {
				return err
			}
			if err == nil {
				return errors.New("invalid config accepted")
			}
			return allowed(err, ErrInvalid)
		}
	case "confirm":
		return op, func() error { return allowed(m.s.Confirm(m.ctx, ""), ErrNoChange, ErrExpired) }
	case "revert":
		return op, func() error { return allowed(m.s.Revert(m.ctx), ErrNoChange) }
	case "addEntry":
		set := rapid.SampledFrom([]string{SetAllow, SetBlock}).Draw(t, "set")
		in := EntryInput{
			CIDR:    rapid.SampledFrom(fwCIDRs).Draw(t, "cidr"),
			Comment: rapid.SampledFrom([]string{"", "office"}).Draw(t, "comment"),
			TTL:     time.Duration(rapid.SampledFrom([]int{0, 24}).Draw(t, "ttl hours")) * time.Hour,
		}
		return op, func() error {
			_, err := m.s.AddEntry(m.ctx, set, in, fwCaller)
			return allowed(err, ErrInvalid)
		}
	case "editEntry":
		id := rapid.SampledFrom(ids).Draw(t, "entry")
		set := m.entries[id].set
		c := rapid.SampledFrom([]string{"", "renamed"}).Draw(t, "comment")
		ttl := time.Duration(rapid.SampledFrom([]int{0, 24}).Draw(t, "ttl hours")) * time.Hour
		return op, func() error {
			_, err := m.s.UpdateEntry(m.ctx, set, id, EntryUpdate{Comment: &c, TTL: &ttl}, Caller{})
			return allowed(err, ErrNotFound)
		}
	case "deleteEntry":
		id := rapid.SampledFrom(ids).Draw(t, "entry")
		set := m.entries[id].set
		return op, func() error { return allowed(m.s.DeleteEntry(m.ctx, set, id, Caller{}), ErrNotFound) }
	case "trace":
		ip := rapid.SampledFrom([]string{fwBot, fwBotPeer, "203.0.113.5", "2001:db8::5"}).Draw(t, "ip")
		port := rapid.SampledFrom([]int{22, 443, 2222, 5432}).Draw(t, "port")
		return op, func() error {
			_, err := m.s.Trace(m.ctx, ip, port, "tcp", false)
			return err
		}
	default:
		return op, func() error {
			if _, err := m.s.State(m.ctx); err != nil {
				return err
			}
			_, err := m.s.Entries(m.ctx, SetAllow)
			return err
		}
	}
}

func (m *fwMachine) between(t *rapid.T) {
	switch rapid.IntRange(0, 5).Draw(t, "between") {
	case 0:
		m.now = m.now.Add(time.Duration(rapid.IntRange(10, 180).Draw(t, "seconds")) * time.Second)
		if err := m.s.expire(m.ctx); err != nil {
			t.Fatalf("expire: %v", err)
		}
	case 1:
		m.s.disarm()
		m.start()
		if err := m.s.Start(m.ctx); err != nil {
			t.Fatalf("start: %v", err)
		}
	}
}

func TestFirewallConcurrentEdits(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		m := newFwMachine(t)
		defer m.s.disarm()
		acts := m.actions()
		for step := range rapid.IntRange(2, 8).Draw(rt, "batches") {
			m.between(rt)
			m.resync(rt)
			n := rapid.IntRange(2, 4).Draw(rt, fmt.Sprintf("batch %d", step))
			names := make([]string, n)
			fns := make([]func(), n)
			errs := make([]error, n)
			for i := range n {
				var op func() error
				names[i], op = m.drawConcurrent(rt, acts)
				fns[i] = func() { errs[i] = op() }
			}
			racetest.Together(fns...)
			for i, err := range errs {
				if err != nil {
					rt.Fatalf("%s in batch %v: %v", names[i], names, err)
				}
			}
			m.resync(rt)
			if slices.Contains(names, "confirm") {
				m.bootChains = nil
				if boot, ok := m.bootRules(rt); ok {
					m.bootChains = rulesetChains(boot)
				}
			}
			m.check(rt)
		}
	})
}
