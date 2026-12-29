package mcpserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/ingrest-dev/ingrest/internal/audit"
)

const (
	operators = ";&|<>()"
	inert     = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789 \t_./:=,+%@~|-"
)

var (
	configRe     = regexp.MustCompile(`^[+\-\s]*([A-Za-z_][A-Za-z0-9_.-]*)(?:\s*(:)|\s+=)\s*`)
	assignRe     = regexp.MustCompile(`^[+\-]*([A-Za-z_][A-Za-z0-9_.-]*)=`)
	envRe        = regexp.MustCompile(`^[ \t]*(?:export[ \t]+)?([A-Za-z_][A-Za-z0-9_.-]*)[ \t]*[=:][ \t]*(.*)$`)
	pemOpenRe    = regexp.MustCompile(`^['"]-----BEGIN [A-Z0-9 ]+-----\r?$`)
	pemRe        = regexp.MustCompile(`^(?:[A-Za-z0-9+/]+={0,2}|-----END [A-Z0-9 ]+-----['"]?)\r?$`)
	jsonStringRe = regexp.MustCompile(`"(?:[^"\\]|\\.)*(?:"|$)`)
	urlSecretRe  = regexp.MustCompile("(?i)\\b([a-z][a-z0-9+.-]*://(?:[^/@\\s:]*:)?)([^/@\\s:;&|<>()$`'\"\\\\]+)@")
)

var approvalText = map[string]func(string) string{
	"sql": func(x string) string { return maskURLs(audit.HideSQLSecrets(x, hidden)) },
	"env": maskEnv,
}

func maskLines(x string) string {
	lines := strings.Split(x, "\n")
	closed, joined := true, false
	for i, l := range lines {
		lines[i] = maskLine(l, closed, joined)
		closed = closed && quotesClose(l, joined)
		joined = strings.HasSuffix(l, `\`)
	}
	return maskURLs(strings.Join(lines, "\n"))
}

func maskURLs(x string) string {
	return urlSecretRe.ReplaceAllStringFunc(x, func(u string) string {
		m := urlSecretRe.FindStringSubmatch(u)
		return m[1] + hidden(m[2]) + "@"
	})
}

func maskEnv(x string) string {
	lines := strings.Split(x, "\n")
	open := false
	for i, l := range lines {
		if open && pemRe.MatchString(l) {
			lines[i] = hidden(l)
			open = !strings.HasPrefix(l, "-----END")
			continue
		}
		open = false
		m := envRe.FindStringSubmatchIndex(l)
		if m == nil {
			continue
		}
		value := l[m[4]:]
		if !audit.SecretKey(l[m[2]:m[3]]) {
			lines[i] = l[:m[4]] + maskLine(value, true, false)
			continue
		}
		lines[i] = l[:m[4]] + hidden(value)
		open = pemOpenRe.MatchString(value)
	}
	return maskURLs(strings.Join(lines, "\n"))
}

func maskPreview(x string) string {
	if !strings.HasPrefix(x, "{") && !strings.HasPrefix(x, "[") {
		return maskLines(x)
	}
	return jsonStringRe.ReplaceAllStringFunc(x, func(q string) string {
		var s string
		if json.Unmarshal([]byte(q), &s) != nil {
			return maskLines(q)
		}
		masked := maskLines(s)
		if masked == s {
			return q
		}
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		if enc.Encode(masked) != nil {
			return q
		}
		return strings.TrimSuffix(b.String(), "\n")
	})
}

func hidden(value string) string {
	if strings.Trim(value, `'"`) == "" {
		return value
	}
	return fmt.Sprintf("***[%d hidden]", utf8.RuneCountInString(value))
}

func maskLine(l string, closed, joined bool) string {
	var out strings.Builder
	i, quoted := 0, 0
	if m := configRe.FindStringSubmatchIndex(l); m != nil && audit.SecretKey(l[m[2]:m[3]]) {
		colon := m[4] >= 0
		if !colon || !strings.HasPrefix(l[m[5]:], ":") {
			i = m[1] + valueEnd(l[m[1]:], !colon || !closed || joined, closed)
			out.WriteString(l[:m[1]] + hidden(l[m[1]:i]))
		}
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
			if quoted = quoteEnd(l, i, false); quoted < 0 {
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
	if s[i] == '`' || strings.HasPrefix(s[i:], "$(") {
		return true
	}
	rest, ok := strings.CutPrefix(s[i:], "${")
	return ok && (rest == "" || isBlank(rest[0]) || rest[0] == '|')
}

func inertEnd(s string, open int) int {
	from, closing := open+1, s[open]
	if closing == '$' {
		from, closing = open+2, ')'
		if s[open+1] == '{' {
			closing = '}'
		}
	}
	end := strings.IndexByte(s[from:], closing)
	if end < 0 || strings.Trim(s[from:from+end], inert) != "" {
		return -1
	}
	return from + end + 1
}

func quoteEnd(s string, open int, skip bool) int {
	q := s[open]
	if q == '\'' {
		end := strings.IndexByte(s[open+1:], q)
		if end < 0 || open > 0 && s[open-1] == '$' && strings.Contains(s[open+1:open+1+end], `\`) {
			return -1
		}
		return open + 1 + end + 1
	}
	for i := open + 1; i < len(s); i++ {
		switch {
		case s[i] == q:
			return i + 1
		case s[i] == '\\':
			i++
		case skip && strings.HasPrefix(s[i:], "${"), substitution(s, i):
			end := -1
			if skip {
				end = inertEnd(s, i)
			}
			if end < 0 {
				return -1
			}
			i = end - 1
		}
	}
	return -1
}

func quotesClose(l string, joined bool) bool {
	for i := 0; i < len(l); i++ {
		end := i + 1
		switch c := l[i]; {
		case c == '\\':
			end++
		case strings.HasPrefix(l[i:], "${"), substitution(l, i):
			end = inertEnd(l, i)
		case quoteAt(c):
			end = quoteEnd(l, i, true)
		case strings.HasPrefix(l[i:], "$["), strings.HasPrefix(l[i:], "[["), strings.HasPrefix(l[i:], "(("):
			return false
		case c == '(' && i > 0 && strings.IndexByte("?*+@!", l[i-1]) >= 0:
			return false
		case c == '#' && (i == 0 && !joined || i > 0 && (isBlank(l[i-1]) || strings.IndexByte(operators, l[i-1]) >= 0)):
			return true
		}
		if end < 0 {
			return false
		}
		i = end - 1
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
				end = quoteEnd(s, i, false)
			}
			if end < 0 {
				closed = false
				continue
			}
			i = end - 1
		}
	}
	return len(s)
}
