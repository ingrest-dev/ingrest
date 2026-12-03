package app

import (
	"slices"
	"testing"
)

func TestPanelSourcesCanonical(t *testing.T) {
	got, err := panelSources([]string{"::ffff:10.0.0.0/104", "203.0.113.7/32", "203.0.113.7", "2001:db8::1/64"})
	want := []string{"10.0.0.0/8", "203.0.113.7", "2001:db8::/64"}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("got %v %v", got, err)
	}
	if got, err := panelSources([]string{"fe80::1%eth0"}); err != nil || !slices.Equal(got, []string{"fe80::1"}) {
		t.Fatalf("zoned entry: %v %v", got, err)
	}
	if _, err := panelSources([]string{"192.0.2.0/24", "nope"}); err == nil {
		t.Fatal("a broken entry is dropped silently")
	}
}
