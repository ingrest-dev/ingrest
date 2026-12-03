package firewall

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func earlyInput() renderInput {
	return renderInput{
		Config: Config{Enabled: true, Policy: "drop", GeoBlock: []string{"XA"}, Exceptions: []string{"198.51.100.0/24"}, Rules: []Rule{
			{ID: "q", Action: "accept", Protocol: "udp", Ports: "3478,49152-49200"},
			{ID: "t", Action: "accept", Protocol: "tcp", Ports: "8080"},
			{ID: "x", Action: "drop", Protocol: "udp", Ports: "9999"},
		}},
		Essentials: []Port{{Protocol: "tcp", Port: 22}, {Protocol: "udp", Port: 443}}, SSHPorts: []int{22},
		Countries: map[string][]netip.Prefix{"XA": {netip.MustParsePrefix("1.0.1.0/24")}},
		Uplinks:   []string{"eth0", "eth1"},
		Ephemeral: [2]int{32768, 60999},
	}
}

func chainText(t *testing.T, script, name string) string {
	t.Helper()
	rs, _, ok := parseScript(script)
	if !ok {
		t.Fatal("does not parse")
	}
	o, found := rs.find(name)
	if !found {
		t.Fatalf("no chain %s in\n%s", name, script)
	}
	return strings.Join(o.lines, "\n")
}

func TestRenderEarly(t *testing.T) {
	out := render(earlyInput())
	early := chainText(t, out, chainEarly)
	for _, want := range []string{
		`type filter hook ingress devices = { "eth0", "eth1" } priority -500; policy accept;`,
		"tcp flags & (syn | ack) == syn jump early_new",
		"udp dport { 443, 3478, 49152-49200 } jump early_new",
		"udp dport != { 443, 3478, 32768-60999 } jump early_new",
		"icmp type echo-request jump early_new",
		"icmpv6 type echo-request jump early_new",
	} {
		if !strings.Contains(early, want) {
			t.Fatalf("no %q in\n%s", want, early)
		}
	}
	if strings.Contains(early, "9999") {
		t.Fatal("a port the host does not serve needs no early check")
	}
	news := chainText(t, out, chainEarlyNew)
	if a, b, g := strings.Index(news, "@allowlist4 accept"), strings.Index(news, `@blocklist4 counter drop comment "blocklist"`), strings.Index(news, "goto early_intel"); a < 0 || b < a || g < b {
		t.Fatalf("order in early_new:\n%s", news)
	}
	if strings.Contains(news, "ct ") {
		t.Fatal("no conntrack before conntrack")
	}
	intel := chainText(t, out, chainEarlyIntel)
	if e, w, d := strings.Index(intel, "ip saddr 198.51.100.0/24 return"), strings.Index(intel, "tcp dport @acme_open return"), strings.Index(intel, "goto intel_drop"); e < 0 || w < e || d < w {
		t.Fatalf("order in early_intel:\n%s", intel)
	}
	if strings.Contains(intel, "fib") {
		t.Fatal("fib is refused on the ingress hook")
	}
	if !strings.Contains(chainText(t, out, "input"), "ct direction original") {
		t.Fatal("the base chains keep every check")
	}

	in := earlyInput()
	in.Ephemeral = [2]int{}
	if strings.Contains(chainText(t, render(in), chainEarly), "!=") {
		t.Fatal("an unknown reply range must keep every UDP port out of the early stage")
	}
	in.Config.GeoBlock = nil
	out = render(in)
	if strings.Contains(out, chainEarlyIntel) || strings.Contains(chainText(t, out, chainEarlyNew), "goto") {
		t.Fatalf("no intel, no early intel:\n%s", out)
	}
	in.Uplinks = nil
	if out = render(in); strings.Contains(out, "chain early") {
		t.Fatal("no uplinks, no early stage")
	}
	in = earlyInput()
	in.Peers = []PeerPort{{Name: "PostgreSQL main", Port: 5433, Sources: []netip.Addr{netip.MustParseAddr("1.0.1.7"), netip.MustParseAddr("2001:db8::7")}}}
	if strings.Contains(render(in), "5433") {
		t.Fatal("peers are a forward exemption: no forward chain, no early exemption")
	}
	in.Config.Containers = true
	news = chainText(t, render(in), chainEarlyNew)
	if p, b, g := strings.Index(news, "ip saddr { 1.0.1.7 } tcp dport 5433 accept"), strings.Index(news, "@blocklist6"), strings.Index(news, "goto early_intel"); p < b || g < p || !strings.Contains(news, "ip6 saddr { 2001:db8::7 } tcp dport 5433 accept") {
		t.Fatalf("replication peers skip the early intel stage like they skip it in forward:\n%s", news)
	}
	in = earlyInput()
	in.Config.DropLog = true
	if !strings.Contains(chainText(t, render(in), chainEarlyNew), `counter goto drop_log_`) {
		t.Fatal("early drops reach the drop log")
	}
}

