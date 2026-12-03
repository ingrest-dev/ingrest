package shield

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/nginxconf"
	"github.com/ingrest-dev/ingrest/internal/sites"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/waf"
)

func TestManyValuesStayUnderTheNginxParameterLimit(t *testing.T) {
	long := func(n int, f func(int) string) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = f(i)
		}
		return out
	}
	conds := []ShieldCondition{
		{Field: "user_agent", Op: "eq", Values: long(maxValues, func(i int) string { return fmt.Sprintf("Agent/%d %s", i, strings.Repeat("x", 240)) })},
		{Field: "path", Op: "contains", Values: long(maxValues, func(i int) string { return fmt.Sprintf("/p%d/%s", i, strings.Repeat("y", 240)) })},
		{Field: "ja4", Op: "in", Values: long(maxValues, func(i int) string { return fmt.Sprintf("t13d1516h2_%012x_02713d6af862", i) })},
		{Field: "host", Op: "ne", Values: long(maxValues, func(i int) string { return fmt.Sprintf("h%d.%s.example", i, strings.Repeat("z", 60)) })},
	}
	list := []sites.Site{{ID: "s1", Name: "site", Type: sites.TypeStatic, Enabled: true}}
	for _, c := range conds {
		rule := ShieldRule{ID: "01a19000-0000-7000-8000-000000000001", Name: "many", Action: ActionBlock, Conditions: []ShieldCondition{c}}
		if err := validateRule("rule", &rule, map[string]bool{"s1": true}); err != nil {
			t.Fatalf("%s %s: %v", c.Field, c.Op, err)
		}
		out := NewGuard(Config{Sites: map[string]string{"s1": ModeOn}, Rules: []ShieldRule{rule}, Fingerprints: true}, Env{}).HTTP(list)
		if _, err := nginxconf.ParseString(out); err != nil {
			t.Fatalf("%s %s: %v", c.Field, c.Op, err)
		}
		for l := range strings.Lines(out) {
			if len(l) > 4000 {
				t.Fatalf("%s %s: a %d byte line, nginx takes parameters up to 4096", c.Field, c.Op, len(l))
			}
		}
	}
}

func TestWildcardHostMatchesSubdomains(t *testing.T) {
	for _, op := range []string{"eq", "ne"} {
		c := ShieldCondition{Field: "host", Op: op, Values: []string{"*.example.com"}}
		if err := validateCondition("c", &c); err != nil {
			t.Fatal(err)
		}
		cc, err := compileCond(c)
		if err != nil {
			t.Fatal(err)
		}
		for host, want := range map[string]bool{"a.example.com": true, "a.b.example.com": true, "example.com": false, "aexample.com": false, "a.example.com.evil": false, "*.example.com": false} {
			got := cc.match(&previewEntry{host: host})
			if op == "ne" {
				got = !got
			}
			if got != want {
				t.Errorf("%s %s: matched %v, want %v (pattern %q)", op, host, got, want, patterns(c))
			}
		}
	}
}

func TestMappedPrefixesBecomeIPv4(t *testing.T) {
	c := ShieldCondition{Field: "ip", Op: "in", Values: []string{"::ffff:1.2.3.0/120", "::ffff:5.6.7.8"}}
	if err := validateCondition("c", &c); err != nil {
		t.Fatal(err)
	}
	if strings.Join(c.Values, " ") != "1.2.3.0/24 5.6.7.8/32" {
		t.Fatalf("values %v", c.Values)
	}
	overlap := ShieldCondition{Field: "ip", Op: "in", Values: []string{"::ffff:1.2.3.0/120", "1.2.3.4"}}
	if err := validateCondition("c", &overlap); err == nil {
		t.Fatalf("overlap of a mapped prefix accepted: %v", overlap.Values)
	}
}

func TestRegexEscapedBackslashBeforeP(t *testing.T) {
	for v, ok := range map[string]bool{`^/a\\path`: true, `\\Css`: true, `\pL`: false, `\\\pL`: false, `\C`: false, `\\\C`: false} {
		c := ShieldCondition{Field: "path", Op: "matches", Values: []string{v}}
		if err := validateCondition("c", &c); (err == nil) != ok {
			t.Errorf("%s: %v", v, err)
		}
	}
}

func TestRuleNameIsOneLine(t *testing.T) {
	for name, want := range map[string]string{"a\nb": "a b", "a\r\nb": "a  b", "a\x00b": "a b", "x\n": "x"} {
		r := blockPath(name, "/x")
		if err := validateRule("rule", &r, nil); err != nil || r.Name != want {
			t.Errorf("name %q: %q, %v", name, r.Name, err)
		}
	}
}

