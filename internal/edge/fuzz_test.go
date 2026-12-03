package edge

import (
	"regexp"
	"testing"
)

func hiddenMatch(t *testing.T, patterns []string, uri string) bool {
	t.Helper()
	for _, re := range newHiddenSet(false, patterns).regexes() {
		r, err := regexp.Compile(re)
		if err != nil {
			t.Fatalf("patterns %q compile to a bad regex %q: %v", patterns, re, err)
		}
		if r.MatchString(uri) {
			return true
		}
	}
	return false
}

func FuzzHiddenMerge(f *testing.F) {
	for _, s := range [][4]string{
		{".env", ".env.local", "env*", "/app/.env.local"},
		{"/private/", "/private*", "private", "/private"},
		{"*.sql", "*.sql.gz", "dump.sql", "/a/dump.sql.gz"},
		{"node_modules/", "node*", "*modules/", "/x/node_modules/y"},
		{"/a/b", "/a/", "a/b/", "/a/b/c"},
		{"backup.tar", "backup*", "*.tar", "/BACKUP.TAR"},
	} {
		f.Add(s[0], s[1], s[2], s[3])
	}
	f.Fuzz(func(t *testing.T, a, b, c, uri string) {
		all := []string{a, b, c}
		any := false
		for _, p := range all {
			if hiddenMatch(t, []string{p}, uri) {
				any = true
			}
		}
		if merged := hiddenMatch(t, all, uri); merged != any {
			t.Fatalf("patterns %q on %q: together %v, one by one %v\n%q", all, uri, merged, any, newHiddenSet(false, all).regexes())
		}
	})
}
