package firewall

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

const (
	sourceListID = "019a0000-0000-7000-8000-00000000000a"
	blockListID  = "019a0000-0000-7000-8000-00000000000b"
)

func sourceConfig() Config {
	return Config{Enabled: true, Policy: "drop", Rules: []Rule{}, Lists: []IPList{
		{ID: sourceListID, Name: "office", URL: "https://example.com/office", Use: listSource},
		{ID: blockListID, Name: "bad", URL: "https://example.com/bad"},
	}}
}

func TestNormalizeNewSources(t *testing.T) {
	for in, want := range map[string]string{
		"@asn:15169":           "@asn:15169",
		"@ASN:AS15169":         "@asn:15169",
		"@list:" + blockListID: "@list:" + blockListID,
	} {
		if got, err := normalizeSource(in); err != nil || got != want {
			t.Errorf("%s: %q %v", in, got, err)
		}
	}
	for _, bad := range []string{"@asn:", "@asn:0", "@asn:x", "@asn:4294967296", "@list:", "@list:office"} {
		if got, err := normalizeSource(bad); err == nil {
			t.Errorf("%s accepted as %q", bad, got)
		}
	}
	c := Config{Rules: []Rule{}}
	for i := range maxASNs + 1 {
		c.Rules = append(c.Rules, Rule{Action: "accept", Ports: "22", Sources: []string{"@asn:" + string(rune('1'+i%9)) + strings.Repeat("0", i/9+1)}})
	}
	if err := normalize(&c); err == nil || !strings.Contains(err.Error(), "AS numbers") {
		t.Fatalf("err %v", err)
	}
}

func TestRuleListFollowsTheList(t *testing.T) {
	rule := Rule{Action: "accept", Ports: "22", Sources: []string{"@list:" + sourceListID}}
	c := sourceConfig()
	c.Rules = []Rule{rule}
	if err := normalize(&c); err != nil {
		t.Fatal(err)
	}
	field := "rules[0].sources[0]"
	wantErr := func(what string, c Config) {
		t.Helper()
		var fe *fielderr.Error
		if err := normalize(&c); !errors.As(err, &fe) || fe.Field != field {
			t.Fatalf("%s: %v", what, err)
		}
	}
	c.Lists[0].Use = ""
	wantErr("block list", c)
	c.Lists[0].Use = "block"
	wantErr("named block list", c)
	c.Lists[0].Use = listSource
	c.Lists[0].Disabled = true
	wantErr("disabled list", c)
	c.Rules[0].Disabled = true
	if err := normalize(&c); err != nil {
		t.Fatalf("disabled rule: %v", err)
	}
	c.Lists[0].Disabled, c.Rules[0].Disabled = false, false
	saved := c.Lists
	c.Lists = saved[1:]
	wantErr("removed list", c)
	c.Lists = saved
	c.Lists[0].Use = "other"
	if err := normalize(&c); err == nil || !strings.Contains(err.Error(), "use") {
		t.Fatalf("unknown use: %v", err)
	}
}

func TestRenderSources(t *testing.T) {
	c := sourceConfig()
	c.Rules = []Rule{{Action: "accept", Protocol: "tcp", Ports: "22", Sources: []string{"@list:" + sourceListID, "@asn:15169"}}}
	if err := normalize(&c); err != nil {
		t.Fatal(err)
	}
	out := render(renderInput{
		Config: c,
		Lists:  map[string][]netip.Prefix{sourceListID: {netip.MustParsePrefix("10.1.0.0/16")}, blockListID: {netip.MustParsePrefix("5.5.5.0/24")}},
		ASNs:   map[uint32][]netip.Prefix{15169: {netip.MustParsePrefix("8.8.8.0/24")}},
	})
	for _, want := range []string{
		"set list_0_4 {", "elements = { 10.1.0.0/16 }", "set asn_15169_4 {", "elements = { 8.8.8.0/24 }",
		"ip saddr @list_0_4 tcp dport 22 counter accept", "ip6 saddr @list_0_6 tcp dport 22 counter accept",
		"ip saddr @asn_15169_4 tcp dport 22 counter accept", "ip6 saddr @asn_15169_6 tcp dport 22 counter accept",
		"5.5.5.0/24 : goto intel_list_" + blockListID, `counter drop comment "list:` + blockListID + `"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, `drop comment "list:`+sourceListID) {
		t.Errorf("a source list drops:\n%s", out)
	}
}

