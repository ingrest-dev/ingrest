package firewall

import (
	"encoding/json"
	"net/netip"
	"os"
	"os/exec"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"
)

const fuzzList = "01a19000-0000-7000-8000-0000000000a1"

type fwSeed struct {
	ports, source, iface, comment, family, proto, action string
	fwdAddr                                              string
	fwdPort, fwdTarget                                   int
	obKind, obName, obDest, obPorts                      string
	exception, geo                                       string
	asn                                                  uint32
}

func FuzzFirewallConfig(f *testing.F) {
	for _, s := range []fwSeed{
		{"80,443", "198.51.100.0/24", "", "web", "any", "tcp", "accept", "", 8080, 80, "all", "", "203.0.113.0/24", "25", "@country:XA", "XB", 64500},
		{" 8000-8100 , 22", "@country:xa", "eth0", "  ops ", "ipv4", "udp", "only", "192.0.2.10", 2222, 22, "container", "web.1", "@asn:as64500", "", "@asn:64501", "", 64501},
		{"", "@list:" + fuzzList, "tailscale0", "a\x1b[2Jb", "ipv6", "any", "drop", "2001:db8::10", 53, 5353, "user", "svc", "@list:" + fuzzList, "443", "2001:db8::/32", "XC", 0},
		{"1-65535", "@allowlist", "wg0.1", "\u202eevil", "", "", "reject", "", 1, 2, "network", "bridge-net", "", "0-1", "@blocklist", "xa", 4294967295},
		{"22", "::ffff:192.0.2.1", "a b", "x", "any", "tcp", "accept", "127.0.0.1", 80, 80, "host", "", "10.0.0.1/8", "53", "@list:nope", "ZZZ", 1},
		{"\"; flush ruleset", "1.2.3.4\"", "eth0\"", "ok", "any", "tcp", "drop", "1.2.3.4 } ", 80, 81, "container", "a\"b", "1.2.3.4;", "80 }", "@country:X\"", "X\n", 64496},
	} {
		f.Add(s.ports, s.source, s.iface, s.comment, s.family, s.proto, s.action, s.fwdAddr, s.fwdPort, s.fwdTarget, s.obKind, s.obName, s.obDest, s.obPorts, s.exception, s.geo, s.asn)
	}
	realNFT := os.Getenv("INGREST_NFT_NETNS") == "1"
	if realNFT {
		if out, err := exec.CommandContext(f.Context(), "sh", "-c", "ip link show eth0 || { ip link add eth0 type dummy && ip link set eth0 up; }").CombinedOutput(); err != nil {
			f.Fatalf("%v %s", err, out)
		}
	}
	f.Fuzz(func(t *testing.T, ports, source, iface, comment, family, proto, action, fwdAddr string, fwdPort, fwdTarget int, obKind, obName, obDest, obPorts, exception, geo string, asn uint32) {
		c := DefaultConfig()
		c.Enabled, c.Policy, c.SSHRate, c.Containers, c.AllowPing, c.DropLog = true, "drop", 30, true, true, true
		c.Lists = []IPList{{ID: fuzzList, Name: "src", URL: "https://lists.example.com/a.txt", Use: listSource}}
		c.Rules = []Rule{{Ports: "443", Action: "accept"}}
		var comments []*string
		for _, add := range []func(*Config) *string{
			func(c *Config) *string {
				c.Rules = append(c.Rules, Rule{Ports: ports, Sources: []string{source}, Interface: iface, Comment: comment, Family: family, Protocol: proto, Action: action})
				return &c.Rules[len(c.Rules)-1].Comment
			},
			func(c *Config) *string {
				c.Forwards = append(c.Forwards, Forward{Protocol: proto, Port: fwdPort, TargetAddr: fwdAddr, TargetPort: fwdTarget, Interface: iface, Comment: comment})
				return &c.Forwards[len(c.Forwards)-1].Comment
			},
			func(c *Config) *string {
				c.Outbound = append(c.Outbound, OutboundDeny{Target: DenyTarget{Kind: obKind, Name: obName}, Destinations: []string{obDest}, Protocol: proto, Ports: obPorts, Comment: comment})
				return &c.Outbound[len(c.Outbound)-1].Comment
			},
			func(c *Config) *string { c.Exceptions = append(c.Exceptions, exception); return nil },
			func(c *Config) *string { c.GeoBlock = append(c.GeoBlock, geo); return nil },
			func(c *Config) *string { c.ASNBlock = append(c.ASNBlock, asn, 64496, asn); return nil },
			func(c *Config) *string {
				c.Access = append(c.Access, PortAccess{Service: "ssh", Sources: []string{source, exception}})
				return nil
			},
			func(c *Config) *string {
				c.Access = append(c.Access, PortAccess{Service: ServiceWeb, Sources: []string{exception, source}})
				return nil
			},
		} {
			next := cloneConfig(t, c)
			got := add(&next)
			if normalize(&next) != nil {
				continue
			}
			c = next
			if got != nil {
				comments = append(comments, got)
			}
		}
		if err := normalize(&c); err != nil {
			t.Fatalf("pieces that pass alone fail together: %v", err)
		}
		for _, s := range comments {
			if strings.ContainsFunc(*s, func(r rune) bool { return r != ' ' && !unicode.IsGraphic(r) }) {
				t.Errorf("comment %q kept invisible characters", *s)
			}
		}
		again := cloneConfig(t, c)
		if err := normalize(&again); err != nil {
			t.Fatalf("a saved config is refused on the next save: %v\n%+v", err, c)
		}
		if !reflect.DeepEqual(again, c) {
			t.Fatalf("normalize is not stable:\n%+v\n%+v", c, again)
		}
		in := fuzzInput(c)
		out := render(in)
		if second := render(in); second != out {
			a, b := strings.Split(out, "\n"), strings.Split(second, "\n")
			for i := range min(len(a), len(b)) {
				if a[i] != b[i] {
					t.Fatalf("render is not stable at line %d:\n%s\n%s", i+1, a[i], b[i])
				}
			}
			t.Fatalf("render is not stable: %d and %d lines", len(a), len(b))
		}
		checkScript(t, out)
		if realNFT {
			if res, err := (OSNFT{}).Run(t.Context(), out, "-c", "-f", "-"); err != nil {
				t.Fatalf("nft refuses a valid config: %v\n%s\n%s", err, res, out)
			}
		}
	})
}

