package nginxconf

import "regexp"

var namedGroupRe = regexp.MustCompile(`\(\?(?:P?<[A-Za-z_]|P?'|P=|&)`)

func SetsVariables(pattern string) bool {
	return namedGroupRe.MatchString(pattern)
}
