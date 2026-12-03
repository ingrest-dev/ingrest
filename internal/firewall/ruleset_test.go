package firewall

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"
)

func normalState(t *testing.T, script string) string {
	t.Helper()
	rs, _, ok := parseScript(script)
	if !ok {
		t.Fatalf("does not parse:\n%s", script)
	}
	if rs == nil {
		return ""
	}
	objs := slices.Clone(rs.objs)
	slices.SortFunc(objs, func(a, b nftObject) int { return strings.Compare(a.name, b.name) })
	var b strings.Builder
	for _, o := range objs {
		for i, l := range o.lines {
			o.lines[i] = elemTimeoutRe.ReplaceAllString(l, "")
		}
		o.write(&b)
	}
	return b.String()
}

func TestParseScriptRoundTrip(t *testing.T) {
	script := render(renderInput{
		Config:     Config{Enabled: true, Policy: "drop", SSHRate: 5, DropLog: true, Containers: true, GeoBlock: []string{"XA"}, Rules: []Rule{{ID: "a", Action: "accept", Ports: "8080"}}},
		Essentials: []Port{{Protocol: "tcp", Port: 22}}, SSHPorts: []int{22},
		Countries: map[string][]netip.Prefix{"XA": {netip.MustParsePrefix("1.0.1.0/24")}},
		Entries:   []entry{{Set: SetBlock, CIDR: "203.0.113.0/24", Expires: time.Now().Add(time.Hour)}}, Now: time.Now(),
	})
	rs, rest, ok := parseScript(script)
	if !ok || rest != "" || rs.String() != script {
		t.Fatalf("round trip %v %q", ok, rest)
	}
	if _, _, ok := parseScript(script + "junk\n"); !ok {
		t.Fatal("trailing script after the table is the forward part")
	}
	if _, _, ok := parseScript(strings.Replace(script, "    chain input {", "    chain input extra {", 1)); ok {
		t.Fatal("an unknown object line must not parse")
	}
	if rs, rest, ok := parseScript(resetScript()); !ok || rs != nil || rest != "" {
		t.Fatal("reset script is an empty ruleset")
	}
}

func TestDeltaKeepsUnchangedSets(t *testing.T) {
	big := []netip.Prefix{netip.MustParsePrefix("1.0.1.0/24"), netip.MustParsePrefix("1.0.4.0/22")}
	in := renderInput{
		Config:     Config{Enabled: true, Policy: "drop", SSHRate: 5, GeoBlock: []string{"XA"}},
		Essentials: []Port{{Protocol: "tcp", Port: 22}}, SSHPorts: []int{22},
		Countries: map[string][]netip.Prefix{"XA": big}, Now: time.Now(),
	}
	prev, _, _ := parseScript(render(in))
	in.Config.Rules = []Rule{{ID: "a", Action: "accept", Protocol: "tcp", Ports: "8080"}}
	next, _, _ := parseScript(render(in))
	d := next.delta(prev)
	if strings.Contains(d, "1.0.4.0/22") || strings.Contains(d, "ssh_meter") && !strings.Contains(d, "add @ssh_meter") {
		t.Fatalf("unchanged sets resent:\n%s", d)
	}
	if !strings.Contains(d, "flush chain inet ingrest input\n") || !strings.Contains(d, "tcp dport 8080") || strings.Contains(d, "delete ") {
		t.Fatalf("chains not rebuilt in place:\n%s", d)
	}

	in.Countries["XA"] = big[:1]
	next2, _, _ := parseScript(render(in))
	d = next2.delta(next)
	if !strings.Contains(d, "flush map inet ingrest intel4\n") || !strings.HasSuffix(d, "add element inet ingrest intel4 { 1.0.1.0/24 : goto intel_geo_xa }\n") {
		t.Fatalf("changed set not resent:\n%s", d)
	}

	var many []netip.Prefix
	for i := range 64 {
		many = append(many, netip.PrefixFrom(netip.AddrFrom4([4]byte{1, 1, byte(i * 2), 0}), 24))
	}
	in.Countries["XA"] = many
	full, _, _ := parseScript(render(in))
	in.Countries["XA"] = append(slices.Clone(many[1:]), netip.MustParsePrefix("1.2.0.0/24"))
	refresh, _, _ := parseScript(render(in))
	if d = refresh.delta(full); !strings.Contains(d, "flush map inet ingrest intel4\n") || strings.Contains(d, "delete element") || !strings.Contains(d, "1.2.0.0/24") {
		t.Fatalf("a small change of a big map must refill it:\n%s", d)
	}
	next2 = refresh

	in.Config.SSHRate = 0
	next3, _, _ := parseScript(render(in))
	if d = next3.delta(next2); !strings.Contains(d, "delete set inet ingrest ssh_meter4\n") {
		t.Fatalf("removed set kept:\n%s", d)
	}
	if i, j := strings.Index(d, "flush chain"), strings.Index(d, "delete set"); i < 0 || j < i {
		t.Fatalf("sets must go after the rules that use them:\n%s", d)
	}
}

