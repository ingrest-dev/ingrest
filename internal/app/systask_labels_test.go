package app

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestEverySystemTaskHasALabel(t *testing.T) {
	key := regexp.MustCompile(`systasks\.Task\{Key: "([a-z_.]+)"`)
	var keys []string
	err := filepath.WalkDir("..", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return err
		}
		src, err := os.ReadFile(p)
		for _, m := range key.FindAllSubmatch(src, -1) {
			keys = append(keys, string(m[1]))
		}
		return err
	})
	if err != nil || len(keys) < 20 {
		t.Fatalf("found %d task keys: %v", len(keys), err)
	}
	for _, lang := range []string{"en", "ru"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "web", "src", "locales", lang+".ts"))
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range keys {
			label := regexp.MustCompile(`(?m)^\s+` + regexp.QuoteMeta(strings.ReplaceAll(k, ".", "_")) + `:`)
			if n := len(label.FindAllIndex(raw, -1)); n < 2 {
				t.Errorf("%s: task %s has %d of name and description", lang, k, n)
			}
		}
	}
}
