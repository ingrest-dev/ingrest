package firewall

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

type fwT interface {
	Helper()
	Fatal(args ...any)
	Fatalf(format string, args ...any)
}

type fwEntry struct {
	set, cidr, comment string
	expires            time.Time
	auto               int
}

type fwMachine struct {
	ctx        context.Context
	host       *fakeHost
	root       string
	st         *store.Store
	nft        *fakeNFT
	bootChains []string
	s          *Service
	now        time.Time
	draft      Config
	confirmed  Config
	pending    *Config
	deadline   time.Time
	entries    map[string]fwEntry
	bans       int
}

var (
	fwCaller   = netip.MustParseAddr("192.0.2.1")
	fwCIDRs    = []string{"203.0.113.0/28", "203.0.113.5", "203.0.113.64/26", "198.51.100.7", "192.0.2.0/24", "2001:db8::/48", "2001:db8::5"}
	fwPorts    = []string{"", "80", "443", "80,443", "8000-8100", "5432", "53"}
	fwSources  = []string{"10.0.0.0/8", "2001:db8::/32", "@allowlist", "@country:XA", "198.51.100.0/24"}
	fwGeo      = map[string][]netip.Prefix{"XA": {netip.MustParsePrefix("100.64.1.0/24"), netip.MustParsePrefix("fd00:a::/35")}, "XE": {netip.MustParsePrefix("100.65.0.0/16")}}
	fwASNs     = map[uint32][]netip.Prefix{64496: {netip.MustParsePrefix("100.66.0.0/16"), netip.MustParsePrefix("fd00:b::/35")}, 64497: {netip.MustParsePrefix("100.65.0.0/17")}}
	fwElemList = regexp.MustCompile(`elements = \{ (.*) \}`)
	fwBot      = "100.64.1.201"
	fwBotPeer  = "100.64.1.10"
	fwBans     = []string{"203.0.113.5", "203.0.113.77", "198.51.100.7", "198.51.100.8", "100.65.0.9", "192.0.2.50", "2001:db8:0:1::/64", "2001:db8:5:6::/64", "2001:db9:1:1::/64"}
)

