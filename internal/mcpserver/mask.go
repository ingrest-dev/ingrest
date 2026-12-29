package mcpserver

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/ingrest-dev/ingrest/internal/audit"
)

const operators = ";&|<>()"

var (
	configRe    = regexp.MustCompile(`^[+\-\s]*([A-Za-z_][A-Za-z0-9_.-]*)(?:\s*:|\s+=)\s*`)
	assignRe    = regexp.MustCompile(`^[+\-]*([A-Za-z_][A-Za-z0-9_.-]*)=`)
	urlSecretRe = regexp.MustCompile("(?i)\\b([a-z][a-z0-9+.-]*://(?:[^/@\\s:]*:)?)([^/@\\s:;&|<>()$`'\"\\\\]+)@")
)

func maskLines(x string) string {
	lines := strings.Split(x, "\n")
	closed := true
	for i, l := range lines {
		lines[i] = maskLine(l, closed)
		closed = closed && quotesClose(l)
	}
	return urlSecretRe.ReplaceAllStringFunc(strings.Join(lines, "\n"), func(u string) string {
		m := urlSecretRe.FindStringSubmatch(u)
		return m[1] + hidden(m[2]) + "@"
	})
}

func hidden(value string) string {
	if strings.Trim(value, `'"`) == "" {
		return value
	}
	return fmt.Sprintf("***[%d hidden]", utf8.RuneCountInString(value))
}

func maskLine(l string, closed bool) string {
	var out strings.Builder
	i, quoted := 0, 0
	if m := configRe.FindStringSubmatchIndex(l); m != nil && audit.SecretKey(l[m[2]:m[3]]) {
		i = m[1] + valueEnd(l[m[1]:], false, closed)
		out.WriteString(l[:m[1]] + hidden(l[m[1]:i]))
	}
	for start := i == 0; i < len(l); {
		if start {
			if m := assignRe.FindStringSubmatchIndex(l[i:]); m != nil && audit.SecretKey(l[i+m[2]:i+m[3]]) {
				from := i + m[1]
				i = from + valueEnd(l[from:], true, closed && from >= quoted)
				out.WriteString(l[from-m[1]:from] + hidden(l[from:i]))
				start = false
				continue
			}
		}
		c := l[i]
		if quoteAt(c) && i >= quoted {
			if quoted = quoteEnd(l, i); quoted < 0 {
				quoted = len(l)
			}
		}
		start = isBlank(c) || quoteAt(c) || strings.IndexByte(operators+"`", c) >= 0
		out.WriteByte(c)
		i++
		if c == '\\' && i < len(l) {
			out.WriteByte(l[i])
			i++
		}
	}
	return out.String()
}

func isBlank(c byte) bool { return c == ' ' || c == '\t' || c == '\r' }

func quoteAt(c byte) bool { return c == '\'' || c == '"' }

func substitution(s string, i int) bool {
	return s[i] == '`' || strings.HasPrefix(s[i:], "$(")
}

func quoteEnd(s string, open int) int {
	q := s[open]
	escapes := q == '"' || open > 0 && s[open-1] == '$'
	for i := open + 1; i < len(s); i++ {
		switch {
		case s[i] == q:
			return i + 1
		case s[i] == '\\' && escapes:
			i++
		case q == '"' && substitution(s, i):
			return -1
		}
	}
	return -1
}

func quotesClose(l string) bool {
	for i := 0; i < len(l); i++ {
		switch {
		case l[i] == '\\':
			i++
		case substitution(l, i):
			return false
		case quoteAt(l[i]):
			end := quoteEnd(l, i)
			if end < 0 {
				return false
			}
			i = end - 1
		}
	}
	return true
}

func valueEnd(s string, word, closed bool) int {
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\' && closed:
			i++
		case substitution(s, i), strings.IndexByte(operators, c) >= 0, word && isBlank(c):
			return i
		case quoteAt(c):
			end := -1
			if closed {
				end = quoteEnd(s, i)
			}
			if end < 0 {
				word, closed = true, false
				continue
			}
			i = end - 1
		}
	}
	return len(s)
}
