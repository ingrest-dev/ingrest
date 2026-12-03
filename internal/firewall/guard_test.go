package firewall

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/drift"
)

func TestGuardRestores(t *testing.T) {
	nft := &fakeNFT{}
	s := newService(t, nft)
	board := drift.New()
	s.env.Drift = board
	ports := []int{2222}
	s.env.SSHPorts = func(context.Context) ([]int, error) { return ports, nil }
	ctx := t.Context()
	cfg := DefaultConfig()
	cfg.Enabled = true
	if _, err := s.Apply(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Confirm(ctx, Caller{}); err != nil {
		t.Fatal(err)
	}
	s.guard(ctx, 1)
	if len(board.List()) != 0 {
		t.Fatalf("drift without a change: %+v", board.List())
	}
	nft.mu.Lock()
	nft.loaded = ""
	nft.mu.Unlock()
	s.guard(ctx, 1)
	if nft.script() == "" || len(board.List()) != 1 || board.List()[0].Code != "firewall_removed" {
		t.Fatalf("not restored: %+v", board.List())
	}
	ports = []int{2200}
	s.guard(ctx, guardSSH)
	l := board.List()
	if len(l) != 2 || l[1].Code != "firewall_ssh" || l[1].Args[0] != "2200" || !strings.Contains(plainNFT(nft.script()), "2200") {
		t.Fatalf("ssh port: %+v", l)
	}
}

func TestOtherFirewall(t *testing.T) {
	parse := func(s string) nftObjects {
		var d nftObjects
		if err := json.Unmarshal([]byte(s), &d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	for in, want := range map[string]string{
		`{"nftables":[{"chain":{"family":"inet","table":"ingrest","name":"input","hook":"input","policy":"drop"}},{"chain":{"family":"ip","table":"filter","name":"FORWARD","hook":"forward","policy":"drop"}}]}`: "",
		`{"nftables":[{"chain":{"family":"ip","table":"filter","name":"INPUT","hook":"input","policy":"drop"}},{"chain":{"family":"ip","table":"filter","name":"ufw-user-input"}}]}`:                              "ufw",
		`{"nftables":[{"chain":{"family":"inet","table":"firewalld","name":"filter_INPUT","hook":"input","policy":"accept"}}]}`:                                                                                   "firewalld",
		`{"nftables":[{"chain":{"family":"inet","table":"filter","name":"input","hook":"input","policy":"drop"}}]}`:                                                                                               "nftables inet filter",
	} {
		if got := otherFirewall(parse(in)); got != want {
			t.Errorf("%s: got %q want %q", in, got, want)
		}
	}
}

func TestGuardNetworkRules(t *testing.T) {
	nft := &fakeNFT{chains: `{"nftables":[{"chain":{"family":"ip","table":"nat","name":"DOCKER"}}]}`}
	s := newService(t, nft)
	var repaired []string
	s.env.RepairNetwork = func(_ context.Context, kind string) error {
		repaired = append(repaired, kind)
		return errors.New("still broken")
	}
	ctx := t.Context()
	s.guard(ctx, guardChain)
	if len(repaired) != 0 {
		t.Fatalf("repaired present rules: %v", repaired)
	}
	nft.mu.Lock()
	nft.chains = `{"nftables":[]}`
	nft.mu.Unlock()
	s.guard(ctx, guardChain)
	if strings.Join(repaired, ",") != "docker" {
		t.Fatalf("repaired %v", repaired)
	}
	s.guard(ctx, guardChain)
	if len(repaired) != 1 {
		t.Fatalf("retried too soon: %v", repaired)
	}
}

func TestGuardRepairAgain(t *testing.T) {
	nft := &fakeNFT{chains: `{"nftables":[]}`}
	s := newService(t, nft)
	s.netSeen["docker"] = true
	n := 0
	s.env.RepairNetwork = func(_ context.Context, kind string) error {
		if kind == "docker" {
			n++
		}
		return nil
	}
	ctx := t.Context()
	s.guard(ctx, guardChain)
	s.guard(ctx, guardChain)
	if n != 1 {
		t.Fatalf("repaired %d times while the rules never came back", n)
	}
	nft.mu.Lock()
	nft.chains = `{"nftables":[{"chain":{"family":"ip","table":"nat","name":"DOCKER"}}]}`
	nft.mu.Unlock()
	s.guard(ctx, guardChain)
	nft.mu.Lock()
	nft.chains = `{"nftables":[]}`
	nft.mu.Unlock()
	s.guard(ctx, guardChain)
	if n != 2 {
		t.Fatalf("a successful repair must not delay the next removal: %d", n)
	}
}

func ruleListing(n int) string {
	return `{"nftables":[{"table":{}}` + strings.Repeat(`,{"rule":{}}`, n) + `]}`
}

func applyEnabled(t *testing.T, s *Service) {
	t.Helper()
	cfg := DefaultConfig()
	cfg.Enabled = true
	if _, err := s.Apply(t.Context(), cfg, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Confirm(t.Context(), Caller{}); err != nil {
		t.Fatal(err)
	}
}

func (f *fakeNFT) setListing(v string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listing = v
}

func (f *fakeNFT) count(call string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == call {
			n++
		}
	}
	return n
}

func TestGuardDetectsChangedRules(t *testing.T) {
	nft := &fakeNFT{listing: ruleListing(3)}
	s := newService(t, nft)
	board := drift.New()
	s.env.Drift = board
	applyEnabled(t, s)
	s.guard(t.Context(), 1)
	if len(board.List()) != 0 {
		t.Fatalf("drift without a change: %+v", board.List())
	}
	loads := nft.count("-f -")
	nft.setListing(ruleListing(2))
	s.guard(t.Context(), 1)
	if l := board.List(); len(l) != 1 || l[0].Code != "firewall_changed" {
		t.Fatalf("rule removed outside the panel: %+v", l)
	}
	if nft.count("-f -") != loads+1 {
		t.Fatal("rules not restored")
	}
}

func TestGuardSeesChangeRightAfterInstall(t *testing.T) {
	nft := &fakeNFT{listing: ruleListing(3)}
	s := newService(t, nft)
	board := drift.New()
	s.env.Drift = board
	applyEnabled(t, s)
	nft.setListing(ruleListing(4))
	s.guard(t.Context(), 1)
	if l := board.List(); len(l) != 1 || l[0].Code != "firewall_changed" {
		t.Fatalf("baseline not taken at install: %+v", l)
	}
}

func TestGuardLearnsCountAfterFailedListing(t *testing.T) {
	nft := &fakeNFT{listing: ruleListing(3), listErr: true}
	s := newService(t, nft)
	board := drift.New()
	s.env.Drift = board
	applyEnabled(t, s)
	nft.mu.Lock()
	nft.listErr = false
	nft.mu.Unlock()
	s.guard(t.Context(), 1)
	if len(board.List()) != 0 {
		t.Fatalf("no baseline, no drift: %+v", board.List())
	}
	if s.rules != 3 {
		t.Fatalf("baseline %d", s.rules)
	}
}

func TestGuardChainCadence(t *testing.T) {
	const chains = "-j list chains"
	nft := &fakeNFT{listing: ruleListing(3)}
	s := newService(t, nft)
	s.env.Drift = drift.New()
	applyEnabled(t, s)
	s.guard(t.Context(), 1)
	if n := nft.count(chains); n != 0 {
		t.Fatalf("chains read on a quiet tick: %d", n)
	}
	s.guard(t.Context(), guardChain)
	if n := nft.count(chains); n != 1 {
		t.Fatalf("chains not read on a chain tick: %d", n)
	}
	nft.setListing(ruleListing(2))
	s.guard(t.Context(), 1)
	if n := nft.count(chains); n != 2 {
		t.Fatalf("chains not read after a change: %d", n)
	}
}

func TestGuardReportsOtherFirewall(t *testing.T) {
	nft := &fakeNFT{chains: `{"nftables":[{"chain":{"family":"inet","table":"firewalld","name":"filter_INPUT","hook":"input","policy":"accept"}}]}`}
	s := newService(t, nft)
	board := drift.New()
	s.env.Drift = board
	applyEnabled(t, s)
	s.guard(t.Context(), guardChain)
	if l := board.List(); len(l) != 1 || l[0].Code != "firewall_other" || l[0].Args[0] != "firewalld" {
		t.Fatalf("other firewall: %+v", l)
	}
	nft.mu.Lock()
	nft.chains = `{"nftables":[]}`
	nft.mu.Unlock()
	s.guard(t.Context(), guardChain)
	if l := board.List(); len(l) != 0 {
		t.Fatalf("stale report: %+v", l)
	}
}

func TestNetworkRulesTables(t *testing.T) {
	doc := func(raw string) nftObjects {
		var d nftObjects
		if err := json.Unmarshal([]byte(raw), &d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	if !networkRules(doc(`{"nftables":[{"chain":{"family":"inet","table":"docker-bridges","name":"x"}}]}`))["docker"] {
		t.Fatal("the nftables firewall backend of docker was missed")
	}
	if networkRules(doc(`{"nftables":[{"chain":{"family":"inet","table":"other","name":"x"}}]}`))["docker"] {
		t.Fatal("an unrelated table counted as docker rules")
	}
}

func TestGuardRepairOutcome(t *testing.T) {
	for _, c := range []struct {
		name   string
		err    error
		repeat int
	}{{"success stays quiet", nil, 1}, {"failure retries", errors.New("still broken"), 2}} {
		t.Run(c.name, func(t *testing.T) {
			nft := &fakeNFT{chains: `{"nftables":[]}`}
			s := newService(t, nft)
			s.netSeen["docker"] = true
			now := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
			s.now = func() time.Time { return now }
			n := 0
			s.env.RepairNetwork = func(context.Context, string) error {
				n++
				return c.err
			}
			s.guard(t.Context(), guardChain)
			now = now.Add(netRetry + time.Second)
			s.guard(t.Context(), guardChain)
			if n != c.repeat {
				t.Fatalf("%d repairs", n)
			}
		})
	}
}

func TestGuardIgnoresOtherFirewallWhileOff(t *testing.T) {
	nft := &fakeNFT{chains: `{"nftables":[{"chain":{"family":"inet","table":"firewalld","name":"filter_INPUT","hook":"input","policy":"accept"}}]}`}
	s := newService(t, nft)
	board := drift.New()
	s.env.Drift = board
	for tick := 1; tick <= 3*guardChain; tick++ {
		s.guard(t.Context(), tick)
		if l := board.List(); len(l) != 0 {
			t.Fatalf("tick %d, firewall off: %+v", tick, l)
		}
	}
	applyEnabled(t, s)
	s.guard(t.Context(), guardChain)
	if l := board.List(); len(l) != 1 || l[0].Code != "firewall_other" {
		t.Fatalf("firewall on: %+v", l)
	}
}

func TestGuardRemovesRulesLeftByAFailedRollback(t *testing.T) {
	nft := &fakeNFT{}
	s := newService(t, nft)
	cfg := DefaultConfig()
	cfg.Enabled = true
	if _, err := s.Apply(t.Context(), cfg, false); err != nil {
		t.Fatal(err)
	}
	nft.mu.Lock()
	nft.checkFn = func(string) ([]byte, error) { return []byte("busy"), errors.New("nft failed") }
	nft.mu.Unlock()
	later := s.now().Add(time.Hour)
	s.now = func() time.Time { return later }
	if err := s.expire(t.Context()); err == nil {
		t.Fatal("rollback reported success")
	}
	if !strings.Contains(nft.script(), "table inet "+Table+" {") {
		t.Fatal("setup: the unconfirmed rules are gone already")
	}
	nft.mu.Lock()
	nft.checkFn = nil
	nft.mu.Unlock()
	s.guard(t.Context(), 1)
	if strings.Contains(nft.script(), "table inet "+Table+" {") {
		t.Fatalf("unconfirmed rules stay with the firewall off:\n%s", nft.script())
	}
}
