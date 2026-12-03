package egress

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/ingrest-dev/ingrest/internal/resolver"
)

func FuzzOutboundRule(f *testing.F) {
	for _, s := range [][5]string{
		{"Example.COM.", "block", "", "ads", ""},
		{"*.tracker.example", "override", " 192.0.2.1 ", "pin\x1b[2J", "container:web"},
		{"a_b.example", "override", "fe80::1%eth0", "\u202eevil", "stack:shop"},
		{"*.", "override", "::ffff:192.0.2.1", "", "rootless:alice"},
		{"-a.example", "block", "", strings.Repeat("n", 300), "host"},
		{"xn--e1afmkfd.example", "block", "", "", "container:a\x00b"},
	} {
		f.Add(s[0], s[1], s[2], s[3], s[4])
	}
	f.Fuzz(func(t *testing.T, name, action, answer, note, workload string) {
		in := OutboundRuleInput{Name: name, Action: action, Answers: []string{answer}, Note: note, Workload: workload, Enabled: true}
		if in.normalize() != nil {
			return
		}
		again := cloneJSON(t, in)
		if err := again.normalize(); err != nil {
			t.Fatalf("a saved rule is refused on the next save: %v\n%+v", err, in)
		}
		if !reflect.DeepEqual(again, in) {
			t.Fatalf("normalize is not stable:\n%+v\n%+v", in, again)
		}
		if strings.ContainsFunc(in.Note, func(r rune) bool { return !unicode.IsGraphic(r) }) || utf8.RuneCountInString(in.Note) > maxNoteLength {
			t.Errorf("note %q kept invisible characters or is too long", in.Note)
		}
		rules := []resolver.Rule{{ID: "r1", Workload: in.Workload, Name: in.Name, Action: in.Action, Answers: in.Answers}}
		query := strings.TrimPrefix(in.Name, "*.")
		if resolver.Match(rules, in.Workload, query+".") == nil || resolver.Match(rules, in.Workload, strings.ToUpper(query)) == nil {
			t.Errorf("rule %q does not match %q", in.Name, query)
		}
		if strings.HasPrefix(in.Name, "*.") && resolver.Match(rules, in.Workload, "sub."+query) == nil {
			t.Errorf("rule %q does not match a subdomain", in.Name)
		}
		if resolver.Match(rules, in.Workload, "x"+query) != nil && !strings.HasPrefix(in.Name, "*.") {
			t.Errorf("rule %q matches x%s", in.Name, query)
		}
		for _, a := range in.Answers {
			if !plainIP(a) || strings.Contains(a, "%") {
				t.Errorf("override answer %q", a)
			}
		}
	})
}

func FuzzOutboundDNS(f *testing.F) {
	for _, s := range [][4]string{
		{"tls://dns.example.com", "9.9.9.9", "corp.example", "100.100.100.100"},
		{"192.0.2.53:5353", "fe80::1%eth0", "Corp.Example.", "https://dns.example.com/dns-query"},
		{"[2001:db8::53]:53", "::ffff:192.0.2.1", "a..b", "quic://dns.example.com:853"},
		{"udp://192.0.2.1:0", "192.0.2.1", "ts.net", "tcp://192.0.2.1:53"},
		{"https://dns.example.com/dns-query?x=\"", "0.0.0.0", "_srv.example", "1.1.1.1:65536"},
		{"sdns://AgcAAAAAAAAA", "224.0.0.1", "", "h3://dns.example.com"},
	} {
		f.Add(s[0], s[1], s[2], s[3])
	}
	f.Fuzz(func(t *testing.T, upstream, plain, domain, routeUpstream string) {
		d := defaults().DNSConfig
		d.Upstreams = []string{upstream}
		d.Fallback = []string{plain}
		d.Bootstrap = []string{plain}
		d.Routes = []OutboundDNSRoute{{Domain: domain, Upstreams: []string{routeUpstream}}}
		if d.normalize() != nil {
			return
		}
		again := cloneJSON(t, d)
		if err := again.normalize(); err != nil {
			t.Fatalf("saved settings are refused on the next save: %v\n%+v", err, d)
		}
		if !reflect.DeepEqual(again, d) {
			t.Fatalf("normalize is not stable:\n%+v\n%+v", d, again)
		}
		for _, u := range append(append(append([]string{}, d.Upstreams...), d.Fallback...), d.Routes[0].Upstreams...) {
			if err := resolver.CheckUpstream(u); err != nil {
				t.Errorf("saved server %q is skipped by the resolver: %v", u, err)
			}
		}
	})
}

func cloneJSON[T any](t *testing.T, v T) T {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out T
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestOutboundRuleNoteLimit(t *testing.T) {
	for _, c := range []struct {
		note string
		ok   bool
		want string
	}{
		{strings.Repeat("ш", maxNoteLength), true, strings.Repeat("ш", maxNoteLength)},
		{" a\x1bb\u202e ", true, "a b"},
		{strings.Repeat("ш", maxNoteLength+1), false, ""},
	} {
		in := OutboundRuleInput{Name: "example.com", Action: "block", Note: c.note}
		err := in.normalize()
		if (err == nil) != c.ok || c.ok && in.Note != c.want {
			t.Errorf("note %q: %v %q", c.note[:min(len(c.note), 12)], err, in.Note)
		}
	}
}