func TestAccessKnowsNewSources(t *testing.T) {
	ip := netip.MustParseAddr("203.0.113.9")
	cfg := sourceConfig()
	in := accessInput{cfg: cfg, caller: Caller{IP: ip}, port: 8443, asn: 64500, lists: map[string][]netip.Prefix{
		sourceListID: {netip.MustParsePrefix("203.0.113.0/24")},
	}}
	if got := blockedBy(in); got != "policy" {
		t.Fatalf("source list dropped or passed by itself: %q", got)
	}
	in.cfg.Rules = []Rule{{Action: "accept", Protocol: "tcp", Ports: "8443", Sources: []string{"@asn:64500"}}}
	if got := blockedBy(in); got != "" {
		t.Fatalf("asn rule: %q", got)
	}
	in.cfg.Rules[0].Sources = []string{"@asn:64501"}
	if got := blockedBy(in); got != "policy" {
		t.Fatalf("other asn: %q", got)
	}
	in.cfg.Rules[0].Sources = []string{"@list:" + sourceListID}
	if got := blockedBy(in); got != "" {
		t.Fatalf("list rule: %q", got)
	}
	in.cfg.Rules[0].Action = "drop"
	if got := blockedBy(in); got != "rules[0]" {
		t.Fatalf("drop by list: %q", got)
	}
}

func TestSourceListsKeepPrivateNetworks(t *testing.T) {
	text := "10.1.0.0/16\n192.168.1.5\n8.8.8.0/24\n0.0.0.0/4\n"
	list, skipped, err := parseList(strings.NewReader(text), false)
	if err != nil || len(list) != 1 || skipped != 3 {
		t.Fatalf("block list: %v, %d, %v", list, skipped, err)
	}
	list, skipped, err = parseList(strings.NewReader(text), true)
	if err != nil || len(list) != 3 || skipped != 1 {
		t.Fatalf("source list: %v, %d, %v", list, skipped, err)
	}
}

