package firewall

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

type fakeNFT struct {
	mu        sync.Mutex
	loaded    string
	last      string
	calls     []string
	failOn    string
	checkFn   func(script string) ([]byte, error)
	chains    string
	listing   string
	listErr   bool
	dockerNft bool
	fulls     int
	after     func(cmd string)
	failAfter string
}

func (f *fakeNFT) Available() bool { return true }

func (f *fakeNFT) Run(ctx context.Context, stdin string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cmd := strings.Join(args, " ")
	adds := cmd == "-f -" && strings.HasPrefix(stdin, "add element ")
	if adds {
		cmd = strings.TrimSpace(stdin)
	}
	f.calls = append(f.calls, cmd)
	if f.after != nil {
		defer f.after(cmd)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch {
	case cmd == "-c -f -" && f.checkFn != nil:
		return f.checkFn(stdin)
	case cmd == "-f -" && incremental(stdin):
		f.last = stdin
		if f.checkFn != nil {
			if out, err := f.checkFn(stdin); err != nil {
				return out, err
			}
		}
		f.loaded = applyDelta(f.loaded, stdin)
	case cmd == "-f -":
		if _, _, ok := parseScript(stdin); strings.HasPrefix(stdin, resetScript()) && !ok {
			panic("rendered ruleset does not parse back:\n" + stdin)
		}
		f.fulls++
		if f.checkFn != nil {
			if out, err := f.checkFn(stdin); err != nil {
				return out, err
			}
		}
		f.last = stdin
		f.loaded = stdin
	case cmd == "-j list chains":
		return []byte(f.chains), nil
	case cmd == "list table ip "+dockerNftTable:
		if !f.dockerNft {
			return nil, errors.New("No such file or directory")
		}
		return nil, nil
	case cmd == "list table inet "+ForwardTable:
		if !strings.Contains(f.loaded, "table inet "+ForwardTable+" {") {
			return nil, errors.New("No such file or directory")
		}
		return nil, nil
	case strings.HasPrefix(cmd, "list table"), strings.HasPrefix(cmd, "-t list table"), strings.HasPrefix(cmd, "-j -t list table"):
		if f.loaded == "" || f.loaded == resetScript() {
			return nil, errors.New("No such file or directory")
		}
		if strings.HasPrefix(cmd, "-j") {
			if f.listErr {
				return nil, errors.New("listing failed")
			}
			return []byte(f.listing), nil
		}
	}
	if f.failOn != "" && strings.HasPrefix(cmd, f.failOn) {
		return nil, errors.New("nft failed")
	}
	if len(args) == 6 && args[1] == "element" && args[3] == Table && strings.HasPrefix(f.loaded, resetScript()+"table") {
		f.loaded = f.element(args[0], args[4], strings.TrimSuffix(strings.TrimPrefix(args[5], "{ "), " }"))
	}
	if adds && strings.HasPrefix(f.loaded, resetScript()+"table") {
		f.loaded = applyDelta(f.loaded, stdin)
	}
	if f.failAfter != "" && strings.HasPrefix(cmd, f.failAfter) {
		return nil, errors.New("nft killed after its commit")
	}
	return nil, nil
}

func (f *fakeNFT) has(set, cidr string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	rs, _, _ := parseScript(f.loaded)
	o, ok := rs.find(set)
	return ok && slices.ContainsFunc(strings.Split(o.elems, ","), func(e string) bool {
		fields := strings.Fields(e)
		return len(fields) > 0 && fields[0] == cidr
	})
}

func (f *fakeNFT) timeout(set, cidr string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	rs, _, _ := parseScript(f.loaded)
	o, _ := rs.find(set)
	return slices.ContainsFunc(strings.Split(o.elems, ","), func(e string) bool {
		fields := strings.Fields(e)
		return len(fields) > 1 && fields[0] == cidr && fields[1] == "timeout"
	})
}

func (f *fakeNFT) element(op, set, elem string) string {
	if op == "add" {
		return applyDelta(f.loaded, fmt.Sprintf("add element inet %s %s { %s }\n", Table, set, elem))
	}
	rs, _, _ := parseScript(f.loaded)
	o, ok := rs.find(set)
	if !ok {
		return f.loaded
	}
	var keep []string
	for _, e := range strings.Split(o.elems, ", ") {
		if e != elem && !strings.HasPrefix(e, elem+" timeout ") {
			keep = append(keep, e)
		}
	}
	return applyDelta(f.loaded, fmt.Sprintf("flush set inet %s %s\n", Table, set)+addLine(set, keep))
}

func addLine(set string, elems []string) string {
	if len(elems) == 0 {
		return ""
	}
	return fmt.Sprintf("add element inet %s %s { %s }\n", Table, set, strings.Join(elems, ", "))
}

func incremental(stdin string) bool {
	return strings.HasPrefix(stdin, deltaHead) || strings.HasPrefix(stdin, "flush set inet "+Table+" ")
}

func applyDelta(loaded, delta string) string {
	rs, kept, ok := parseScript(loaded)
	if !ok || rs == nil {
		panic("delta on top of an unknown ruleset:\n" + loaded)
	}
	body := strings.TrimPrefix(delta, deltaHead)
	rest := kept
	if i := strings.Index(body, "table inet "+ForwardTable+"\n"); i >= 0 {
		body, rest = body[:i], body[i:]
	}
	drop := func(name string) {
		rs.objs = slices.DeleteFunc(rs.objs, func(o nftObject) bool { return o.name == name })
	}
	put := func(o nftObject) {
		if i := slices.IndexFunc(rs.objs, func(p nftObject) bool { return p.name == o.name }); i >= 0 {
			rs.objs[i] = o
			return
		}
		rs.objs = append(rs.objs, o)
	}
	elems := func(name string, fn func(o *nftObject)) {
		i := slices.IndexFunc(rs.objs, func(p nftObject) bool { return p.name == name })
		if i < 0 {
			panic("no set " + name)
		}
		o := &rs.objs[i]
		fn(o)
		o.lines = slices.DeleteFunc(o.lines, func(l string) bool { return strings.HasPrefix(strings.TrimSpace(l), "elements = ") })
		if o.elems != "" {
			o.lines = append(o.lines, "        elements = { "+o.elems+" }")
		}
		o.finish()
	}
	ref := "inet " + Table + " "
	for len(body) > 0 {
		line, tail, _ := strings.Cut(body, "\n")
		body = tail
		f := strings.Fields(line)
		switch {
		case strings.HasPrefix(line, "flush chain "+ref):
		case strings.HasPrefix(line, "delete ") && len(f) == 5:
			drop(f[4])
		case strings.HasPrefix(line, "flush ") && len(f) == 5:
			elems(f[4], func(o *nftObject) { o.elems = "" })
		case strings.HasPrefix(line, "delete element "+ref):
			gone := strings.Split(strings.TrimSuffix(strings.SplitN(line, " { ", 2)[1], " }"), ", ")
			elems(f[4], func(o *nftObject) {
				var keep []string
				for _, e := range strings.Split(o.elems, ", ") {
					if !slices.Contains(gone, strings.SplitN(e, " : ", 2)[0]) {
						keep = append(keep, e)
					}
				}
				o.elems = strings.Join(keep, ", ")
			})
		case strings.HasPrefix(line, "add element "+ref):
			name := f[4]
			add := strings.TrimSuffix(strings.SplitN(line, " { ", 2)[1], " }")
			elems(name, func(o *nftObject) { o.elems = strings.TrimPrefix(o.elems+", "+add, ", ") })
		case line == "table inet "+Table+" {":
			end := strings.Index(body, "\n}\n")
			block, _, _ := parseScript(resetScript() + line + "\n" + body[:end+3])
			body = body[end+3:]
			for _, o := range block.objs {
				put(o)
			}
		default:
			panic("unexpected delta line: " + line)
		}
	}
	return rs.String() + rest
}

func (f *fakeNFT) lastScript() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.last
}

