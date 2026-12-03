package firewall

import (
	"strings"
	"testing"
)

func TestListNameCountsLetters(t *testing.T) {
	name := strings.Repeat("ш", 64)
	cfg := func(n string) Config {
		return Config{Policy: "accept", Lists: []IPList{{Name: n, URL: "https://example.com/bad", Use: "block"}}}
	}
	c := cfg(" " + name + " ")
	if err := normalize(&c); err != nil || c.Lists[0].Name != name {
		t.Fatalf("64 letters: %+v %v", c.Lists, err)
	}
	if err := normalize(&c); err != nil || c.Lists[0].Name != name {
		t.Fatalf("saved again: %+v %v", c.Lists, err)
	}
	bad := cfg(name + "ш")
	if err := normalize(&bad); err == nil {
		t.Fatal("65 letters accepted")
	}
}
