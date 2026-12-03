package fail2ban

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func FuzzParseStatus(f *testing.F) {
	f.Add("Status for the jail: sshd\n|- Filter\n|  |- Currently failed:\t2\n|  `- Total failed:\t9\n`- Actions\n   |- Currently banned:\t1\n   `- Banned IP list:\t198.51.100.7 2001:db8::1\n")
	f.Add("198.51.100.7 \t2026-11-25 12:00:00 + 600 = 2026-11-25 12:10:00\n2001:db8::1 2026-13-40 99:99:99 + 1 = 2026-13-40 99:99:99\n")
	f.Add("|- Number of jail:\t2\n`- Jail list:\tsshd, recidive\n")
	f.Fuzz(func(t *testing.T, out string) {
		j := parseJail("sshd", out)
		if j.Bans == nil {
			t.Fatal("nil bans")
		}
		for _, b := range append(j.Bans, parseBans(out)...) {
			if b.IP == "" || strings.ContainsAny(b.IP, " \t\n") || utf8.ValidString(out) && !utf8.ValidString(b.IP) {
				t.Fatalf("ban %+v", b)
			}
		}
		for _, name := range parseJails(out) {
			if name == "" || strings.ContainsAny(name, ", \t\n") {
				t.Fatalf("jail %q", name)
			}
		}
	})
}
