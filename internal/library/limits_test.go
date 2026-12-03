package library

import (
	"strings"
	"testing"
)

func TestManifestTextCountsLetters(t *testing.T) {
	b, err := loadBuiltin()
	if err != nil {
		t.Fatal(err)
	}
	for _, base := range b {
		for _, c := range []struct {
			name, desc string
			ok         bool
		}{
			{strings.Repeat("ш", 60), strings.Repeat("ш", 300), true},
			{strings.Repeat("ш", 61), "", false},
			{"app", strings.Repeat("ш", 301), false},
		} {
			m := *base
			m.Name, m.Description = c.name, c.desc
			if err := m.Validate(t.Context(), true); (err == nil) != c.ok {
				t.Errorf("name %d, description %d letters: %v", len([]rune(c.name)), len([]rune(c.desc)), err)
			}
		}
		break
	}
}
