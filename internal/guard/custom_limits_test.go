package guard

import (
	"strings"
	"testing"
)

func TestCustomRuleNameCountsLetters(t *testing.T) {
	name := strings.Repeat("ш", 80)
	rule := func(n string) []RuntimeCustomRule {
		return []RuntimeCustomRule{{Name: n, Kind: KindExec, Severity: SeverityInfo, Binaries: []string{"sh"}}}
	}
	got, err := validateCustom(rule(" " + name + " "))
	if err != nil || got[0].Name != name {
		t.Fatalf("80 letters: %+v %v", got, err)
	}
	again, err := validateCustom(got)
	if err != nil || again[0].Name != name || again[0].ID != got[0].ID {
		t.Fatalf("saved again: %+v %v", again, err)
	}
	if _, err := validateCustom(rule(name + "ш")); err == nil {
		t.Fatal("81 letters accepted")
	}
}
