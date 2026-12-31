package audit

import (
	"regexp"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	maxSQL     = 512
	maxCommand = 1024
)

var (
	secretKeyRe  = regexp.MustCompile(`(?i)pass|pwd|secret|token|private|credential|api_?key|access_?key|authorization|bearer|cookie|session|jwt|signature|hmac|dsn`)
	urlUserRe    = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://[^/@\s:]*):[^/@\s]*@`)
	urlTokenRe   = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://)[^/@\s:]+@`)
	inlineRe     = regexp.MustCompile(`([A-Za-z_][\w.-]*)(\s*=\s*|:\s*)('[^']*'|"[^"]*"|\S+)`)
	flagValueRe  = regexp.MustCompile(`(--?[A-Za-z][\w-]*)(\s+)('[^']*'|"[^"]*"|\S+)`)
	schemeRe     = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[\w.~+/=-]+`)
	sqlPasswdRe  = regexp.MustCompile(`(?i)\b(password)\s+('[^']*'|"[^"]*")`)
	sqlSecretRe  = regexp.MustCompile(`([A-Za-z_][\w$]*)"?(?:\s*(?::=|=>|=)\s*|\s+)[eE]?$`)
	pairSecretRe = regexp.MustCompile(`([A-Za-z_][\w.-]*)"?(\s*(?::=|=>|=)\s*|\s+)([eE]?(?:''[^\s'"\\;,()|$&<>*]+''|'[^\s'"\\;,()|$&<>*]+'))`)
	connPair     = `(?:host|hostaddr|port|dbname|user|password|passfile|options|application_name|fallback_application_name|connect_timeout|client_encoding|service|target_session_attrs|keepalives\w*|tcp_user_timeout|channel_binding|require_auth|gss\w*|krbsrvname|ssl\w*)\s*=\s*(?:''[^'\\]*''|'[^'\\]*'|[^\s'"\\()*]+)`
	connText     = `\s*` + connPair + `(?:\s+` + connPair + `)+\s*`
	connRe       = regexp.MustCompile(`^` + connText + `$`)
	connInnerRe  = regexp.MustCompile(`'` + connText + `'`)
	connSecretRe = regexp.MustCompile(`(password|sslpassword)(\s*=\s*)(''[^']*''|'[^']*'|\S+)`)
	urlRe        = regexp.MustCompile(`^\s*[A-Za-z][A-Za-z0-9+.-]*://[^\s'"\\()*]+\s*$`)
	urlParamRe   = regexp.MustCompile(`([?&][\w.-]+)(=)([^&#\s]+)`)
	secretFlagRe = regexp.MustCompile(`^--?[A-Za-z][\w-]*$`)
)

func SecretKey(name string) bool { return secretKeyRe.MatchString(name) }

func MaskURL(s string) string {
	return urlTokenRe.ReplaceAllString(urlUserRe.ReplaceAllString(s, "$1:***@"), "$1***@")
}

func cut(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return strings.ToValidUTF8(s[:limit], "") + "…"
}

func SQL(s string) string { return cut(strings.Join(strings.Fields(MaskSQL(s)), " "), maxSQL) }

func SQLHash(s string) string { return textx.SHA256Hex([]byte(s)) }

