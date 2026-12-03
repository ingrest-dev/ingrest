package shield

import (
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/nginxconf"
	"github.com/ingrest-dev/ingrest/internal/sites"
)

func FuzzRenderRule(f *testing.F) {
	for _, s := range [][3]string{
		{"path", "starts", "/admin"},
		{"path", "matches", `^/a(b|c)$`},
		{"user_agent", "contains", `a"b\c`},
		{"host", "eq", "a.test"},
		{"ip", "in", "10.0.0.0/8"},
		{"method", "in", "POST"},
		{"header", "eq", "x;y{z}"},
		{"path", "contains", "$host ${x} '"},
		{"path", "matches", "a\nb"},
		{"ja4", "in", "t13d1516h2_8daaf6152771_02713d6af862"},
		{"ja4", "contains", "_8daaf6152771_"},
		{"ja4", "matches", `^q13d03\d{2}h3_`},
		{"tls", "in", "none"},
		{"tls", "not_in", "openssl"},
		{"bot", "in", "spoofed"},
	} {
		f.Add(s[0], s[1], s[2], "block")
	}
	f.Fuzz(func(t *testing.T, field, op, value, action string) {
		rule := ShieldRule{
			ID:         "01a19000-0000-7000-8000-000000000001",
			Name:       "fuzz",
			Conditions: []ShieldCondition{{Field: field, Header: "X-Test", Op: op, Values: []string{value}}},
			Action:     action,
		}
		if action == "limit" {
			rule.Limit = &ShieldLimit{Requests: 10, Per: "second"}
		}
		if err := validateRule("rule", &rule, map[string]bool{"s1": true}); err != nil {
			return
		}
		list := []sites.Site{{ID: "s1", Name: "site", Type: sites.TypeStatic, Enabled: true}}
		cfg := Config{Sites: map[string]string{"s1": ModeOn}, Rules: []ShieldRule{rule}, Fingerprints: true}
		out := NewGuard(cfg, Env{}).HTTP(list)
		if again := NewGuard(cfg, Env{}).HTTP(list); again != out {
			t.Fatal("render is not stable")
		}
		file, err := nginxconf.ParseString(out)
		if err != nil {
			t.Fatalf("value %q breaks the config: %v\n%s", value, err, out)
		}
		for _, n := range file.Nodes {
			if !strings.HasPrefix(n.Name, "map") && n.Name != "limit_req_zone" && n.Name != "geo" {
				t.Fatalf("value %q added a %q directive at http level", value, n.Name)
			}
		}
	})
}

func TestRegexCannotSetVariables(t *testing.T) {
	for _, v := range []string{`(?<ingrest_hidden>)`, `(?P<shield>x)`, `^/(?'sh_pow_key'.*)`, `a(?P<ingrest_csp>b)c`} {
		c := ShieldCondition{Field: "path", Op: "matches", Values: []string{v}}
		if err := validateCondition("conditions[0]", &c); err == nil {
			t.Errorf("%s: named group accepted", v)
		}
	}
	for _, v := range []string{`^/a(b|c)$`, `(?i)/\.env`, `(?:x)+`} {
		c := ShieldCondition{Field: "path", Op: "matches", Values: []string{v}}
		if err := validateCondition("conditions[0]", &c); err != nil {
			t.Errorf("%s: %v", v, err)
		}
	}
}
