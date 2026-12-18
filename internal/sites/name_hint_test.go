package sites

import (
	"strings"
	"testing"
)

func TestSuggestName(t *testing.T) {
	for in, want := range map[string]string{
		"api.test.lan": "api-test-lan", "My Site": "my-site", "--x__y--": "x-y", "...": "", "ok-name": "ok-name",
		strings.Repeat("a", 39) + ".b.c": strings.Repeat("a", 39),
	} {
		if got := suggestName(in); got != want {
			t.Fatalf("%q: %q, want %q", in, got, want)
		}
	}
	err := ValidName("api.test.lan")
	if err == nil || !strings.Contains(err.Error(), `such as "api-test-lan"`) {
		t.Fatalf("name error %v", err)
	}
	if err := ValidName("..."); err == nil || strings.Contains(err.Error(), "such as") {
		t.Fatalf("no suggestion for %v", err)
	}
}
