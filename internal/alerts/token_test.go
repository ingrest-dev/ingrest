package alerts

import (
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/geoip"
)

func TestTokenAddressSequence(t *testing.T) {
	h := &hook{}
	srv := httptest.NewServer(h)
	defer srv.Close()
	geo := map[string]geoip.Info{
		"198.51.100.0/24": {Country: "XA", ASN: 64500, Org: "Home Net"},
		"198.51.101.0/24": {Country: "XA", ASN: 64500, Org: "Home Net"},
		"203.0.113.0/24":  {Country: "XB", ASN: 64501, Org: "Cloud Co"},
		"2001:db8::/32":   {Country: "XC", ASN: 64502, Org: "Six Net"},
	}
	s := newTestService(t, Deps{GeoIP: func(ip netip.Addr) geoip.Info {
		for p, info := range geo {
			if netip.MustParsePrefix(p).Contains(ip) {
				return info
			}
		}
		return geoip.Info{}
	}})
	s.seededOnce.Do(func() { close(s.seeded) })
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	ctx := t.Context()
	ch, _ := s.CreateChannel(ctx, hookInput(srv.URL))
	rule, err := s.CreateRule(ctx, AlertRuleInput{
		Kind: KindTokenNewIP, Severity: SeverityWarning, Channels: []string{ch.ID},
		Params: AlertRuleParams{Target: "x", Except: []string{"ci@192.0.2.0/24", "10.9.0.0/16"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if rule.Params.Mode != TokenNewASN || rule.Params.Target != "" || rule.Expression != "token.new_asn unless ci@192.0.2.0/24, 10.9.0.0/16" {
		t.Fatalf("rule %+v", rule)
	}
	var seen []string
	use := func(name string, u TokenUse, want ...string) {
		t.Helper()
		now = now.Add(time.Minute)
		u.At = now
		if err := s.TokenSeen(ctx, u); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		_, resolved, _ := s.Incidents(ctx, 200)
		got := []string{}
		for _, i := range resolved {
			got = append(got, i.Title+" | "+i.Detail)
		}
		seen = append(seen, want...)
		slices.Sort(got)
		if !slices.Equal(got, slices.Sorted(slices.Values(seen))) {
			t.Fatalf("%s: incidents\n%q\nwant\n%q", name, got, seen)
		}
		if len(h.events()) != len(seen) {
			t.Fatalf("%s: sent %d, want %d", name, len(h.events()), len(seen))
		}
	}
	codex := func(ip string) TokenUse {
		return TokenUse{Cred: "grant-1", Name: "oauth-codex", Grant: true, MCP: true, IP: netip.MustParseAddr(ip)}
	}
	ci := func(ip string) TokenUse {
		return TokenUse{Cred: "token-1", Name: "ci", IP: netip.MustParseAddr(ip)}
	}
	tail := " If it was not you, revoke the token or the connection and limit where it works from."

	use("the first use of a connection only learns", codex("198.51.100.7"))
	use("the same address", codex("198.51.100.7"))
	use("a new address in the same network", codex("198.51.101.20"))
	use("a new network", codex("203.0.113.9"),
		"oauth-codex used from a new address 203.0.113.9 | The first request of this token or connection from this network. Network: AS64501 Cloud Co, XB. Over MCP."+tail)
	use("that network again from another address", codex("203.0.113.10"))
	use("IPv6 learns its /64", codex("2001:db8::1"),
		"oauth-codex used from a new address 2001:db8::1 | The first request of this token or connection from this network. Network: AS64502 Six Net, XC. Over MCP."+tail)
	use("the same /64", codex("2001:db8::ffff"))
	use("another token learns on its own", ci("203.0.113.9"))
	use("an unknown network compares addresses", ci("192.0.4.200"),
		"ci used from a new address 192.0.4.200 | The first request of this token or connection from this network. Over the REST API."+tail)
	use("an excepted name@CIDR", ci("192.0.2.50"))
	use("an excepted network", codex("10.9.3.3"))
	use("an unknown network for an excepted name elsewhere", ci("192.0.3.1"),
		"ci used from a new address 192.0.3.1 | The first request of this token or connection from this network. Over the REST API."+tail)

	refused := codex("203.0.113.66")
	refused.Refused = true
	use("a refused request alerts on a known network", refused,
		"oauth-codex refused from 203.0.113.66 | A valid token was sent from an address its sources do not allow. Network: AS64501 Cloud Co, XB. Over MCP."+tail)
	use("a refused request is not learned and waits", refused)
	now = now.Add(tokenRefusedGap)
	use("a refused request after the gap", refused,
		"oauth-codex refused from 203.0.113.66 | A valid token was sent from an address its sources do not allow. Network: AS64501 Cloud Co, XB. Over MCP."+tail)
	use("a refused address is still new when allowed", codex("203.0.113.66"))

	strict, err := s.UpdateRule(ctx, rule.ID, AlertRuleInput{Kind: KindTokenNewIP, Severity: SeverityWarning, Channels: []string{ch.ID}, Params: AlertRuleParams{Mode: SSHNewIP}})
	if err != nil || strict.Expression != "token.new_ip" {
		t.Fatalf("strict %+v %v", strict, err)
	}
	use("new_ip alerts in a known network", codex("198.51.100.99"),
		"oauth-codex used from a new address 198.51.100.99 | The first request of this token or connection from this network. Network: AS64500 Home Net, XA. Over MCP."+tail)
	use("new_ip stays quiet on a known address", codex("198.51.100.99"))

	if _, err := s.UpdateRule(ctx, rule.ID, AlertRuleInput{Kind: KindTokenNewIP, Severity: SeverityWarning, Channels: []string{ch.ID}, Enabled: ptr(false)}); err != nil {
		t.Fatal(err)
	}
	use("with the rule off a network is still learned", codex("192.0.2.1"))
	if _, err := s.UpdateRule(ctx, rule.ID, AlertRuleInput{Kind: KindTokenNewIP, Severity: SeverityWarning, Channels: []string{ch.ID}, Enabled: ptr(true)}); err != nil {
		t.Fatal(err)
	}
	use("the network learned while off stays quiet", codex("192.0.2.1"))

	_, resolved, _ := s.Incidents(ctx, 1)
	if resolved[0].Link != "/tokens#oauth" {
		t.Fatalf("link %q", resolved[0].Link)
	}
	before := len(h.events())
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			u := codex("192.0.5.1")
			u.At = now
			if err := s.TokenSeen(ctx, u); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	_, after, _ := s.Incidents(ctx, 200)
	n := 0
	for _, i := range after {
		if strings.Contains(i.Title, "192.0.5.1") {
			n++
		}
	}
	if sent := len(h.events()) - before; sent != 1 || n != 1 {
		t.Fatalf("parallel first requests from a new network: %d incidents, %d alerts sent", n, sent)
	}
	for _, bad := range []AlertRuleParams{{Mode: "every"}, {Except: []string{"ci@"}}, {Except: make([]string, 51)}} {
		if _, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindTokenNewIP, Severity: SeverityWarning, Params: bad}); err == nil {
			t.Fatalf("params %+v accepted", bad)
		}
	}
}