func cloneConfig(t *testing.T, c Config) Config {
	t.Helper()
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var out Config
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func fuzzInput(c Config) renderInput {
	net4, net6 := netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("2001:db8:1::/48")
	in := renderInput{
		Config: c,
		Essentials: []Port{
			{Protocol: "tcp", Port: 22, Reason: "ssh", Service: "ssh"},
			{Protocol: "tcp", Port: 24817, Reason: "panel", Service: ServicePanel, Sources: []string{"203.0.113.7"}},
			{Protocol: "tcp", Port: 80, Reason: "web", Service: ServiceWeb},
			{Protocol: "tcp", Port: 443, Reason: "web", Service: ServiceWeb},
			{Protocol: "udp", Port: 8853, Reason: "dns site", Service: siteServicePfx + "dns"},
		},
		SSHPorts:  []int{22},
		Countries: map[string][]netip.Prefix{},
		ASNs:      map[uint32][]netip.Prefix{},
		Lists:     map[string][]netip.Prefix{fuzzList: {net4, net6}, trustedID: {netip.MustParsePrefix("66.249.64.0/27"), netip.MustParsePrefix("2001:db8:b07::/48")}},
		Now:       time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC),
		Uplinks:   []string{"eth0"},
		Ephemeral: [2]int{32768, 60999},
		Workloads: Workloads{
			Containers: map[string][]netip.Addr{},
			Bridges:    map[string]string{},
			Users:      map[string]int{},
		},
	}
	in.Essentials = withAccess(in.Essentials, c)
	for _, code := range c.Countries() {
		in.Countries[code] = []netip.Prefix{net4, net6}
	}
	for _, n := range slices.Concat(c.ASNs(), c.ASNBlock) {
		in.ASNs[n] = []netip.Prefix{net4}
	}
	for _, r := range c.Outbound {
		switch r.Target.Kind {
		case TargetContainer:
			in.Workloads.Containers[r.Target.Name] = []netip.Addr{netip.MustParseAddr("172.17.0.5")}
		case TargetNetwork:
			in.Workloads.Bridges[r.Target.Name] = "br-0123456789ab"
		case TargetUser:
			in.Workloads.Users[r.Target.Name] = 1001
		}
	}
	return in
}

