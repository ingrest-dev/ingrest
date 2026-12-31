package files

import (
	"archive/tar"
	"archive/zip"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

type linkEntry struct{ name, link, body string }

func packEntries(t *testing.T, path string, entries []linkEntry) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if filepath.Ext(path) == ".zip" {
		zw := zip.NewWriter(f)
		for _, e := range entries {
			h := &zip.FileHeader{Name: e.name}
			h.SetMode(0o644)
			body := e.body
			if e.link != "" {
				h.SetMode(fs.ModeSymlink | 0o777)
				body = e.link
			}
			w, err := zw.CreateHeader(h)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write([]byte(body)); err != nil {
				t.Fatal(err)
			}
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		return
	}
	tw := tar.NewWriter(f)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Mode: 0o644, Typeflag: tar.TypeReg, Size: int64(len(e.body))}
		if e.link != "" {
			h = &tar.Header{Name: e.name, Mode: 0o777, Typeflag: tar.TypeSymlink, Linkname: e.link}
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestExtractLinksStayInside(t *testing.T) {
	entries := []linkEntry{
		{name: "current", link: "releases/v2"},
		{name: "releases/v2/index.html", body: "v2"},
		{name: "releases/v2/assets", link: "../../shared"},
		{name: "shared/app.css", body: "css"},
		{name: "lib/a.so", link: "../lib/a.so.1"},
		{name: "lib/a.so.1", body: "so"},
		{name: "later", link: "uploads/today"},
		{name: "here", link: "."},
		{name: "one", link: "here/../note.txt"},
		{name: "two", link: "gap/../../note.txt"},
		{name: "three", link: "late/../note.txt"},
		{name: "late", link: "here"},
		{name: "four", link: "none/../note.txt"},
		{name: "here/five", link: "late/late/../../note.txt"},
	}
	keep := []string{"current", "releases/v2/assets", "lib/a.so", "later", "here", "late"}
	drop := []string{"one", "two", "three", "four", "five"}
	for _, ext := range []string{"tar", "zip"} {
		for _, overwrite := range []bool{false, true} {
			s, base := newTestService(t)
			web := filepath.Join(base, "sites", "site1", "web")
			if err := os.MkdirAll(web, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(base, "sites", "site1", "note.txt"), []byte("n"), 0o644); err != nil {
				t.Fatal(err)
			}
			arc := filepath.Join(base, "sites", "pack."+ext)
			packEntries(t, arc, entries)
			for round := range 2 {
				if err := s.Extract(t.Context(), nopReporter{}, ExtractParams{Path: arc, Dest: web, Overwrite: overwrite}); err != nil {
					t.Fatal(err)
				}
				for _, n := range keep {
					if _, err := os.Lstat(filepath.Join(web, n)); err != nil {
						t.Errorf("%s overwrite=%v round %d: %s lost: %v", ext, overwrite, round, n, err)
					}
				}
				for _, n := range drop {
					if to, err := os.Readlink(filepath.Join(web, n)); err == nil {
						t.Errorf("%s overwrite=%v round %d: %s -> %s stays", ext, overwrite, round, n, to)
					}
				}
			}
		}
	}
}

func TestExtractKeepsItsOwnLinks(t *testing.T) {
	s, base := newTestService(t)
	web := filepath.Join(base, "sites", "web")
	for _, d := range []string{"a", "b"} {
		if err := os.MkdirAll(filepath.Join(web, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	arc := filepath.Join(base, "sites", "pack.tar")
	packEntries(t, arc, []linkEntry{
		{name: "dir", link: "a"},
		{name: "dir/x", link: "gap/../../../note.txt"},
		{name: "dir/y", link: "gap/../note.txt"},
		{name: "dir", link: "b"},
	})
	if err := s.Extract(t.Context(), nopReporter{}, ExtractParams{Path: arc, Dest: web, Overwrite: true}); err != nil {
		t.Fatal(err)
	}
	if to, _ := os.Readlink(filepath.Join(web, "dir")); to != "a" {
		t.Fatalf("dir -> %s", to)
	}
	for _, n := range []string{"a/x", "a/y"} {
		if _, err := os.Lstat(filepath.Join(web, n)); err == nil {
			t.Errorf("%s stays", n)
		}
	}
}
