package files

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/auth"
)

func TestWritesThroughLinksNeedTheRealPath(t *testing.T) {
	s, base := newTestService(t)
	site := filepath.Join(base, "sites", "site1")
	other, second := filepath.Join(base, "other"), filepath.Join(base, "second")
	for _, d := range []string{site, second} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	src := filepath.Join(site, "a.txt")
	if err := os.WriteFile(src, []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	arc := filepath.Join(site, "export.tar")
	packEntries(t, arc, []linkEntry{{name: "x", body: "x"}})
	link := filepath.Join(site, "export")
	point := func(to string) {
		_ = os.Remove(link)
		if err := os.Symlink(to, link); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, base string) func(...string) error {
		return func(ok ...string) error {
			_, err := s.Write(filepath.Join(link, name), "v", base, base == "", true, ok...)
			return err
		}
	}
	confirmed := func(ok []string) string {
		if len(ok) > 0 {
			return ok[0]
		}
		return ""
	}
	for _, c := range []struct {
		name string
		real string
		run  func(ok ...string) error
	}{
		{"extract", "", func(ok ...string) error {
			return s.PrepareExtract(&ExtractParams{Path: arc, Dest: link, Confirmed: confirmed(ok)}, true)
		}},
		{"archive", "b.zip", func(ok ...string) error {
			return s.PrepareArchive(&ArchiveParams{Paths: []string{src}, Dest: filepath.Join(link, "b.zip"), Format: "zip", Confirmed: confirmed(ok)}, true)
		}},
		{"fetch", "f.bin", func(ok ...string) error {
			return s.PrepareFetch(&FetchParams{URL: "https://example.com/f", Path: filepath.Join(link, "f.bin"), Confirmed: confirmed(ok)}, true)
		}},
		{"new file", "n.txt", write("n.txt", "")},
		{"mkdir", "d", func(ok ...string) error { return s.Mkdir(filepath.Join(link, "d"), true, ok...) }},
		{"mkdir parents", "p/q", func(ok ...string) error { return s.MkdirParents(filepath.Join(link, "p", "q"), true, ok...) }},
		{"copy", "c.txt", func(ok ...string) error { return s.Copy(src, filepath.Join(link, "c.txt"), false, true, ok...) }},
		{"move", "a.txt", func(ok ...string) error { return s.Move(src, filepath.Join(link, "a.txt"), false, true, ok...) }},
	} {
		point(other)
		var linked *LinkedError
		want := filepath.Join(resolved(other), c.real)
		if err := c.run(); !errors.As(err, &linked) || linked.Real != want {
			t.Fatalf("%s: %v", c.name, err)
		}
		point(second)
		if err := c.run(want); !errors.As(err, &linked) || linked.Real != filepath.Join(resolved(second), c.real) {
			t.Fatalf("%s after the link moved: %v", c.name, err)
		}
		point(other)
		if err := c.run(want); err != nil {
			t.Fatalf("%s confirmed: %v", c.name, err)
		}
	}

	if err := s.Mkdir(filepath.Join(other, "direct"), true); err != nil {
		t.Fatalf("typed outside sites: %v", err)
	}
	cur, err := s.Read(filepath.Join(link, "n.txt"), true, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := write("n.txt", cur.Hash)(); err != nil {
		t.Fatalf("save of a file that was read: %v", err)
	}

	item := filepath.Join(site, "gone", "t.txt")
	if err := os.MkdirAll(filepath.Dir(item), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(item, []byte("t"), 0o644); err != nil {
		t.Fatal(err)
	}
	ids, err := s.Delete([]string{item}, false, true, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Remove(filepath.Dir(item)), os.Symlink(other, filepath.Dir(item))); err != nil {
		t.Fatal(err)
	}
	var linked *LinkedError
	if _, err := s.Restore(ids[0], true); !errors.As(err, &linked) {
		t.Fatalf("restore: %v", err)
	}
	if _, err := s.Restore(ids[0], true, linked.Real); err != nil {
		t.Fatalf("restore confirmed: %v", err)
	}
}

func TestLinkedSiteFolderNeedsNoConfirmation(t *testing.T) {
	s, base := newTestService(t)
	site, disk := filepath.Join(base, "sites", "big"), filepath.Join(base, "disk")
	if err := errors.Join(os.Mkdir(disk, 0o755), os.Symlink(disk, site), os.Symlink(filepath.Join(base, "other"), filepath.Join(disk, "out"))); err != nil {
		t.Fatal(err)
	}
	if err := s.Mkdir(filepath.Join(site, "a"), true); err != nil {
		t.Fatal(err)
	}
	var linked *LinkedError
	if err := s.Mkdir(filepath.Join(site, "out", "a"), true); !errors.As(err, &linked) {
		t.Fatalf("a link inside the site: %v", err)
	}
}

func TestLinkedSitesDirNeedsNoConfirmation(t *testing.T) {
	s, base := newTestService(t)
	sites, disk := filepath.Join(base, "sites"), filepath.Join(base, "disk")
	if err := errors.Join(os.Remove(sites), os.Mkdir(disk, 0o755), os.Symlink(disk, sites)); err != nil {
		t.Fatal(err)
	}
	if err := s.Mkdir(filepath.Join(sites, "a"), true); err != nil {
		t.Fatal(err)
	}
}

func TestUploadThroughLinkNeedsTheRealPath(t *testing.T) {
	s, base := newTestService(t)
	u := NewUploads(s, nil, nil)
	p := &auth.Principal{Actor: "admin", Source: auth.SourceToken, Scopes: []string{"files:write", auth.ScopeSudo}}
	link := filepath.Join(base, "sites", "site1", "export")
	send := func(extra ...string) (int, string) {
		w := tusRequest(t, u, p, http.MethodPost, UploadPath, "", map[string]string{"Upload-Length": "1", "Upload-Metadata": tusMeta(append([]string{"filename", "x", "dir", link}, extra...)...)})
		var body struct {
			Code   string
			Errors []struct{ Location, Value string }
		}
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		if body.Code == "linked_path" && len(body.Errors) == 1 && body.Errors[0].Location == "query.real_path" {
			return w.Code, body.Errors[0].Value
		}
		return w.Code, ""
	}
	mkFile(t, filepath.Join(base, "sites", "site2", "f"))
	for _, to := range []string{filepath.Join(base, "other"), filepath.Join(base, "sites", "site2")} {
		mkLink(t, to, link)
		code, real := send()
		if code != http.StatusConflict || real != resolved(to) {
			t.Fatalf("%s: %d %q", to, code, real)
		}
		if code, _ := send("real_path", real); code != http.StatusCreated {
			t.Fatalf("%s confirmed: %d", to, code)
		}
	}
	mkLink(t, filepath.Join(base, "sites", "site1", "releases"), link)
	mkFile(t, filepath.Join(base, "sites", "site1", "releases", "f"))
	if code, _ := send(); code != http.StatusCreated {
		t.Fatalf("inside the site: %d", code)
	}
}
