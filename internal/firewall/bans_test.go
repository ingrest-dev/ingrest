package firewall

import (
	"net/netip"
	"os"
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