func TestEarlyUplinksSequence(t *testing.T) {
	nft := &fakeNFT{}
	s := newService(t, nft)
	ctx := t.Context()
	up := []string{"eth0"}
	s.env.Uplinks = func(context.Context) ([]string, error) { return up, nil }
	cfg := DefaultConfig()
	cfg.Enabled = true
	confirmed(t, s, cfg)
	if !strings.Contains(nft.script(), `hook ingress devices = { "eth0" }`) {
		t.Fatalf("no early stage:\n%s", nft.script())
	}
	probes := nft.count("-c -f -")

	confirmed(t, s, cfg)
	s.guard(ctx, 1)
	if nft.count("-c -f -") != probes {
		t.Fatal("a known interface is probed once")
	}

	up = []string{"ens3"}
	nft.checkFn = func(script string) ([]byte, error) {
		if strings.Contains(script, "_probe") && strings.Contains(script, `"ens3"`) {
			return []byte("Error: Could not process rule: Operation not supported"), errors.New("exit status 1")
		}
		return nil, nil
	}
	s.guard(ctx, 1)
	if strings.Contains(nft.script(), "chain early") {
		t.Fatalf("an interface without ingress support gets no early stage:\n%s", nft.script())
	}

	up = []string{"ens3", "eth0"}
	s.guard(ctx, 1)
	if !strings.Contains(nft.script(), `devices = { "eth0" }`) {
		t.Fatalf("supported uplinks keep the early stage:\n%s", nft.script())
	}
	calls := len(nft.calls)
	s.guard(ctx, 1)
	for _, c := range nft.calls[calls:] {
		if c == "-f -" {
			t.Fatal("unchanged uplinks reload nothing")
		}
	}

	up = []string{"eth0", "eth1"}
	if _, err := s.Apply(ctx, cfg, true); err != nil {
		t.Fatal(err)
	}
	s.guard(ctx, 1)
	if !strings.Contains(nft.script(), `devices = { "eth0", "eth1" }`) {
		t.Fatalf("a dry run does not hide an uplink change from the guard:\n%s", nft.script())
	}

	s.env.Uplinks = func(context.Context) ([]string, error) { return nil, errors.New("netlink") }
	s.guard(ctx, 1)
	if strings.Contains(nft.script(), "chain early") {
		t.Fatal("an unknown uplink list drops the early stage")
	}
}

