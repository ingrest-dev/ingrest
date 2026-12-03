package logs

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

type term struct {
	key string
	op  string
	val string
	num float64
	neg bool
}

type Query struct {
	terms []term
	err   error
}

func ParseQuery(s string) Query {
	var q Query
	for _, tok := range tokenize(s) {
		t := term{}
		if strings.HasPrefix(tok, "-") && len(tok) > 1 {
			t.neg = true
			tok = tok[1:]
		}
		if k, rest, ok := strings.Cut(tok, ":"); ok && k != "" && rest != "" && isKey(k) {
			t.key = strings.ToLower(k)
			t.op = ":"
			for _, op := range []string{">=", "<=", ">", "<", "="} {
				if strings.HasPrefix(rest, op) {
					t.op, rest = op, rest[len(op):]
					break
				}
			}
			t.val = strings.ToLower(rest)
			if t.op != ":" && t.op != "=" {
				n, err := strconv.ParseFloat(rest, 64)
				if rest != "" && (err != nil || math.IsNaN(n) || math.IsInf(n, 0)) {
					if q.err == nil {
						q.err = fmt.Errorf("%s:%s needs a number, got %q", k, t.op, rest)
					}
					continue
				}
				t.num = n
			}
		} else {
			t.val = strings.ToLower(tok)
		}
		if t.val != "" {
			q.terms = append(q.terms, t)
		}
	}
	return q
}

func tokenize(s string) []string {
	var out []string
	var cur strings.Builder
	quoted := false
	for _, r := range s {
		switch {
		case r == '"':
			quoted = !quoted
		case !quoted && (r == ' ' || r == '\t' || r == '\n'):
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
		default:
			cur.WriteRune(r)
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func isKey(k string) bool {
	for _, r := range k {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' {
			return false
		}
	}
	return true
}

func (q Query) Empty() bool { return len(q.terms) == 0 }

func (q Query) Err() error { return q.err }

type foldedLine struct {
	msg, who string
	ready    bool
}

func (f *foldedLine) load(l *LogEntry) {
	if !f.ready {
		f.msg, f.who, f.ready = strings.ToLower(l.Message), strings.ToLower(l.Who), true
	}
}

func (q Query) Match(l *LogEntry) bool {
	var f foldedLine
	for _, t := range q.terms {
		if t.match(l, &f) == t.neg {
			return false
		}
	}
	return true
}

func (t term) match(l *LogEntry, f *foldedLine) bool {
	if t.key == "" {
		f.load(l)
		return strings.Contains(f.msg, t.val) || strings.Contains(f.who, t.val)
	}
	var v string
	var ok bool
	switch t.key {
	case "level":
		return strings.HasPrefix(l.Level, t.val)
	case "source":
		return strings.HasPrefix(l.Source, t.val)
	case "who":
		v, ok = l.Who, true
	case "msg", "message":
		v, ok = l.Message, true
	default:
		v, ok = l.Fields[t.key]
	}
	if !ok {
		return false
	}
	switch t.op {
	case ":":
		return containsFold(v, t.val)
	case "=":
		return strings.EqualFold(v, t.val)
	}
	n, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil {
		return false
	}
	switch t.op {
	case ">=":
		return n >= t.num
	case "<=":
		return n <= t.num
	case ">":
		return n > t.num
	default:
		return n < t.num
	}
}

func containsFold(s, sub string) bool {
	if sub == "" {
		return true
	}
	if len(sub) > len(s) {
		return false
	}
	return strings.Contains(strings.ToLower(s), sub)
}
