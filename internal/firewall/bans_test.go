package firewall

import (
	"net/netip"
	"os"
	"slices"
	"testing"
)

func TestExceptionListsAreParsedOnce(t *testing.T) {
	s := newService(t, &fakeNFT{})
	s.env.ListsDir = t.TempDir()
	drop := IPList{ID: blockListID, Name: "drop", URL: "https://example.com/drop"}
	office := IPList{ID: sourceListID, Name: "office", URL: "https://example.com/office", Use: listSource}
	cfg := Config{Lists: []IPList{drop, office}, Exceptions: []string{listPrefix + office.ID}}
	write := func(l IPList, text string) {
		t.Helper()
		if _, err := writeList(s.listPath(l.ID), []netip.Prefix{netip.MustParsePrefix(text)}); err != nil {
			t.Fatal(err)
		}
	}
	write(drop, "203.0.113.0/24")
	write(office, "198.51.100.0/24")
	first := s.exceptionLists(t.Context(), cfg)
	if len(first) != 1 || len(first[office.ID]) != 1 {
		t.Fatalf("lists %v, want only the one of the exception", first)
	}
	if again := s.exceptionLists(t.Context(), cfg); &again[office.ID][0] != &first[office.ID][0] {
		t.Fatal("an unchanged list was parsed again")
	}
	write(office, "198.51.101.0/24")
	if got := s.exceptionLists(t.Context(), cfg)[office.ID]; len(got) != 1 || got[0].String() != "198.51.101.0/24" {
		t.Fatalf("changed list: %v", got)
	}
	if err := os.Remove(s.listPath(office.ID)); err != nil {
		t.Fatal(err)
	}
	if got := s.exceptionLists(t.Context(), cfg); len(got) != 0 {
		t.Fatalf("removed list: %v", got)
	}
	cfg.Exceptions = nil
	if got := s.exceptionLists(t.Context(), cfg); len(got) != 0 || len(s.parsed) != 0 {
		t.Fatalf("unused list kept: %v %v", got, s.parsed)
	}
}

func TestOverlapping(t *testing.T) {
	var used []netip.Prefix
	for _, p := range []string{"198.51.100.0/24", "203.0.113.7/32", "203.0.113.64/26", "2001:db8::/48", "2001:db8:1:1::5/128"} {
		used = append(used, netip.MustParsePrefix(p))
	}
	slices.SortFunc(used, netip.Prefix.Compare)
	for _, c := range []string{
		"198.51.100.0/32", "198.51.100.255/32", "198.51.101.0/32", "198.51.99.255/32", "198.51.0.0/16", "203.0.113.0/24", "203.0.113.7/32", "203.0.113.8/32",
		"203.0.113.127/32", "203.0.113.128/32", "0.0.0.0/8", "255.255.255.255/32", "2001:db8:0:ffff::/64", "2001:db8:1::/64", "2001:db8:1:1::/64", "::/64", "ffff::/64",
	} {
		p := netip.MustParsePrefix(c)
		_, got := overlapping(used, p)
		if want := slices.ContainsFunc(used, p.Overlaps); got != want {
			t.Errorf("%s: %v, want %v", c, got, want)
		}
	}
}