func TestSystemRulesFollowRender(t *testing.T) {
	in := earlyInput()
	in.Resolver = "10.253.0.0/24"
	in.Bridges = []string{"pg0"}
	in.Peers = []PeerPort{
		{Name: "PostgreSQL main", Port: 15433},
		{Name: "PostgreSQL secondary", Port: 15432, Sources: []netip.Addr{netip.MustParseAddr("198.51.100.25"), netip.MustParseAddr("2001:db8::7")}},
	}
	want := func(r FirewallSystemRule) []string {
		switch {
		case r.Reason == "ipv6 neighbour discovery":
			return []string{"icmpv6 type { nd-router-solicit"}
		case r.Reason == "dhcpv6":
			return []string{"ip6 saddr fe80::/10 udp dport 546 accept"}
		case r.Containers && r.Action == "accept":
			return []string{"ip saddr { 198.51.100.25 } meta l4proto tcp ct original proto-dst 15432 accept", "ip6 saddr { 2001:db8::7 } meta l4proto tcp ct original proto-dst 15432 accept"}
		case r.Containers:
			return []string{"meta l4proto tcp ct original proto-dst " + strings.TrimSuffix(r.Match, "/tcp") + " drop"}
		}
		var out []string
		for _, i := range r.Interfaces {
			out = append(out, fmt.Sprintf("iifname %q ip daddr 10.253.0.0/24 meta l4proto { tcp, udp } th dport 53 accept", i))
		}
		return out
	}
	steps := []struct {
		name  string
		edit  func()
		count int
	}{
		{"containers off", func() {}, 3},
		{"containers on", func() { in.Config.Containers = true }, 6},
		{"no resolver", func() { in.Resolver = "" }, 5},
		{"no peers", func() { in.Peers = nil }, 2},
		{"firewall off", func() { in.Config.Enabled = false }, 0},
	}
	for _, st := range steps {
		st.edit()
		rules, script := systemRules(in), render(in)
		if len(rules) != st.count {
			t.Fatalf("%s: %d system rules, want %d: %+v", st.name, len(rules), st.count, rules)
		}
		plumbing := 0
		for _, r := range rules {
			if r.Plumbing {
				plumbing++
				if r.Family != FamilyIPv6 || r.Containers || len(r.Interfaces) > 0 {
					t.Fatalf("%s: a rule that changes user rules is hidden: %+v", st.name, r)
				}
			}
		}
		if want := min(st.count, 2); plumbing != want {
			t.Fatalf("%s: %d hidden rules, want %d", st.name, plumbing, want)
		}
		for _, r := range rules {
			lines := want(r)
			if len(lines) == 0 {
				t.Fatalf("%s: no rendered line for %+v", st.name, r)
			}
			for _, l := range lines {
				if !strings.Contains(script, l) {
					t.Fatalf("%s: %q is shown but not rendered:\n%s", st.name, l, script)
				}
			}
		}
		shown := 0
		for _, r := range rules {
			if r.Containers {
				shown += len(want(r))
			}
		}
		if rendered := strings.Count(script, "proto-dst 15432 ") + strings.Count(script, "proto-dst 15433 "); rendered != shown {
			t.Fatalf("%s: %d replication lines rendered, %d shown", st.name, rendered, shown)
		}
	}
}

func TestReplyPorts(t *testing.T) {
	for _, c := range []struct {
		eph    [2]int
		served []string
		want   string
	}{
		{[2]int{32768, 60999}, nil, "32768-60999"},
		{[2]int{32768, 60999}, []string{"53", "443"}, "53, 443, 32768-60999"},
		{[2]int{32768, 60999}, []string{"32767", "60999-61010", "40000"}, "32767-61010"},
		{[2]int{1024, 65535}, []string{"443"}, "443, 1024-65535"},
		{[2]int{}, []string{"443"}, ""},
	} {
		if got := strings.Join(replyPorts(c.eph, c.served), ", "); got != c.want {
			t.Errorf("%v %v: %q, want %q", c.eph, c.served, got, c.want)
		}
	}
}

func TestEphemeralCoversContainerRange(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "proc/sys/net/ipv4")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	s := &Service{}
	s.env.Root = root
	for _, c := range []struct {
		text string
		want [2]int
	}{
		{"32768\t60999\n", [2]int{32768, 60999}},
		{"40000\t50000\n", [2]int{32768, 60999}},
		{"1024\t65535\n", [2]int{1024, 65535}},
		{"50000\t40000\n", [2]int{}},
		{"bad\n", [2]int{}},
	} {
		if err := os.WriteFile(filepath.Join(dir, "ip_local_port_range"), []byte(c.text), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := s.ephemeral(); got != c.want {
			t.Errorf("%q: %v, want %v", c.text, got, c.want)
		}
	}
}
