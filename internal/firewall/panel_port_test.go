package firewall

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/httpx"
	"github.com/ingrest-dev/ingrest/internal/server"
)

func TestPanelPortAudienceSequence(t *testing.T) {
	nft := &fakeNFT{}
	s := newService(t, nft)
	ctx := t.Context()
	aud := Audience{}
	s.env.PanelAudience = func() Audience { return aud }
	s.env.PublicPort = func() int { return 41234 }
	var published *httpx.PrefixSet
	calls := 0
	s.OnPanelAccess(func(p *httpx.PrefixSet) { published, calls = p, calls+1 })
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Policy = "drop"
	cfg.Rules = []Rule{{Action: "accept", Protocol: "tcp", Ports: "24817", Sources: []string{"192.0.2.10"}, Comment: "office"}}
	if err := normalize(&cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Confirm(ctx, Caller{}); err != nil {
		t.Fatal(err)
	}

	outside := netip.MustParseAddr("198.51.100.1")
	inside := netip.MustParseAddr("203.0.113.7")
	office := netip.MustParseAddr("192.0.2.10")
	proxy := netip.MustParseAddr("192.0.2.200")
	allowed := func(ip netip.Addr, port int) bool {
		t.Helper()
		tr, err := s.Trace(ctx, ip.String(), port, "tcp", false)
		if err != nil {
			t.Fatal(err)
		}
		return tr.Allowed
	}
	check := func(step string, open bool, field string, want, not []string) {
		t.Helper()
		for _, policy := range []string{"drop", "accept"} {
			c := cfg
			c.Policy = policy
			if err := s.save(ctx, c, nil); err != nil {
				t.Fatal(err)
			}
			if err := s.Refresh(ctx); err != nil {
				t.Fatalf("%s: %v", step, err)
			}
			script := nft.script()
			for _, w := range want {
				if !strings.Contains(script, w) {
					t.Fatalf("%s/%s: missing %q in\n%s", step, policy, w, script)
				}
			}
			for _, n := range not {
				if strings.Contains(script, n) {
					t.Fatalf("%s/%s: unexpected %q", step, policy, n)
				}
			}
			if !strings.Contains(script, "41234") || strings.Contains(script, "dport 41234 drop") {
				t.Fatalf("%s/%s: public port not open", step, policy)
			}
			if rule, drop := strings.Index(script, "ip saddr 192.0.2.10 tcp dport 24817"), strings.Index(script, `tcp dport 24817 counter drop comment "access:panel"`); drop >= 0 && rule > drop {
				t.Fatalf("%s/%s: user rule after the panel drop", step, policy)
			}
		}
		if err := s.save(ctx, cfg, nil); err != nil {
			t.Fatal(err)
		}
		if got := allowed(outside, 24817); got != open {
			t.Fatalf("%s: outside on the panel port allowed=%v", step, got)
		}
		if !allowed(outside, 41234) {
			t.Fatalf("%s: public port closed for outside", step)
		}
		if !allowed(office, 24817) {
			t.Fatalf("%s: a user accept rule lost to the panel restriction", step)
		}
		var fe *fielderr.Error
		err := s.CheckAccess(ctx, cfg, Caller{IP: outside, Ports: []int{24817}})
		if open != (err == nil) || (err != nil && (!errors.As(err, &fe) || fe.Field != field)) {
			t.Fatalf("%s: lockout check for outside: %v", step, err)
		}
		sources := len(cfg.accessOf(ServicePanel)) > 0
		if sources == (published == nil) || published.Contains(outside) == sources {
			t.Fatalf("%s: published panel set %v", step, published)
		}
	}
	setSources := func(src ...string) {
		t.Helper()
		cfg.Access = nil
		if len(src) > 0 {
			cfg.Access = []PortAccess{{Service: ServicePanel, Sources: src}}
		}
		if err := normalize(&cfg); err != nil {
			t.Fatal(err)
		}
	}

	check("open", true, "", []string{"24817, 41234 }", "tcp dport {"}, []string{`tcp dport 24817 counter drop comment "access:panel"`, "iifname \"wg0\""})

	aud = Audience{Trusted: []netip.Prefix{netip.MustParsePrefix("192.0.2.200/32")}}
	setSources("203.0.113.0/24", "2001:db8::/32")
	check("allow", false, "access[0]", []string{
		"ip saddr 192.0.2.200 tcp dport 24817 accept",
		"ip saddr 203.0.113.0/24 tcp dport 24817 accept",
		"ip6 saddr 2001:db8::/32 tcp dport 24817 accept",
		`tcp dport 24817 counter drop comment "access:panel"`,
	}, []string{"24817, 41234 }", "iifname \"wg0\""})
	if !allowed(inside, 24817) || !allowed(proxy, 24817) {
		t.Fatal("allow: a listed address or the trusted proxy is dropped")
	}
	if err := s.CheckAccess(ctx, cfg, Caller{IP: inside, Ports: []int{24817}}); err != nil {
		t.Fatalf("allow: listed caller refused: %v", err)
	}

	aud = Audience{Interfaces: []string{"wg0"}}
	setSources()
	check("interface", false, "panel", []string{
		`iifname "wg0" tcp dport 24817 accept`, `tcp dport 24817 counter drop comment "access:panel"`,
	}, []string{"24817, 41234 }"})
	if err := s.CheckAccess(ctx, cfg, Caller{IP: inside, Ports: []int{24817}, Iface: "wg0"}); err != nil {
		t.Fatalf("interface: caller over the private network refused: %v", err)
	}
	if err := s.CheckAccess(ctx, cfg, Caller{IP: inside, Ports: []int{24817}, Iface: "eth0"}); err == nil {
		t.Fatal("interface: caller from another interface accepted")
	}

	aud = Audience{Interfaces: []string{"eth1", "wg0"}}
	setSources("203.0.113.0/24", "2001:db8::/32")
	check("interfaces and allow", false, "access[0]", []string{
		`ip saddr 203.0.113.0/24 iifname { "eth1", "wg0" } tcp dport 24817 accept`,
		`ip6 saddr 2001:db8::/32 iifname { "eth1", "wg0" } tcp dport 24817 accept`,
		`tcp dport 24817 counter drop comment "access:panel"`,
	}, []string{"24817, 41234 }"})
	if err := s.CheckAccess(ctx, cfg, Caller{IP: inside, Ports: []int{24817}, Iface: "wg0"}); err != nil {
		t.Fatalf("interfaces and allow: listed caller on wg0 refused: %v", err)
	}
	if err := s.CheckAccess(ctx, cfg, Caller{IP: outside, Ports: []int{24817}, Iface: "wg0"}); err == nil {
		t.Fatal("interfaces and allow: unlisted caller on wg0 accepted")
	}
	if err := s.CheckAccess(ctx, cfg, Caller{IP: inside, Ports: []int{24817}, Iface: "eth0"}); err == nil {
		t.Fatal("interfaces and allow: listed caller on eth0 accepted")
	}

	t.Log("the firewall off keeps the panel sources")
	aud = Audience{}
	off := cfg
	off.Enabled = false
	if _, err := s.Apply(ctx, off, false); err != nil {
		t.Fatal(err)
	}
	if published == nil || published.Contains(outside) || !published.Contains(inside) {
		t.Fatalf("firewall off: published %v", published)
	}
	if err := s.CheckAccess(ctx, off, Caller{IP: outside, Ports: []int{24817}}); err == nil {
		t.Fatal("firewall off: an outside caller may lock itself out of the panel")
	}
	if err := s.Revert(ctx); err != nil {
		t.Fatal(err)
	}

	setSources()
	check("open again", true, "", []string{"24817, 41234 }"}, []string{`tcp dport 24817 counter drop comment "access:panel"`, "iifname \"wg0\""})
	if calls == 0 {
		t.Fatal("no panel access published")
	}
}

func TestPanelPortEssentialCarriesAudience(t *testing.T) {
	s := newService(t, &fakeNFT{})
	s.env.PanelAudience = func() Audience { return Audience{Interfaces: []string{"wg0"}} }
	got, err := s.essentials(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Access: []PortAccess{{Service: ServicePanel, Sources: []string{"203.0.113.7", "@asn:64496"}}}}
	for _, p := range withAccess(got, cfg) {
		if p.Port == 24817 {
			if p.Service != ServicePanel || strings.Join(p.Sources, ",") != "203.0.113.7,@asn:64496" || strings.Join(p.Interfaces, ",") != "wg0" {
				t.Fatalf("panel port %+v", p)
			}
			return
		}
	}
	t.Fatal("panel port missing")
}

func TestPanelPortClosedSequence(t *testing.T) {
	s := newService(t, &fakeNFT{})
	aud := Audience{Interfaces: []string{"wg0"}}
	s.env.PanelAudience = func() Audience { return aud }
	ip := netip.MustParseAddr("203.0.113.7")
	edge := context.WithValue(t.Context(), http.LocalAddrContextKey, &net.UnixAddr{Name: "panel.sock", Net: "unix"})
	for _, step := range []struct {
		name   string
		closed bool
	}{{"open", false}, {"closed", true}, {"open again", false}} {
		aud.Closed = step.closed
		got, err := s.essentials(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		has := slices.ContainsFunc(got, func(p Port) bool { return p.Port == 24817 })
		if has == step.closed {
			t.Fatalf("%s: panel port essential %v", step.name, has)
		}
		c := CallerFrom(edge, ip, s.panelPort())
		if slices.Contains(c.Ports, 24817) == step.closed || !slices.Contains(c.Ports, 443) {
			t.Fatalf("%s: edge caller ports %v", step.name, c.Ports)
		}
	}
}

func TestDomainCallerSkipsAnInterfaceBoundPanelPort(t *testing.T) {
	s := newService(t, &fakeNFT{})
	s.env.PanelAudience = func() Audience { return Audience{Interfaces: []string{"wg0"}} }
	s.env.PublicPort = func() int { return 41234 }
	ip := netip.MustParseAddr("203.0.113.7")
	edge := context.WithValue(t.Context(), http.LocalAddrContextKey, &net.UnixAddr{Name: "panel.sock", Net: "unix"})
	domain := CallerFrom(edge, ip, s.panelPort())
	direct := Caller{IP: ip, Ports: []int{24817}, Iface: "wg0"}
	public := Caller{IP: ip, Ports: []int{24817, 41234}, Iface: "eth0", public: true}
	cfg := DefaultConfig()
	for _, step := range []struct {
		name           string
		edit           func(*Config)
		domain, direct bool
		public         bool
	}{
		{"enable", func(c *Config) { c.Enabled = true }, true, true, true},
		{"policy drop", func(c *Config) { c.Policy = "drop" }, true, true, true},
		{"drop the panel port", func(c *Config) {
			c.Rules = []Rule{{Action: "drop", Protocol: "tcp", Ports: "24817", Sources: []string{"203.0.113.0/24"}}}
		}, true, false, true},
		{"drop 443 as well", func(c *Config) {
			c.Rules = append(c.Rules, Rule{Action: "drop", Protocol: "tcp", Ports: "443", Sources: []string{"203.0.113.0/24"}})
		}, false, false, true},
		{"drop the public port", func(c *Config) {
			c.Rules = []Rule{{Action: "drop", Protocol: "tcp", Ports: "41234", Sources: []string{"203.0.113.0/24"}}}
		}, true, true, false},
		{"rules gone", func(c *Config) { c.Rules = nil }, true, true, true},
	} {
		step.edit(&cfg)
		next := cfg
		if err := normalize(&next); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if err := s.CheckAccess(t.Context(), next, domain); (err == nil) != step.domain {
			t.Fatalf("%s: domain caller %v", step.name, err)
		}
		if err := s.CheckAccess(t.Context(), next, direct); (err == nil) != step.direct {
			t.Fatalf("%s: wg0 caller %v", step.name, err)
		}
		if err := s.CheckAccess(t.Context(), next, public); (err == nil) != step.public {
			t.Fatalf("%s: public port caller %v", step.name, err)
		}
	}
}

func TestCallerInterfaceComesFromTheListener(t *testing.T) {
	s := newService(t, &fakeNFT{})
	s.env.PanelAudience = func() Audience { return Audience{Interfaces: []string{"tailscale0"}} }
	ip := netip.MustParseAddr("100.64.0.7")
	local := context.WithValue(t.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP("192.0.2.10"), Port: 24817})
	bound := CallerFrom(server.WithListenDevice(local, "tailscale0"), ip, s.panelPort())
	guessed := CallerFrom(local, ip, s.panelPort())
	if bound.Iface != "tailscale0" || guessed.Iface == "tailscale0" {
		t.Fatalf("interfaces: bound %q, guessed %q", bound.Iface, guessed.Iface)
	}
	cfg := DefaultConfig()
	cfg.Enabled = true
	if err := normalize(&cfg); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckAccess(t.Context(), cfg, bound); err != nil {
		t.Fatalf("caller on the bound socket refused: %v", err)
	}
	if err := s.CheckAccess(t.Context(), cfg, guessed); err == nil {
		t.Fatal("a caller with an unknown interface passed an interface-bound panel port")
	}
}

func TestPublicInterfacesFollowTheBind(t *testing.T) {
	s := newService(t, &fakeNFT{})
	port := 41234
	s.env.PublicPort = func() int { return port }
	s.env.SitePorts = func(context.Context) ([]Port, error) {
		return []Port{{Protocol: "udp", Port: 443, Reason: "HTTP/3", Service: ServiceWeb}, {Protocol: "tcp", Port: 8443, Reason: "site s1", Service: "site:s1"}}, nil
	}
	var ifaces []string
	s.env.PublicInterfaces = func() []string { return ifaces }
	steps := []struct {
		name    string
		port    int
		ifaces  []string
		limited []string
	}{
		{name: "every interface", port: 41234},
		{name: "tailnet only", port: 41234, ifaces: []string{"tailscale0"}, limited: []string{"tcp/41234"}},
		{name: "two interfaces", port: 41234, ifaces: []string{"eth1", "tailscale0"}, limited: []string{"tcp/41234"}},
		{name: "port closed", port: 0, ifaces: []string{"eth1"}},
		{name: "open again", port: 41235, ifaces: []string{"eth1"}, limited: []string{"tcp/41235"}},
		{name: "cleared", port: 41235},
	}
	for _, step := range steps {
		port, ifaces = step.port, step.ifaces
		got, err := s.essentials(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var limited []string
		for _, p := range got {
			if len(p.Interfaces) == 0 {
				continue
			}
			limited = append(limited, fmt.Sprintf("%s/%d", p.Protocol, p.Port))
			if p.Service != ServicePublic || !slices.Equal(p.Interfaces, step.ifaces) {
				t.Fatalf("%s: %s %s/%d interfaces %v", step.name, p.Service, p.Protocol, p.Port, p.Interfaces)
			}
		}
		if !slices.Equal(limited, step.limited) {
			t.Fatalf("%s: limited %v, want %v", step.name, limited, step.limited)
		}
		ruleset := render(renderInput{Config: Config{Enabled: true, Policy: "drop"}, Essentials: got})
		for _, l := range step.limited {
			proto, port, _ := strings.Cut(l, "/")
			want := fmt.Sprintf("%s %s dport %s accept", ifaceMatch(step.ifaces), proto, port)
			if !strings.Contains(ruleset, want) {
				t.Fatalf("%s: ruleset misses %q:\n%s", step.name, want, ruleset)
			}
		}
		if regexp.MustCompile(`iifname \S+ (tcp|udp) dport (80|443) `).MatchString(ruleset) {
			t.Fatalf("%s: web ports limited to interfaces:\n%s", step.name, ruleset)
		}
	}
}