func TestWAFPathKeepsModSecuritySyntax(t *testing.T) {
	svc, _ := newService(t, site("s1", "shop"))
	svc.deps.CRS, svc.deps.WAFModule = &fakeCRS{version: waf.DefaultCRS, installed: true}, func(context.Context) bool { return true }
	opts := Options{Actor: "test", DryRun: true}
	for p, ok := range map[string]bool{"/wp-admin/": true, "/api/v1/a%20b": true, "/путь": true, "/a\vb": false, "/a\x00b": false, "/a\x7fb": false, "/%{REMOTE_ADDR}": false, "/a;b": false} {
		_, err := svc.SetWAF(t.Context(), opts, WAFConfig{Exclusions: []WAFExclusion{{Rule: 1, Path: p}}})
		if (err == nil) != ok {
			t.Errorf("WAF %q: %v", p, err)
		}
		_, err = svc.SetSiteWAF(t.Context(), opts, "s1", SiteWAF{Exclusions: []WAFExclusion{{Rule: 1, Path: p}}})
		if (err == nil) != ok {
			t.Errorf("site WAF %q: %v", p, err)
		}
	}
}

func TestOldValuesDoNotBlockOtherChanges(t *testing.T) {
	svc, _ := newService(t, site("s1", "shop"))
	ctx := t.Context()
	old := Config{
		Sites: map[string]string{"s1": ModeOn},
		Rules: []ShieldRule{{ID: NewID(), Name: "two\nlines", Action: ActionBlock, Conditions: []ShieldCondition{{Field: "path", Op: "starts", Values: []string{"/x"}}}}},
		WAF:   WAFConfig{Sites: map[string]WAFSite{}, Exclusions: []WAFExclusion{{ID: NewID(), Rule: 1, Path: "/%{REMOTE_ADDR}"}}},
	}
	if err := svc.st.Tx(ctx, func(q *db.Queries) error { return save(ctx, q, old) }); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetAttack(ctx, Options{Actor: "test"}, 30); err != nil {
		t.Fatalf("attack mode with an old rule name and WAF path: %v", err)
	}
	if _, err := svc.CreateRule(ctx, Options{Actor: "test"}, blockPath("new", "/y")); err != nil {
		t.Fatalf("new rule: %v", err)
	}
	cfg, err := svc.Config(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Rules[0].Name != "two lines" {
		t.Fatalf("old name %q", cfg.Rules[0].Name)
	}
}

func TestLimitRuleDropsBan(t *testing.T) {
	r := ShieldRule{Name: "limit", Action: ActionLimit, Ban: true, Limit: &ShieldLimit{Requests: 10, Per: "second"}, Conditions: []ShieldCondition{{Field: "path", Op: "starts", Values: []string{"/api"}}}}
	if err := validateRule("rule", &r, nil); err != nil {
		t.Fatal(err)
	}
	if r.Ban {
		t.Fatal("a limit rule keeps ban, which is never rendered")
	}
}

func TestIPValuesDedupeAndOverlap(t *testing.T) {
	c := ShieldCondition{Field: "ip", Op: "in", Values: []string{"2001:db8::/32", "1.2.3.4", "10.0.0.0/8", "1.2.3.4/32", "::ffff:1.2.3.4"}}
	if err := validateCondition("c", &c); err != nil {
		t.Fatal(err)
	}
	if strings.Join(c.Values, " ") != "1.2.3.4/32 10.0.0.0/8 2001:db8::/32" {
		t.Fatalf("values %v", c.Values)
	}
	for _, vals := range [][]string{{"10.1.0.0/16", "192.0.2.1", "10.0.0.0/8"}, {"10.0.0.0/8", "11.0.0.0/8", "10.2.3.4"}, {"2001:db8::1", "2001:db8::/48"}} {
		c := ShieldCondition{Field: "ip", Op: "in", Values: vals}
		if err := validateCondition("c", &c); err == nil {
			t.Errorf("%v: overlap accepted", vals)
		}
	}
	many := make([]string, maxIPValues)
	for i := range many {
		many[i] = fmt.Sprintf("10.%d.%d.0/24", i/256, i%256)
	}
	c = ShieldCondition{Field: "ip", Op: "in", Values: many}
	if err := validateCondition("c", &c); err != nil || len(c.Values) != maxIPValues {
		t.Fatalf("%d disjoint prefixes: %v", maxIPValues, err)
	}
}
