package firewall

import (
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

var listingNoise = regexp.MustCompile(`packets \d+ bytes \d+|(timeout|expires) [0-9dhms.]+|# handle \d+`)

func nftListing(t *testing.T) string {
	t.Helper()
	out, err := (OSNFT{}).Run(t.Context(), "", "list", "table", "inet", Table)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	var blocks []string
	var cur strings.Builder
	for line := range strings.Lines(listingNoise.ReplaceAllString(string(out), "")) {
		if strings.TrimSpace(line) == "" {
			continue
		}
		cur.WriteString(line)
		if line == "\t}\n" {
			blocks = append(blocks, cur.String())
			cur.Reset()
		}
	}
	slices.Sort(blocks)
	return strings.Join(blocks, "") + cur.String()
}

func nftLoad(t *testing.T, step, script string) {
	t.Helper()
	if out, err := (OSNFT{}).Run(t.Context(), script, "-f", "-"); err != nil {
		t.Fatalf("%s: %v\n%s\n%s", step, err, out, script)
	}
}

func TestNftDeltaSequence(t *testing.T) {
	if os.Getenv("INGREST_NFT_NETNS") != "1" {
		t.Skip("set INGREST_NFT_NETNS=1 and run as root inside unshare -n")
	}
	for _, dev := range []string{"d0", "d1"} {
		if out, err := exec.CommandContext(t.Context(), "sh", "-c", "ip link add "+dev+" type dummy && ip link set "+dev+" up").CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	now := time.Now()
	in := renderInput{
		Uplinks:    []string{"d0"},
		Ephemeral:  [2]int{32768, 60999},
		Config:     Config{Enabled: true, Policy: "drop", AllowPing: true, Containers: true, GeoBlock: []string{"XA"}},
		Essentials: []Port{{Protocol: "tcp", Port: 22}, {Protocol: "udp", Port: 443}}, SSHPorts: []int{22}, Now: now,
		Countries: map[string][]netip.Prefix{
			"XA": {netip.MustParsePrefix("1.0.1.0/24"), netip.MustParsePrefix("1.0.2.0/23"), netip.MustParsePrefix("2001:250::/35")},
			"XE": {netip.MustParsePrefix("5.8.0.0/16"), netip.MustParsePrefix("5.9.0.0/16")},
		},
	}
	steps := []struct {
		name string
		edit func()
	}{
		{"add rule", func() { in.Config.Rules = []Rule{{ID: "a", Action: "accept", Protocol: "tcp", Ports: "8080"}} }},
		{"add country", func() { in.Config.GeoBlock = []string{"XA", "XE"} }},
		{"add ASNs", func() {
			in.Config.ASNBlock = []uint32{64496, 64497}
			in.ASNs = map[uint32][]netip.Prefix{64496: {netip.MustParsePrefix("1.0.1.0/25"), netip.MustParsePrefix("203.0.113.0/25")}, 64497: {netip.MustParsePrefix("2001:db8:a::/48")}}
		}},
		{"autoban", func() { in.Entries = []entry{{Set: SetBlock, CIDR: "203.0.113.0/24", Expires: now.Add(time.Hour)}} }},
		{"drop log on", func() { in.Config.DropLog = true }},
		{"ssh rate on", func() { in.Config.SSHRate = 5 }},
		{"acme window", func() { in.ACMEUntil = now.Add(5 * time.Minute) }},
		{"country rule", func() {
			in.Config.Rules = append(in.Config.Rules, Rule{ID: "b", Action: "drop", Protocol: "any", Sources: []string{"@country:XE"}})
		}},
		{"shrink a country", func() { in.Countries["XA"] = in.Countries["XA"][:1] }},
		{"policy accept", func() { in.Config.Policy = "accept" }},
		{"containers off", func() { in.Config.Containers = false }},
		{"ssh rate off", func() { in.Config.SSHRate = 0 }},
		{"drop log off", func() { in.Config.DropLog = false }},
		{"drop a country", func() { in.Config.GeoBlock = []string{"XE"}; in.Config.Rules = in.Config.Rules[:1] }},
		{"add lists", func() {
			in.Config.Lists = []IPList{{ID: "drop1", Name: "d1", URL: "https://example.com/1"}, {ID: "drop2", Name: "d2", URL: "https://example.com/2"}}
			in.Lists = map[string][]netip.Prefix{"drop1": nil, "drop2": {netip.MustParsePrefix("5.8.0.0/15"), netip.MustParsePrefix("2001:250::/36")}}
			for i := range 60 {
				in.Lists["drop1"] = append(in.Lists["drop1"], netip.PrefixFrom(netip.AddrFrom4([4]byte{100, byte(i * 2), 0, 0}), 16))
			}
		}},
		{"list refresh, small change", func() {
			in.Lists["drop1"] = append(slices.Clone(in.Lists["drop1"][2:]), netip.MustParsePrefix("100.1.0.0/16"), netip.MustParsePrefix("100.0.0.0/24"))
		}},
		{"lists reordered", func() { in.Config.Lists[0], in.Config.Lists[1] = in.Config.Lists[1], in.Config.Lists[0] }},
		{"drop a list", func() { in.Config.Lists = in.Config.Lists[:1] }},
		{"uplink renamed", func() { in.Uplinks = []string{"d1"} }},
		{"two uplinks", func() { in.Uplinks = []string{"d0", "d1"} }},
		{"udp rule", func() {
			in.Config.Rules = append(in.Config.Rules, Rule{ID: "u", Action: "accept", Protocol: "udp", Ports: "443,400-500,3478"})
		}},
		{"no uplinks", func() { in.Uplinks = nil }},
		{"uplink back", func() { in.Uplinks = []string{"d0"} }},
		{"unban", func() { in.Entries = nil }},
		{"drop an ASN", func() { in.Config.ASNBlock = in.Config.ASNBlock[:1] }},
		{"no ASNs", func() { in.Config.ASNBlock = nil }},
		{"no intel", func() { in.Config.GeoBlock = nil }},
		{"intel off", func() { in.Config.Lists = nil }},
		{"intel back", func() { in.Config.GeoBlock = []string{"XA"} }},
		{"containers on", func() { in.Config.Containers = true }},
	}
	prev, _, _ := parseScript(render(in))
	nftLoad(t, "initial", prev.String())
	for _, st := range steps {
		st.edit()
		script := render(in)
		next, _, ok := parseScript(script)
		if !ok {
			t.Fatalf("%s: render does not parse", st.name)
		}
		d := next.delta(prev)
		if st.name == "list refresh, small change" && (!strings.Contains(d, "flush map inet "+Table+" intel4\n") || strings.Contains(d, "delete element")) {
			t.Fatalf("a changed map must be refilled, not edited element by element:\n%s", d)
		}
		nftLoad(t, st.name+" delta", d)
		got := nftListing(t)
		nftLoad(t, st.name+" full", script)
		if want := nftListing(t); got != want {
			t.Fatalf("%s: delta state differs from a full load\ndelta:\n%s\nfull:\n%s\nscript:\n%s", st.name, got, want, next.delta(prev))
		}
		prev = next
	}
	nftLoad(t, "cleanup", resetScript())
}

func TestNftDeltaKeepsMeters(t *testing.T) {
	if os.Getenv("INGREST_NFT_NETNS") != "1" {
		t.Skip("set INGREST_NFT_NETNS=1 and run as root inside unshare -n")
	}
	in := renderInput{Config: Config{Enabled: true, Policy: "drop", SSHRate: 5}, Essentials: []Port{{Protocol: "tcp", Port: 22}}, SSHPorts: []int{22}, Now: time.Now()}
	prev, _, _ := parseScript(render(in))
	nftLoad(t, "initial", prev.String())
	nftLoad(t, "meter element", "add element inet "+Table+" ssh_meter4 { 192.0.2.7 }\n")
	in.Config.Rules = []Rule{{ID: "a", Action: "accept", Protocol: "tcp", Ports: "8080"}}
	next, _, _ := parseScript(render(in))
	nftLoad(t, "delta", next.delta(prev))
	if !strings.Contains(nftListing(t), "192.0.2.7") {
		t.Fatal("an unchanged meter lost its state")
	}
	nftLoad(t, "cleanup", resetScript())
}

func TestNftResyncSets(t *testing.T) {
	if os.Getenv("INGREST_NFT_NETNS") != "1" {
		t.Skip("set INGREST_NFT_NETNS=1 and run as root inside unshare -n")
	}
	now := time.Now()
	in := renderInput{
		Config:     Config{Enabled: true, Policy: "drop", SSHRate: 5, GeoBlock: []string{"XA"}},
		Essentials: []Port{{Protocol: "tcp", Port: 22}}, SSHPorts: []int{22}, Now: now,
		Countries: map[string][]netip.Prefix{"XA": {netip.MustParsePrefix("1.0.1.0/24"), netip.MustParsePrefix("2001:250::/35")}},
		Entries:   []entry{{Set: SetBlock, CIDR: "203.0.113.0/24", Expires: now.Add(24 * time.Hour)}},
	}
	script := render(in)
	live, _, _ := parseScript(script)
	nftLoad(t, "initial", script)
	nftLoad(t, "meter element", "add element inet "+Table+" ssh_meter4 { 192.0.2.7 }\n")
	want := nftListing(t)
	handles := func() string {
		out, err := (OSNFT{}).Run(t.Context(), "", "-a", "list", "chain", "inet", Table, "input")
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return regexp.MustCompile(`packets \d+ bytes \d+`).ReplaceAllString(string(out), "")
	}
	before := handles()
	nftLoad(t, "out of band", "flush set inet "+Table+" "+SetBlock+"4\ndelete element inet "+Table+" intel4 { 1.0.1.0/24 }\n")
	if nftListing(t) == want {
		t.Fatal("the out-of-band edit did not change the table")
	}
	in.Now = now.Add(ListRefresh)
	next, _, _ := parseScript(render(in))
	d, ok := next.resync(live)
	if !ok {
		t.Fatal("an unchanged config resyncs its sets")
	}
	nftLoad(t, "resync", d)
	if got := nftListing(t); got != want {
		t.Fatalf("the resync restores the sets and keeps the meter\ngot:\n%s\nwant:\n%s", got, want)
	}
	if after := handles(); after != before {
		t.Fatalf("the resync touched the chains\nbefore:\n%s\nafter:\n%s", before, after)
	}
	nftLoad(t, "cleanup", resetScript())
}

func TestNftBans(t *testing.T) {
	if os.Getenv("INGREST_NFT_NETNS") != "1" {
		t.Skip("set INGREST_NFT_NETNS=1 and run as root inside unshare -n")
	}
	s := newService(t, OSNFT{})
	s.env.Root = t.TempDir()
	s.maxAuto = 300
	cfg := DefaultConfig()
	cfg.Enabled = true
	confirmed(t, s, cfg)
	if _, err := s.AddEntry(t.Context(), SetBlock, EntryInput{CIDR: "203.0.113.0/24"}, netip.Addr{}); err != nil {
		t.Fatal(err)
	}
	check := func(step string) {
		t.Helper()
		rows, err := s.Entries(t.Context(), SetBlock)
		if err != nil {
			t.Fatal(err)
		}
		var want, got []string
		for _, r := range rows {
			want = append(want, r.CIDR)
		}
		for _, fam := range []string{"4", "6"} {
			out, err := (OSNFT{}).Run(t.Context(), "", "list", "set", "inet", Table, SetBlock+fam)
			if err != nil {
				t.Fatal(err)
			}
			_, elems, _ := strings.Cut(string(out), "elements = { ")
			elems, _, _ = strings.Cut(elems, " }")
			for e := range strings.SplitSeq(elems, ",") {
				if f := strings.Fields(e); len(f) > 0 {
					got = append(got, f[0])
				}
			}
		}
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("%s: kernel has %d addresses, database %d\n%v\n%v", step, len(got), len(want), got, want)
		}
	}
	for step, size := range []int{1, 150, 100, 40, 1, 200} {
		var list []BanInput
		for i := range size {
			list = append(list, BanInput{IP: benchAddr(i%2 == 0, step<<8|i), TTL: time.Hour, Source: "shield"})
		}
		if _, err := s.BanAll(t.Context(), list); err != nil {
			t.Fatal(err)
		}
		check(fmt.Sprintf("batch %d", step))
	}
	rows, err := s.Entries(t.Context(), SetBlock)
	if err != nil || len(rows) != 301 {
		t.Fatalf("%d bans, want 300 and the one by hand: %v", len(rows), err)
	}
	if err := s.dropEntries(t.Context(), SetBlock, rows[:20]); err != nil {
		t.Fatal(err)
	}
	check("lifted")
}