func TestIncrementalApplySequence(t *testing.T) {
	nft := &fakeNFT{}
	s := newService(t, nft)
	ctx := t.Context()
	geo := map[string][]netip.Prefix{
		"XA": {netip.MustParsePrefix("1.0.1.0/24"), netip.MustParsePrefix("2001:250::/35")},
		"XE": {netip.MustParsePrefix("5.8.0.0/16")},
	}
	s.env.Countries = func(codes []string) (map[string][]netip.Prefix, error) {
		out := map[string][]netip.Prefix{}
		for _, c := range codes {
			out[c] = geo[c]
		}
		return out, nil
	}
	caller := netip.MustParseAddr("192.0.2.1")
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Policy = "drop"
	cfg.GeoBlock = []string{"XA"}

	check := func(step string) {
		t.Helper()
		c, p, err := s.load(ctx)
		if err != nil {
			t.Fatal(err)
		}
		want, err := s.script(ctx, effective(c, p))
		if err != nil {
			t.Fatal(err)
		}
		if got, exp := normalState(t, nft.script()), normalState(t, want); got != exp {
			t.Fatalf("%s: kernel state differs from a fresh render\ngot:\n%s\nwant:\n%s", step, got, exp)
		}
	}
	steps := []struct {
		name string
		do   func()
		sent func(string) bool
	}{
		{"enable", func() { confirmed(t, s, cfg) }, func(d string) bool { return strings.HasPrefix(d, resetScript()) }},
		{"add rule", func() {
			cfg.Rules = append(cfg.Rules, Rule{Action: "accept", Ports: "8080"})
			confirmed(t, s, cfg)
		}, func(d string) bool { return strings.HasPrefix(d, deltaHead) && !strings.Contains(d, "1.0.1.0/24") }},
		{"add country", func() {
			cfg.GeoBlock = []string{"XA", "XE"}
			confirmed(t, s, cfg)
		}, func(d string) bool {
			return strings.Contains(d, "flush map inet ingrest intel4\n") && strings.Contains(d, "5.8.0.0/16") && !strings.Contains(d, "delete element")
		}},
		{"autoban", func() {
			if _, err := s.AddEntry(ctx, SetBlock, EntryInput{CIDR: "203.0.113.9", TTL: time.Hour}, caller); err != nil {
				t.Fatal(err)
			}
		}, nil},
		{"ssh rate after autoban", func() {
			cfg.SSHRate = 7
			confirmed(t, s, cfg)
		}, func(d string) bool {
			return strings.Contains(d, "add element inet ingrest blocklist4 { 203.0.113.9 timeout")
		}},
		{"unban", func() {
			list, _ := s.Entries(ctx, SetBlock)
			if err := s.DeleteEntry(ctx, SetBlock, list[0].ID, Caller{}); err != nil {
				t.Fatal(err)
			}
		}, nil},
		{"policy accept, no rate", func() {
			cfg.Policy = "accept"
			cfg.SSHRate = 0
			confirmed(t, s, cfg)
		}, func(d string) bool { return strings.Contains(d, "delete set inet ingrest ssh_meter4") }},
		{"drop a country", func() {
			cfg.GeoBlock = []string{"XE"}
			confirmed(t, s, cfg)
		}, func(d string) bool {
			return strings.Contains(d, "delete chain inet ingrest intel_geo_xa") && !strings.Contains(d, "goto intel_geo_xa")
		}},
		{"disable", func() {
			cfg.Enabled = false
			confirmed(t, s, cfg)
		}, func(d string) bool { return d == resetScript() }},
		{"enable again", func() {
			cfg.Enabled = true
			confirmed(t, s, cfg)
		}, func(d string) bool { return strings.HasPrefix(d, resetScript()) }},
		{"revert", func() {
			cfg.Rules = nil
			applied(t, s, cfg)
			s.mu.Lock()
			c, _, _ := s.load(ctx)
			err := s.revert(ctx, c)
			s.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
		}, func(d string) bool { return strings.HasPrefix(d, deltaHead) && strings.Contains(d, "tcp dport 8080") }},
	}
	for _, st := range steps {
		st.do()
		if st.sent != nil && !st.sent(nft.lastScript()) {
			t.Fatalf("%s: unexpected script:\n%s", st.name, nft.lastScript())
		}
		check(st.name)
	}
}

