package firewall

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/httpx"
)

type accessRig struct {
	t    *testing.T
	s    *Service
	nft  *fakeNFT
	ssh  []int
	asn  []netip.Prefix
	keep []netip.Addr
}

func newAccessRig(t *testing.T) *accessRig {
	r := &accessRig{t: t, nft: &fakeNFT{}, ssh: []int{2222}, asn: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("2001:db8:a::/48")}}
	r.s = newService(t, r.nft)
	r.s.env.ListsDir = t.TempDir()
	r.s.env.SSHPorts = func(context.Context) ([]int, error) { return r.ssh, nil }
	r.s.env.SitePorts = func(context.Context) ([]Port, error) {
		return []Port{{Protocol: "tcp", Port: 7000, Reason: "site game", Service: "site:game"}}, nil
	}
	r.s.env.ASNs = func(numbers []uint32) (map[uint32][]netip.Prefix, error) {
		out := map[uint32][]netip.Prefix{}
		for _, n := range numbers {
			if n == 64496 {
				out[n] = r.asn
			}
		}
		return out, nil
	}
	r.s.env.ASN = func(ip netip.Addr) uint32 {
		for _, p := range r.asn {
			if p.Contains(ip) {
				return 64496
			}
		}
		return 0
	}
	r.s.env.Protected = func(context.Context) []netip.Addr { return r.keep }
	r.s.sockets = func() ([]socket, error) {
		var out []socket
		for _, p := range []int{22, 80, 443, 2222, 7000} {
			out = append(out, socket{proto: "tcp", addr: netip.IPv4Unspecified(), port: p, inode: "0"})
		}
		return append(out, socket{proto: "tcp", addr: netip.MustParseAddr("127.0.0.1"), port: loopbackSSH, inode: "0"}), nil
	}
	return r
}

const loopbackSSH = 2200

func (r *accessRig) apply(cfg Config) error {
	r.t.Helper()
	if _, err := r.s.Apply(r.t.Context(), cfg, false); err != nil {
		return err
	}
	return r.s.Confirm(r.t.Context(), "")
}

func (r *accessRig) allowed(ip string, port int, proto string) bool {
	r.t.Helper()
	tr, err := r.s.Trace(r.t.Context(), ip, port, proto, false)
	if err != nil {
		r.t.Fatal(err)
	}
	return tr.Allowed
}

func (r *accessRig) invariants(step string, cfg Config) {
	r.t.Helper()
	script := r.nft.script()
	input := script[strings.Index(script, "chain input {"):]
	ess, err := r.s.essentials(r.t.Context())
	if err != nil {
		r.t.Fatal(err)
	}
	exp, err := r.s.Exposure(r.t.Context())
	if err != nil {
		r.t.Fatal(err)
	}
	for _, p := range ess {
		if p.Service == ServicePanel {
			continue
		}
		srcs := cfg.accessOf(p.Service)
		drop := strings.Index(input, `counter drop comment "`+accessKeyPfx+p.Service+`"`)
		if (len(srcs) > 0) != (drop >= 0) {
			r.t.Fatalf("%s: %s/%d sources %v, drop line at %d\n%s", step, p.Protocol, p.Port, srcs, drop, input)
		}
		bare := regexp.MustCompile(`(?m)^\s*` + p.Protocol + ` dport ` + strconv.Itoa(p.Port) + ` accept$`).FindStringIndex(input)
		if len(srcs) > 0 && bare != nil && bare[0] < drop {
			r.t.Fatalf("%s: %d open to everyone before its drop\n%s", step, p.Port, input)
		}
		if outsider := r.allowed("198.51.100.77", p.Port, p.Protocol); outsider == (len(srcs) > 0) {
			r.t.Fatalf("%s: outsider on %d allowed=%v with sources %v", step, p.Port, outsider, srcs)
		}
		if slices.Contains(srcs, "@asn:64496") && !r.allowed("203.0.113.40", p.Port, p.Protocol) {
			r.t.Fatalf("%s: the AS lost %d", step, p.Port)
		}
		for _, k := range r.keep {
			if !r.allowed(k.String(), p.Port, p.Protocol) {
				r.t.Fatalf("%s: a panel session address lost %d", step, p.Port)
			}
		}
		if p.Protocol != "tcp" {
			continue
		}
		i := slices.IndexFunc(exp, func(e Exposure) bool { return e.Protocol == p.Protocol && e.Port == p.Port })
		if i < 0 {
			r.t.Fatalf("%s: no exposure for tcp/%d", step, p.Port)
		}
		if e := exp[i]; p.Port == loopbackSSH {
			if e.Status != StatusLocal || e.Via != "bind" {
				r.t.Fatalf("%s: a loopback listener on %d is %s via %s", step, p.Port, e.Status, e.Via)
			}
		} else if (e.Status == StatusRestricted) != (len(srcs) > 0) {
			r.t.Fatalf("%s: exposure of %d is %s with sources %v", step, p.Port, e.Status, srcs)
		}
	}
	if !r.allowed("198.51.100.9", 24817, "tcp") {
		r.t.Fatalf("%s: the panel port follows its own setting only", step)
	}
}

