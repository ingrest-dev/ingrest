package backups

import (
	"strings"

	"github.com/ingrest-dev/ingrest/internal/textx"
)

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func writeVar(b *strings.Builder, name, val string) {
	b.WriteString(name + "=" + shellQuote(val) + "\n")
}

func writeVarNote(b *strings.Builder, name, val string) {
	if strings.ContainsAny(val, "\r\n") {
		writeNote(b, name, " has a line break: copy it from the panel")
		return
	}
	b.WriteString("# " + name + "=" + shellQuote(val) + "\n")
}

func writeNote(b *strings.Builder, parts ...string) {
	b.WriteString("# " + textx.Printable(strings.Join(parts, "")) + "\n")
}