func (f *fakeNFT) script() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.loaded
}

func newService(t testing.TB, nft NFT) *Service {
	t.Helper()
	st := storetest.Open(t)
	s := NewService(st, nft, Env{
		PanelPort: 24817,
		SSHPorts:  func(context.Context) ([]int, error) { return []int{2222}, nil },
		SitePorts: func(context.Context) ([]Port, error) {
			return []Port{{Protocol: "udp", Port: 5353, Reason: "site dns"}}, nil
		},
	})
	s.trustedURL = ""
	return s
}

func TestNormalize(t *testing.T) {
	c := Config{Enabled: true, Rules: []Rule{
		{Action: "accept", Ports: " 443, 80 ,8000-8100", Sources: []string{"10.0.0.1/8", "2001:db8::1", "@allowlist", "10.0.0.0/8"}},
		{Action: "drop", Protocol: "udp", Ports: "53"},
	}}
	if err := normalize(&c); err != nil {
		t.Fatal(err)
	}
	r := c.Rules[0]
	if r.ID == "" || r.Protocol != "tcp" || r.Ports != "80,443,8000-8100" || strings.Join(r.Sources, " ") != "10.0.0.0/8 2001:db8::1 @allowlist" || c.Policy != "accept" {
		t.Fatalf("normalized %+v %+v", c, r)
	}
	bad := map[string]Config{
		"policy":              {Policy: "deny"},
		"rules[0].ports":      {Rules: []Rule{{Action: "accept", Ports: "80-70"}}},
		"rules[0].sources[1]": {Rules: []Rule{{Action: "accept", Sources: []string{"1.2.3.4", "example.com"}}}},
		"rules[0].sources[0]": {Rules: []Rule{{Action: "drop", Sources: []string{"@country:xyz"}}}},
		"rules[0].action":     {Rules: []Rule{{Action: "allow"}}},
		"rules[0]":            {Rules: []Rule{{Action: "drop"}}},
		"rules[1].ports":      {Rules: []Rule{{Action: "accept"}, {Action: "accept", Ports: "1-100,50"}}},
	}
	for field, cfg := range bad {
		var fe *fielderr.Error
		if err := normalize(&cfg); !errors.As(err, &fe) || fe.Field != field {
			t.Fatalf("%s: %v", field, err)
		}
	}
}

func TestRender(t *testing.T) {
	cfg := Config{Enabled: true, Policy: "drop", AllowPing: true, SSHRate: 10, Containers: true, Rules: []Rule{
		{ID: "a", Action: "accept", Protocol: "tcp", Ports: "5432", Sources: []string{"10.0.0.0/8", "2001:db8::/32", "@allowlist"}},
		{ID: "b", Action: "reject", Protocol: "any", Ports: "8000-8100,9000"},
		{ID: "c", Action: "drop", Protocol: "tcp", Ports: "25", Disabled: true},
		{ID: "d", Action: "accept", Protocol: "any", Interface: "tailscale0"},
	}}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	out := render(renderInput{
		Config:     cfg,
		Essentials: []Port{{Protocol: "tcp", Port: 22}, {Protocol: "tcp", Port: 443}, {Protocol: "udp", Port: 443}},
		SSHPorts:   []int{22},
		Entries: []entry{
			{Set: SetBlock, CIDR: "203.0.113.0/24"},
			{Set: SetBlock, CIDR: "198.51.100.7", Expires: now.Add(time.Hour)},
			{Set: SetBlock, CIDR: "198.51.100.8", Expires: now.Add(-time.Hour)},
			{Set: SetAllow, CIDR: "2001:db8::5"},
		},
		Now: now,
	})
	if !strings.Contains(out, `ip saddr @blocklist4 ct direction original counter drop comment "blocklist"`) || !strings.Contains(out, `counter drop comment "policy"`) {
		t.Fatalf("counters missing:\n%s", out)
	}
	out = plainNFT(out)
	for _, want := range []string{
		"table inet ingrest\ndelete table inet ingrest\ntable inet ingrest {\n",
		"    set blocklist4 {\n        type ipv4_addr\n        flags interval, timeout\n        elements = { 203.0.113.0/24, 198.51.100.7 timeout 3600s }\n    }",
		"    set allowlist6 {\n        type ipv6_addr\n        flags interval, timeout\n        elements = { 2001:db8::5 }\n    }",
		"tcp dport 22 ct state new add @ssh_meter4 { ip saddr limit rate over 10/minute } drop",
		"        # field: rules[0]\n        ip saddr @allowlist4 tcp dport 5432 accept\n        ip6 saddr @allowlist6 tcp dport 5432 accept\n        ip saddr 10.0.0.0/8 tcp dport 5432 accept\n        ip6 saddr 2001:db8::/32 tcp dport 5432 accept\n",
		"meta l4proto { tcp, udp } th dport { 8000-8100, 9000 } reject",
		"        # field: rules[3]\n        iifname \"tailscale0\" accept\n",
		"        tcp dport { 22, 443 } accept\n        udp dport 443 accept\n        # field: policy\n        drop\n    }",
		"ct status & dnat == 0 accept",
		"iifname \"docker*\" accept",
		"ip saddr 10.0.0.0/8 meta l4proto tcp ct original proto-dst 5432 accept",
		"meta l4proto { tcp, udp } ct original proto-dst { 8000-8100, 9000 } reject",
		"icmp type echo-request accept",
		"ct state invalid drop",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "198.51.100.8") || strings.Contains(out, "dport 25") {
		t.Fatalf("expired entry or disabled rule rendered:\n%s", out)
	}
	if strings.Count(out, "\n    }\n") < 2 || !strings.HasSuffix(out, "}\n") {
		t.Fatal(out)
	}
	cfg.Enabled = false
	if render(renderInput{Config: cfg}) != resetScript() {
		t.Fatal("disabled config must only remove the table")
	}
}

func TestRenderResolver(t *testing.T) {
	cfg := Config{Enabled: true, Policy: "drop"}
	if got := render(renderInput{Config: cfg}); strings.Contains(got, "dport 53") {
		t.Fatal("no resolver, no rule:\n" + got)
	}
	got := render(renderInput{Config: cfg, Resolver: "10.253.0.0/24"})
	allow := strings.Index(got, `iifname "docker*" ip daddr 10.253.0.0/24 meta l4proto { tcp, udp } th dport 53 accept`)
	if allow < 0 || !strings.Contains(got, `iifname "br-*" ip daddr 10.253.0.0/24`) {
		t.Fatal(got)
	}
	if allow > strings.Index(got, `comment "`+KeyPolicy+`"`) {
		t.Fatal("resolver rule must come before the policy drop:\n" + got)
	}
}

