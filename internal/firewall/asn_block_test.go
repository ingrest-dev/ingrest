package firewall

import (
	"encoding/json"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

func asnError(t *testing.T, err error, field string) {
	t.Helper()
	if fe, ok := errors.AsType[*fielderr.Error](err); !ok || fe.Field != field {
		t.Fatalf("error %v, want one on %s", err, field)
	}
}

func TestNormalizeASNBlock(t *testing.T) {
	c := Config{Enabled: true, Policy: "drop", ASNBlock: []uint32{64501, 64496, 64501, 4294967295}}
	if err := normalize(&c); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.ASNBlock, []uint32{64496, 64501, 4294967295}) {
		t.Fatalf("asn_block %v", c.ASNBlock)
	}
	c.ASNBlock = []uint32{64496, 0}
	asnError(t, normalize(&c), "asn_block[1]")

	var full []uint32
	for i := range uint32(maxASNBlock) {
		full = append(full, 64512+i)
	}
	c.ASNBlock = full
	if err := normalize(&c); err != nil {
		t.Fatalf("a full block list takes nothing from the limit of rule sources: %v", err)
	}
	c.ASNBlock = append(slices.Clone(full), 64496)
	asnError(t, normalize(&c), "asn_block")

	c.ASNBlock = []uint32{}
	if err := normalize(&c); err != nil || c.ASNBlock != nil {
		t.Fatalf("empty block list: %v %v", c.ASNBlock, err)
	}
	if raw, _ := json.Marshal(c); strings.Contains(string(raw), "asn_block") {
		t.Fatalf("an unused setting reaches the stored config and older nodes: %s", raw)
	}
}

