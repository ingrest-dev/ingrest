package files

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestListPagesDirectoriesFirst(t *testing.T) {
	s, sites := newTestService(t)
	root := filepath.Join(sites, "big")
	for i := range 5 {
		if err := os.MkdirAll(filepath.Join(root, fmt.Sprintf("d%d", i)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 250 {
		if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("f%03d.txt", i)), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var seen []string
	for off := 0; ; off += 100 {
		l, err := s.List(root, ListOptions{Offset: off, Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		if l.Total != 255 || l.Offset != off || l.Limit != 100 {
			t.Fatalf("page %d: total %d offset %d limit %d", off, l.Total, l.Offset, l.Limit)
		}
		if len(l.Entries) == 0 {
			break
		}
		for _, e := range l.Entries {
			seen = append(seen, e.Name)
		}
	}
	if len(seen) != 255 || seen[0] != "d0" || seen[4] != "d4" || seen[5] != "f000.txt" || seen[254] != "f249.txt" {
		t.Fatalf("order across pages: %d entries, %v … %v", len(seen), seen[:6], seen[len(seen)-1])
	}
	uniq := slices.Clone(seen)
	slices.Sort(uniq)
	if len(slices.Compact(uniq)) != 255 {
		t.Fatal("an entry repeats across pages")
	}
	l, err := s.List(root, ListOptions{Query: "F24", Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if l.Total != 10 || len(l.Entries) != 10 || l.Entries[0].Name != "f240.txt" {
		t.Fatalf("filter covers the whole directory: total %d, %d entries", l.Total, len(l.Entries))
	}
	l, _ = s.List(root, ListOptions{})
	if l.Limit != DefaultPage || len(l.Entries) != DefaultPage {
		t.Fatalf("default page: limit %d, %d entries", l.Limit, len(l.Entries))
	}
}

func TestDirUsageIsComputedOnRequestAndShownInListing(t *testing.T) {
	s, sites := newTestService(t)
	app := filepath.Join(sites, "app")
	if err := os.MkdirAll(filepath.Join(app, "a", "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(p string, n int) {
		if err := os.WriteFile(filepath.Join(app, p), make([]byte, n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("top.bin", 100)
	write("a/mid.bin", 200)
	write("a/b/deep.bin", 300)
	if err := os.Symlink("/etc", filepath.Join(app, "a", "etc")); err != nil {
		t.Fatal(err)
	}
	usage := func() *DirUsage {
		l, err := s.List(sites, ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range l.Entries {
			if e.Name == "app" {
				return e.Usage
			}
		}
		t.Fatal("app not listed")
		return nil
	}
	if u := usage(); u != nil {
		t.Fatalf("size shown before it was asked for: %+v", u)
	}
	got, err := s.Usage(t.Context(), []string{app, filepath.Join(app, "top.bin"), "/proc"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Path != app || got[0].Size != 600 || got[0].Files != 3 || got[0].Partial {
		t.Fatalf("usage %+v", got)
	}
	if u := usage(); u == nil || u.Size != 600 || u.Path != app {
		t.Fatalf("listing after compute: %+v", u)
	}
	write("a/b/more.bin", 50)
	if u := usage(); u.Size != 600 {
		t.Fatalf("cached size changed without a recompute: %+v", u)
	}
	if _, err := s.Usage(t.Context(), []string{app}); err != nil {
		t.Fatal(err)
	}
	if u := usage(); u.Size != 650 || u.Files != 4 {
		t.Fatalf("recompute: %+v", u)
	}
	if _, err := s.Usage(t.Context(), []string{"relative"}); err == nil {
		t.Fatal("relative path accepted")
	}
}