func TestCountrySources(t *testing.T) {
	cfg := Config{Enabled: true, Rules: []Rule{
		{Action: "drop", Protocol: "any", Sources: []string{"@Country:xa", "@country:XE"}},
		{Action: "accept", Ports: "22", Sources: []string{"@country:xa"}},
		{Action: "drop", Sources: []string{"@country:XC"}, Disabled: true},
	}}
	if err := normalize(&cfg); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(cfg.Countries(), ","); got != "XA,XE" || cfg.Rules[0].Sources[0] != "@country:XA" {
		t.Fatalf("countries %q %v", got, cfg.Rules[0].Sources)
	}
	out := plainNFT(render(renderInput{Config: cfg, Countries: map[string][]netip.Prefix{
		"XA": {netip.MustParsePrefix("1.0.1.0/24"), netip.MustParsePrefix("2001:250::/35")},
	}}))
	for _, want := range []string{
		"    set country_xa4 {\n        type ipv4_addr\n        flags interval\n        elements = { 1.0.1.0/24 }\n    }",
		"    set country_xa6 {\n        type ipv6_addr\n        flags interval\n        elements = { 2001:250::/35 }\n    }",
		"    set country_xe4 {\n        type ipv4_addr\n        flags interval\n    }",
		"ip saddr @country_xa4 drop\n        ip6 saddr @country_xa6 drop\n        ip saddr @country_xe4 drop",
		"ip saddr @country_xa4 tcp dport 22 accept",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "country_xc") {
		t.Fatalf("disabled rule country rendered:\n%s", out)
	}
	s := newService(t, &fakeNFT{})
	var fe *fielderr.Error
	if _, err := s.Apply(t.Context(), cfg, true); !errors.As(err, &fe) || fe.Field != "rules" {
		t.Fatalf("apply without country database: %v", err)
	}
}

func TestRenderNft(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root for nft -c")
	}
	if _, err := exec.LookPath("nft"); err != nil {
		t.Skip("nft not installed")
	}
	cfg := Config{Enabled: true, Policy: "drop", AllowPing: true, SSHRate: 5, Containers: true, Rules: []Rule{
		{ID: "a", Action: "accept", Protocol: "tcp", Ports: "5432", Sources: []string{"10.0.0.0/8", "2001:db8::/32", "@allowlist"}},
		{ID: "b", Action: "reject", Protocol: "any", Ports: "8000-8100,9000"},
		{ID: "c", Action: "drop", Protocol: "any", Sources: []string{"@blocklist"}},
		{ID: "d", Action: "drop", Protocol: "any", Sources: []string{"@country:XA", "@country:XE"}},
	}}
	script := render(renderInput{
		Config: cfg, Essentials: []Port{{Protocol: "tcp", Port: 22}}, SSHPorts: []int{22},
		Countries: map[string][]netip.Prefix{"XA": {netip.MustParsePrefix("1.0.1.0/24"), netip.MustParsePrefix("1.0.2.0/23"), netip.MustParsePrefix("2001:250::/35")}},
		Entries:   []entry{{Set: SetBlock, CIDR: "203.0.113.0/24", Expires: time.Now().Add(time.Hour)}}, Now: time.Now(),
		Peers: []PeerPort{{Name: "a", Port: 6432, Sources: []netip.Addr{netip.MustParseAddr("192.0.2.7"), netip.MustParseAddr("2001:db8::7")}}, {Name: "b", Port: 6433}},
	})
	if out, err := (OSNFT{}).Run(t.Context(), script, "-c", "-f", "-"); err != nil {
		t.Fatalf("%v\n%s\n%s", err, out, script)
	}
}

