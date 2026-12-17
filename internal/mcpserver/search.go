package mcpserver

import (
	"slices"
	"strings"
	"unicode"
)

const (
	searchLimit      = 10
	searchGroupLimit = 6
	searchGroupsMax  = 5
	searchMaxLimit   = 50
	searchTitleMax   = 80
)

type searchDoc struct {
	name   map[string]bool
	title  map[string]bool
	params map[string]bool
	desc   map[string]bool
	fields map[string]bool
}

var stopwords = map[string]bool{"a": true, "an": true, "the": true, "of": true, "for": true, "to": true, "in": true, "on": true, "and": true, "or": true, "with": true, "by": true, "is": true}

var synonyms = map[string]string{
	"remove": "delete", "drop": "delete", "destroy": "delete", "rm": "delete",
	"add": "create", "new": "create", "make": "create",
	"show": "get", "read": "get", "view": "get", "fetch": "get",
	"restart": "control", "stop": "control", "start": "control", "kill": "control",
	"change": "update", "edit": "update", "modify": "update",
	"ls": "list", "all": "list",
	"db": "postgres", "database": "postgres", "pg": "postgres", "sql": "postgres",
	"cert": "certs", "certificate": "certs", "certificates": "certs",
}

func stem(w string) string {
	switch {
	case len(w) > 4 && strings.HasSuffix(w, "ies"):
		return w[:len(w)-3] + "y"
	case len(w) > 4 && strings.HasSuffix(w, "sses"):
		return w[:len(w)-2]
	case len(w) > 3 && strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss"):
		return w[:len(w)-1]
	}
	return w
}

func tokens(text string) []string {
	var out []string
	for w := range strings.FieldsFuncSeq(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if stopwords[w] {
			continue
		}
		if s, ok := synonyms[w]; ok {
			w = s
		}
		w = stem(w)
		if !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	return out
}

func tokenSet(text string) map[string]bool {
	m := map[string]bool{}
	for _, w := range tokens(text) {
		m[w] = true
	}
	return m
}

func newSearchDoc(t *tool) searchDoc {
	var params []string
	for k := range t.props {
		params = append(params, k)
	}
	return searchDoc{
		name:   tokenSet(t.def.Name + " " + t.domain),
		title:  tokenSet(t.op.Summary),
		params: tokenSet(strings.Join(params, " ")),
		desc:   tokenSet(t.op.Description),
		fields: tokenSet(strings.Join(nestedFields(t.schema), " ")),
	}
}

func nestedFields(schema map[string]any) []string {
	defs, _ := schema["$defs"].(map[string]any)
	var out []string
	for _, d := range defs {
		props, _ := d.(map[string]any)["properties"].(map[string]any)
		for k := range props {
			out = append(out, k)
		}
	}
	return out
}

func (d searchDoc) score(name, domain string, query []string, raw string) (int, int) {
	if raw != "" && name == raw {
		return len(query) + 1, 1000
	}
	hits, score := 0, 0
	for _, q := range query {
		best := 0
		switch {
		case stem(domain) == q || domain == q:
			best = 8
		case d.name[q]:
			best = 6
		case d.title[q]:
			best = 4
		case len(q) >= 3 && prefixOf(d.name, q):
			best = 3
		case d.params[q]:
			best = 2
		case d.desc[q], d.fields[q]:
			best = 1
		}
		if best > 0 {
			hits++
			score += best
		}
	}
	return hits, score
}

func prefixOf(set map[string]bool, q string) bool {
	for w := range set {
		if strings.HasPrefix(w, q) {
			return true
		}
	}
	return false
}

func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