func TestRenderASNBlock(t *testing.T) {
	in := earlyInput()
	plain := render(in)
	in.ASNs = map[uint32][]netip.Prefix{64496: {netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("2001:db8:a::/48"), netip.MustParsePrefix("1.0.1.0/25")}}
	if render(in) != plain {
		t.Fatal("ASN data changes the rules of a config that blocks no ASN")
	}

	in.Config.ASNBlock = []uint32{64496}
	out := render(in)
	for _, want := range []string{
		"1.0.1.0/24 : goto intel_geo_xa, 203.0.113.0/24 : goto intel_asn_64496",
		"2001:db8:a::/48 : goto intel_asn_64496",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if hit := chainText(t, out, "intel_asn_64496"); !strings.Contains(hit, `counter drop comment "asn"`) {
		t.Fatalf("hit chain:\n%s", hit)
	}
	if strings.Contains(out, "set asn_64496_") {
		t.Fatal("a blocked ASN loads its prefixes twice")
	}

	in.Config.GeoBlock = nil
	in.Config.Containers = true
	out = render(in)
	if early := chainText(t, out, chainEarlyNew); !strings.Contains(early, "goto early_intel") {
		t.Fatalf("an ASN alone does not turn the early stage on:\n%s", early)
	}
	for _, chain := range []string{"input", "forward"} {
		if text := chainText(t, out, chain); !strings.Contains(text, "jump "+chainIntel) {
			t.Fatalf("%s skips the ASN block:\n%s", chain, text)
		}
	}
	if !in.gatesACME() || !in.Config.trustedNeeded() {
		t.Fatal("an ASN block needs the certificate window and trusted bots like a country does")
	}
}

func TestASNBlockTrace(t *testing.T) {
	in := accessInput{cfg: Config{Enabled: true, Policy: "accept", ASNBlock: []uint32{64496}}, caller: Caller{IP: netip.MustParseAddr("203.0.113.9")}, port: 443}
	steps := []struct {
		name string
		edit func()
		want string
	}{
		{"unknown network", func() {}, ""},
		{"other network", func() { in.asn = 64501 }, ""},
		{"blocked network", func() { in.asn = 64496 }, "asn_block"},
		{"country goes first", func() { in.country, in.cfg.GeoBlock = "XA", []string{"XA"} }, "geo_block"},
		{"country excepted", func() { in.cfg.Exceptions = []string{"@country:XA"} }, ""},
		{"other exception", func() { in.cfg.GeoBlock, in.cfg.Exceptions = nil, []string{"198.51.100.0/24"} }, "asn_block"},
		{"network excepted", func() { in.cfg.Exceptions = []string{"@asn:64496"} }, ""},
		{"allowlisted", func() { in.cfg.Exceptions, in.allow = nil, []netip.Prefix{netip.MustParsePrefix("203.0.113.9/32")} }, ""},
		{"allowlist entry gone", func() { in.allow = nil }, "asn_block"},
	}
	for _, st := range steps {
		st.edit()
		if got := blockedBy(in); got != st.want {
			t.Fatalf("%s: blocked by %q, want %q", st.name, got, st.want)
		}
	}
	tr := trace(in)
	if last := tr[len(tr)-1]; last.Step != StepIntel || last.Detail != "AS64496" {
		t.Fatalf("trace ends with %+v", last)
	}
}

func TestASNBlockEditSequence(t *testing.T) {
	nft := &fakeNFT{}
	s := newService(t, nft)
	ctx := t.Context()
	db := map[uint32][]netip.Prefix{64496: {netip.MustParsePrefix("203.0.113.0/24")}, 64497: {netip.MustParsePrefix("198.51.100.0/24")}}
	s.env.ASNs = func(numbers []uint32) (map[uint32][]netip.Prefix, error) {
		out := map[uint32][]netip.Prefix{}
		for _, n := range numbers {
			if list := db[n]; len(list) > 0 {
				out[n] = list
			}
		}
		return out, nil
	}
	cfg := DefaultConfig()
	cfg.Enabled = true
	confirmed(t, s, cfg)
	before := nft.script()

	cfg.ASNBlock = []uint32{64496, 64500}
	_, err := s.Apply(ctx, cfg, false)
	asnError(t, err, "asn_block")
	if nft.script() != before {
		t.Fatal("a refused number changed the rules")
	}

	cfg.ASNBlock = []uint32{64497, 64496}
	confirmed(t, s, cfg)
	if out := nft.script(); !strings.Contains(out, "203.0.113.0/24 : goto intel_asn_64496") || !strings.Contains(out, "198.51.100.0/24 : goto intel_asn_64497") {
		t.Fatalf("blocked networks are not loaded:\n%s", out)
	}

	delete(db, 64497)
	if err := s.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if out := nft.script(); strings.Contains(out, "198.51.100.0/24") || !strings.Contains(out, "203.0.113.0/24 : goto intel_asn_64496") {
		t.Fatalf("a database update does not reach the rules:\n%s", out)
	}
	cfg.SSHRate = 5
	confirmed(t, s, cfg)

	known := s.env.ASNs
	s.env.ASNs = nil
	cfg.SSHRate = 6
	_, err = s.Apply(ctx, cfg, false)
	asnError(t, err, "asn_block")
	s.env.ASNs = known

	cfg.SSHRate = DefaultConfig().SSHRate
	cfg.ASNBlock = nil
	confirmed(t, s, cfg)
	if fwCanon(t, nft.script()) != fwCanon(t, before) {
		t.Fatalf("rules keep traces of a removed block:\n%s", nft.script())
	}
}

func TestStoredConfigWithoutASNBlock(t *testing.T) {
	const stored = `{"enabled":true,"policy":"drop","allow_ping":true,"ssh_rate":0,"containers":true,"rules":[{"id":"018f0000-0000-7000-8000-000000000001","protocol":"tcp","ports":"443","action":"accept","sources":["@asn:64496"]}],"geo_block":["XA"],"exceptions":["@asn:64497"]}`
	var c Config
	if err := json.Unmarshal([]byte(stored), &c); err != nil {
		t.Fatal(err)
	}
	if err := normalize(&c); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(c)
	if err != nil || strings.Contains(string(raw), "asn_block") {
		t.Fatalf("a config of an older panel gains the setting: %s %v", raw, err)
	}
	if !slices.Equal(c.ASNs(), []uint32{64496, 64497}) {
		t.Fatalf("rule sources %v", c.ASNs())
	}
}

func TestASNBlockOverAPI(t *testing.T) {
	f := newFirewallAPI(t)
	f.s.env.ASNs = func(numbers []uint32) (map[uint32][]netip.Prefix, error) {
		out := map[uint32][]netip.Prefix{}
		for _, n := range numbers {
			out[n] = []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}
		}
		return out, nil
	}
	body := func(asns any) map[string]any {
		b := map[string]any{"enabled": true, "policy": "accept", "allow_ping": true, "ssh_rate": 0, "containers": true, "rules": []any{}}
		if asns != nil {
			b["asn_block"] = asns
		}
		return b
	}
	stored := func(step string, want bool) {
		t.Helper()
		f.call(step+": confirm", 200, "", "POST", "/firewall/confirm", nil)
		cfg := f.call(step, 200, "", "GET", "/firewall", nil)["config"].(map[string]any)
		if _, ok := cfg["asn_block"]; ok != want {
			t.Fatalf("%s: config %v", step, cfg)
		}
	}
	f.call("a client that does not know the field", 200, "", "PUT", "/firewall", body(nil))
	stored("without the field", false)
	f.call("largest number", 200, "", "PUT", "/firewall", body([]int64{4294967295}))
	stored("largest number", true)
	for name, bad := range map[string]any{"zero": []int64{0}, "too large": []int64{4294967296}, "negative": []int64{-1}, "text": []string{"AS64496"}} {
		f.call(name, 422, "asn_block", "PUT", "/firewall", body(bad))
	}
	f.call("cleared", 200, "", "PUT", "/firewall", body([]int64{}))
	stored("cleared", false)
}

func TestNeighbourDiscoveryBeforeIntel(t *testing.T) {
	list := IPList{ID: "l1", Name: "bad", URL: "https://lists.example.com/a.txt"}
	for name, edit := range map[string]func(*Config){
		"country": func(c *Config) { c.GeoBlock = []string{"XA"} },
		"network": func(c *Config) { c.ASNBlock = []uint32{64500} },
		"list":    func(c *Config) { c.Lists = []IPList{list} },
	} {
		for _, policy := range []string{"accept", "drop"} {
			c := DefaultConfig()
			c.Enabled, c.Policy = true, policy
			edit(&c)
			in := fuzzInput(c)
			in.Lists[list.ID] = in.Lists[fuzzList]
			_, input, _ := strings.Cut(render(in), "chain input {")
			input, _, _ = strings.Cut(input, "}\n    chain ")
			nd, intel := strings.Index(input, "nd-neighbor-advert"), strings.Index(input, "jump intel")
			if nd < 0 || intel < 0 || nd > intel {
				t.Errorf("%s, policy %s: neighbour discovery at %d, blocking at %d:\n%s", name, policy, nd, intel, input)
			}
		}
	}
}