func TestApplyConfirmRevert(t *testing.T) {
	nft := &fakeNFT{}
	s := newService(t, nft)
	ctx := t.Context()
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Policy = "drop"
	cfg.Rules = []Rule{{Action: "accept", Ports: "8080"}}

	dry, err := s.Apply(ctx, cfg, true)
	if err != nil || !dry.Changed || !strings.Contains(plainNFT(dry.Diff), "+        tcp dport 8080 accept") || nft.script() != "" {
		t.Fatalf("dry run: %v %+v", err, dry)
	}
	ch, err := s.Apply(ctx, cfg, false)
	if err != nil || ch.Deadline == nil {
		t.Fatalf("apply: %v", err)
	}
	loaded := plainNFT(nft.script())
	for _, want := range []string{"tcp dport { 80, 443, 2222, 24817 } accept", "udp dport 5353 accept", "tcp dport 8080 accept"} {
		if !strings.Contains(loaded, want) {
			t.Fatalf("missing %q in\n%s", want, loaded)
		}
	}
	st, _ := s.State(ctx)
	if st.Pending == nil || st.Config.Enabled || !st.Active || len(st.Essentials) != 5 {
		t.Fatalf("state after apply %+v", st)
	}
	if err := s.Confirm(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.Confirm(ctx, ""); !errors.Is(err, ErrNoChange) {
		t.Fatalf("second confirm: %v", err)
	}
	st, _ = s.State(ctx)
	if st.Pending != nil || !st.Config.Enabled || st.Config.Rules[0].ID == "" {
		t.Fatalf("state after confirm %+v", st)
	}

	cfg2 := st.Config
	cfg2.Rules = append(cfg2.Rules, Rule{Action: "drop", Ports: "9000"})
	if _, err := s.Apply(ctx, cfg2, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plainNFT(nft.script()), "tcp dport 9000 drop") {
		t.Fatal("second change not loaded")
	}
	if err := s.Revert(ctx); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(nft.script(), "9000") || !strings.Contains(nft.script(), "8080") {
		t.Fatalf("revert did not restore\n%s", nft.script())
	}

	s.window = 50 * time.Millisecond
	if _, err := s.Apply(ctx, cfg2, false); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.timer.Stop()
	s.mu.Unlock()
	s.now = func() time.Time { return time.Now().Add(time.Minute) }
	if err := s.expire(ctx); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(nft.script(), "9000") {
		t.Fatal("expired change kept")
	}
	if st, _ := s.State(ctx); st.Pending != nil {
		t.Fatal("pending kept after expiry")
	}

	if err := Reset(ctx, s.st, nft, ""); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.State(ctx); st.Config.Enabled || len(st.Config.Rules) != 1 || nft.script() != resetScript() {
		t.Fatalf("reset %+v", st)
	}
}

func TestApplyCheckError(t *testing.T) {
	nft := &fakeNFT{checkFn: func(script string) ([]byte, error) {
		n := 0
		for i, l := range strings.Split(script, "\n") {
			if strings.Contains(l, "dport 8080") {
				n = i + 1
			}
		}
		return []byte("/dev/stdin:" + strconv.Itoa(n) + ":9-20: Error: something"), errors.New("exit status 1")
	}}
	s := newService(t, nft)
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Rules = []Rule{{Action: "accept", Ports: "22"}, {Action: "accept", Ports: "8080"}}
	_, err := s.Apply(t.Context(), cfg, false)
	var te *TestError
	if !errors.As(err, &te) || te.Field != "rules[1]" {
		t.Fatalf("got %v %+v", err, te)
	}
	if nft.script() != "" {
		t.Fatal("ruleset loaded after failed check")
	}
}

func TestEntries(t *testing.T) {
	nft := &fakeNFT{}
	s := newService(t, nft)
	ctx := t.Context()
	cfg := DefaultConfig()
	cfg.Enabled = true
	if _, err := s.Apply(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	caller := netip.MustParseAddr("198.51.100.20")
	var fe *fielderr.Error
	if _, err := s.AddEntry(ctx, SetBlock, EntryInput{CIDR: "198.51.100.0/24"}, caller); !errors.As(err, &fe) || fe.Field != "cidr" {
		t.Fatalf("self block: %v", err)
	}
	e, err := s.AddEntry(ctx, SetBlock, EntryInput{CIDR: "203.0.113.9", Comment: "scanner", TTL: time.Hour}, caller)
	if err != nil || e.ExpiresAt == nil || e.Source != "manual" {
		t.Fatalf("add: %v %+v", err, e)
	}
	if !strings.Contains(strings.Join(nft.calls, "\n"), "add element inet ingrest blocklist4 { 203.0.113.9 timeout 3600s }") {
		t.Fatalf("element not added live: %v", nft.calls)
	}
	if _, err := s.AddEntry(ctx, SetBlock, EntryInput{CIDR: "203.0.113.0/24"}, caller); !errors.As(err, &fe) {
		t.Fatalf("overlap: %v", err)
	}
	if _, err := s.AddEntry(ctx, SetAllow, EntryInput{CIDR: "2001:db8::/64"}, caller); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddEntry(ctx, "other", EntryInput{CIDR: "1.1.1.1"}, caller); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown set: %v", err)
	}
	list, _ := s.Entries(ctx, SetBlock)
	if len(list) != 1 {
		t.Fatalf("entries %+v", list)
	}
	script, _ := s.script(ctx, cfg)
	if !strings.Contains(script, "203.0.113.9 timeout") || !strings.Contains(script, "elements = { 2001:db8::/64 }") {
		t.Fatalf("entries not rendered\n%s", script)
	}
	note, permanent := "noisy scanner", time.Duration(0)
	u, err := s.UpdateEntry(ctx, SetBlock, e.ID, EntryUpdate{Comment: &note, TTL: &permanent}, Caller{})
	if err != nil || u.Comment != note || u.ExpiresAt != nil {
		t.Fatalf("update: %v %+v", err, u)
	}
	if !strings.Contains(strings.Join(nft.calls, "\n"), "add element inet ingrest blocklist4 { 203.0.113.9 }") {
		t.Fatalf("element not re-added without timeout: %v", nft.calls)
	}
	if _, err := s.UpdateEntry(ctx, SetAllow, e.ID, EntryUpdate{Comment: &note}, Caller{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("wrong set update: %v", err)
	}
	if err := s.DeleteEntry(ctx, SetAllow, e.ID, Caller{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("wrong set delete: %v", err)
	}
	if err := s.DeleteEntry(ctx, SetBlock, e.ID, Caller{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(nft.calls, "\n"), "delete element inet ingrest blocklist4 { 203.0.113.9 }") {
		t.Fatal("element not removed live")
	}
}

func TestEvaluate(t *testing.T) {
	cfg := Config{Enabled: true, Policy: "drop", Containers: true, Rules: []Rule{
		{ID: "r1", Protocol: "tcp", Ports: "5432", Sources: []string{"10.0.0.0/8"}, Action: "accept"},
		{ID: "r2", Protocol: "tcp", Ports: "8080", Action: "accept"},
		{ID: "r3", Protocol: "any", Ports: "9000-9100", Action: "drop"},
	}}
	ess := []Port{{Protocol: "tcp", Port: 22}}
	cases := []struct {
		proto   string
		port    int
		forward bool
		status  string
		via     string
	}{
		{"tcp", 5432, false, StatusRestricted, "policy"},
		{"tcp", 8080, true, StatusPublic, "r2"},
		{"udp", 9050, false, StatusBlocked, "r3"},
		{"tcp", 22, false, StatusPublic, "essential"},
		{"tcp", 22, true, StatusBlocked, "policy"},
		{"tcp", 3306, false, StatusBlocked, "policy"},
	}
	for _, c := range cases {
		st, via := evaluate(cfg, ess, FamilyIPv4, c.proto, c.port, c.forward)
		if st != c.status || via != c.via {
			t.Fatalf("%+v: got %s %s", c, st, via)
		}
	}
	cfg.Policy = "accept"
	if st, _ := evaluate(cfg, ess, FamilyIPv4, "tcp", 3306, false); st != StatusPublic {
		t.Fatal(st)
	}
	cfg.Enabled = false
	if st, via := evaluate(cfg, ess, FamilyIPv4, "udp", 9050, false); st != StatusPublic || via != "disabled" {
		t.Fatal(st, via)
	}
}

func TestProcNet(t *testing.T) {
	dir := t.TempDir()
	tcp := "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n" +
		"   0: 0100007F:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 111 1 0 100 0 0 10 0\n" +
		"   1: 00000000:0016 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 222 1 0 100 0 0 10 0\n" +
		"   2: 0100007F:0016 0200007F:D431 01 00000000:00000000 00:00000000 00000000     0        0 333 1 0 100 0 0 10 0\n"
	tcp6 := "  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n" +
		"   0: 00000000000000000000000000000000:01BB 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 444 1 0 100 0 0 10 0\n"
	if err := os.WriteFile(filepath.Join(dir, "tcp"), []byte(tcp), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tcp6"), []byte(tcp6), 0o600); err != nil {
		t.Fatal(err)
	}
	v4, err := parseProcNet(filepath.Join(dir, "tcp"), "tcp")
	if err != nil || len(v4) != 2 || v4[0].addr.String() != "127.0.0.1" || v4[0].port != 8080 || v4[1].addr.String() != "0.0.0.0" || v4[1].inode != "222" {
		t.Fatalf("v4 %+v %v", v4, err)
	}
	v6, err := parseProcNet(filepath.Join(dir, "tcp6"), "tcp")
	if err != nil || len(v6) != 1 || v6[0].addr.String() != "::" || v6[0].port != 443 {
		t.Fatalf("v6 %+v %v", v6, err)
	}
	if a, ok := decodeAddr("B80D0120000000000000000001000000"); !ok || a.String() != "2001:db8::1" {
		t.Fatalf("decode %v", a)
	}
}

var nftExtrasRe = regexp.MustCompile(`counter | comment "[^"]*"`)

func plainNFT(s string) string { return nftExtrasRe.ReplaceAllString(s, "") }

func TestBanEscalation(t *testing.T) {
	if Escalated(time.Hour, 1) != time.Hour || Escalated(time.Hour, 3) != 4*time.Hour || Escalated(24*time.Hour, 10) != maxBanTTL || Escalated(60*24*time.Hour, 2) != 60*24*time.Hour {
		t.Fatal("escalated")
	}
	s := newService(t, &fakeNFT{})
	ctx := t.Context()
	now := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	in := BanInput{IP: "198.51.100.9", TTL: time.Hour, Reason: "shield: rate limit", Source: "shield", Escalate: true}
	res, err := s.Ban(ctx, in)
	if err != nil || res.Repeat != 1 || res.TTL != time.Hour {
		t.Fatalf("first ban: %+v %v", res, err)
	}
	if res, err = s.Ban(ctx, in); err != nil || !res.Already {
		t.Fatalf("active ban: %+v %v", res, err)
	}
	now = now.Add(2 * time.Hour)
	res, err = s.Ban(ctx, in)
	if err != nil || res.Repeat != 2 || res.TTL != 2*time.Hour {
		t.Fatalf("repeat ban: %+v %v", res, err)
	}
	list, _ := s.Entries(ctx, SetBlock)
	if len(list) != 1 || !strings.Contains(list[0].Comment, "repeat ×2") {
		t.Fatalf("entries: %+v", list)
	}
	now = now.Add(40 * 24 * time.Hour)
	if res, _ = s.Ban(ctx, in); res.Repeat != 1 {
		t.Fatalf("history must expire: %+v", res)
	}
}

func TestParseCounters(t *testing.T) {
	out := []byte(`{"nftables":[{"metainfo":{}},{"chain":{"name":"input"}},{"rule":{"chain":"input","handle":7,"comment":"rule:a","expr":[{"match":{}},{"counter":{"packets":5,"bytes":300}},{"accept":null}]}},{"rule":{"chain":"input","handle":8,"expr":[{"accept":null}]}}]}`)
	list, err := parseCounters(out)
	if err != nil || len(list) != 1 || list[0].key != "rule:a" || list[0].line != "input/7" || list[0].value.packets != 5 {
		t.Fatalf("%+v %v", list, err)
	}
}

func TestParseList(t *testing.T) {
	in := `; Spamhaus DROP
{"cidr":"1.10.16.0/20","sblid":"SBL256894","rir":"apnic"}
{"type":"metadata","timestamp":1700000000}
# FireHOL
0.0.0.0/8
10.0.0.0/8
192.168.1.0/24
5.8.10.7
5.8.10.0/24 ; comment
2a06:1280::/32
fe80::/10
198.51.100.0/24 extra
1.2.3.0/3
`
	list, skipped, err := parseList(strings.NewReader(in), false)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, len(list))
	for i, p := range list {
		got[i] = p.String()
	}
	want := "1.10.16.0/20,5.8.10.0/24,5.8.10.7/32,198.51.100.0/24,2a06:1280::/32"
	if strings.Join(got, ",") != want || skipped != 5 {
		t.Fatalf("got %v skipped %d", got, skipped)
	}
}

func TestParseTorExitList(t *testing.T) {
	in := "2.56.10.36\n2001:67c:e60:c0c:192:42:116:16\n2a0b:f4c2::1\n2a0b:f4c2::1\n185.220.101.1\n2620:7:6003::ffff:c759:e640\n"
	list, skipped, err := parseList(strings.NewReader(in), false)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, len(list))
	for i, p := range list {
		got[i] = p.String()
	}
	want := "2.56.10.36/32,185.220.101.1/32,2001:67c:e60:c0c:192:42:116:16/128,2620:7:6003::ffff:c759:e640/128,2a0b:f4c2::1/128"
	if strings.Join(got, ",") != want || skipped != 0 {
		t.Fatalf("got %v skipped %d", got, skipped)
	}
}

func TestIntelRender(t *testing.T) {
	cfg := Config{Enabled: true, GeoBlock: []string{"xa", "XC", "XA"}, Lists: []IPList{
		{Name: "Spamhaus DROP", URL: "https://www.spamhaus.org/drop/drop_v4.json"},
		{Name: "Off", URL: "https://example.com/off.txt", Disabled: true},
	}}
	if err := normalize(&cfg); err != nil {
		t.Fatal(err)
	}
	if strings.Join(cfg.GeoBlock, ",") != "XA,XC" || cfg.Lists[0].ID == "" || strings.Join(cfg.Countries(), ",") != "XA,XC" {
		t.Fatalf("normalize: %+v", cfg)
	}
	bad := cfg
	bad.Lists = append(slices.Clone(cfg.Lists), IPList{Name: "dup", URL: cfg.Lists[0].URL})
	if err := normalize(&bad); err == nil {
		t.Fatal("duplicate list URL accepted")
	}
	out := render(renderInput{Config: cfg, Lists: map[string][]netip.Prefix{cfg.Lists[0].ID: {netip.MustParsePrefix("1.10.16.0/20")}}})
	for _, want := range []string{
		"map intel4 {\n        type ipv4_addr : verdict\n        flags interval\n        elements = { 1.10.16.0/20 : goto intel_list_" + cfg.Lists[0].ID + " }",
		"chain intel_geo_xa {\n        # field: geo_block\n        counter drop comment \"geo\"",
		"chain intel_list_" + cfg.Lists[0].ID + " {\n        # field: lists[0]\n        counter drop comment \"list:" + cfg.Lists[0].ID + "\"",
		"ip saddr vmap @intel4",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "list_0_") || strings.Contains(out, "country_xa") {
		t.Fatal("drop-only sources need no sets of their own")
	}
	if strings.Contains(out, "list_1_") || strings.Contains(out, cfg.Lists[1].ID) {
		t.Fatal("disabled list rendered")
	}
	if i, j := strings.Index(out, "@blocklist4 ct direction original counter drop"), strings.Index(out, "jump intel"); i < 0 || j < i {
		t.Fatal("geo drop must follow the blocklist")
	}
}

func TestCustomBridgeGetsContainerRules(t *testing.T) {
	cfg := Config{Enabled: true, Policy: "drop", Containers: true}
	got := render(renderInput{Config: cfg, Resolver: "10.253.0.0/24", Bridges: []string{"lan0"}})
	for _, want := range []string{`iifname "lan0" ip daddr 10.253.0.0/24 meta l4proto { tcp, udp } th dport 53 accept`, `iifname "lan0" accept`} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %s in\n%s", want, got)
		}
	}
}