func TestListUseChangeFetchesAgain(t *testing.T) {
	s := newService(t, &fakeNFT{})
	s.env.ListsDir = t.TempDir()
	keep := netip.MustParseAddr("10.1.0.7")
	s.env.Protected = func(context.Context) []netip.Addr { return []netip.Addr{keep} }
	c := sourceConfig()
	if err := os.WriteFile(s.listPath(sourceListID), []byte("10.1.0.0/16\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.listPath(blockListID), []byte("5.5.5.0/24\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !s.staleLists(t.Context(), c) {
		t.Fatal("a list that changed its use must be fetched again")
	}
	url := func(id string) string {
		return c.Lists[slices.IndexFunc(c.Lists, func(l IPList) bool { return l.ID == id })].URL
	}
	if err := s.saveListStates(t.Context(), map[string]listState{sourceListID: {URL: url(sourceListID), Use: listSource}, blockListID: {URL: url(blockListID)}}); err != nil {
		t.Fatal(err)
	}
	if s.staleLists(t.Context(), c) {
		t.Fatal("nothing changed")
	}
	if got := s.listPrefixes(t.Context(), c)[sourceListID]; len(got) != 1 {
		t.Fatalf("a source list lost a protected network: %v", got)
	}
	c.Lists[0].Use = ""
	if !s.staleLists(t.Context(), c) {
		t.Fatal("switching back must fetch too")
	}
}

func TestApplyNeedsTheASNDatabase(t *testing.T) {
	nft := &fakeNFT{}
	s := newService(t, nft)
	c := sourceConfig()
	c.Rules = []Rule{{Action: "accept", Ports: "22", Sources: []string{"@asn:64500"}}}
	if _, err := s.Apply(t.Context(), c, true); err == nil || !strings.Contains(err.Error(), "AS sources") {
		t.Fatalf("err %v", err)
	}
	s.env.ASNs = func([]uint32) (map[uint32][]netip.Prefix, error) {
		return map[uint32][]netip.Prefix{64500: {netip.MustParsePrefix("203.0.113.0/24")}}, nil
	}
	if _, err := s.Apply(t.Context(), c, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(nft.loaded, "ip saddr @asn_64500_4 tcp dport 22") {
		t.Fatalf("loaded:\n%s", nft.loaded)
	}
}

func TestExceptionsNormalize(t *testing.T) {
	c := sourceConfig()
	c.Exceptions = []string{"@country:aq", "@ASN:AS64500", "203.0.113.5/32", "203.0.113.5", "@list:" + sourceListID}
	if err := normalize(&c); err != nil {
		t.Fatal(err)
	}
	if strings.Join(c.Exceptions, " ") != "@country:AQ @asn:64500 203.0.113.5 @list:"+sourceListID {
		t.Fatalf("exceptions %v", c.Exceptions)
	}
	if !slices.Contains(c.Countries(), "AQ") || !slices.Contains(c.ASNs(), 64500) {
		t.Fatalf("sets %v %v", c.Countries(), c.ASNs())
	}
	for _, bad := range []string{"@allowlist", "@blocklist", "nope", "@list:" + blockListID, "@list:019a0000-0000-7000-8000-0000000000ff"} {
		c := sourceConfig()
		c.Exceptions = []string{bad}
		var fe *fielderr.Error
		if err := normalize(&c); !errors.As(err, &fe) || fe.Field != "exceptions[0]" {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func TestRenderIntelChain(t *testing.T) {
	c := sourceConfig()
	c.Containers = true
	c.GeoBlock = []string{"AQ"}
	c.Exceptions = []string{"203.0.113.5", "@asn:64500"}
	if err := normalize(&c); err != nil {
		t.Fatal(err)
	}
	out := render(renderInput{Config: c})
	chain := out[strings.Index(out, "chain intel {"):strings.Index(out, "chain input {")]
	ret, drop := strings.Index(chain, "ip saddr @asn_64500_4 return"), strings.Index(chain, "goto "+chainIntelDrop)
	addr := strings.Index(chain, "ip saddr 203.0.113.5 return")
	if ret < 0 || addr < 0 || drop < 0 || ret > drop || addr > drop {
		t.Fatalf("order in:\n%s", chain)
	}
	input := out[strings.Index(out, "chain input {"):strings.Index(out, "chain forward {")]
	forward := out[strings.Index(out, "chain forward {"):]
	if strings.Index(input, "jump intel") < strings.Index(input, "@blocklist4") || !strings.Contains(forward, "jump intel") {
		t.Fatalf("no jump after the bans:\n%s\n%s", input, forward)
	}
	if strings.Contains(input, "country_aq4") || strings.Contains(forward, "country_aq4") {
		t.Fatalf("drops left in the base chains:\n%s", out)
	}

	c.GeoBlock, c.Lists, c.Exceptions = nil, nil, nil
	if out := render(renderInput{Config: c}); strings.Contains(out, "intel") {
		t.Fatalf("chain without anything to drop:\n%s", out)
	}
}

func TestExceptionBeatsGlobalDrops(t *testing.T) {
	ip := netip.MustParseAddr("203.0.113.9")
	cfg := sourceConfig()
	cfg.Policy = "accept"
	cfg.GeoBlock = []string{"AQ"}
	in := accessInput{cfg: cfg, caller: Caller{IP: ip}, port: 22, country: "AQ", asn: 64500, lists: map[string][]netip.Prefix{
		blockListID:  {netip.MustParsePrefix("203.0.113.0/24")},
		sourceListID: {netip.MustParsePrefix("203.0.113.9/32")},
	}}
	if got := blockedBy(in); got != "geo_block" {
		t.Fatalf("no exception: %q", got)
	}
	for _, ex := range []string{"203.0.113.0/24", "@asn:64500", "@country:AQ", "@list:" + sourceListID} {
		in.cfg.Exceptions = []string{ex}
		if got := blockedBy(in); got != "" {
			t.Errorf("%s: %q", ex, got)
		}
	}
	in.block = []netip.Prefix{netip.MustParsePrefix("203.0.113.9/32")}
	if got := blockedBy(in); got != "blocklist" {
		t.Fatalf("a ban by hand must win: %q", got)
	}
	in.block = nil
	in.cfg.Rules = []Rule{{Action: "drop", Protocol: "tcp", Ports: "22"}}
	if got := blockedBy(in); got != "rules[0]" {
		t.Fatalf("rules must still apply: %q", got)
	}
}

func TestExceptionsAndBansAcrossEdits(t *testing.T) {
	nft := &fakeNFT{}
	s := newService(t, nft)
	ctx := t.Context()
	const auto, hand, other = "203.0.113.9", "203.0.113.10", "198.51.100.1"
	s.env.Country = func(ip netip.Addr) string {
		if ip.String() == other {
			return "ZZ"
		}
		return "AQ"
	}
	s.env.Countries = func(codes []string) (map[string][]netip.Prefix, error) {
		return map[string][]netip.Prefix{"AQ": {netip.MustParsePrefix("203.0.113.0/24")}}, nil
	}
	cfg := Config{Enabled: true, Policy: "accept", Rules: []Rule{}}
	entries := func() []string {
		list, err := s.Entries(ctx, SetBlock)
		if err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for _, e := range list {
			out = append(out, e.CIDR)
		}
		slices.Sort(out)
		return out
	}
	apply := func(c Config) {
		t.Helper()
		if _, err := s.Apply(ctx, c, false); err != nil {
			t.Fatal(err)
		}
		if err := s.Confirm(ctx, ""); err != nil {
			t.Fatal(err)
		}
	}
	apply(cfg)
	for _, ip := range []string{auto, other} {
		if res, err := s.Ban(ctx, BanInput{IP: ip, TTL: time.Hour, Reason: "x", Source: "shield"}); err != nil || res.Excepted {
			t.Fatalf("%s: %+v %v", ip, res, err)
		}
	}
	if _, err := s.AddEntry(ctx, SetBlock, EntryInput{CIDR: hand}, netip.Addr{}); err != nil {
		t.Fatal(err)
	}

	t.Log("not confirmed: nothing is lifted, a revert brings the ban logic back")
	cfg.Exceptions = []string{"@country:AQ"}
	if _, err := s.Apply(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	if got := entries(); len(got) != 3 {
		t.Fatalf("lifted before confirm: %v", got)
	}
	if res, err := s.Ban(ctx, BanInput{IP: "203.0.113.50", TTL: time.Hour, Reason: "x", Source: "shield"}); err != nil || !res.Excepted {
		t.Fatalf("pending exception: %+v %v", res, err)
	}
	if err := s.Revert(ctx); err != nil {
		t.Fatal(err)
	}
	if got := entries(); len(got) != 3 {
		t.Fatalf("after revert: %v", got)
	}

	t.Log("confirmed: the automatic ban goes, the one by hand and the other country stay")
	apply(cfg)
	if got := entries(); !slices.Equal(got, []string{other, hand}) {
		t.Fatalf("after confirm: %v", got)
	}
	res, err := s.Ban(ctx, BanInput{IP: auto, TTL: time.Hour, Reason: "x", Source: "shield"})
	if err != nil || !res.Excepted {
		t.Fatalf("excepted ban: %+v %v", res, err)
	}

	t.Log("exception removed: bans work again")
	cfg.Exceptions = nil
	apply(cfg)
	if res, err := s.Ban(ctx, BanInput{IP: auto, TTL: time.Hour, Reason: "x", Source: "shield"}); err != nil || res.Excepted || res.Repeat == 0 {
		t.Fatalf("after removal: %+v %v", res, err)
	}
}

func TestOnlyRule(t *testing.T) {
	const port = 2222
	c := Config{Enabled: true, Policy: "accept", Containers: true, Rules: []Rule{}}
	var fe *fielderr.Error
	c.Rules = []Rule{{Action: "only", Ports: "2222"}}
	if err := normalize(&c); !errors.As(err, &fe) {
		t.Fatalf("no sources: %v", err)
	}
	c.Rules = []Rule{{Action: "only", Sources: []string{"203.0.113.0/24"}}}
	if err := normalize(&c); !errors.As(err, &fe) {
		t.Fatalf("no ports: %v", err)
	}
	c.Rules = []Rule{{Action: "only", Protocol: "tcp", Ports: "2222", Sources: []string{"203.0.113.0/24"}}}
	if err := normalize(&c); err != nil {
		t.Fatal(err)
	}
	id := c.Rules[0].ID
	out := render(renderInput{Config: c, Essentials: []Port{{Protocol: "tcp", Port: port}}, Protected: []netip.Addr{netip.MustParseAddr("198.51.100.1"), netip.MustParseAddr("2001:db8::1")}})
	input := out[strings.Index(out, "chain input {"):strings.Index(out, "chain forward {")]
	keep, keep6, pass, drop, ess := strings.Index(input, "ip saddr 198.51.100.1 tcp dport 2222 accept"), strings.Index(input, "ip6 saddr 2001:db8::1 tcp dport 2222 accept"), strings.Index(input, "ip saddr 203.0.113.0/24 tcp dport 2222 accept"), strings.Index(input, `tcp dport 2222 counter drop comment "rule:`+id+`"`), strings.Index(input, "tcp dport 2222 accept\n")
	if keep < 0 || keep6 < 0 || pass < keep || drop < pass {
		t.Fatalf("order %d %d %d %d in:\n%s", keep, keep6, pass, drop, input)
	}
	if ess >= 0 && strings.LastIndex(input, "tcp dport 2222 accept") < drop {
		t.Fatalf("essential port before the drop:\n%s", input)
	}
	forward := out[strings.Index(out, "chain forward {"):]
	if !strings.Contains(forward, `meta l4proto tcp ct original proto-dst 2222 counter drop comment "rule:`+id+`"`) {
		t.Fatalf("no drop for published ports:\n%s", forward)
	}

	ess2 := []Port{{Protocol: "tcp", Port: port}}
	in := accessInput{cfg: c, ess: ess2, port: port}
	in.caller.IP = netip.MustParseAddr("203.0.113.7")
	if got := blockedBy(in); got != "" {
		t.Fatalf("source: %q", got)
	}
	in.caller.IP = netip.MustParseAddr("192.0.2.1")
	if got := blockedBy(in); got != "rules[0]" {
		t.Fatalf("outsider on an essential port: %q", got)
	}
	in.keep = []netip.Addr{in.caller.IP}
	if got := blockedBy(in); got != "" {
		t.Fatalf("protected: %q", got)
	}
	if status, id := evaluate(c, ess2, FamilyIPv4, "tcp", port, false); status != StatusRestricted || id != c.Rules[0].ID {
		t.Fatalf("exposure %s %s", status, id)
	}
}

type onlyRig struct {
	s        *Service
	nft      *fakeNFT
	cfg      Config
	networks []netip.Prefix
}

func newOnlyRig(t *testing.T) *onlyRig {
	t.Helper()
	nft := &fakeNFT{}
	r := &onlyRig{s: newService(t, nft), nft: nft, networks: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("198.51.100.0/24")}}
	r.s.env.ListsDir = t.TempDir()
	r.s.env.Drift = drift.New()
	r.s.env.Countries = func([]string) (map[string][]netip.Prefix, error) {
		return map[string][]netip.Prefix{"AQ": r.networks}, nil
	}
	r.cfg = Config{Enabled: true, Policy: "accept", Rules: []Rule{{Action: "only", Protocol: "tcp", Ports: "8022", Sources: []string{"@country:AQ"}}}}
	return r
}

func (r *onlyRig) apply(t *testing.T) {
	t.Helper()
	if _, err := r.s.Apply(t.Context(), r.cfg, false); err != nil {
		t.Fatal(err)
	}
	if err := r.s.Confirm(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
}

func (r *onlyRig) held(t *testing.T) []string {
	t.Helper()
	st, err := r.s.State(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return st.Held
}

func (r *onlyRig) wantLoaded(t *testing.T, want bool, text string) {
	t.Helper()
	if strings.Contains(r.nft.loaded, text) != want {
		t.Fatalf("%q in the table: want %v\n%s", text, want, r.nft.loaded)
	}
}

func TestOnlyKeepsDataThroughAShrinkingUpdate(t *testing.T) {
	r := newOnlyRig(t)
	ctx := t.Context()
	r.apply(t)
	r.wantLoaded(t, true, "198.51.100.0/24")

	t.Log("a small change passes")
	r.networks = []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("198.51.100.0/25")}
	if err := r.s.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	r.wantLoaded(t, false, "198.51.100.0/24")
	if held := r.held(t); len(held) != 0 {
		t.Fatalf("held %v", held)
	}

	for name, shrunk := range map[string][]netip.Prefix{"shrunk": {netip.MustParsePrefix("203.0.113.0/30")}, "empty": nil} {
		t.Log(name + ": the previous data stays and an alert goes out")
		r.networks = shrunk
		if err := r.s.Refresh(ctx); err != nil {
			t.Fatal(err)
		}
		r.wantLoaded(t, true, "198.51.100.0/24")
		if held := r.held(t); !slices.Equal(held, []string{"country:AQ"}) {
			t.Fatalf("held %v", held)
		}
		if items := r.s.env.Drift.List(); len(items) != 1 || items[0].Code != "only_shrunk" {
			t.Fatalf("drift %+v", items)
		}
	}

	t.Log("an unrelated change keeps holding")
	r.networks = []netip.Prefix{netip.MustParsePrefix("203.0.113.0/30")}
	r.cfg.AllowPing = true
	r.apply(t)
	r.wantLoaded(t, true, "198.51.100.0/24")

	t.Log("accepting and letting it expire goes back to the kept data")
	if _, err := r.s.AcceptData(ctx); err != nil {
		t.Fatal(err)
	}
	r.wantLoaded(t, false, "198.51.100.0/24")
	if err := r.s.Revert(ctx); err != nil {
		t.Fatal(err)
	}
	r.wantLoaded(t, true, "198.51.100.0/24")
	if held := r.held(t); len(held) != 1 {
		t.Fatalf("held after revert %v", held)
	}

	t.Log("accepted and confirmed: the new data is the base")
	if _, err := r.s.AcceptData(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.s.Confirm(ctx, ""); err != nil {
		t.Fatal(err)
	}
	r.wantLoaded(t, false, "198.51.100.0/24")
	if held := r.held(t); len(held) != 0 {
		t.Fatalf("held after accept %v", held)
	}
	if items := r.s.env.Drift.List(); len(items) != 0 {
		t.Fatalf("drift after accept %+v", items)
	}
	if err := r.s.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	r.wantLoaded(t, false, "198.51.100.0/24")
}

func TestOnlyRefusesAnEmptySource(t *testing.T) {
	r := newOnlyRig(t)
	r.networks = nil
	var fe *fielderr.Error
	if _, err := r.s.Apply(t.Context(), r.cfg, true); !errors.As(err, &fe) || fe.Field != "rules[0].sources" {
		t.Fatalf("err %v", err)
	}
	r.cfg.Rules[0].Sources = []string{"@country:AQ", "203.0.113.5"}
	if _, err := r.s.Apply(t.Context(), r.cfg, true); err != nil {
		t.Fatal(err)
	}
}

func TestExceptionNetworksAreAddressesOnly(t *testing.T) {
	r := newOnlyRig(t)
	r.cfg.Rules = []Rule{}
	r.cfg.Exceptions = []string{"203.0.113.5", "198.51.100.0/24", "@country:AQ"}
	calls := 0
	r.s.OnConfirm(func(context.Context) { calls++ })
	if _, err := r.s.Apply(t.Context(), r.cfg, false); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.s.ExceptionNetworks(t.Context()); len(got) != 0 || calls != 0 {
		t.Fatalf("pending change reached fail2ban: %v, %d", got, calls)
	}
	if err := r.s.Confirm(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	got, err := r.s.ExceptionNetworks(t.Context())
	if err != nil || len(got) != 2 || got[0].String() != "203.0.113.5/32" || got[1].String() != "198.51.100.0/24" || calls != 1 {
		t.Fatalf("%v %v, calls %d", got, err, calls)
	}
}

func traceSteps(list []TraceStep) string {
	out := make([]string, 0, len(list))
	for _, s := range list {
		out = append(out, s.Step+":"+s.Verdict)
	}
	return strings.Join(out, " ")
}

func TestTraceWalksTheOrder(t *testing.T) {
	ip := netip.MustParseAddr("203.0.113.9")
	base := func() accessInput {
		c := Config{Enabled: true, Policy: "drop", SSHRate: 10, GeoBlock: []string{"AQ"}}
		return accessInput{cfg: c, ess: []Port{{Protocol: "tcp", Port: 22}}, ssh: []int{22}, caller: Caller{IP: ip}, port: 22}
	}
	net := []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}
	for name, tc := range map[string]struct {
		edit func(*accessInput)
		want string
	}{
		"allowlist": {func(in *accessInput) { in.allow = net }, "allowlist:accept"},
		"ban":       {func(in *accessInput) { in.block = net }, "allowlist:pass bans:drop"},
		"country":   {func(in *accessInput) { in.country = "AQ" }, "allowlist:pass bans:pass intel:drop"},
		"exception": {func(in *accessInput) { in.country, in.cfg.Exceptions = "AQ", []string{"203.0.113.9"} }, "allowlist:pass bans:pass intel:pass ssh_rate:limit rules:pass essential:accept"},
		"essential": {func(*accessInput) {}, "allowlist:pass bans:pass intel:pass ssh_rate:limit rules:pass essential:accept"},
		"rule": {func(in *accessInput) {
			in.cfg.Rules = []Rule{{Action: "drop", Protocol: "tcp", Ports: "22"}}
		}, "allowlist:pass bans:pass intel:pass ssh_rate:limit rules:drop"},
		"only": {func(in *accessInput) {
			in.cfg.Rules = []Rule{{Action: "only", Protocol: "tcp", Ports: "22", Sources: []string{"198.51.100.1"}}}
		}, "allowlist:pass bans:pass intel:pass ssh_rate:limit rules:drop"},
		"policy":  {func(in *accessInput) { in.port = 8080 }, "allowlist:pass bans:pass intel:pass rules:pass essential:pass policy:drop"},
		"forward": {func(in *accessInput) { in.forward = true }, "allowlist:pass bans:pass intel:pass rules:pass essential:skip policy:drop"},
		"udp":     {func(in *accessInput) { in.proto = "udp" }, "allowlist:pass bans:pass intel:pass rules:pass essential:pass policy:drop"},
	} {
		in := base()
		tc.edit(&in)
		if got := traceSteps(trace(in)); got != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, tc.want)
		}
	}
}

func TestTraceFollowsTheRenderedOrder(t *testing.T) {
	c := Config{Enabled: true, Policy: "drop", SSHRate: 10, GeoBlock: []string{"AQ"}, Rules: []Rule{}}
	c.Rules = []Rule{{Action: "accept", Protocol: "tcp", Ports: "8443"}}
	if err := normalize(&c); err != nil {
		t.Fatal(err)
	}
	out := render(renderInput{Config: c, SSHPorts: []int{22}, Essentials: []Port{{Protocol: "tcp", Port: 22}}})
	input := out[strings.Index(out, "chain input {"):]
	marks := map[string]string{
		StepAllowlist: "ip saddr @allowlist4 accept",
		StepBans:      "ip saddr @blocklist4",
		StepIntel:     "jump intel",
		StepSSHRate:   "add @ssh_meter4",
		StepRules:     "tcp dport 8443",
		StepEssential: "tcp dport 22 accept",
		StepPolicy:    `counter drop comment "policy"`,
	}
	steps := trace(accessInput{cfg: c, ess: []Port{{Protocol: "tcp", Port: 22}}, ssh: []int{22}, caller: Caller{IP: netip.MustParseAddr("203.0.113.9")}, port: 22})
	steps = append(steps, TraceStep{Step: StepPolicy})
	last := -1
	for _, s := range steps {
		i := strings.Index(input, marks[s.Step])
		if i < 0 || i < last {
			t.Fatalf("step %s out of order (%d after %d) in:\n%s", s.Step, i, last, input)
		}
		last = i
	}
}

func TestTraceService(t *testing.T) {
	r := newOnlyRig(t)
	ctx := t.Context()
	r.cfg.Rules = []Rule{{Action: "drop", Protocol: "tcp", Ports: "8080", Sources: []string{"@country:AQ"}}}
	r.s.env.Country = func(netip.Addr) string { return "AQ" }
	r.s.env.ASN = func(netip.Addr) uint32 { return 64500 }
	r.apply(t)
	got, err := r.s.Trace(ctx, " ::ffff:203.0.113.9 ", 8080, "tcp", false)
	if err != nil || got.Allowed || got.Country != "AQ" || got.ASN != 64500 || got.Steps[0].Verdict != VerdictSkip {
		t.Fatalf("%+v %v", got, err)
	}
	if !strings.HasSuffix(traceSteps(got.Steps), "rules:drop") {
		t.Fatalf("steps %s", traceSteps(got.Steps))
	}
	r.s.env.Fail2banJail = func(context.Context, netip.Addr) string { return "sshd" }
	got, err = r.s.Trace(ctx, "203.0.113.9", 2222, "tcp", false)
	if err != nil || got.Allowed || len(got.Steps) != 1 || got.Steps[0].Detail != "sshd" {
		t.Fatalf("fail2ban: %+v %v", got, err)
	}
	if got, err = r.s.Trace(ctx, "203.0.113.9", 2222, "tcp", true); err != nil || got.Steps[0].Verdict != VerdictSkip {
		t.Fatalf("fail2ban on a published port: %+v, %v", got, err)
	}
	if got, err = r.s.Trace(ctx, "203.0.113.9", 2222, "udp", false); err != nil || got.Steps[0].Verdict != VerdictSkip {
		t.Fatalf("fail2ban on udp: %+v, %v", got, err)
	}
	if got, err = r.s.Trace(ctx, "203.0.113.9", 8080, "tcp", false); err != nil || got.Steps[0].Verdict != VerdictSkip {
		t.Fatalf("fail2ban on another port: %+v %v", got, err)
	}
	r.cfg.Enabled = false
	r.apply(t)
	if got, err = r.s.Trace(ctx, "203.0.113.9", 8080, "tcp", false); err != nil || !got.Allowed || got.Enabled {
		t.Fatalf("off: %+v %v", got, err)
	}
	for _, bad := range []struct {
		addr string
		port int
	}{{"nope", 22}, {"203.0.113.9", 0}, {"203.0.113.9", 70000}} {
		var fe *fielderr.Error
		if _, err := r.s.Trace(ctx, bad.addr, bad.port, "tcp", false); !errors.As(err, &fe) {
			t.Errorf("%v: %v", bad, err)
		}
	}
}

func pfx(list ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(list))
	for i, s := range list {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

var shrinkSteps = []struct {
	name     string
	networks []netip.Prefix
	held     bool
	gone     string
}{
	{"three quarters", pfx("203.0.113.0/24", "198.51.100.0/25"), false, "198.51.100.200"},
	{"exactly half of the new base", pfx("203.0.113.0/25", "198.51.100.0/26"), false, "198.51.100.100"},
	{"half again", pfx("203.0.113.0/26", "198.51.100.0/27"), false, "198.51.100.50"},
	{"under half", pfx("203.0.113.0/27", "198.51.100.0/29"), true, "198.51.100.20"},
}

func TestOnlyHoldsBelowHalfOfTheLastBase(t *testing.T) {
	r := newOnlyRig(t)
	ctx := t.Context()
	r.apply(t)
	for _, step := range shrinkSteps {
		r.networks = step.networks
		if err := r.s.Refresh(ctx); err != nil {
			t.Fatal(err)
		}
		if held := r.held(t); (len(held) > 0) != step.held {
			t.Fatalf("%s: held %v", step.name, held)
		}
		r.apply(t)
	}
}

func TestEverySourceFieldIsReferenced(t *testing.T) {
	c := Config{
		Exceptions: []string{"@asn:64501", "@country:XA"},
		Rules:      []Rule{{Sources: []string{"@asn:64502", "@list:a"}}, {Disabled: true, Sources: []string{"@asn:64599", "@country:XZ"}}},
		Outbound:   []OutboundDeny{{Destinations: []string{"@asn:64503", "@country:XB"}}, {Disabled: true, Destinations: []string{"@list:z"}}},
		Access:     []PortAccess{{Sources: []string{"@asn:64504", "@list:b", "@country:XA"}}},
	}
	if got := c.ASNs(); !slices.Equal(got, []uint32{64501, 64502, 64503, 64504}) {
		t.Fatalf("asns %v", got)
	}
	if got := c.referenced(countryPrefix); !slices.Equal(got, []string{"XA", "XB"}) {
		t.Fatalf("countries %v", got)
	}
	if got := c.referenced(listPrefix); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("lists %v", got)
	}
}

func TestOnlyHoldsAFamilyThatShrank(t *testing.T) {
	v6 := netip.MustParsePrefix("2001:db8::/32")
	for name, next := range map[string][]netip.Prefix{
		"ipv4 gone":   {v6},
		"ipv6 gone":   {netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("198.51.100.0/24")},
		"ipv4 shrunk": {netip.MustParsePrefix("203.0.113.0/30"), v6},
	} {
		t.Run(name, func(t *testing.T) {
			r := newOnlyRig(t)
			r.networks = append(r.networks, v6)
			r.apply(t)
			r.networks = next
			if err := r.s.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			r.wantLoaded(t, true, "198.51.100.0/24")
			r.wantLoaded(t, true, "2001:db8::/32")
			if held := r.held(t); !slices.Equal(held, []string{"country:AQ"}) {
				t.Fatalf("held %v", held)
			}
		})
	}
	r := newOnlyRig(t)
	r.networks = append(r.networks, v6)
	r.apply(t)
	r.networks = []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("198.51.100.0/25"), v6}
	if err := r.s.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if held := r.held(t); len(held) != 0 {
		t.Fatalf("a small change is held: %v", held)
	}
}

func TestStartMovesListPresetsToFireHOL(t *testing.T) {
	s := newService(t, &fakeNFT{})
	ctx := t.Context()
	cfg := Config{Policy: "accept", Rules: []Rule{}, Lists: []IPList{
		{ID: "019a0000-0000-7000-8000-000000000001", Name: "Spamhaus DROP", URL: "https://www.spamhaus.org/drop/drop_v4.json"},
		{ID: "019a0000-0000-7000-8000-000000000002", Name: "Spamhaus DROP IPv6", URL: "https://www.spamhaus.org/drop/drop_v6.json"},
		{ID: "019a0000-0000-7000-8000-000000000003", Name: "Tor", URL: "https://check.torproject.org/torbulkexitlist", Use: listSource},
		{ID: "019a0000-0000-7000-8000-000000000004", Name: "level 1 old", URL: "https://iplists.firehol.org/files/firehol_level1.netset"},
		{ID: "019a0000-0000-7000-8000-000000000005", Name: "level 1", URL: fireHOLBase + "firehol_level1.netset"},
		{ID: "019a0000-0000-7000-8000-000000000006", Name: "own", URL: "https://example.com/bad"},
		{ID: "019a0000-0000-7000-8000-000000000007", Name: "blocklist.de", URL: "https://lists.blocklist.de/lists/all.txt"},
	}}
	cfg.Rules = []Rule{{Action: "accept", Ports: "22", Sources: []string{"@list:" + cfg.Lists[2].ID}}}
	if err := normalize(&cfg); err != nil {
		t.Fatal(err)
	}
	if err := s.save(ctx, cfg, nil); err != nil {
		t.Fatal(err)
	}
	want := []string{
		fireHOLBase + "spamhaus_drop.netset",
		"https://www.spamhaus.org/drop/drop_v6.json",
		fireHOLBase + "tor_exits.ipset",
		"https://iplists.firehol.org/files/firehol_level1.netset",
		fireHOLBase + "firehol_level1.netset",
		"https://example.com/bad",
		"https://lists.blocklist.de/lists/all.txt",
	}
	for _, step := range []string{"first start", "second start"} {
		if err := s.Start(ctx); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		got, _, err := s.load(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for i, l := range got.Lists {
			if l.URL != want[i] || l.ID != cfg.Lists[i].ID || l.Name != cfg.Lists[i].Name || l.Use != cfg.Lists[i].Use {
				t.Fatalf("%s: list %d %+v, want url %s", step, i, l, want[i])
			}
		}
		if err := normalize(&got); err != nil || !slices.Equal(got.Rules[0].Sources, cfg.Rules[0].Sources) {
			t.Fatalf("%s: moved config: %v %+v", step, err, got.Rules)
		}
	}
}

func TestSourceListFollowsListsWithinAMinute(t *testing.T) {
	s := newService(t, &fakeNFT{})
	s.env.ListsDir = t.TempDir()
	clock := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return clock }
	c := sourceConfig()
	if err := s.save(t.Context(), c, nil); err != nil {
		t.Fatal(err)
	}
	if got := s.SourceList(sourceListID); len(got) != 0 {
		t.Fatalf("a list without a file matched %v", got)
	}
	if err := os.WriteFile(s.listPath(sourceListID), []byte("10.1.0.0/16\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := s.SourceList(sourceListID); len(got) != 0 {
		t.Fatal("the cache must hold for a minute")
	}
	clock = clock.Add(sourceListsTTL)
	if got := s.SourceList(sourceListID); len(got) != 1 || !got[0].Contains(netip.MustParseAddr("10.1.2.3")) {
		t.Fatalf("the refreshed list %v", got)
	}
	c.Lists = slices.DeleteFunc(c.Lists, func(l IPList) bool { return l.ID == sourceListID })
	if err := s.save(t.Context(), c, nil); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(sourceListsTTL)
	if got := s.SourceList(sourceListID); len(got) != 0 {
		t.Fatalf("a removed list still matches %v", got)
	}
}