func identByte(c byte) bool {
	return c == '_' || c == '$' || c >= 0x80 || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func dollarTag(s string, at int) string {
	if at > 0 && identByte(s[at-1]) {
		return ""
	}
	for i := at + 1; i < len(s); i++ {
		c := s[i]
		if c == '$' {
			return s[at : i+1]
		}
		if !identByte(c) || i == at+1 && c >= '0' && c <= '9' {
			return ""
		}
	}
	return ""
}

func stringEnd(s string, at int, backslash bool) int {
	for i := at + 1; i < len(s); i++ {
		switch {
		case backslash && s[i] == '\\':
			i++
		case s[i] == '\'':
			if i+1 < len(s) && s[i+1] == '\'' {
				i++
				continue
			}
			return i + 1
		}
	}
	return len(s)
}

func commentEnd(s string, at int) int {
	depth := 0
	for i := at; i+1 < len(s); i++ {
		switch s[i : i+2] {
		case "/*":
			depth++
			i++
		case "*/":
			depth--
			i++
			if depth == 0 {
				return i + 1
			}
		}
	}
	return len(s)
}

func escapeString(s string, at int) bool {
	return at > 0 && (s[at-1] == 'e' || s[at-1] == 'E') && (at == 1 || !identByte(s[at-2]))
}

func sqlToken(s string, at int) (kind byte, end int) {
	c := s[at]
	switch {
	case c == '\'':
		return c, stringEnd(s, at, escapeString(s, at))
	case c == '"':
		for i := at + 1; i < len(s); i++ {
			if s[i] != '"' {
				continue
			}
			if i+1 == len(s) || s[i+1] != '"' {
				return c, i + 1
			}
			i++
		}
		return c, -1
	case c == '$' && dollarTag(s, at) != "":
		tag := dollarTag(s, at)
		end := strings.Index(s[at+len(tag):], tag)
		if end < 0 {
			return c, -1
		}
		return c, at + len(tag) + end + len(tag)
	case strings.HasPrefix(s[at:], "--"):
		if end := strings.IndexAny(s[at:], "\r\n"); end >= 0 {
			return c, at + end
		}
		return c, len(s)
	case strings.HasPrefix(s[at:], "/*"):
		return c, commentEnd(s, at)
	}
	return 0, at + 1
}

func MaskSQL(s string) string {
	var b strings.Builder
	b.Grow(min(len(s), 4096))
	for i := 0; i < len(s); {
		kind, end := sqlToken(s, i)
		switch {
		case kind == '\'':
			b.WriteString("'***'")
		case kind == '"' && end < 0:
			b.WriteString(`"***"`)
		case kind == '$':
			b.WriteString("$$***$$")
		case kind == '/':
			b.WriteByte(' ')
		case kind != '-':
			b.WriteString(s[i:end])
		}
		if end < 0 {
			break
		}
		i = end
	}
	return b.String()
}

func HideSQLSecrets(s string, hide func(string) string) string {
	var b strings.Builder
	var code []byte
	for i := 0; i < len(s); {
		kind, end := sqlToken(s, i)
		if end < 0 {
			end = len(s)
		}
		part := s[i:end]
		switch kind {
		case '\'', '$':
			if m := sqlSecretRe.FindSubmatch(code); m != nil && SecretKey(string(m[1])) {
				part = hide(part)
			} else {
				part = hideInLiteral(part, hide)
			}
			code = code[:0]
		case '-', '/':
			code = append(code, ' ')
		default:
			code = append(code, part...)
		}
		b.WriteString(part)
		i = end
	}
	return b.String()
}

func hideInLiteral(s string, hide func(string) string) string {
	open, end := 1, len(s)
	if s[0] == '$' {
		open = len(dollarTag(s, 0))
	}
	if tail := s[:open]; len(s) >= 2*open && strings.HasSuffix(s, tail) {
		end -= open
	}
	body := s[open:end]
	switch {
	case connRe.MatchString(body):
		body = hideValues(connSecretRe, body, hide)
	case urlRe.MatchString(body):
		body = hideValues(urlParamRe, body, hide)
	default:
		body = connInnerRe.ReplaceAllStringFunc(body, func(m string) string {
			return "'" + hideValues(connSecretRe, m[1:len(m)-1], hide) + "'"
		})
		body = hideValues(pairSecretRe, body, hide)
	}
	return s[:open] + body + s[end:]
}

func hideValues(re *regexp.Regexp, s string, hide func(string) string) string {
	return re.ReplaceAllStringFunc(s, func(m string) string {
		p := re.FindStringSubmatch(m)
		if !SecretKey(p[1]) {
			return m
		}
		return m[:len(m)-len(p[3])] + hide(p[3])
	})
}

func maskArg(s string) string {
	s = schemeRe.ReplaceAllString(s, "$1 ***")
	s = sqlPasswdRe.ReplaceAllString(s, "$1 ***")
	s = flagValueRe.ReplaceAllStringFunc(s, func(m string) string {
		p := flagValueRe.FindStringSubmatch(m)
		if SecretKey(p[1]) {
			return p[1] + p[2] + "***"
		}
		return m
	})
	s = inlineRe.ReplaceAllStringFunc(s, func(m string) string {
		p := inlineRe.FindStringSubmatch(m)
		if SecretKey(p[1]) {
			return p[1] + p[2] + "***"
		}
		return m
	})
	return MaskURL(s)
}

func Command(argv []string) string {
	out := make([]string, len(argv))
	secret := false
	for i, a := range argv {
		if secret {
			out[i] = "***"
			secret = false
			continue
		}
		secret = secretFlagRe.MatchString(a) && SecretKey(a)
		out[i] = maskArg(a)
	}
	return cut(strings.Join(out, " "), maxCommand)
}

var (
	jsonSecretRe = regexp.MustCompile(`"([\w.-]+)"(\s*:\s*)"(?:[^"\\]|\\.)*"`)
	tokenRe      = regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|glpat-[A-Za-z0-9_-]{20,}|sk-[A-Za-z0-9_-]{20,}|xox[abprs]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16}|igt_[A-Za-z0-9_-]{16,}|whsec_[A-Za-z0-9_-]{16,}|eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,})`)
)

func MaskText(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		l = jsonSecretRe.ReplaceAllStringFunc(l, func(m string) string {
			p := jsonSecretRe.FindStringSubmatch(m)
			if SecretKey(p[1]) {
				return `"` + p[1] + `"` + p[2] + `"***"`
			}
			return m
		})
		lines[i] = tokenRe.ReplaceAllString(maskArg(l), "***")
	}
	return strings.Join(lines, "\n")
}
