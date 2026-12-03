package firewall

import (
	"net/netip"
	"strings"
	"testing"
	"time"
)

func acmeElement(script string) string {
	i := strings.Index(script, "set "+setACME+" {")
	if i < 0 {
		return "no set"
	}
	end := strings.Index(script[i:], "}")
	body := script[i : i+end]
	if j := strings.Index(body, "elements = { 80 timeout "); j >= 0 {
		return "open"
	}
	return "closed"
}

func TestACMEWindowSequence(t *testing.T) {
	nft := &fakeNFT{}
	s := newService(t, nft)
	ctx := t.Context()
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	apply := func(step string, cfg Config) {
		t.Helper()
		if _, err := s.Apply(ctx, cfg, false); err != nil {
			t.Fatalf("%s: apply: %v", step, err)
		}
		if err := s.Confirm(ctx, Caller{}); err != nil {
			t.Fatalf("%s: confirm: %v", step, err)
		}
	}
	state := func(step, want string, open bool) {
		t.Helper()
		if got := acmeElement(nft.script()); got != want {
			t.Fatalf("%s: rendered window %s, want %s\n%s", step, got, want, nft.script())
		}
		st, err := s.State(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if (st.ACMEUntil != nil) != open {
			t.Fatalf("%s: state window %v", step, st.ACMEUntil)
		}
		tr, err := s.Trace(ctx, "203.0.113.7", 80, "tcp", false)
		if err != nil {
			t.Fatal(err)
		}
		hit := false
		for _, x := range tr.Steps {
			hit = hit || x.Field == "acme_window"
		}
		if hit != (open && want != "no set") {
			t.Fatalf("%s: trace window %v: %+v", step, hit, tr.Steps)
		}
	}
	geo := Config{Enabled: true, Lists: []IPList{{Name: "drop", URL: "https://example.com/drop.txt"}}}
	plain := Config{Enabled: true}

	apply("plain", plain)
	closeNoop, opened, err := s.OpenACME(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if opened {
		t.Fatal("opened without an intel chain")
	}
	state("no intel: nothing to open", "no set", false)
	closeNoop()
	if strings.Contains(strings.Join(nft.calls, "\n"), "delete element inet ingrest acme_open") {
		t.Fatal("a no-op window touched nft")
	}

	apply("geo", geo)
	state("geo, closed", "closed", false)
	if !strings.Contains(nft.script(), `tcp dport @acme_open fib daddr type local counter return comment "acme"`) {
		t.Fatalf("window rule missing:\n%s", nft.script())
	}
	if i, j := strings.Index(nft.script(), "@acme_open fib"), strings.Index(nft.script(), "goto "+chainIntelDrop); i < 0 || j < i {
		t.Fatal("the window must come before geo_block")
	}
	first, opened, err := s.OpenACME(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !opened || !strings.Contains(strings.Join(nft.calls, "\n"), "add element inet ingrest acme_open { 80 timeout 600s }") {
		t.Fatal("open did not reach nft")
	}
	state("open", "open", true)
	now = now.Add(3 * time.Minute)
	if err := s.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	state("refresh keeps it", "open", true)
	if !strings.Contains(nft.script(), "elements = { 80 timeout 420s }") {
		t.Fatalf("remaining timeout not kept:\n%s", nft.script())
	}
	second, _, err := s.OpenACME(ctx)
	if err != nil {
		t.Fatal(err)
	}
	apply("geo removed while open", plain)
	state("no intel chain", "no set", true)
	apply("source list only while open", Config{Enabled: true, Lists: []IPList{{Name: "src", URL: "https://example.com/src.txt", Use: listSource}}})
	state("source list: no intel chain", "no set", true)
	apply("geo back while open", geo)
	state("geo back", "open", true)
	first()
	first()
	state("one of two closed", "open", true)
	second()
	if calls := nft.calls; calls[len(calls)-1] != "delete element inet ingrest acme_open { 80 }" {
		t.Fatalf("last close did not delete the element: %v", calls[len(calls)-3:])
	}
	if err := s.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	state("refresh after close", "closed", false)

	third, _, _ := s.OpenACME(ctx)
	now = now.Add(ACMEWindow + time.Second)
	if err := s.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	state("expired", "closed", false)
	third()

	apply("disabled", Config{})
	off, opened, err := s.OpenACME(ctx)
	if err != nil {
		t.Fatal(err)
	}
	off()
	if opened {
		t.Fatal("disabled firewall reported an open window")
	}
	if st, _ := s.State(ctx); st.ACMEUntil != nil {
		t.Fatal("disabled firewall opened a window")
	}
}

func TestApplyWithTimeoutsShowsOnlyRealChanges(t *testing.T) {
	nft := &fakeNFT{}
	s := newService(t, nft)
	ctx := t.Context()
	now := time.Date(2026, 11, 8, 12, 0, 0, 900_000_000, time.UTC)
	s.now = func() time.Time {
		now = now.Add(300 * time.Millisecond)
		return now
	}
	geo := Config{Enabled: true, Lists: []IPList{{Name: "drop", URL: "https://example.com/drop.txt"}}}
	if _, err := s.Apply(ctx, geo, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Confirm(ctx, Caller{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddEntry(ctx, SetBlock, EntryInput{CIDR: "198.51.100.7", TTL: time.Hour}, netip.Addr{}); err != nil {
		t.Fatal(err)
	}
	closeWindow, opened, err := s.OpenACME(ctx)
	if err != nil || !opened {
		t.Fatalf("window: %v %v", opened, err)
	}
	defer closeWindow()
	withRule := geo
	withRule.Rules = []Rule{{Action: "accept", Protocol: "tcp", Ports: "8080"}}
	for i, step := range []struct {
		cfg     Config
		changed bool
	}{
		{geo, false},
		{geo, false},
		{withRule, true},
		{geo, false},
		{geo, false},
	} {
		ch, err := s.Apply(ctx, step.cfg, true)
		if err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		if ch.Changed != step.changed {
			t.Fatalf("step %d: changed %v, diff:\n%s", i, ch.Changed, ch.Diff)
		}
		if strings.Contains(ch.Diff, "timeout") {
			t.Fatalf("step %d: timeouts in the diff:\n%s", i, ch.Diff)
		}
	}
}

func TestStateAnswersWhileARefreshHoldsTheLock(t *testing.T) {
	s := newService(t, &fakeNFT{})
	s.mu.Lock()
	done := make(chan error, 1)
	go func() {
		_, err := s.State(t.Context())
		done <- err
	}()
	select {
	case err := <-done:
		s.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		s.mu.Unlock()
		t.Fatal("State waits for the firewall lock")
	}
}
