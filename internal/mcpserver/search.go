package mcpserver

import (
	"math"
	"regexp"
	"strings"
	"unicode"
)

const (
	searchLimit      = 10
	searchGroupLimit = 6
	searchMaxLimit   = 50
	searchTitleMax   = 80
	maxQuery         = 1000
)

type searchDoc struct {
	name   map[string]bool
	title  map[string]bool
	params map[string]bool
	desc   map[string]bool
	fields map[string]bool
	keys   map[string]bool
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
	seen := map[string]bool{}
	for w := range strings.FieldsFuncSeq(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if stopwords[w] {
			continue
		}
		if s, ok := synonyms[w]; ok {
			w = s
		}
		w = stem(w)
		if !seen[w] {
			seen[w] = true
			out = append(out, w)
		}
	}
	return out
}

var (
	hostRe   = regexp.MustCompile(`(?i)\b[a-z0-9-]+(?:\.[a-z0-9-]+)*\.([a-z]{2,})\b`)
	fileExts = map[string]bool{"txt": true, "json": true, "yml": true, "yaml": true, "conf": true, "php": true, "html": true, "htm": true, "js": true, "css": true, "env": true, "log": true, "md": true, "xml": true, "sh": true, "py": true, "toml": true, "ini": true, "sql": true, "gz": true, "zip": true, "tar": true, "pem": true, "key": true, "crt": true}
)

func queryTokens(query string) []string {
	query = hostRe.ReplaceAllStringFunc(query, func(h string) string {
		if fileExts[strings.ToLower(h[strings.LastIndexByte(h, '.')+1:])] {
			return h
		}
		return " site domain "
	})
	return tokens(query)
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
		keys:   tokenSet(toolKeywords[t.def.Name]),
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

type searchIndex struct {
	docs map[*tool]searchDoc
	idf  map[string]float64
	rare float64
}

func newSearchIndex(tools []*tool) *searchIndex {
	ix := &searchIndex{docs: map[*tool]searchDoc{}, idf: map[string]float64{}}
	df := map[string]int{}
	for _, t := range tools {
		d := newSearchDoc(t)
		ix.docs[t] = d
		seen := map[string]bool{}
		for _, set := range []map[string]bool{d.name, d.title, d.params, d.desc, d.fields, d.keys} {
			for w := range set {
				seen[w] = true
			}
		}
		for w := range seen {
			df[w]++
		}
	}
	n := float64(len(tools))
	ix.rare = math.Log(1 + n)
	for w, c := range df {
		ix.idf[w] = math.Log(1 + n/float64(c))
	}
	return ix
}

func (ix *searchIndex) score(t *tool, query []string, raw string) float64 {
	if raw != "" && t.def.Name == raw {
		return math.MaxFloat64
	}
	d := ix.docs[t]
	score := 0.0
	for _, q := range query {
		best, word := 0, q
		for _, alt := range append([]string{q}, queryExpand[q]...) {
			if b := d.weight(alt, t.domain); b > best {
				best, word = b, alt
			}
		}
		if best > 0 {
			idf, ok := ix.idf[word]
			if !ok {
				idf = ix.rare
			}
			score += float64(best) * idf
		}
	}
	return score
}

func (d searchDoc) weight(q, domain string) int {
	switch {
	case stem(domain) == q || domain == q:
		return 8
	case d.name[q]:
		return 6
	case d.keys[q]:
		return 5
	case d.title[q]:
		return 4
	case len(q) >= 3 && prefixOf(d.name, q):
		return 3
	case d.params[q]:
		return 2
	case d.desc[q], d.fields[q]:
		return 1
	}
	return 0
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