func TestProcNetUDP(t *testing.T) {
	path := filepath.Join(t.TempDir(), "udp")
	udp := "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n" +
		"   0: 00000000:0035 00000000:0000 07 00000000:00000000 00:00000000 00000000     0        0 111 2 0\n" +
		"   1: 0100007F:D431 0200007F:0035 07 00000000:00000000 00:00000000 00000000     0        0 222 2 0\n"
	if err := os.WriteFile(path, []byte(udp), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := parseProcNet(path, "udp")
	if err != nil || len(got) != 1 || got[0].port != 53 {
		t.Fatalf("a connected socket counts as a listener: %+v %v", got, err)
	}
}

func TestParseListBreadthAndComments(t *testing.T) {
	in := `# 9.9.9.9 listed in a comment
9.9.9.8 # 9.9.9.7
8.0.0.0/8
6.0.0.0/7
2a00::/19
2c00::/18
`
	list, skipped, err := parseList(strings.NewReader(in), false)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, len(list))
	for i, p := range list {
		got[i] = p.String()
	}
	if want := "8.0.0.0/8,9.9.9.8/32,2a00::/19"; strings.Join(got, ",") != want || skipped != 2 {
		t.Fatalf("got %v skipped %d", got, skipped)
	}
}

func TestParseFireHOLLevel1(t *testing.T) {
	in := `#
# firehol_level1
#
# ipv4 hash:net ipset
#
# Maintainer URL  : http://iplists.firehol.org/
# Source File Date: Tue Dec  1 05:59:51 UTC 2026
# Version         : 33233
# This File Date  : Tue Dec  1 06:45:31 UTC 2026
# Entries         : 3902 subnets, 611176001 unique IPs
#
0.0.0.0/8
1.10.16.0/20
10.0.0.0/8
100.64.0.0/10
127.0.0.0/8
169.254.0.0/16
172.16.0.0/12
192.0.0.0/24
192.168.0.0/16
198.18.0.0/15
224.0.0.0/3
`
	list, skipped, err := parseList(strings.NewReader(in), false)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, len(list))
	for i, p := range list {
		got[i] = p.String()
	}
	if want := "1.10.16.0/20,192.0.0.0/24,198.18.0.0/15"; strings.Join(got, ",") != want || skipped != 8 {
		t.Fatalf("got %v skipped %d", got, skipped)
	}
}

