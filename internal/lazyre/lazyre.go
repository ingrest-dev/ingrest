package lazyre

import (
	"regexp"
	"regexp/syntax"
	"sync"
)

func New(expr string) func() *regexp.Regexp {
	if _, err := syntax.Parse(expr, syntax.Perl); err != nil {
		panic("lazyre: " + err.Error())
	}
	return sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(expr) })
}
