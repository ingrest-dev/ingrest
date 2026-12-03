package hostname

import (
	"net/netip"
	"regexp"
	"strings"
)

var nameRe = regexp.MustCompile(`^(\*\.)?([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)*[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func Normalize(d string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(d), "."))
}

func Syntax(h string) bool {
	return len(h) <= 253 && nameRe.MatchString(h)
}

func Valid(d string) bool {
	if !Syntax(d) || (!strings.Contains(strings.TrimPrefix(d, "*."), ".") && d != "localhost") {
		return false
	}
	_, err := netip.ParseAddr(d)
	return err != nil
}

func Wildcard(d string) bool { return strings.HasPrefix(d, "*.") }
