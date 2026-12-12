package backups

import (
	"strings"
	"testing"
)

func TestVarNotesKeepValues(t *testing.T) {
	for _, c := range []struct{ val, want string }{
		{"ab cd", "# P='ab cd'\n"},
		{"ab\tcd", "# P has control characters: copy it from the panel\n"},
		{"\x1b[2J", "# P has control characters: copy it from the panel\n"},
		{"it's", `# P='it'\''s'` + "\n"},
		{"a\nb", "# P has control characters: copy it from the panel\n"},
	} {
		var b strings.Builder
		writeVarNote(&b, "P", c.val)
		if b.String() != c.want {
			t.Fatalf("%q: %q, want %q", c.val, b.String(), c.want)
		}
	}
}