func TestIntelRanges(t *testing.T) {
	pfx := func(list ...string) []netip.Prefix {
		var out []netip.Prefix
		for _, s := range list {
			out = append(out, netip.MustParsePrefix(s))
		}
		return out
	}
	sources := []intelSource{
		{chain: "a", prefixes: pfx("10.0.0.0/24", "10.0.1.0/24", "2001:db8::/32", "::ffff:192.0.2.0/120")},
		{chain: "b", prefixes: pfx("10.0.0.128/25", "10.0.0.0/8", "198.51.100.7/32")},
	}
	got := func(v6 bool) string {
		var parts []string
		for _, r := range intelRanges(sources, v6) {
			parts = append(parts, r.String()+":"+sources[r.src].chain)
		}
		return strings.Join(parts, " ")
	}
	if got(false) != "10.0.0.0/23:a 10.0.2.0-10.255.255.255:b 192.0.2.0/24:a 198.51.100.7:b" {
		t.Fatalf("v4 ranges, the first source wins on overlap: %s", got(false))
	}
	if got(true) != "2001:db8::/32:a" {
		t.Fatalf("v6 ranges: %s", got(true))
	}
	all := []intelSource{{chain: "x", prefixes: pfx("0.0.0.0/0", "1.2.3.0/24")}, {chain: "y", prefixes: pfx("::/0")}}
	if r := intelRanges(all, false); len(r) != 1 || r[0].String() != "0.0.0.0/0" {
		t.Fatalf("whole v4 space: %v", r)
	}
	if r := intelRanges(all, true); len(r) != 1 || r[0].String() != "::/0" || r[0].src != 1 {
		t.Fatalf("whole v6 space: %v", r)
	}
	if r := intelRanges(nil, false); r != nil {
		t.Fatalf("no sources: %v", r)
	}
}

type cancelNFT struct {
	*fakeNFT
	cancel context.CancelFunc
}

func (c cancelNFT) Run(ctx context.Context, stdin string, args ...string) ([]byte, error) {
	if strings.HasPrefix(stdin, deltaHead) {
		c.cancel()
		return nil, errors.New("signal: killed")
	}
	return c.fakeNFT.Run(ctx, stdin, args...)
}

func TestDeltaCanceledSkipsFullLoad(t *testing.T) {
	nft := &fakeNFT{}
	ctx, cancel := context.WithCancel(t.Context())
	s := newService(t, cancelNFT{nft, cancel})
	cfg := DefaultConfig()
	cfg.Enabled = true
	confirmed(t, s, cfg)
	full := nft.count("-c -f -")
	cfg.Rules = []Rule{{Action: "accept", Protocol: "tcp", Ports: "8080"}}
	if err := normalize(&cfg); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	err := s.installConfig(ctx, cfg)
	live := s.live
	s.mu.Unlock()
	if err == nil || nft.count("-c -f -") != full || live != nil {
		t.Fatalf("a canceled delta must not fall back to a full load: %v", err)
	}
	if err := s.Refresh(t.Context()); err != nil || !strings.HasPrefix(nft.lastScript(), resetScript()) {
		t.Fatalf("the next install loads the whole ruleset: %v", err)
	}
}

