package logs

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestFirewallDropsInSecurityLogs(t *testing.T) {
	s, f, base := newShipTest(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Minute)
	s.journal = ""
	s.f2b.read = func(context.Context) string { return "" }
	rows := []db.InsertFirewallDropParams{
		{ID: "01", NodeID: store.LocalNode, At: now.Add(-3 * time.Hour), IP: "1.0.1.5", RuleKey: "geo:CN", Action: "drop", Protocol: "tcp", Port: 22, Packets: 4},
		{ID: "02", NodeID: store.LocalNode, At: now.Add(-2 * time.Minute), IP: "2001:db8::1", RuleKey: "rule:b", Action: "reject", Protocol: "udp", Port: 53, Packets: 1},
		{ID: "03", NodeID: store.LocalNode, At: now.Add(-time.Minute), IP: "1.0.1.5", RuleKey: "policy", Action: "drop", Protocol: "icmp", Packets: 2},
	}
	for _, r := range rows {
		if err := s.d.Store.Q.InsertFirewallDrop(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	search := func(q string, from time.Time, noSecurity bool) []string {
		t.Helper()
		res := s.Search(ctx, Params{From: from, To: now.Add(time.Minute), Limit: 100, Sources: []string{SourceSecurity}, Only: true, Query: q, NoSecurity: noSecurity})
		var out []string
		for _, l := range res.Lines {
			if l.Who == "firewall" {
				out = append(out, l.Message)
			}
		}
		return out
	}
	got := strings.Join(search("", now.Add(-time.Hour), false), " | ")
	if got != "reject 2001:db8::1 udp/53 · rule=rule:b · 1 packets | drop 1.0.1.5 icmp · rule=policy · 2 packets" {
		t.Fatalf("last hour: %s", got)
	}
	if got := search("ip:1.0.1.5", now.Add(-4*time.Hour), false); len(got) != 2 {
		t.Fatalf("by address: %v", got)
	}
	if got := search("rule:geo:CN", now.Add(-4*time.Hour), false); len(got) != 1 {
		t.Fatalf("by rule: %v", got)
	}
	if got := search("", now.Add(-90*time.Second), false); len(got) != 1 {
		t.Fatalf("a row belongs to the start of its minute: %v", got)
	}
	if got := search("", now.Add(-4*time.Hour), true); len(got) != 0 {
		t.Fatalf("security hidden without the scope: %v", got)
	}

	sh := &shipper{s: s, c: &vlClient{base: base, http: http.DefaultClient}, sources: set(Sources), stats: map[string]*LogShipper{SourceSecurity: {Source: SourceSecurity}}, st: shipState{Since: now.Add(-time.Hour)}}
	n, err := sh.firewallStep(ctx)
	if err != nil || n != 2 || sh.st.Firewall != "03" {
		t.Fatalf("ship: %d %v %q", n, err, sh.st.Firewall)
	}
	if n, err := sh.firewallStep(ctx); err != nil || n != 0 {
		t.Fatalf("shipped twice: %d %v", n, err)
	}
	mid := &shipper{s: s, c: sh.c, sources: set(Sources), stats: map[string]*LogShipper{SourceSecurity: {Source: SourceSecurity}}, st: shipState{Since: now.Add(-90 * time.Second)}}
	if n, err := mid.firewallStep(ctx); err != nil || n != 2 {
		t.Fatalf("a start inside a minute ships that minute: %d %v", n, err)
	}
	if len(f.records) != 4 || f.records[2]["rule"] != "rule:b" || f.records[3]["rule"] != "policy" || f.records[0]["who"] != "firewall" || f.records[0]["rule"] != "rule:b" || f.records[1]["packets"] != "2" || f.records[0]["source"] != SourceSecurity {
		t.Fatalf("records %v", f.records)
	}
}