func TestHTTPSOnly(t *testing.T) {
	req := func(raw string) *http.Request {
		r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, raw, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	via := make([]*http.Request, 4)
	if err := httpsOnly(req("https://example.com/list"), via); err != nil {
		t.Fatalf("plain https redirect: %v", err)
	}
	if err := httpsOnly(req("https://example.com/list"), make([]*http.Request, 5)); err == nil {
		t.Fatal("redirect chain not limited")
	}
	if err := httpsOnly(req("https://user:pw@example.com/list"), via); err == nil {
		t.Fatal("credentials in a redirect accepted")
	}
	if err := httpsOnly(req("http://example.com/list"), via); err == nil {
		t.Fatal("plain http redirect accepted")
	}
}

func TestMissingLists(t *testing.T) {
	s := newService(t, &fakeNFT{})
	id := "019a0000-0000-7000-8000-000000000001"
	cfg := Config{Lists: []IPList{{ID: id}}}
	if s.staleLists(t.Context(), cfg) {
		t.Fatal("no lists directory, nothing can be missing")
	}
	s.env.ListsDir = t.TempDir()
	if !s.staleLists(t.Context(), cfg) {
		t.Fatal("a list without a file must be fetched")
	}
	if s.staleLists(t.Context(), Config{Lists: []IPList{{ID: id, Disabled: true}}}) {
		t.Fatal("a disabled list is not missing")
	}
	if err := os.WriteFile(s.listPath(id), []byte("5.5.5.5/32\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if s.staleLists(t.Context(), cfg) {
		t.Fatal("the list is on disk")
	}
}

func TestNormalizeBounds(t *testing.T) {
	const id = "019a0000-0000-7000-8000-000000000001"
	ports := func(n int) string {
		list := make([]string, n)
		for i := range list {
			list[i] = strconv.Itoa(i + 1)
		}
		return strings.Join(list, ",")
	}
	addrs := func(n int) []string {
		list := make([]string, n)
		for i := range list {
			list[i] = fmt.Sprintf("10.0.0.%d", i+1)
		}
		return list
	}
	accept := func(n int) []Rule {
		list := make([]Rule, n)
		for i := range list {
			list[i] = Rule{Action: "accept"}
		}
		return list
	}
	lists := func(n int) []IPList {
		list := make([]IPList, n)
		for i := range list {
			list[i] = IPList{Name: "l", URL: fmt.Sprintf("https://example.com/%d", i)}
		}
		return list
	}
	geo := func(n int) []string { return slices.Repeat([]string{"XF"}, n) }
	longURL := func(n int) string {
		base := "https://example.com/"
		return base + strings.Repeat("a", n-len(base))
	}
	rule := func(r Rule) Config { r.Action = cmp.Or(r.Action, "accept"); return Config{Rules: []Rule{r}} }
	cases := []struct {
		name  string
		cfg   Config
		field string
	}{
		{"max ports", rule(Rule{Ports: ports(maxPorts)}), ""},
		{"too many ports", rule(Rule{Ports: ports(maxPorts + 1)}), "rules[0].ports"},
		{"flat range", rule(Rule{Ports: "80-80"}), "rules[0].ports"},
		{"short range", rule(Rule{Ports: "80-81"}), ""},
		{"touching ranges", rule(Rule{Ports: "80-90,90-95"}), "rules[0].ports"},
		{"adjacent ranges", rule(Rule{Ports: "80-90,91-95"}), ""},
		{"port 0", rule(Rule{Ports: "0"}), "rules[0].ports"},
		{"port 1", rule(Rule{Ports: "1"}), ""},
		{"port 65535", rule(Rule{Ports: "65535"}), ""},
		{"port 65536", rule(Rule{Ports: "65536"}), "rules[0].ports"},
		{"max ssh rate", Config{SSHRate: 1000}, ""},
		{"ssh rate over", Config{SSHRate: 1001}, "ssh_rate"},
		{"ssh rate zero", Config{SSHRate: 0}, ""},
		{"ssh rate negative", Config{SSHRate: -1}, "ssh_rate"},
		{"max rules", Config{Rules: accept(maxRules)}, ""},
		{"too many rules", Config{Rules: accept(maxRules + 1)}, "rules"},
		{"longest comment", rule(Rule{Comment: strings.Repeat("c", 128)}), ""},
		{"comment over", rule(Rule{Comment: strings.Repeat("c", 129)}), "rules[0].comment"},
		{"max sources", rule(Rule{Sources: addrs(maxSources)}), ""},
		{"too many sources", rule(Rule{Sources: addrs(maxSources + 1)}), "rules[0].sources"},
		{"max countries", Config{GeoBlock: geo(maxGeo)}, ""},
		{"too many countries", Config{GeoBlock: geo(maxGeo + 1)}, "geo_block"},
		{"max lists", Config{Lists: lists(maxLists)}, ""},
		{"too many lists", Config{Lists: lists(maxLists + 1)}, "lists"},
		{"list id", Config{Lists: []IPList{{ID: id, Name: "l", URL: "https://example.com/l"}}}, ""},
		{"list id escapes", Config{Lists: []IPList{{ID: "../../etc/passwd", Name: "l", URL: "https://example.com/l"}}}, "lists[0].id"},
		{"longest list name", Config{Lists: []IPList{{Name: strings.Repeat("n", 64), URL: "https://example.com/l"}}}, ""},
		{"list name over", Config{Lists: []IPList{{Name: strings.Repeat("n", 65), URL: "https://example.com/l"}}}, "lists[0].name"},
		{"longest url", Config{Lists: []IPList{{Name: "l", URL: longURL(512)}}}, ""},
		{"url over", Config{Lists: []IPList{{Name: "l", URL: longURL(513)}}}, "lists[0].url"},
	}
	for _, c := range cases {
		err := normalize(&c.cfg)
		var fe *fielderr.Error
		if c.field == "" && err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		if c.field != "" && (!errors.As(err, &fe) || fe.Field != c.field) {
			t.Errorf("%s: want %s, got %v", c.name, c.field, err)
		}
	}
}

func TestRenderOmitsEmptyParts(t *testing.T) {
	base := Config{Enabled: true, Policy: "accept"}
	ssh := []int{22}
	cases := []struct {
		name   string
		in     renderInput
		wanted []string
		absent []string
	}{
		{"empty sets", renderInput{Config: base}, nil, []string{"elements"}},
		{"ssh limit off", renderInput{Config: base, SSHPorts: ssh}, nil, []string{"ssh_meter"}},
		{"no ssh ports", renderInput{Config: Config{Enabled: true, SSHRate: 5}}, nil, []string{"ssh_meter"}},
		{"ssh limit on", renderInput{Config: Config{Enabled: true, SSHRate: 1}, SSHPorts: ssh}, []string{"set ssh_meter4", "limit rate over 1/minute"}, nil},
		{"tcp only", renderInput{Config: base, Essentials: []Port{{Protocol: "tcp", Port: 22}}}, []string{"tcp dport 22 accept"}, []string{"udp dport {"}},
		{"udp only", renderInput{Config: base, Essentials: []Port{{Protocol: "udp", Port: 53}}}, []string{"udp dport 53 accept"}, []string{"tcp dport {"}},
		{"both", renderInput{Config: base, Essentials: []Port{{Protocol: "tcp", Port: 22}, {Protocol: "udp", Port: 53}}}, []string{"tcp dport 22 accept", "udp dport 53 accept"}, nil},
		{"v4 sources", renderInput{Config: Config{Enabled: true, Rules: []Rule{{ID: "a", Action: "accept", Protocol: "tcp", Ports: "22", Sources: []string{"10.0.0.0/8"}}}}}, []string{"ip saddr 10.0.0.0/8 tcp dport 22 accept"}, []string{"ip6 saddr {", "saddr  "}},
		{"v6 sources", renderInput{Config: Config{Enabled: true, Rules: []Rule{{ID: "a", Action: "accept", Protocol: "tcp", Ports: "22", Sources: []string{"2001:db8::/32"}}}}}, []string{"ip6 saddr 2001:db8::/32 tcp dport 22 accept"}, []string{"ip saddr {", "saddr  "}},
		{"entry about to expire", renderInput{Config: base, Now: time.Unix(1000, 0), Entries: []entry{{Set: SetBlock, CIDR: "198.51.100.7", Expires: time.Unix(1000, 500)}}}, nil, []string{"198.51.100.7"}},
	}
	for _, c := range cases {
		out := plainNFT(render(c.in))
		for _, w := range c.wanted {
			if !strings.Contains(out, w) {
				t.Errorf("%s: %q missing\n%s", c.name, w, out)
			}
		}
		for _, w := range c.absent {
			if strings.Contains(out, w) {
				t.Errorf("%s: %q present\n%s", c.name, w, out)
			}
		}
	}
}

func TestForwardChainPolicy(t *testing.T) {
	forward := func(policy string) string {
		out := render(renderInput{Config: Config{Enabled: true, Policy: policy, Containers: true}})
		_, chain, ok := strings.Cut(out, "chain forward")
		if !ok {
			t.Fatal("no forward chain")
		}
		return chain
	}
	policyDrop := `counter drop comment "policy"`
	if !strings.Contains(forward("drop"), policyDrop) {
		t.Fatal("drop policy must also close published ports")
	}
	if strings.Contains(forward("accept"), policyDrop) {
		t.Fatal("accept policy must not drop forwarded traffic")
	}
}

func TestTestErrorField(t *testing.T) {
	script := "table\n# field: rules[0]\nrule a\n# field: rules[1]\nrule b\n"
	for line, want := range map[int]string{1: "", 3: "rules[0]", 4: "rules[0]", 5: "rules[1]"} {
		e := testError(script, []byte("/dev/stdin:"+strconv.Itoa(line)+":1-2: Error: bad"), nil)
		if e.Line != line || e.Field != want {
			t.Errorf("line %d: %+v", line, e)
		}
	}
}

func TestBanFirstComment(t *testing.T) {
	s := newService(t, &fakeNFT{})
	in := BanInput{IP: "198.51.100.9", TTL: time.Hour, Reason: "shield", Source: "shield", Escalate: true}
	if _, err := s.Ban(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	list, err := s.Entries(t.Context(), SetBlock)
	if err != nil || len(list) != 1 || list[0].Comment != "shield" {
		t.Fatalf("entries %+v %v", list, err)
	}
}

func TestEssentialsOrder(t *testing.T) {
	s := newService(t, &fakeNFT{})
	got, err := s.essentials(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, p := range got {
		keys = append(keys, fmt.Sprintf("%d/%s", p.Port, p.Protocol))
	}
	if want := "80/tcp 443/tcp 2222/tcp 5353/udp 24817/tcp"; strings.Join(keys, " ") != want {
		t.Fatalf("essentials %v", keys)
	}
	s.env.PanelPort = 0
	got, _ = s.essentials(t.Context())
	if slices.ContainsFunc(got, func(p Port) bool { return p.Port == 0 }) {
		t.Fatalf("port 0 opened: %+v", got)
	}
}

func TestEntryChangesNotify(t *testing.T) {
	s := newService(t, &fakeNFT{})
	ctx := t.Context()
	var sets, removed []string
	s.OnEntriesChange(func(_ context.Context, set string) { sets = append(sets, set) })
	s.OnEntryLifted(func(_ context.Context, set, cidr string) { removed = append(removed, set+" "+cidr) })
	e, err := s.AddEntry(ctx, SetBlock, EntryInput{CIDR: "203.0.113.9"}, netip.Addr{})
	if err != nil {
		t.Fatal(err)
	}
	if len(sets) != 1 || sets[0] != SetBlock {
		t.Fatalf("after add: %v", sets)
	}
	if _, err := s.AddEntry(ctx, SetBlock, EntryInput{CIDR: "203.0.113.9"}, netip.Addr{}); err == nil {
		t.Fatal("duplicate accepted")
	}
	if len(sets) != 1 {
		t.Fatalf("a refused change notified: %v", sets)
	}
	if len(removed) != 0 {
		t.Fatalf("removal reported on add: %v", removed)
	}
	ttl := func(d time.Duration) *time.Duration { return &d }
	if _, err := s.UpdateEntry(ctx, SetBlock, e.ID, EntryUpdate{TTL: ttl(0)}, Caller{}); err != nil {
		t.Fatal(err)
	}
	if len(removed) != 0 {
		t.Fatalf("a permanent entry was reported lifted: %v", removed)
	}
	if _, err := s.UpdateEntry(ctx, SetBlock, e.ID, EntryUpdate{TTL: ttl(time.Hour)}, Caller{}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(removed, ",") != "blocklist 203.0.113.9" {
		t.Fatalf("a permanent entry made temporary must be reported lifted: %v", removed)
	}
	if _, err := s.UpdateEntry(ctx, SetBlock, e.ID, EntryUpdate{TTL: ttl(48 * time.Hour)}, Caller{}); err != nil {
		t.Fatal(err)
	}
	if len(removed) != 1 {
		t.Fatalf("an extended entry was reported lifted: %v", removed)
	}
	if _, err := s.UpdateEntry(ctx, SetBlock, e.ID, EntryUpdate{TTL: ttl(time.Second)}, Caller{}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(removed, ",") != "blocklist 203.0.113.9,blocklist 203.0.113.9" {
		t.Fatalf("a shortened entry must be reported lifted: %v", removed)
	}
	if err := s.DeleteEntry(ctx, SetBlock, e.ID, Caller{}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteEntry(ctx, SetBlock, e.ID, Caller{}); err == nil {
		t.Fatal("second delete accepted")
	}
	if len(removed) != 3 || len(sets) != 6 {
		t.Fatalf("after delete: removed %v, sets %v", removed, sets)
	}
}

func TestEntryBounds(t *testing.T) {
	s := newService(t, &fakeNFT{})
	ctx := t.Context()
	const year = 365 * 24 * time.Hour
	ok, over := strings.Repeat("c", 128), strings.Repeat("c", 129)
	var fe *fielderr.Error
	e, err := s.AddEntry(ctx, SetBlock, EntryInput{CIDR: "203.0.113.1", Comment: ok, TTL: year}, netip.Addr{})
	if err != nil {
		t.Fatalf("limits: %v", err)
	}
	if _, err := s.AddEntry(ctx, SetBlock, EntryInput{CIDR: "203.0.113.2", Comment: over}, netip.Addr{}); !errors.As(err, &fe) || fe.Field != "comment" {
		t.Fatalf("long comment: %v", err)
	}
	if _, err := s.AddEntry(ctx, SetBlock, EntryInput{CIDR: "203.0.113.2", TTL: year + time.Second}, netip.Addr{}); !errors.As(err, &fe) || fe.Field != "ttl" {
		t.Fatalf("long ttl: %v", err)
	}
	day := 24 * time.Hour
	if _, err := s.UpdateEntry(ctx, SetBlock, e.ID, EntryUpdate{TTL: &day}, Caller{}); err != nil {
		t.Fatalf("ttl only: %v", err)
	}
	full := year
	if _, err := s.UpdateEntry(ctx, SetBlock, e.ID, EntryUpdate{Comment: &ok, TTL: &full}, Caller{}); err != nil {
		t.Fatalf("update limits: %v", err)
	}
	if _, err := s.UpdateEntry(ctx, SetBlock, e.ID, EntryUpdate{Comment: &over}, Caller{}); !errors.As(err, &fe) || fe.Field != "comment" {
		t.Fatalf("long comment: %v", err)
	}
	beyond := year + time.Second
	if _, err := s.UpdateEntry(ctx, SetBlock, e.ID, EntryUpdate{TTL: &beyond}, Caller{}); !errors.As(err, &fe) || fe.Field != "ttl" {
		t.Fatalf("long ttl: %v", err)
	}
}

func TestDeleteEntryLeavesTheSetClean(t *testing.T) {
	nft := &fakeNFT{}
	s := newService(t, nft)
	ctx := t.Context()
	cfg := DefaultConfig()
	cfg.Enabled = true
	if _, err := s.Apply(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	e, err := s.AddEntry(ctx, SetBlock, EntryInput{CIDR: "203.0.113.9"}, netip.Addr{})
	if err != nil {
		t.Fatal(err)
	}
	nft.mu.Lock()
	nft.calls = nil
	nft.mu.Unlock()
	if err := s.DeleteEntry(ctx, SetBlock, e.ID, Caller{}); err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(nft.calls, func(c string) bool { return strings.HasPrefix(c, "add element") }) {
		t.Fatalf("deleted address went back into the set: %v", nft.calls)
	}
	if list, _ := s.Entries(ctx, SetBlock); len(list) != 0 {
		t.Fatalf("entries %+v", list)
	}
}

func TestDisarmWithoutTimer(t *testing.T) {
	s := newService(t, &fakeNFT{})
	s.disarm()
	if s.timer != nil {
		t.Fatal("timer set")
	}
}

func TestBanLongReasonKeepsRepeat(t *testing.T) {
	s := newService(t, &fakeNFT{})
	ctx := t.Context()
	now := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	reason := strings.Repeat("ш", 200)
	in := BanInput{IP: "198.51.100.10", TTL: time.Hour, Reason: reason, Source: "shield", Escalate: true}
	for repeat := 1; repeat <= 4; repeat++ {
		res, err := s.Ban(ctx, in)
		if err != nil || res.Repeat != repeat {
			t.Fatalf("ban %d: %+v %v", repeat, res, err)
		}
		list, _ := s.Entries(ctx, SetBlock)
		if len(list) != 1 {
			t.Fatalf("ban %d entries: %+v", repeat, list)
		}
		c := list[0].Comment
		if utf8.RuneCountInString(c) != 128 || !strings.HasPrefix(reason, strings.TrimSuffix(c, fmt.Sprintf(" · repeat ×%d", repeat))) {
			t.Fatalf("ban %d comment %q", repeat, c)
		}
		if repeat > 1 && !strings.HasSuffix(c, fmt.Sprintf(" · repeat ×%d", repeat)) {
			t.Fatalf("ban %d lost the repeat count: %q", repeat, c)
		}
		now = now.Add(time.Duration(1<<repeat) * time.Hour)
	}
}

func TestBanIPv6Prefix(t *testing.T) {
	s := newService(t, &fakeNFT{})
	ctx := t.Context()
	for _, bad := range []string{"2001:db8::/48", "198.51.100.0/24", "::ffff:198.51.100.0/120"} {
		if _, err := s.Ban(ctx, BanInput{IP: bad, TTL: time.Hour, Source: "shield"}); err == nil {
			t.Fatalf("%s accepted", bad)
		}
	}
	res, err := s.Ban(ctx, BanInput{IP: "2001:db8:1:2::/64", TTL: time.Hour, Reason: "shield: blocks", Source: "shield"})
	if err != nil || res.Repeat != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	list, _ := s.Entries(ctx, SetBlock)
	if len(list) != 1 || list[0].CIDR != "2001:db8:1:2::/64" {
		t.Fatalf("entries: %+v", list)
	}
}

func TestPrefixBanHonoursNarrowerExceptions(t *testing.T) {
	s := newService(t, &fakeNFT{})
	cfg := Config{Exceptions: []string{"2001:db8:1:2::5", "@country:aq"}}
	if !exceptedIn(cfg, s.exceptionLists(t.Context(), cfg), netip.MustParsePrefix("2001:db8:1:2::/64")) {
		t.Fatal("a /64 ban would cover an excepted address")
	}
	if exceptedIn(cfg, s.exceptionLists(t.Context(), cfg), netip.MustParsePrefix("2001:db8:1:3::/64")) {
		t.Fatal("an unrelated /64 is excepted")
	}
}

func TestNarrowerExceptionLiftsPrefixBan(t *testing.T) {
	s := newService(t, &fakeNFT{})
	ctx := t.Context()
	for _, ip := range []string{"2001:db8:1:2::/64", "2001:db8:1:3::/64"} {
		if _, err := s.Ban(ctx, BanInput{IP: ip, TTL: time.Hour, Source: "shield"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.liftExcepted(ctx, Config{Exceptions: []string{"2001:db8:1:2::5"}}); err != nil {
		t.Fatal(err)
	}
	list, _ := s.Entries(ctx, SetBlock)
	if len(list) != 1 || list[0].CIDR != "2001:db8:1:3::/64" {
		t.Fatalf("entries: %+v", list)
	}
}