func TestDeltaDropsMapsBeforeChains(t *testing.T) {
	in := renderInput{Config: Config{Enabled: true, Policy: "drop", GeoBlock: []string{"XA"}}, Countries: map[string][]netip.Prefix{"XA": {netip.MustParsePrefix("1.0.1.0/24")}}}
	prev, _, _ := parseScript(render(in))
	in.Config.GeoBlock = nil
	next, _, _ := parseScript(render(in))
	d := next.delta(prev)
	m, c := strings.Index(d, "delete map inet "+Table+" intel4"), strings.Index(d, "delete chain inet "+Table+" intel_geo_xa")
	if m < 0 || c < m {
		t.Fatalf("vmap elements hold their goto chains: the map goes first\n%s", d)
	}
}

func TestResyncSetsSequence(t *testing.T) {
	nft := &fakeNFT{}
	s := newService(t, nft)
	ctx := t.Context()
	now := time.Now()
	s.now = func() time.Time { return now }
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.SSHRate = 5
	confirmed(t, s, cfg)
	if _, err := s.AddEntry(ctx, SetBlock, EntryInput{CIDR: "203.0.113.7"}, netip.Addr{}); err != nil {
		t.Fatal(err)
	}
	ban := "add element inet " + Table + " " + SetBlock + "4 { 203.0.113.7"
	wantLive := func(step string) {
		t.Helper()
		if s.live == nil || !strings.HasPrefix(nft.script(), s.live.String()) {
			t.Fatalf("%s: the kernel and the live snapshot differ\nkernel:\n%s", step, nft.script())
		}
		o, _ := s.live.find(SetBlock + "4")
		if !strings.Contains(o.elems, "203.0.113.7") {
			t.Fatalf("%s: the ban is not in the live snapshot", step)
		}
	}
	outOfBand := func() {
		nft.mu.Lock()
		nft.loaded = applyDelta(nft.loaded, "flush set inet "+Table+" "+SetBlock+"4\n")
		nft.mu.Unlock()
	}
	resyncs := func() int { return strings.Count(strings.Join(nft.calls, "\n"), "-f -") }

	outOfBand()
	calls := resyncs()
	now = now.Add(ListRefresh - time.Minute)
	s.guard(ctx, 1)
	if resyncs() != calls {
		t.Fatal("no resync before the refresh period")
	}

	now = now.Add(time.Minute)
	s.guard(ctx, 1)
	d := nft.lastScript()
	if !strings.HasPrefix(d, deltaHead) || !strings.Contains(d, ban) || strings.Contains(d, "flush chain") || strings.Contains(d, "ssh_meter") {
		t.Fatalf("resync sends static sets only, no chains, no meters:\n%s", d)
	}
	wantLive("resync")

	calls = resyncs()
	s.guard(ctx, 1)
	if resyncs() != calls {
		t.Fatal("a resync restarts the period")
	}

	now = now.Add(ListRefresh / 2)
	cfg.Rules = []Rule{{ID: "01a19d17-380c-7688-b326-2a9baf864301", Action: "accept", Protocol: "tcp", Ports: "8080"}}
	confirmed(t, s, cfg)
	now = now.Add(ListRefresh/2 + time.Minute)
	calls = resyncs()
	s.guard(ctx, 1)
	if resyncs() != calls {
		t.Fatal("an apply restarts the period")
	}

	now = now.Add(ListRefresh)
	nft.checkFn = func(script string) ([]byte, error) {
		if strings.HasPrefix(script, deltaHead) && !strings.Contains(script, "flush chain") {
			return []byte("Error"), errors.New("exit status 1")
		}
		return nil, nil
	}
	s.guard(ctx, 1)
	nft.checkFn = nil
	if !strings.Contains(nft.lastScript(), "table inet "+Table+" {") {
		t.Fatalf("a failed resync reloads the ruleset:\n%s", nft.lastScript())
	}
	wantLive("failed resync")
	if s.now().Sub(s.liveAt) != 0 {
		t.Fatal("the reload restarts the period")
	}
}
