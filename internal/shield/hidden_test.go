package shield

import (
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/sites"
)

func TestSecretsRuleUsesHiddenFiles(t *testing.T) {
	legacy := ShieldRule{ID: "a", Managed: "generic/secrets", Name: "Secret scanners", Action: ActionBlock, Ban: true, Conditions: []ShieldCondition{{Field: "path", Op: "matches", Values: []string{legacyProbePaths}}}}
	edited := legacy
	edited.ID = "b"
	edited.Conditions = []ShieldCondition{{Field: "path", Op: "matches", Values: []string{`(?i)/\.env`}}}
	cfg := Config{Rules: []ShieldRule{legacy, edited}, Presets: []string{"generic"}}
	cfg.normalize()
	if c := cfg.Rules[0].Conditions; len(c) != 1 || c[0].Field != "file" || c[0].Values[0] != FileHidden {
		t.Fatalf("legacy rule: %+v", c)
	}
	if cfg.Rules[1].Conditions[0].Field != "path" {
		t.Fatalf("edited rule changed: %+v", cfg.Rules[1].Conditions)
	}
	if preset := findPreset("generic").Rules[0]; preset.Conditions[0].Field != "file" {
		t.Fatalf("preset: %+v", preset)
	}

	for _, v := range []string{"hidden", "HIDDEN"} {
		c := ShieldCondition{Field: "file", Op: "in", Values: []string{v}}
		if err := validateCondition("c", &c); err != nil || c.Values[0] != FileHidden {
			t.Fatalf("%s: %v %v", v, err, c.Values)
		}
	}
	for _, c := range []ShieldCondition{{Field: "file", Op: "in", Values: []string{"secret"}}, {Field: "file", Op: "matches", Values: []string{"x"}}} {
		if err := validateCondition("c", &c); err == nil {
			t.Fatalf("%+v accepted", c)
		}
	}

	rules := []ShieldRule{
		{ID: "h", Name: "h", Action: ActionBlock, Conditions: []ShieldCondition{{Field: "file", Op: "in", Values: []string{FileHidden}}}},
		{ID: "n", Name: "n", Action: ActionBlock, Conditions: []ShieldCondition{{Field: "file", Op: "not_in", Values: []string{FileHidden}}, {Field: "path", Op: "starts", Values: []string{"/x"}}}},
	}
	conf := NewGuard(Config{Sites: map[string]string{"s1": ModeOn}, Rules: rules}, Env{}).HTTP([]sites.Site{site("s1", "shop")})
	for _, want := range []string{"map $ingrest_hidden $sh_rhc0 {\n    default 0;\n    1 1;\n}", "map $ingrest_hidden $sh_rnc0 {\n    default 1;\n    1 0;\n}"} {
		if !strings.Contains(conf, want) {
			t.Errorf("missing %q in\n%s", want, conf)
		}
	}
}