func newFwMachine(t *testing.T) *fwMachine {
	m := &fwMachine{ctx: t.Context(), nft: &fakeNFT{}, now: time.Now().UTC().Truncate(time.Second), entries: map[string]fwEntry{}, root: t.TempDir()}
	m.host = &fakeHost{docker: true, rules: map[string][]string{}, forward: "0", sysctlV6: "1"}
	for _, d := range []string{"/etc/sysctl.d", "/etc/systemd/system", "/run"} {
		if err := os.MkdirAll(m.root+d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	m.st = storetest.Open(t)
	if err := os.MkdirAll(filepath.Join(m.root, "lists"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m.root, "lists", trustedID+".txt"), []byte("100.64.1.200/29\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m.start()
	if err := m.s.saveListStates(m.ctx, map[string]listState{trustedID: {URL: m.s.trustedURL, Use: listSource, Entries: 1, CheckedAt: m.now}}); err != nil {
		t.Fatal(err)
	}
	m.draft = DefaultConfig()
	m.draft.Enabled = true
	m.draft.Policy = "drop"
	m.draft.GeoBlock = []string{"XA"}
	m.draft.Rules = []Rule{{Action: "accept", Protocol: "tcp", Ports: "80,443"}}
	if _, err := m.s.Apply(m.ctx, cloneJSON(t, m.draft), false); err != nil {
		t.Fatal(err)
	}
	if err := m.s.Confirm(m.ctx, ""); err != nil {
		t.Fatal(err)
	}
	m.confirmed = m.state(t).Config
	m.draft = cloneJSON(t, m.confirmed)
	m.checkBoot(t, m.confirmed, false)
	return m
}

func (m *fwMachine) start() {
	s := NewService(m.st, m.nft, Env{
		PanelPort: 24817,
		SSHPorts:  func(context.Context) ([]int, error) { return []int{2222}, nil },
		SitePorts: func(context.Context) ([]Port, error) {
			return []Port{{Protocol: "udp", Port: 5353, Reason: "site dns"}}, nil
		},
		Cmd:        m.host.run,
		Root:       m.root,
		Drift:      drift.New(),
		ForwardDir: filepath.Join(m.root, "data", "firewall"),
		BootDir:    filepath.Join(m.root, "data", "firewall"),
		Uplinks:    func(context.Context) ([]string, error) { return []string{"eth0"}, nil },
	})
	s.now = func() time.Time { return m.now }
	s.window = 2 * time.Minute
	s.bootDelay = 0
	s.maxAuto = 4
	s.trustedURL = "https://bots.invalid/trusted-bots.txt"
	s.env.ListsDir = filepath.Join(m.root, "lists")
	s.env.Country = func(ip netip.Addr) string {
		for code, list := range fwGeo {
			if inAny(list, ip) {
				return code
			}
		}
		return ""
	}
	s.env.Countries = func(codes []string) (map[string][]netip.Prefix, error) {
		out := map[string][]netip.Prefix{}
		for _, c := range codes {
			out[c] = fwGeo[c]
		}
		return out, nil
	}
	s.env.ASN = func(ip netip.Addr) uint32 {
		for n, list := range fwASNs {
			if inAny(list, ip) {
				return n
			}
		}
		return 0
	}
	s.env.ASNs = func(numbers []uint32) (map[uint32][]netip.Prefix, error) {
		out := map[uint32][]netip.Prefix{}
		for _, n := range numbers {
			out[n] = fwASNs[n]
		}
		return out, nil
	}
	m.s = s
}

func (m *fwMachine) state(t fwT) *State {
	st, err := m.s.State(m.ctx)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func (m *fwMachine) effective() Config {
	if m.pending != nil {
		return *m.pending
	}
	return m.confirmed
}

func fwCanon(t fwT, script string) string {
	if script == "" {
		return ""
	}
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
		lines := slices.Clone(o.lines)
		for i, l := range lines {
			l = elemTimeoutRe.ReplaceAllString(l, "")
			lines[i] = fwElemList.ReplaceAllStringFunc(l, func(s string) string {
				elems := strings.Split(fwElemList.FindStringSubmatch(s)[1], ", ")
				slices.Sort(elems)
				return "elements = { " + strings.Join(elems, ", ") + " }"
			})
		}
		o.lines = lines
		o.write(&b)
	}
	return b.String()
}

func (m *fwMachine) snapshot(t fwT) string {
	c, p, err := m.s.load(m.ctx)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString(fwCanon(t, m.nft.script()))
	b.WriteString(cloneJSONString(t, c))
	if p != nil {
		b.WriteString(cloneJSONString(t, *p))
	}
	for _, set := range []string{SetAllow, SetBlock} {
		list, err := m.s.Entries(m.ctx, set)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range list {
			b.WriteString(e.Set + e.CIDR + e.Comment + "\n")
		}
	}
	return b.String()
}

func (m *fwMachine) check(t fwT) {
	t.Helper()
	confirmed, pending, err := m.s.load(m.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(confirmed, m.confirmed) {
		t.Fatalf("confirmed config:\n%+v\nwant\n%+v", confirmed, m.confirmed)
	}
	if (pending != nil) != (m.pending != nil) || pending != nil && (!reflect.DeepEqual(pending.Config, *m.pending) || !pending.Deadline.Equal(m.deadline)) {
		t.Fatalf("pending change %+v, want %+v until %s", pending, m.pending, m.deadline)
	}
	again := cloneJSON(t, confirmed)
	if err := normalize(&again); err != nil || !reflect.DeepEqual(again, confirmed) {
		t.Fatalf("saved config does not normalize to itself: %v\n%+v\n%+v", err, confirmed, again)
	}
	got := map[string]fwEntry{}
	for _, set := range []string{SetAllow, SetBlock} {
		list, err := m.s.Entries(m.ctx, set)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range list {
			got[e.ID] = fwEntry{set: e.Set, cidr: e.CIDR, comment: e.Comment}
		}
	}
	want := map[string]fwEntry{}
	for id, e := range m.entries {
		if e.expires.IsZero() || e.expires.After(m.now) {
			want[id] = fwEntry{set: e.set, cidr: e.cidr, comment: e.comment}
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("entries %v, want %v", got, want)
	}
	m.s.mu.Lock()
	script, err := m.s.script(m.ctx, effective(confirmed, pending))
	again2, err2 := m.s.script(m.ctx, effective(confirmed, pending))
	m.s.mu.Unlock()
	if err != nil || err2 != nil {
		t.Fatal(errors.Join(err, err2))
	}
	if script != again2 {
		t.Fatalf("render is not stable:\n%s\n%s", script, again2)
	}
	if loaded, fresh := fwCanon(t, m.nft.script()), fwCanon(t, script); loaded != fresh {
		t.Fatalf("loaded ruleset differs from a fresh render\nloaded:\n%s\nfresh:\n%s", loaded, fresh)
	}
	m.checkHost(t, activeForwards(effective(confirmed, pending).Forwards))
	m.checkBoot(t, confirmed, pending != nil)
	m.checkTrusted(t, effective(confirmed, pending), script)
}

func rulesetChains(rs *ruleset) []string {
	var out []string
	for _, o := range rs.objs {
		if o.kind == "chain" && o.name != chainEarly {
			out = append(out, o.name+"\n"+strings.Join(o.lines, "\n"))
		}
	}
	slices.Sort(out)
	return out
}

func (m *fwMachine) bootRules(t fwT) (*ruleset, bool) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(m.s.env.BootDir, bootNft))
	_, uerr := os.Stat(m.s.path(bootUnitPath))
	if err != nil || uerr != nil {
		if err == nil || uerr == nil {
			t.Fatalf("boot rules half there: file %v, unit %v", err, uerr)
		}
		return nil, false
	}
	boot, _, ok := parseScript(string(data))
	if !ok || boot == nil {
		t.Fatalf("boot rules do not parse:\n%s", data)
	}
	if _, early := boot.find(chainEarly); early {
		t.Fatal("boot rules carry the early stage: its devices may not exist yet at boot")
	}
	return boot, true
}

func (m *fwMachine) checkBoot(t fwT, confirmed Config, pending bool) {
	t.Helper()
	boot, ok := m.bootRules(t)
	if ok != confirmed.Enabled {
		t.Fatalf("boot rules present %v, confirmed firewall on %v", ok, confirmed.Enabled)
	}
	var got []string
	if ok {
		got = rulesetChains(boot)
	}
	if pending {
		if !slices.Equal(got, m.bootChains) {
			t.Fatal("boot rules changed before the change was confirmed")
		}
		return
	}
	if ok {
		for _, set := range []string{SetAllow, SetBlock} {
			var want []string
			timed := map[string]bool{}
			for _, e := range m.entries {
				switch {
				case e.set != set:
				case e.expires.IsZero():
					want = append(want, e.cidr)
				default:
					timed[e.cidr] = true
				}
			}
			var got []string
			for _, fam := range []string{"4", "6"} {
				o, _ := boot.find(set + fam)
				for e := range strings.SplitSeq(o.key, ", ") {
					if e != "" && !timed[e] {
						got = append(got, e)
					}
				}
			}
			slices.Sort(want)
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Fatalf("boot %s %v, want %v", set, got, want)
			}
		}
		live, _, lok := parseScript(m.nft.script())
		if !lok || live == nil {
			t.Fatalf("loaded rules do not parse:\n%s", m.nft.script())
		}
		if _, early := live.find(chainEarly); !early {
			t.Fatal("loaded rules lost the early stage")
		}
		if !slices.Equal(got, rulesetChains(live)) {
			t.Fatalf("boot chains differ from the loaded ones\nboot:\n%s\nloaded:\n%s", strings.Join(got, "\n"), m.nft.script())
		}
	}
	m.bootChains = got
}

func (m *fwMachine) checkTrusted(t fwT, cfg Config, script string) {
	t.Helper()
	for line := range strings.Lines(script) {
		if strings.Contains(line, "saddr @"+setTrusted) && !strings.Contains(line, "dport { 80, 443 } ") && !strings.Contains(line, "dport 443 ") && !strings.Contains(line, "dport 80 ") {
			t.Fatalf("trusted bots pass outside the site ports: %s", line)
		}
	}
	trace := func(ip string, port int) *Trace {
		tr, err := m.s.Trace(m.ctx, ip, port, "tcp", false)
		if err != nil {
			t.Fatal(err)
		}
		return tr
	}
	if bot, peer := trace(fwBot, 2222), trace(fwBotPeer, 2222); bot.Allowed != peer.Allowed {
		t.Fatalf("a trusted bot gets more than its country on SSH:\n%+v\n%+v", bot.Steps, peer.Steps)
	}
	bot := trace(fwBot, 443)
	if cfg.TrustedBotsOff {
		if peer := trace(fwBotPeer, 443); bot.Allowed != peer.Allowed {
			t.Fatalf("switch off, a trusted bot still differs from its country:\n%+v\n%+v", bot.Steps, peer.Steps)
		}
		return
	}
	if len(bot.Steps) == 0 {
		return
	}
	last := bot.Steps[len(bot.Steps)-1]
	if last.Verdict == VerdictDrop && (last.Step == StepIntel || last.Step == StepEssential && geoSources(cfg.accessOf(ServiceWeb))) {
		t.Fatalf("a trusted bot is dropped by a country restriction on 443: %+v", bot.Steps)
	}
}

func (m *fwMachine) checkHost(t fwT, active []Forward) {
	t.Helper()
	want := map[string]int{}
	v4 := false
	for _, f := range active {
		if !f.remote() {
			continue
		}
		if netip.MustParseAddr(f.TargetAddr).Is6() {
			want["ip6tables"]++
		} else {
			want["iptables"]++
			v4 = true
		}
	}
	m.host.mu.Lock()
	defer m.host.mu.Unlock()
	for _, bin := range []string{"iptables", "ip6tables"} {
		if got := len(m.host.rules[bin]); got != want[bin] {
			t.Fatalf("%s DOCKER-USER holds %d forward rules, want %d: %v", bin, got, want[bin], m.host.rules[bin])
		}
	}
	_, err := os.Stat(m.root + forwardSysctl)
	if v4 && (err != nil || m.host.forward != "1") || !v4 && err == nil {
		t.Fatalf("ip_forward %s, sysctl file %v, remote IPv4 forwards %v", m.host.forward, err, v4)
	}
}

func (m *fwMachine) refused(t *rapid.T, what string, err error, before string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s accepted", what)
	}
	if after := m.snapshot(t); after != before {
		t.Fatalf("refused %s (%v) changed state:\n%s\n%s", what, err, before, after)
	}
}

func (m *fwMachine) exempt(cfg Config, cidr string) bool {
	p := prefixOf(cidr)
	return slices.ContainsFunc(cfg.Exceptions, func(e string) bool {
		if code, ok := strings.CutPrefix(e, countryPrefix); ok {
			return inAny(fwGeo[code], p.Addr())
		}
		return prefixOf(e).Overlaps(p)
	})
}

func (m *fwMachine) listed(set string, p netip.Prefix) bool {
	for _, e := range m.entries {
		if e.set == set && (e.expires.IsZero() || e.expires.After(m.now)) && prefixOf(e.cidr).Overlaps(p) {
			return true
		}
	}
	return false
}

func (m *fwMachine) firstAuto() string {
	first, n := "", 0
	for id, e := range m.entries {
		if e.auto == 0 || !e.expires.IsZero() && !e.expires.After(m.now) {
			continue
		}
		n++
		if strings.HasPrefix(id, "new ") {
			continue
		}
		if first == "" {
			first = id
			continue
		}
		f := m.entries[first]
		switch {
		case e.expires.IsZero() != f.expires.IsZero():
			if f.expires.IsZero() {
				first = id
			}
		case e.expires.Before(f.expires) || e.expires.Equal(f.expires) && e.auto < f.auto:
			first = id
		}
	}
	if n <= m.s.maxAuto {
		return ""
	}
	return first
}

func (m *fwMachine) entryID(t *rapid.T) string {
	var ids []string
	for id, e := range m.entries {
		if e.expires.IsZero() || e.expires.After(m.now) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		t.Skip("no entries")
	}
	slices.Sort(ids)
	return rapid.SampledFrom(ids).Draw(t, "entry")
}

func (m *fwMachine) drawRule(t *rapid.T) Rule {
	r := Rule{
		Action:   rapid.SampledFrom([]string{"accept", "drop", "reject"}).Draw(t, "action"),
		Protocol: rapid.SampledFrom([]string{"tcp", "udp", "any"}).Draw(t, "protocol"),
		Ports:    rapid.SampledFrom(fwPorts).Draw(t, "ports"),
		Family:   rapid.SampledFrom([]string{"", "ipv4", "ipv6"}).Draw(t, "family"),
	}
	for _, src := range fwSources {
		if rapid.IntRange(0, 3).Draw(t, "source "+src) == 0 {
			r.Sources = append(r.Sources, src)
		}
	}
	return r
}

func (m *fwMachine) actions() map[string]func(*rapid.T) {
	return map[string]func(*rapid.T){
		"toggle": func(t *rapid.T) {
			switch rapid.IntRange(0, 12).Draw(t, "field") {
			case 0:
				m.draft.Enabled = !m.draft.Enabled
			case 5, 6, 7, 8:
				m.draft.Enabled = true
			case 1:
				m.draft.Policy = rapid.SampledFrom([]string{"accept", "drop"}).Draw(t, "policy")
			case 2:
				m.draft.AllowPing = !m.draft.AllowPing
			case 3:
				m.draft.SSHRate = rapid.SampledFrom([]int{0, 7, 30}).Draw(t, "ssh rate")
			default:
				m.draft.Containers = !m.draft.Containers
			}
		},
		"geo": func(t *rapid.T) {
			m.draft.GeoBlock = nil
			for _, c := range []string{"XA", "XE"} {
				if rapid.Bool().Draw(t, "geo "+c) {
					m.draft.GeoBlock = append(m.draft.GeoBlock, c)
				}
			}
			m.draft.ASNBlock = nil
			for _, n := range []uint32{64496, 64497} {
				if rapid.Bool().Draw(t, "asn "+strconv.Itoa(int(n))) {
					m.draft.ASNBlock = append(m.draft.ASNBlock, n)
				}
			}
			m.draft.Exceptions = nil
			if rapid.Bool().Draw(t, "exception") {
				m.draft.Exceptions = []string{rapid.SampledFrom([]string{"198.51.100.0/24", "@country:XE", "2001:db8::/32"}).Draw(t, "exception value")}
			}
		},
		"addRule": func(t *rapid.T) {
			if len(m.draft.Rules) >= 6 {
				t.Skip("enough rules")
			}
			m.draft.Rules = append(m.draft.Rules, m.drawRule(t))
		},
		"editRule": func(t *rapid.T) {
			if len(m.draft.Rules) == 0 {
				t.Skip("no rules")
			}
			i := rapid.IntRange(0, len(m.draft.Rules)-1).Draw(t, "rule")
			r := m.drawRule(t)
			r.ID = m.draft.Rules[i].ID
			m.draft.Rules = slices.Clone(m.draft.Rules)
			m.draft.Rules[i] = r
		},
		"toggleRule": func(t *rapid.T) {
			if len(m.draft.Rules) == 0 {
				t.Skip("no rules")
			}
			i := rapid.IntRange(0, len(m.draft.Rules)-1).Draw(t, "rule")
			m.draft.Rules = slices.Clone(m.draft.Rules)
			m.draft.Rules[i].Disabled = !m.draft.Rules[i].Disabled
		},
		"moveRule": func(t *rapid.T) {
			if len(m.draft.Rules) < 2 {
				t.Skip("one rule")
			}
			i := rapid.IntRange(1, len(m.draft.Rules)-1).Draw(t, "rule")
			m.draft.Rules = slices.Clone(m.draft.Rules)
			m.draft.Rules[i-1], m.draft.Rules[i] = m.draft.Rules[i], m.draft.Rules[i-1]
		},
		"dropRule": func(t *rapid.T) {
			if len(m.draft.Rules) == 0 {
				t.Skip("no rules")
			}
			i := rapid.IntRange(0, len(m.draft.Rules)-1).Draw(t, "rule")
			m.draft.Rules = slices.Delete(slices.Clone(m.draft.Rules), i, i+1)
		},
		"addForward": func(t *rapid.T) {
			if len(m.draft.Forwards) >= 4 {
				t.Skip("enough forwards")
			}
			m.draft.Forwards = append(slices.Clone(m.draft.Forwards), Forward{
				Protocol:   rapid.SampledFrom([]string{"tcp", "udp"}).Draw(t, "forward protocol"),
				Port:       rapid.SampledFrom([]int{18080, 18081, 8443}).Draw(t, "forward port"),
				TargetAddr: rapid.SampledFrom([]string{"", "10.9.0.5", "10.9.0.6", "fd00::5"}).Draw(t, "target"),
				TargetPort: rapid.SampledFrom([]int{80, 18082}).Draw(t, "target port"),
			})
		},
		"toggleForward": func(t *rapid.T) {
			if len(m.draft.Forwards) == 0 {
				t.Skip("no forwards")
			}
			i := rapid.IntRange(0, len(m.draft.Forwards)-1).Draw(t, "forward")
			m.draft.Forwards = slices.Clone(m.draft.Forwards)
			m.draft.Forwards[i].Disabled = !m.draft.Forwards[i].Disabled
		},
		"dropForward": func(t *rapid.T) {
			if len(m.draft.Forwards) == 0 {
				t.Skip("no forwards")
			}
			i := rapid.IntRange(0, len(m.draft.Forwards)-1).Draw(t, "forward")
			m.draft.Forwards = slices.Delete(slices.Clone(m.draft.Forwards), i, i+1)
		},
		"addOutbound": func(t *rapid.T) {
			if len(m.draft.Outbound) >= 4 {
				t.Skip("enough outbound rules")
			}
			o := OutboundDeny{
				Target:   DenyTarget{Kind: rapid.SampledFrom([]string{TargetAll, TargetHost}).Draw(t, "outbound target")},
				Protocol: rapid.SampledFrom([]string{"tcp", "udp", "any"}).Draw(t, "outbound protocol"),
				Ports:    rapid.SampledFrom([]string{"", "25", "6667-6669"}).Draw(t, "outbound ports"),
				Action:   rapid.SampledFrom([]string{"drop", "reject"}).Draw(t, "outbound action"),
			}
			if d := rapid.SampledFrom([]string{"", "198.51.100.0/24", "@country:XE", "2001:db8::/32"}).Draw(t, "destination"); d != "" {
				o.Destinations = []string{d}
			}
			m.draft.Outbound = append(slices.Clone(m.draft.Outbound), o)
		},
		"dropOutbound": func(t *rapid.T) {
			if len(m.draft.Outbound) == 0 {
				t.Skip("no outbound rules")
			}
			i := rapid.IntRange(0, len(m.draft.Outbound)-1).Draw(t, "outbound")
			m.draft.Outbound = slices.Delete(slices.Clone(m.draft.Outbound), i, i+1)
		},
		"access": func(t *rapid.T) {
			var out []PortAccess
			for _, svc := range []string{"ssh", "web", "public"} {
				var srcs []string
				for _, src := range []string{"10.0.0.0/8", "2001:db8::/32", "@country:XA", "@country:XE", "198.51.100.7"} {
					if rapid.IntRange(0, 2).Draw(t, svc+" "+src) == 0 {
						srcs = append(srcs, src)
					}
				}
				if len(srcs) > 0 {
					out = append(out, PortAccess{Service: svc, Sources: srcs})
				}
			}
			m.draft.Access = out
		},
		"trustedBots": func(*rapid.T) {
			m.draft.TrustedBotsOff = !m.draft.TrustedBotsOff
		},
		"discardDraft": func(t *rapid.T) {
			m.draft = cloneJSON(t, m.effective())
		},
		"dryRun": func(t *rapid.T) {
			before := m.snapshot(t)
			_, err := m.s.Apply(m.ctx, cloneJSON(t, m.draft), true)
			if after := m.snapshot(t); after != before {
				t.Fatalf("dry run (%v) changed state:\n%s\n%s", err, before, after)
			}
		},
		"apply": func(t *rapid.T) {
			before := m.snapshot(t)
			want := cloneJSON(t, m.draft)
			normErr := normalize(&want)
			ch, err := m.s.Apply(m.ctx, cloneJSON(t, m.draft), false)
			if normErr != nil {
				m.refused(t, "invalid config", err, before)
				return
			}
			if err != nil {
				t.Fatalf("apply: %v\n%+v", err, m.draft)
			}
			if ch.Deadline == nil || !ch.Deadline.Equal(m.now.Add(m.s.window)) {
				t.Fatalf("deadline %v", ch.Deadline)
			}
			_, p, _ := m.s.load(m.ctx)
			for i := range want.Rules {
				want.Rules[i].ID = p.Config.Rules[i].ID
			}
			for i := range want.Forwards {
				want.Forwards[i].ID = p.Config.Forwards[i].ID
			}
			for i := range want.Outbound {
				want.Outbound[i].ID = p.Config.Outbound[i].ID
			}
			if !reflect.DeepEqual(p.Config, want) {
				t.Fatalf("pending config:\n%+v\nwant\n%+v", p.Config, want)
			}
			m.pending, m.deadline = &p.Config, *ch.Deadline
			m.draft = cloneJSON(t, p.Config)
		},
		"confirm": func(t *rapid.T) {
			err := m.s.Confirm(m.ctx, "")
			switch {
			case m.pending == nil:
				if !errors.Is(err, ErrNoChange) {
					t.Fatalf("confirm without a change: %v", err)
				}
			case !m.now.Before(m.deadline):
				if !errors.Is(err, ErrExpired) {
					t.Fatalf("confirm after the deadline: %v", err)
				}
				m.pending = nil
			default:
				if err != nil {
					t.Fatalf("confirm: %v", err)
				}
				m.confirmed, m.pending = *m.pending, nil
				for id, e := range m.entries {
					if e.auto > 0 && m.exempt(m.confirmed, e.cidr) {
						delete(m.entries, id)
					}
				}
			}
		},
		"revert": func(t *rapid.T) {
			err := m.s.Revert(m.ctx)
			if m.pending == nil {
				if !errors.Is(err, ErrNoChange) {
					t.Fatalf("revert without a change: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("revert: %v", err)
			}
			m.pending = nil
		},
		"wait": func(t *rapid.T) {
			m.now = m.now.Add(time.Duration(rapid.IntRange(10, 180).Draw(t, "seconds")) * time.Second)
			if err := m.s.expire(m.ctx); err != nil {
				t.Fatalf("expire: %v", err)
			}
			if m.pending != nil && !m.now.Before(m.deadline) {
				m.pending = nil
			}
		},
		"restart": func(t *rapid.T) {
			m.s.disarm()
			m.start()
			if err := m.s.Start(m.ctx); err != nil {
				t.Fatalf("start: %v", err)
			}
			m.pending = nil
		},
		"reboot": func(t *rapid.T) {
			if len(activeForwards(m.effective().Forwards)) > 0 {
				t.Skip("forwards come back from their own unit")
			}
			m.s.disarm()
			m.nft.mu.Lock()
			m.nft.loaded = ""
			m.nft.mu.Unlock()
			mark := m.s.path(BootMark)
			restored := false
			if _, err := os.Stat(filepath.Join(m.s.env.BootDir, bootNft)); err == nil {
				restored = true
				if err := restoreBoot(m.ctx, m.s.env.BootDir, mark, m.nft); err != nil {
					t.Fatalf("boot restore: %v", err)
				}
				if m.nft.script() == "" {
					t.Fatal("boot restore loaded nothing")
				}
			}
			m.nft.mu.Lock()
			full := m.nft.fulls
			m.nft.mu.Unlock()
			m.start()
			if err := m.s.Start(m.ctx); err != nil {
				t.Fatalf("start: %v", err)
			}
			if _, err := os.Stat(mark); err == nil {
				t.Fatal("boot mark not consumed")
			}
			m.pending = nil
			m.nft.mu.Lock()
			reloaded := m.nft.fulls > full
			m.nft.mu.Unlock()
			if restored && reloaded {
				t.Fatal("start reloaded the whole ruleset over the rules restored at boot")
			}
		},
		"addEntry": func(t *rapid.T) {
			set := rapid.SampledFrom([]string{SetAllow, SetBlock}).Draw(t, "set")
			cidr := rapid.SampledFrom(fwCIDRs).Draw(t, "cidr")
			comment := rapid.SampledFrom([]string{"", "office", "scanner\x1b"}).Draw(t, "comment")
			ttl := time.Duration(rapid.SampledFrom([]int{0, 24, 48}).Draw(t, "ttl hours")) * time.Hour
			p := prefixOf(cidr)
			overlaps := m.listed(set, p)
			before := m.snapshot(t)
			e, err := m.s.AddEntry(m.ctx, set, EntryInput{CIDR: cidr, Comment: comment, TTL: ttl}, fwCaller)
			if overlaps || set == SetBlock && p.Contains(fwCaller) {
				m.refused(t, "entry "+set+" "+cidr, err, before)
				return
			}
			if err != nil {
				t.Fatalf("add %s %s: %v", set, cidr, err)
			}
			var expires time.Time
			if ttl > 0 {
				expires = m.now.Add(ttl)
			}
			m.entries[e.ID] = fwEntry{set: set, cidr: e.CIDR, comment: cleanComment(comment), expires: expires}
		},
		"ban": func(t *rapid.T) {
			ips := rapid.SliceOfNDistinct(rapid.SampledFrom(fwBans), 1, 4, rapid.ID).Draw(t, "addresses")
			ttl := time.Duration(rapid.SampledFrom([]int{24, 48}).Draw(t, "ttl hours")) * time.Hour
			var list []BanInput
			var want []BanResult
			for _, ip := range ips {
				list = append(list, BanInput{IP: ip, TTL: ttl, Reason: "shield", Source: "shield"})
				want = append(want, BanResult{Excepted: m.exempt(m.effective(), ip), Already: m.listed(SetBlock, prefixOf(ip))})
			}
			got, err := m.s.BanAll(m.ctx, list)
			if err != nil {
				t.Fatalf("ban %v: %v", ips, err)
			}
			for i, ip := range ips {
				switch {
				case got[i].Excepted != want[i].Excepted, !want[i].Excepted && got[i].Already != want[i].Already:
					t.Fatalf("ban %s: %+v, want %+v", ip, got[i], want[i])
				case !got[i].Excepted && !got[i].Already:
					m.bans++
					m.entries["new "+ip] = fwEntry{set: SetBlock, cidr: ip, comment: "shield", expires: m.now.Add(ttl), auto: m.bans}
				}
			}
			for id := m.firstAuto(); id != ""; id = m.firstAuto() {
				delete(m.entries, id)
			}
			rows, err := m.s.Entries(m.ctx, SetBlock)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rows {
				if e, ok := m.entries["new "+r.CIDR]; ok {
					delete(m.entries, "new "+r.CIDR)
					m.entries[r.ID] = e
				}
			}
		},
		"editEntry": func(t *rapid.T) {
			id := m.entryID(t)
			e := m.entries[id]
			var in EntryUpdate
			if rapid.Bool().Draw(t, "comment") {
				c := rapid.SampledFrom([]string{"", "renamed", " main\toffice "}).Draw(t, "comment value")
				in.Comment = &c
				e.comment = cleanComment(c)
			}
			if rapid.Bool().Draw(t, "ttl") {
				ttl := time.Duration(rapid.SampledFrom([]int{0, 24}).Draw(t, "ttl hours")) * time.Hour
				in.TTL = &ttl
				e.expires = time.Time{}
				if ttl > 0 {
					e.expires = m.now.Add(ttl)
				}
			}
			if _, err := m.s.UpdateEntry(m.ctx, e.set, id, in, Caller{}); err != nil {
				t.Fatalf("update %s: %v", e.cidr, err)
			}
			m.entries[id] = e
		},
		"deleteEntry": func(t *rapid.T) {
			id := m.entryID(t)
			if err := m.s.DeleteEntry(m.ctx, m.entries[id].set, id, Caller{}); err != nil {
				t.Fatalf("delete: %v", err)
			}
			delete(m.entries, id)
		},
		"": func(t *rapid.T) { m.check(t) },
	}
}

func cloneJSONString[T any](t fwT, v T) string {
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

func cloneJSON[T any](t fwT, v T) T {
	var out T
	if err := json.Unmarshal([]byte(cloneJSONString(t, v)), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestFirewallRandomEdits(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		m := newFwMachine(t)
		defer m.s.disarm()
		rt.Repeat(m.actions())
	})
}
