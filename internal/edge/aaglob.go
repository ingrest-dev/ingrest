package edge

import (
	"bytes"
	"errors"
	"regexp"
	"slices"
	"strings"
)

var errGlob = errors.New("bad AppArmor glob")

func aaRegexp(g string) (*regexp.Regexp, error) {
	var b strings.Builder
	depth := 0
	for i := 0; i < len(g); i++ {
		c := g[i]
		switch c {
		case '\\':
			if i++; i == len(g) {
				return nil, errGlob
			}
			b.WriteString(regexp.QuoteMeta(g[i : i+1]))
		case '*':
			j := i
			for j < len(g) && g[j] == '*' {
				j++
			}
			if i > 0 && g[i-1] == '/' && (j == len(g) || g[j] == '/') {
				b.WriteString("[^/]")
			}
			if j-i > 1 {
				b.WriteString(".*")
			} else {
				b.WriteString("[^/]*")
			}
			i = j - 1
		case '?':
			b.WriteString("[^/]")
		case '{':
			depth++
			b.WriteString("(?:")
		case '}':
			if depth--; depth < 0 {
				return nil, errGlob
			}
			b.WriteString(")")
		case ',':
			if depth == 0 {
				return nil, errGlob
			}
			b.WriteString("|")
		case '[':
			j := strings.IndexByte(g[i:], ']')
			if j < 0 {
				return nil, errGlob
			}
			b.WriteString("[" + g[i+1:i+j] + "]")
			i += j
		default:
			b.WriteString(regexp.QuoteMeta(g[i : i+1]))
		}
	}
	if depth != 0 {
		return nil, errGlob
	}
	return regexp.Compile("^" + b.String() + "$")
}

var auditDenyLine = regexp.MustCompile(`^audit deny "((?:[^"\\]|\\.)+)" [a-z]+,$`)

type auditDenies struct {
	text []byte
	res  []*regexp.Regexp
}

func (a *auditDenies) match(text []byte, path string) bool {
	if !bytes.Equal(text, a.text) {
		var globs []string
		for l := range strings.Lines(string(text)) {
			if m := auditDenyLine.FindStringSubmatch(strings.TrimSpace(l)); m != nil {
				globs = append(globs, m[1])
			}
		}
		slices.Sort(globs)
		a.text, a.res = bytes.Clone(text), nil
		for _, g := range slices.Compact(globs) {
			if re, err := aaRegexp(g); err == nil {
				a.res = append(a.res, re)
			}
		}
	}
	return slices.ContainsFunc(a.res, func(re *regexp.Regexp) bool { return re.MatchString(path) })
}