var quotedRe = regexp.MustCompile(`"[^"]*"`)

var safeQuoted = regexp.MustCompile(`^"[A-Za-z0-9_.:/@ ,=*-]*"$`)

func checkScript(t *testing.T, script string) {
	t.Helper()
	depth := 0
	for i, line := range strings.Split(script, "\n") {
		for _, r := range line {
			if r != '\t' && (r < ' ' || r > '~') {
				t.Fatalf("line %d holds %q:\n%s", i+1, r, line)
			}
		}
		for _, q := range quotedRe.FindAllString(line, -1) {
			if !safeQuoted.MatchString(q) {
				t.Fatalf("line %d quotes %s:\n%s", i+1, q, line)
			}
		}
		if strings.Count(line, `"`)%2 != 0 {
			t.Fatalf("line %d has an open quote:\n%s", i+1, line)
		}
		bare := quotedRe.ReplaceAllString(line, "")
		if strings.HasPrefix(strings.TrimSpace(bare), "#") {
			continue
		}
		if strings.Contains(bare, ";") && !strings.HasPrefix(strings.TrimSpace(bare), "type ") {
			t.Fatalf("line %d holds a statement separator:\n%s", i+1, line)
		}
		depth += strings.Count(bare, "{") - strings.Count(bare, "}")
		if depth < 0 {
			t.Fatalf("line %d closes a block that is not open:\n%s", i+1, line)
		}
	}
	if depth != 0 {
		t.Fatalf("script ends at depth %d", depth)
	}
}

func FuzzParseDrop(f *testing.F) {
	v4 := []byte{0x45, 0, 0, 40, 0, 0, 0x40, 0, 64, 6, 0, 0, 198, 51, 100, 7, 192, 0, 2, 1, 0x1f, 0x90, 0, 22}
	v6 := append([]byte{0x60, 0, 0, 0, 0, 8, 17, 64}, make([]byte, 32)...)
	v6 = append(v6, 0x30, 0x39, 0, 53)
	frag := append([]byte{0x60, 0, 0, 0, 0, 16, 44, 64}, make([]byte, 32)...)
	frag = append(frag, 6, 0, 0, 8, 0, 0, 0, 1)
	for _, p := range [][]byte{v4, v6, frag, {0x4f}, {0x45}, {0x60}, {}} {
		f.Add("rule:01a1 drop\x00", p)
		f.Add("blocklist reject", p)
	}
	f.Fuzz(func(t *testing.T, prefix string, payload []byte) {
		p, ok := parseDrop(prefix, payload)
		if !ok {
			return
		}
		if p.Key == "" || p.Action != "drop" && p.Action != "reject" || !p.IP.IsValid() || p.Protocol == "" {
			t.Fatalf("parsed %+v", p)
		}
		if p.Port != 0 && p.Protocol != "tcp" && p.Protocol != "udp" && p.Protocol != "sctp" {
			t.Fatalf("port %d on %s", p.Port, p.Protocol)
		}
	})
}

func FuzzParseList(f *testing.F) {
	for _, s := range []string{
		"198.51.100.0/24 ; spamhaus\n2001:db8::/32\n# comment 1.2.3.4\n",
		"::ffff:192.0.2.0/120\n::ffff:0.0.0.0/90\n0.0.0.0/0\n10.0.0.0/8\nfe80::1%eth0\n",
		`{"cidr":"203.0.113.0/24","asn":64500}` + "\n",
		"1.2.3.4/33 1.2.3.5\n::/0\n2001:db8::1/129 2001:db8::2\n",
	} {
		f.Add(s, false)
		f.Add(s, true)
	}
	f.Fuzz(func(t *testing.T, text string, source bool) {
		out, _, err := parseList(strings.NewReader(text), source)
		if err != nil {
			return
		}
		for i, p := range out {
			if !p.IsValid() || p != p.Masked() || p.Addr().Is4In6() || p.Addr().Zone() != "" || tooWide(p) {
				t.Fatalf("entry %v", p)
			}
			if !source && isReserved(p) {
				t.Fatalf("reserved %v in a block list", p)
			}
			if i > 0 && (out[i-1] == p || out[i-1].Addr().Compare(p.Addr()) > 0) {
				t.Fatalf("entries not sorted and unique: %v %v", out[i-1], p)
			}
		}
	})
}