func TestEssentialAccessEditSequence(t *testing.T) {
	r := newAccessRig(t)
	cfg := DefaultConfig()
	cfg.Enabled = true
	if err := r.apply(cfg); err != nil {
		t.Fatal(err)
	}
	r.invariants("open", cfg)

	steps := []struct {
		name string
		edit func(*Config)
		ssh  []int
		keep []netip.Addr
	}{
		{name: "ssh to the AS and one address", edit: func(c *Config) {
			c.Access = []PortAccess{{Service: "ssh", Sources: []string{"@asn:AS64496", "192.0.2.7"}}}
		}},
		{name: "a panel session from elsewhere", keep: []netip.Addr{netip.MustParseAddr("198.18.0.5")}},
		{name: "sshd moves to 22 and 2200", ssh: []int{22, 2200}},
		{name: "drop policy", edit: func(c *Config) { c.Policy = "drop" }},
		{name: "web and a stream site too", edit: func(c *Config) {
			c.Access = append(c.Access, PortAccess{Service: "web", Sources: []string{"@asn:64496"}}, PortAccess{Service: "site:game", Sources: []string{"192.0.2.0/24"}})
		}},
		{name: "a user accept rule above for ssh", edit: func(c *Config) {
			c.Rules = []Rule{{Action: "accept", Protocol: "tcp", Ports: "22", Sources: []string{"198.51.100.9"}}}
		}},
		{name: "rule gone", edit: func(c *Config) { c.Rules = []Rule{} }},
		{name: "ssh open again", edit: func(c *Config) { c.Access = c.Access[1:] }},
		{name: "all open", edit: func(c *Config) { c.Access = nil }},
	}
	for _, st := range steps {
		if st.ssh != nil {
			r.ssh = st.ssh
		}
		if st.keep != nil {
			r.keep = st.keep
		}
		if st.edit != nil {
			st.edit(&cfg)
		}
		if err := r.apply(cfg); err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
		if st.ssh != nil {
			if err := r.s.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		saved, _, err := r.s.load(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		r.invariants(st.name, saved)
		if st.name == "a user accept rule above for ssh" && !r.allowed("198.51.100.9", 22, "tcp") {
			t.Fatal("a user accept rule lost to the ssh restriction")
		}
	}
}

func TestEssentialAccessRefusals(t *testing.T) {
	r := newAccessRig(t)
	cfg := DefaultConfig()
	cfg.Enabled = true
	field := func(c Config) string {
		t.Helper()
		_, err := r.s.Apply(t.Context(), c, true)
		var fe *fielderr.Error
		if !errors.As(err, &fe) {
			t.Fatalf("not a field error: %v", err)
		}
		return fe.Field
	}
	bad := map[string]func(*Config){
		"access[0].service": func(c *Config) { c.Access = []PortAccess{{Service: "smtp", Sources: []string{"192.0.2.1"}}} },
		"access[1].service": func(c *Config) {
			c.Access = []PortAccess{{Service: "ssh", Sources: []string{"192.0.2.1"}}, {Service: "ssh", Sources: []string{"192.0.2.2"}}}
		},
		"access[0].sources[0]": func(c *Config) { c.Access = []PortAccess{{Service: "ssh", Sources: []string{"@allowlist"}}} },
		"access[0].sources[1]": func(c *Config) {
			c.Access = []PortAccess{{Service: "ssh", Sources: []string{"192.0.2.1", "@asn:64511"}}}
		},
		"rules[0].ports": func(c *Config) {
			c.Rules = []Rule{{Action: "only", Protocol: "tcp", Ports: "2000-3000", Sources: []string{"192.0.2.1"}}}
		},
	}
	for want, edit := range bad {
		c := cloneConfig(t, cfg)
		edit(&c)
		if got := field(c); got != want {
			t.Fatalf("%s: field %s", want, got)
		}
	}
	c := cloneConfig(t, cfg)
	c.Rules = []Rule{{Action: "only", Protocol: "udp", Ports: "2222", Sources: []string{"192.0.2.1"}}}
	c.Access = []PortAccess{{Service: "nodes", Sources: []string{}}, {Service: "site:game", Sources: []string{" 192.0.2.1 "}}}
	if _, err := r.s.Apply(t.Context(), c, true); err != nil {
		t.Fatalf("only on a free udp port, an empty entry: %v", err)
	}
	var fe *fielderr.Error
	c = cloneConfig(t, cfg)
	c.Access = []PortAccess{{Service: "ssh", Sources: []string{"192.0.2.1"}}}
	if err := r.s.CheckAccess(t.Context(), c, Caller{IP: netip.MustParseAddr("198.51.100.9"), Ports: []int{2222}}); !errors.As(err, &fe) || fe.Field != "access[0]" {
		t.Fatalf("lockout through the ssh row: %v", err)
	}
}

func TestResetOpensThePanel(t *testing.T) {
	r := newAccessRig(t)
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Access = []PortAccess{{Service: ServicePanel, Sources: []string{"192.0.2.0/24"}}, {Service: "ssh", Sources: []string{"192.0.2.0/24"}}}
	if err := r.apply(cfg); err != nil {
		t.Fatal(err)
	}
	if adopted, err := r.s.AdoptPanelSources(t.Context(), []string{"198.51.100.1"}); err != nil || adopted {
		t.Fatalf("adopted over existing panel sources: %v %v", adopted, err)
	}
	if set, err := r.s.PanelAccess(t.Context()); err != nil || set.Contains(netip.MustParseAddr("198.51.100.1")) {
		t.Fatalf("adopting over existing panel sources: %v", err)
	}
	if err := Reset(t.Context(), r.s.st, r.nft, ""); err != nil {
		t.Fatal(err)
	}
	saved, _, err := r.s.load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if saved.Enabled || len(saved.accessOf(ServicePanel)) != 0 || len(saved.accessOf("ssh")) == 0 {
		t.Fatalf("after reset %+v", saved)
	}
	if set, err := r.s.PanelAccess(t.Context()); err != nil || set != nil {
		t.Fatalf("panel still restricted after reset: %v", err)
	}
}

func TestPanelCheckForLoopbackCallers(t *testing.T) {
	r := newAccessRig(t)
	cfg := DefaultConfig()
	cfg.Access = []PortAccess{{Service: ServicePanel, Sources: []string{"192.0.2.0/24"}}}
	loop := netip.MustParseAddr("127.0.0.1")
	var fe *fielderr.Error
	if err := r.s.CheckAccess(t.Context(), cfg, Caller{Panel: loop}); !errors.As(err, &fe) || fe.Field != "access[0]" {
		t.Fatalf("tunneled loopback caller cut off from the panel: %v", err)
	}
	if err := r.s.CheckAccess(t.Context(), cfg, Caller{}); err != nil {
		t.Fatalf("local socket caller: %v", err)
	}
	if err := r.s.CheckAccess(t.Context(), cfg, Caller{IP: netip.MustParseAddr("198.51.100.9")}); err != nil {
		t.Fatalf("remote node caller without ports: %v", err)
	}
	cfg.Access[0].Sources = append(cfg.Access[0].Sources, "127.0.0.1")
	if err := r.s.CheckAccess(t.Context(), cfg, Caller{Panel: loop}); err != nil {
		t.Fatalf("listed loopback caller: %v", err)
	}
}

func TestStoredOnlyRulesOnEssentialPorts(t *testing.T) {
	r := newAccessRig(t)
	ctx := t.Context()
	var site []Port
	r.s.env.SitePorts = func(context.Context) ([]Port, error) { return site, nil }
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Rules = []Rule{{Action: "only", Protocol: "tcp", Ports: "7000-7100", Sources: []string{"192.0.2.0/24"}}}
	if err := r.apply(cfg); err != nil {
		t.Fatal(err)
	}
	st, err := r.s.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stored := st.Config
	site = []Port{{Protocol: "tcp", Port: 7050, Reason: "site game", Service: "site:game"}}
	field := func(step string, c Config) string {
		t.Helper()
		_, err := r.s.Apply(ctx, c, false)
		if err == nil {
			if err := r.s.Confirm(ctx, ""); err != nil {
				t.Fatal(err)
			}
			return ""
		}
		var fe *fielderr.Error
		if !errors.As(err, &fe) {
			t.Fatalf("%s: %v", step, err)
		}
		return fe.Field
	}
	c := cloneConfig(t, stored)
	c.DropLog = true
	if f := field("unrelated edit", c); f != "" {
		t.Fatalf("a stored only rule now covering a site port blocks an unrelated edit: %s", f)
	}
	c = cloneConfig(t, stored)
	c.Rules[0].Comment = "kept"
	c.Rules[0].Sources = []string{"198.51.100.0/24"}
	if f := field("sources edit", c); f != "" {
		t.Fatalf("new sources on a stored rule: %s", f)
	}
	c = cloneConfig(t, stored)
	c.Rules[0].Ports = "7000-7200"
	if f := field("ports edit", c); f != "rules[0].ports" {
		t.Fatalf("widened ports on an essential port: %q", f)
	}
	c = cloneConfig(t, stored)
	c.Rules = append(c.Rules, Rule{Action: "only", Protocol: "tcp", Ports: "7050", Sources: []string{"192.0.2.1"}})
	if f := field("new rule", c); f != "rules[1].ports" {
		t.Fatalf("new only rule on an essential port: %q", f)
	}
	c = cloneConfig(t, stored)
	c.Rules[0].Disabled = true
	if f := field("disable", c); f != "" {
		t.Fatal(f)
	}
	c.Rules[0].Disabled = false
	if f := field("enable again", c); f != "rules[0].ports" {
		t.Fatalf("a disabled only rule turned back on over an essential port: %q", f)
	}
}

func TestWebAccessKeepsTheACMEWindow(t *testing.T) {
	r := newAccessRig(t)
	ctx := t.Context()
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Access = []PortAccess{{Service: ServiceWeb, Sources: []string{"192.0.2.0/24"}}}
	if err := r.apply(cfg); err != nil {
		t.Fatal(err)
	}
	script := r.nft.script()
	win, drop := strings.Index(script, `tcp dport @acme_open counter accept comment "acme"`), strings.Index(script, `tcp dport 80 counter drop comment "access:web"`)
	if acmeElement(script) != "closed" || win < 0 || drop < win {
		t.Fatalf("the window must come before the web drop:\n%s", script)
	}
	if c := strings.Index(script, `iifname "docker*" tcp dport 443 accept`); c < 0 || c > strings.Index(script, `tcp dport 443 counter drop comment "access:web"`) {
		t.Fatalf("containers must keep reaching limited host ports:\n%s", script)
	}
	if !r.s.DropsSources(ctx) {
		t.Fatal("web access does not count as dropping sources")
	}
	if r.allowed("198.51.100.9", 80, "tcp") || !r.allowed("192.0.2.9", 80, "tcp") {
		t.Fatal("web access before the window")
	}
	done, opened, err := r.s.OpenACME(ctx)
	if err != nil || !opened {
		t.Fatalf("window not opened: %v", err)
	}
	if !r.allowed("198.51.100.9", 80, "tcp") || r.allowed("198.51.100.9", 443, "tcp") {
		t.Fatal("the window must open 80 only")
	}
	done()
	if r.allowed("198.51.100.9", 80, "tcp") {
		t.Fatal("80 stays open after the window")
	}
	cfg.Access = nil
	if err := r.apply(cfg); err != nil {
		t.Fatal(err)
	}
	if acmeElement(r.nft.script()) != "no set" || r.s.DropsSources(ctx) {
		t.Fatal("the window set stays without intel and web access")
	}
}

func TestPanelSetKeepsTheLastWhenSourcesEmpty(t *testing.T) {
	r := newAccessRig(t)
	ctx := t.Context()
	cfg := DefaultConfig()
	cfg.Access = []PortAccess{{Service: ServicePanel, Sources: []string{"192.0.2.0/24"}}}
	if set := r.s.panelView(ctx, cfg); !set.Contains(netip.MustParseAddr("192.0.2.9")) {
		t.Fatal("first set")
	}
	cfg.Access[0].Sources = []string{"@asn:64511"}
	if set := r.s.panelView(ctx, cfg); !set.Contains(netip.MustParseAddr("192.0.2.9")) {
		t.Fatal("sources without addresses replaced the last set")
	}
	cfg.Access = nil
	if set := r.s.panelView(ctx, cfg); set != nil {
		t.Fatal("cleared sources keep the panel restricted")
	}
	cfg.Access = []PortAccess{{Service: ServicePanel, Sources: []string{"@asn:64511"}}}
	if set := r.s.panelView(ctx, cfg); set == nil || set.Contains(netip.MustParseAddr("192.0.2.9")) {
		t.Fatal("without a last set empty sources must still close the panel")
	}
}

func TestHeldPanelSourceShowsWithTheFirewallOff(t *testing.T) {
	r := newAccessRig(t)
	ctx := t.Context()
	cfg := DefaultConfig()
	cfg.Access = []PortAccess{{Service: ServicePanel, Sources: []string{"@asn:64496"}}}
	if err := r.apply(cfg); err != nil {
		t.Fatal(err)
	}
	held := func(step string, want bool) {
		t.Helper()
		st, err := r.s.State(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if (len(st.Held) > 0) != want {
			t.Fatalf("%s: held %v", step, st.Held)
		}
	}
	held("loaded", false)
	r.asn = r.asn[:1]
	if err := r.s.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	held("shrunk", true)
	if set, err := r.s.PanelAccess(ctx); err != nil || !set.Contains(netip.MustParseAddr("2001:db8:a::1")) {
		t.Fatalf("held addresses dropped: %v", err)
	}
	if _, err := r.s.AcceptData(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.s.Confirm(ctx, ""); err != nil {
		t.Fatal(err)
	}
	held("accepted", false)
	if set, err := r.s.PanelAccess(ctx); err != nil || set.Contains(netip.MustParseAddr("2001:db8:a::1")) {
		t.Fatalf("accepted data still holds the old addresses: %v", err)
	}
}

func TestLocalSocketCallersSkipThePanelCheck(t *testing.T) {
	r := newAccessRig(t)
	cfg := Config{Access: []PortAccess{{Service: ServicePanel, Sources: []string{"192.0.2.0/24"}}}}
	for _, tc := range []struct {
		name string
		p    auth.Principal
		want bool
	}{
		{"cli", auth.Principal{Source: auth.SourceCLI, Actor: "local", IP: netip.IPv6Loopback()}, false},
		{"stdio mcp", auth.Principal{Source: auth.SourceMCP, Actor: "local", IP: netip.IPv6Loopback()}, false},
		{"tunnel ui", auth.Principal{Source: auth.SourceUI, Actor: "admin", IP: netip.MustParseAddr("127.0.0.1")}, true},
	} {
		err := r.s.CheckAccess(t.Context(), cfg, r.s.caller(auth.WithPrincipal(t.Context(), &tc.p)))
		if (err != nil) != tc.want {
			t.Fatalf("%s: %v", tc.name, err)
		}
	}
	r.s.env.PanelAudience = func() Audience {
		return Audience{Trusted: []netip.Prefix{netip.MustParsePrefix("::ffff:10.0.0.0/104")}}
	}
	if got := r.s.trusted(); len(got) != 1 || got[0] != netip.MustParsePrefix("10.0.0.0/8") {
		t.Fatalf("trusted %v", got)
	}
}

func TestAdoptHundredAllowIPs(t *testing.T) {
	r := newAccessRig(t)
	var hundred []string
	for i := range 100 {
		hundred = append(hundred, "192.0.2."+strconv.Itoa(i+1))
	}
	if adopted, err := r.s.AdoptPanelSources(t.Context(), hundred); err != nil || !adopted {
		t.Fatalf("the old allow_ips limit must fit: %v %v", adopted, err)
	}
	set, err := r.s.PanelAccess(t.Context())
	if err != nil || !set.Contains(netip.MustParseAddr("192.0.2.1")) || !set.Contains(netip.MustParseAddr("192.0.2.100")) || set.Contains(netip.MustParseAddr("192.0.2.101")) {
		t.Fatalf("panel set after adopting: %v", err)
	}
}

func TestOnlyOnEssentialKeepsLegacyStoredRules(t *testing.T) {
	ess := []Port{{Protocol: "tcp", Port: 22, Reason: "ssh", Service: "ssh"}}
	before := Config{Rules: []Rule{{ID: "0195f1a2-7c3d-7e4f-8a9b-0c1d2e3f4a5b", Action: "only", Ports: "20,21-30", Sources: []string{"192.0.2.1"}}}}
	cfg := before
	cfg.Rules = slices.Clone(before.Rules)
	if err := normalize(&cfg); err != nil {
		t.Fatal(err)
	}
	if err := onlyOnEssential(cfg, before, ess); err != nil {
		t.Fatalf("a stored rule without family or protocol counts as changed: %v", err)
	}
	cfg.Rules[0].Ports = "20-40"
	if err := onlyOnEssential(cfg, before, ess); err == nil {
		t.Fatal("a widened only rule on an essential port was accepted")
	}
}

func TestPublicPortCallerSkipsThePanelCheck(t *testing.T) {
	c := Caller{IP: netip.MustParseAddr("198.51.100.7"), Ports: []int{24817}, public: true}
	if c.panelAddr().IsValid() {
		t.Fatal("a public port caller is checked against the panel sources")
	}
	c.public = false
	if c.panelAddr() != c.IP {
		t.Fatal("a panel port caller is not checked")
	}
}

func TestPanelListSourcesRefreshWithTheFirewallOff(t *testing.T) {
	body := "192.0.2.0/24\n"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
	defer srv.Close()
	r := newAccessRig(t)
	r.s.client = srv.Client()
	var published *httpx.PrefixSet
	r.s.OnPanelAccess(func(set *httpx.PrefixSet) { published = set })
	ctx := t.Context()
	cfg := Config{Policy: "accept", Lists: []IPList{{ID: sourceListID, Name: "office", URL: srv.URL + "/office", Use: listSource}}}
	cfg.Access = []PortAccess{{Service: ServicePanel, Sources: []string{"@list:" + sourceListID}}}
	if err := r.s.save(ctx, cfg, nil); err != nil {
		t.Fatal(err)
	}
	if err := r.s.UpdateLists(ctx, false); err != nil {
		t.Fatal(err)
	}
	if published == nil || !published.Contains(netip.MustParseAddr("192.0.2.9")) || published.Contains(netip.MustParseAddr("198.51.100.1")) {
		t.Fatal("a panel list source never loaded while the firewall is off")
	}
	cfg.Access = nil
	if err := r.s.save(ctx, cfg, nil); err != nil {
		t.Fatal(err)
	}
	body = "198.51.100.0/24\n"
	r.s.now = func() time.Time { return time.Now().Add(ListRefresh) }
	if err := r.s.UpdateLists(ctx, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(r.s.listPath(sourceListID)); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(r.s.listPath(sourceListID)); strings.Contains(string(data), "198.51.100.0") {
		t.Fatal("lists refresh with the firewall off and no panel list source")
	}
}

func TestFirewallOffRefreshesOnlyPanelLists(t *testing.T) {
	hits := map[string]int{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits[r.URL.Path]++
		_, _ = w.Write([]byte("192.0.2.0/24\n"))
	}))
	defer srv.Close()
	r := newAccessRig(t)
	r.s.client = srv.Client()
	ctx := t.Context()
	block := "019a0000-0000-7000-8000-00000000000b"
	cfg := Config{Policy: "accept", Lists: []IPList{
		{ID: sourceListID, Name: "office", URL: srv.URL + "/office", Use: listSource},
		{ID: block, Name: "bad", URL: srv.URL + "/bad"},
	}}
	for _, step := range []struct {
		name        string
		panel       bool
		office, bad int
		force       bool
	}{
		{"new source list", false, 1, 0, false},
		{"panel list", true, 2, 0, false},
		{"forced", true, 3, 1, true},
		{"panel list gone", false, 3, 1, false},
	} {
		cfg.Access = nil
		if step.panel {
			cfg.Access = []PortAccess{{Service: ServicePanel, Sources: []string{"@list:" + sourceListID}}}
		}
		if err := r.s.save(ctx, cfg, nil); err != nil {
			t.Fatal(err)
		}
		r.s.now = func() time.Time { return time.Now().Add(time.Duration(hits["/office"]+hits["/bad"]+1) * ListRefresh) }
		if err := r.s.UpdateLists(ctx, step.force); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if hits["/office"] != step.office || hits["/bad"] != step.bad {
			t.Fatalf("%s: downloads %v", step.name, hits)
		}
	}
}

func TestLimitedPortsAgainstForwardsAndContainers(t *testing.T) {
	r := newAccessRig(t)
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Forwards = []Forward{
		{Protocol: "tcp", Port: 2022, TargetPort: 2222},
		{Protocol: "tcp", Port: 8022, TargetPort: 8080},
	}
	step := func(name string, sshLimited bool) {
		t.Helper()
		if err := r.apply(cfg); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		script := r.nft.script()
		hasFwd := strings.Contains(script, "ct original proto-dst 2022 accept")
		if hasFwd == sshLimited {
			t.Fatalf("%s: forward onto ssh rendered %v with ssh limited %v\n%s", name, hasFwd, sshLimited, script)
		}
		if !strings.Contains(script, "ct original proto-dst 8022 accept") {
			t.Fatalf("%s: a forward onto a free port lost its accept", name)
		}
		if strings.Contains(script, `iifname "docker*" tcp dport 2222 accept`) {
			t.Fatalf("%s: containers bypass the ssh row", name)
		}
		if got := r.allowed("198.51.100.9", 2022, "tcp"); got == sshLimited {
			t.Fatalf("%s: outsider through the forward allowed %v", name, got)
		}
		if !r.allowed("192.0.2.9", 2022, "tcp") || !r.allowed("198.51.100.9", 8022, "tcp") {
			t.Fatalf("%s: allowed sources or free forwards dropped", name)
		}
	}
	step("open ssh", false)
	cfg.Access = []PortAccess{{Service: "ssh", Sources: []string{"192.0.2.0/24"}}}
	step("ssh limited", true)
	cfg.Access = []PortAccess{{Service: "site:game", Sources: []string{"192.0.2.0/24"}}}
	step("another row limited", false)
	if !strings.Contains(r.nft.script(), `iifname "docker*" tcp dport 7000 accept`) {
		t.Fatal("containers lost the site stream port")
	}
	cfg.Access = []PortAccess{{Service: "ssh", Sources: []string{"192.0.2.0/24"}}}
	cfg.Rules = []Rule{
		{Action: "accept", Protocol: "tcp", Ports: "2222", Sources: []string{"198.51.100.5"}},
		{Action: "drop", Protocol: "tcp", Ports: "2022", Sources: []string{"192.0.2.9"}},
	}
	step("rules on the target port", true)
	if !r.allowed("198.51.100.5", 2022, "tcp") {
		t.Fatal("a rule on the target port misses redirected traffic")
	}
	cfg.Access = nil
	cfg.Rules = []Rule{{Action: "drop", Protocol: "tcp", Ports: "8080", Sources: []string{"198.51.100.9"}}}
	if err := r.apply(cfg); err != nil {
		t.Fatal(err)
	}
	if r.allowed("198.51.100.9", 8022, "tcp") {
		t.Fatal("a drop rule on the target port misses redirected traffic")
	}
}

type missingNFT struct{ calls int }

func (m *missingNFT) Available() bool { return false }

func (m *missingNFT) Run(context.Context, string, ...string) ([]byte, error) {
	m.calls++
	return nil, errors.New("nft: not found")
}

func TestPanelSourcesWithoutNFT(t *testing.T) {
	nft := &missingNFT{}
	s := newService(t, nft)
	ctx := t.Context()
	var published *httpx.PrefixSet
	s.OnPanelAccess(func(p *httpx.PrefixSet) { published = p })
	me := netip.MustParseAddr("192.0.2.9")
	caller := Caller{IP: me, Ports: []int{24817}}
	in := netip.MustParseAddr("198.51.100.7")
	apply := func(step string, cfg Config, dry bool) error {
		t.Helper()
		if err := s.CheckAccess(ctx, cfg, caller); err != nil {
			return err
		}
		_, err := s.Apply(ctx, cfg, dry)
		return err
	}
	check := func(step string, open bool, allowed ...netip.Addr) {
		t.Helper()
		if open != (published == nil) {
			t.Fatalf("%s: published %v, want open %v", step, published, open)
		}
		for _, ip := range allowed {
			if !published.Contains(ip) {
				t.Fatalf("%s: %s not in the panel set", step, ip)
			}
		}
		if nft.calls != 0 {
			t.Fatalf("%s: nft was called %d times", step, nft.calls)
		}
	}
	cfg := DefaultConfig()
	cfg.Access = []PortAccess{{Service: ServicePanel, Sources: []string{"192.0.2.0/24"}}}
	ch, err := s.Apply(ctx, cfg, true)
	if err != nil || !ch.Changed || !strings.Contains(ch.Diff, "+++ b/panel-sources") || !strings.Contains(ch.Diff, "-any") || !strings.Contains(ch.Diff, "+192.0.2.0/24") {
		t.Fatalf("dry run without nft: %v %+v", err, ch)
	}
	check("dry run publishes nothing", true)
	if err := apply("apply", cfg, false); err != nil {
		t.Fatalf("panel sources without nft: %v", err)
	}
	check("applied", false, me)
	if st, _ := s.State(ctx); st.Pending == nil {
		t.Fatal("no confirmation window")
	}
	if err := s.Confirm(ctx, ""); err != nil {
		t.Fatal(err)
	}
	check("confirmed", false, me)

	next := cloneConfig(t, cfg)
	next.Access[0].Sources = append(next.Access[0].Sources, in.String())
	if err := apply("widen", next, false); err != nil {
		t.Fatal(err)
	}
	check("widened", false, me, in)
	s.mu.Lock()
	s.timer.Stop()
	s.mu.Unlock()
	s.now = func() time.Time { return time.Now().Add(time.Minute) }
	if err := s.expire(ctx); err != nil {
		t.Fatalf("rollback without nft: %v", err)
	}
	check("rolled back", false, me)
	if published.Contains(in) {
		t.Fatal("the expired change stays published")
	}
	s.now = time.Now

	lock := cloneConfig(t, cfg)
	lock.Access[0].Sources = []string{"203.0.113.0/24"}
	var fe *fielderr.Error
	if err := apply("lockout", lock, false); !errors.As(err, &fe) || fe.Field != "access[0]" {
		t.Fatalf("own address dropped without nft: %v", err)
	}
	on := cloneConfig(t, cfg)
	on.Enabled = true
	err = apply("enable", on, false)
	var se huma.StatusError
	if !errors.Is(err, errNoNFT) || !errors.As(apiErr(err), &se) || se.GetStatus() != http.StatusConflict {
		t.Fatalf("enabled without nft: %v", err)
	}
	fwd := cloneConfig(t, cfg)
	fwd.Forwards = []Forward{{Protocol: "tcp", Port: 2022, TargetPort: 22}}
	if err := apply("forward", fwd, false); !errors.Is(err, errNoNFT) {
		t.Fatalf("forward without nft: %v", err)
	}
	check("refusals change nothing", false, me)

	if err := apply("open", DefaultConfig(), false); err != nil {
		t.Fatal(err)
	}
	if err := s.Confirm(ctx, ""); err != nil {
		t.Fatal(err)
	}
	check("opened", true)
	if err := s.Refresh(ctx); err != nil || s.Start(ctx) != nil {
		t.Fatalf("refresh or start without nft: %v", err)
	}
	check("after refresh and start", true)
}

func TestNFTRemovedAfterSetup(t *testing.T) {
	real := &fakeNFT{}
	s := newService(t, real)
	ctx := t.Context()
	var published *httpx.PrefixSet
	s.OnPanelAccess(func(p *httpx.PrefixSet) { published = p })
	commit := func(step string, cfg Config) {
		t.Helper()
		if _, err := s.Apply(ctx, cfg, false); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if err := s.Confirm(ctx, ""); err != nil {
			t.Fatalf("%s: confirm %v", step, err)
		}
	}
	stopTimer := func() {
		s.mu.Lock()
		s.timer.Stop()
		s.mu.Unlock()
	}
	missing := &missingNFT{}
	base := DefaultConfig()
	base.Forwards = []Forward{{Protocol: "tcp", Port: 8022, TargetPort: 8080, Comment: "app"}}
	commit("forward with the firewall off", base)

	s.nft = missing
	panel := cloneConfig(t, base)
	panel.Access = []PortAccess{{Service: ServicePanel, Sources: []string{"192.0.2.0/24"}}}
	panel.Forwards[0].Comment = "renamed"
	if _, err := s.Apply(ctx, panel, false); err != nil {
		t.Fatalf("panel sources and a forward comment with unchanged forwards: %v", err)
	}
	if !published.Contains(netip.MustParseAddr("192.0.2.9")) {
		t.Fatal("panel sources not published")
	}
	stopTimer()
	if err := s.Revert(ctx); err != nil {
		t.Fatalf("revert to a config with loaded forwards: %v", err)
	}
	if published != nil || missing.calls != 0 {
		t.Fatalf("revert kept the panel set or ran nft %d times", missing.calls)
	}
	moved := cloneConfig(t, panel)
	moved.Forwards[0].TargetPort = 9090
	if _, err := s.Apply(ctx, moved, false); !errors.Is(err, errNoNFT) {
		t.Fatalf("changed forwards without nft: %v", err)
	}

	s.nft = real
	on := cloneConfig(t, base)
	on.Enabled = true
	commit("enabled", on)
	s.nft = missing
	off := cloneConfig(t, on)
	off.Enabled = false
	if _, err := s.Apply(ctx, off, false); !errors.Is(err, errNoNFT) {
		t.Fatalf("turning the firewall off without nft leaves its rules loaded: %v", err)
	}
	if st, _ := s.State(ctx); st.Pending != nil || !st.Config.Enabled {
		t.Fatalf("a refused change was saved: %+v", st)
	}

	s.nft = real
	if _, err := s.Apply(ctx, off, false); err != nil {
		t.Fatal(err)
	}
	stopTimer()
	s.nft = missing
	stacked := cloneConfig(t, off)
	stacked.Access = []PortAccess{{Service: ServicePanel, Sources: []string{"192.0.2.0/24"}}}
	if _, err := s.Apply(ctx, stacked, false); err != nil {
		t.Fatalf("panel sources over a pending disabled change: %v", err)
	}
	stopTimer()
	s.now = func() time.Time { return time.Now().Add(time.Hour) }
	if err := s.expire(ctx); !errors.Is(err, errNoNFT) {
		t.Fatalf("rollback to an enabled config that cannot load: %v", err)
	}
	s.mu.Lock()
	rearmed := s.timer != nil
	s.mu.Unlock()
	if rearmed {
		t.Fatal("rollback retry armed with no pending change left")
	}
	st, err := s.State(ctx)
	if err != nil || st.Pending != nil || !st.Config.Enabled || published != nil || missing.calls != 0 {
		t.Fatalf("after rollback %+v %v, nft calls %d", st, err, missing.calls)
	}
}

func TestHeldPanelSourceSurvivesApplyWithoutNFT(t *testing.T) {
	r := newAccessRig(t)
	ctx := t.Context()
	cfg := DefaultConfig()
	cfg.Access = []PortAccess{{Service: ServicePanel, Sources: []string{"@asn:64496"}}}
	if err := r.apply(cfg); err != nil {
		t.Fatal(err)
	}
	r.s.nft = &missingNFT{}
	r.asn = r.asn[:1]
	next := cloneConfig(t, cfg)
	next.Access[0].Sources = append(next.Access[0].Sources, "192.0.2.0/24")
	if _, err := r.s.Apply(ctx, next, false); err != nil {
		t.Fatal(err)
	}
	st, err := r.s.State(ctx)
	if err != nil || len(st.Held) == 0 {
		t.Fatalf("apply without nft dropped the held report: %v %v", st.Held, err)
	}
}

func TestForwardsAndPanelDiffCompareContent(t *testing.T) {
	a := []Forward{
		{ID: "f1", Protocol: "tcp", Port: 8022, TargetPort: 8080, Comment: "app"},
		{ID: "f2", Protocol: "udp", Port: 5353, TargetPort: 53},
		{ID: "f3", Protocol: "tcp", Port: 9000, TargetPort: 9001, Disabled: true},
	}
	b := []Forward{
		{Protocol: "udp", Port: 5353, TargetPort: 53, Comment: "dns"},
		{Protocol: "tcp", Port: 8022, TargetPort: 8080},
	}
	if !sameForwards(a, b) {
		t.Fatal("ids, comments, order and disabled entries changed the forwards")
	}
	b[1].Interface = "eth0"
	if sameForwards(a, b) {
		t.Fatal("an interface change went unnoticed")
	}
	cfg := Config{Lists: []IPList{{ID: "l1", Name: "Office"}}}
	next := cfg
	next.Access = []PortAccess{{Service: ServicePanel, Sources: []string{"@list:l1", "192.0.2.0/24"}}}
	d := panelDiff(cfg, next)
	if !strings.Contains(d, "-any") || !strings.Contains(d, "+Office") || !strings.Contains(d, "+192.0.2.0/24") || strings.Contains(d, "l1") {
		t.Fatalf("panel diff:\n%s", d)
	}
}

func TestDeletedSitesLoseTheirAccess(t *testing.T) {
	r := newAccessRig(t)
	ctx := t.Context()
	names := []string{"game", "chat"}
	var namesErr error
	r.s.env.SiteNames = func(context.Context) ([]string, error) { return names, namesErr }
	src := []string{"192.0.2.0/24"}
	confirmed := Config{Policy: "accept", Access: []PortAccess{
		{Service: "site:game", Sources: src}, {Service: "site:chat", Sources: src}, {Service: "ssh", Sources: src},
	}}
	pending := &Pending{Config: confirmed, Deadline: time.Now().Add(time.Minute).UTC().Truncate(time.Second)}
	if err := r.s.save(ctx, confirmed, pending); err != nil {
		t.Fatal(err)
	}
	services := func(c Config) string {
		var out []string
		for _, a := range c.Access {
			out = append(out, a.Service)
		}
		return strings.Join(out, " ")
	}
	check := func(step, want string) {
		t.Helper()
		c, p, err := r.s.load(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if services(c) != want || p == nil || services(p.Config) != want || !p.Deadline.Equal(pending.Deadline) {
			t.Fatalf("%s: confirmed %q, pending %+v", step, services(c), p)
		}
	}
	for _, step := range []struct {
		name  string
		names []string
		err   error
		want  string
	}{
		{"both sites live", []string{"game", "chat"}, nil, "site:game site:chat ssh"},
		{"sites unreadable", nil, errors.New("db down"), "site:game site:chat ssh"},
		{"game deleted", []string{"chat"}, nil, "site:chat ssh"},
		{"game created again", []string{"game", "chat"}, nil, "site:chat ssh"},
		{"every site deleted", nil, nil, "ssh"},
	} {
		names, namesErr = step.names, step.err
		if err := r.s.Refresh(ctx); (err != nil) != (step.err != nil) {
			t.Fatalf("%s: refresh %v", step.name, err)
		}
		check(step.name, step.want)
	}
}

func TestRefreshPublishesPanelWhenSitesAreUnreadable(t *testing.T) {
	r := newAccessRig(t)
	ctx := t.Context()
	r.s.env.SiteNames = func(context.Context) ([]string, error) { return nil, errors.New("db down") }
	cfg := Config{Policy: "accept", Access: []PortAccess{{Service: ServicePanel, Sources: []string{"192.0.2.0/24"}}}}
	if err := r.s.save(ctx, cfg, nil); err != nil {
		t.Fatal(err)
	}
	var got *httpx.PrefixSet
	r.s.OnPanelAccess(func(set *httpx.PrefixSet) { got = set })
	if err := r.s.Refresh(ctx); err == nil {
		t.Fatal("refresh hid the site list error")
	}
	if got == nil || !got.Contains(netip.MustParseAddr("192.0.2.7")) || got.Contains(netip.MustParseAddr("198.51.100.1")) {
		t.Fatal("refresh skipped the panel access after a site list error")
	}
}

func TestApplyDropsAccessOfUnknownSites(t *testing.T) {
	r := newAccessRig(t)
	ctx := t.Context()
	r.s.env.SiteNames = func(context.Context) ([]string, error) {
		if r.s.mu.TryLock() {
			r.s.mu.Unlock()
			t.Error("site names read outside the service lock: a site deleted in between keeps its access")
		}
		return []string{"game"}, nil
	}
	src := []string{"192.0.2.0/24"}
	cfg := Config{Policy: "accept", Access: []PortAccess{{Service: "site:ghost", Sources: src}, {Service: "site:game", Sources: src}}}
	ch, err := r.s.Apply(ctx, cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(ch.Diff, "ghost") {
		t.Fatalf("dry run keeps an unknown site:\n%s", ch.Diff)
	}
	if _, err := r.s.Apply(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	_, p, err := r.s.load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := p.Config.Access
	if len(got) != 1 || got[0].Service != "site:game" {
		t.Fatalf("pending access %+v", got)
	}
}

func TestApplyFieldsPointAtTheSentAccessRows(t *testing.T) {
	r := newAccessRig(t)
	r.s.env.SiteNames = func(context.Context) ([]string, error) { return []string{"game"}, nil }
	cfg := DefaultConfig()
	cfg.Enabled = true
	src := []string{"192.0.2.0/24"}
	for _, step := range []struct {
		access []PortAccess
		want   string
	}{
		{[]PortAccess{{Service: "site:ghost", Sources: src}, {Service: "ssh", Sources: []string{"@allowlist"}}}, "access[1].sources[0]"},
		{[]PortAccess{{Service: "site:ghost", Sources: src}, {Service: "site:game", Sources: src}, {Service: "ssh", Sources: []string{"192.0.2.1", "@asn:64511"}}}, "access[2].sources[1]"},
		{[]PortAccess{{Service: "ssh", Sources: []string{"@allowlist"}}, {Service: "site:ghost", Sources: src}}, "access[0].sources[0]"},
	} {
		c := cloneConfig(t, cfg)
		c.Access = step.access
		_, err := r.s.Apply(t.Context(), c, true)
		var fe *fielderr.Error
		if !errors.As(err, &fe) || fe.Field != step.want {
			t.Fatalf("want %s, got %v", step.want, err)
		}
	}
}

func TestPanelHoldsBelowHalfOfTheLastBase(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		r := newAccessRig(t)
		ctx := t.Context()
		r.asn = pfx("203.0.113.0/24", "198.51.100.0/24")
		cfg := DefaultConfig()
		cfg.Enabled = enabled
		cfg.Access = []PortAccess{{Service: ServicePanel, Sources: []string{"@asn:64496"}}}
		if err := r.apply(cfg); err != nil {
			t.Fatal(err)
		}
		for _, step := range shrinkSteps {
			r.asn = step.networks
			if err := r.s.Refresh(ctx); err != nil {
				t.Fatal(err)
			}
			st, err := r.s.State(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if (len(st.Held) > 0) != step.held {
				t.Fatalf("enabled=%t %s: held %v", enabled, step.name, st.Held)
			}
			set, err := r.s.PanelAccess(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if got := set.Contains(netip.MustParseAddr(step.gone)); got != step.held {
				t.Fatalf("enabled=%t %s: old address in the panel set %v", enabled, step.name, got)
			}
			if err := r.apply(cfg); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestEssentialsKeepProtocolsApart(t *testing.T) {
	r := newAccessRig(t)
	r.s.env.SitePorts = func(context.Context) ([]Port, error) {
		return []Port{
			{Protocol: "udp", Port: 443, Reason: "HTTP/3", Service: ServiceWeb},
			{Protocol: "tcp", Port: 7000, Reason: "site game", Service: "site:game"},
			{Protocol: "udp", Port: 7000, Reason: "site game", Service: "site:game"},
		}, nil
	}
	ess, err := r.s.essentialsFor(t.Context(), []int{22})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range ess {
		got = append(got, fmt.Sprintf("%d/%s %s", p.Port, p.Protocol, p.Reason))
	}
	want := []string{"22/tcp ssh", "80/tcp web", "443/tcp web", "443/udp HTTP/3", "7000/tcp site game", "7000/udp site game"}
	for _, w := range want {
		if !slices.Contains(got, w) {
			t.Fatalf("missing %q in %v", w, got)
		}
	}
}
