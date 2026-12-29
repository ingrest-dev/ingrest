package files

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

type nopRep struct{ lines []string }

func (r *nopRep) Logf(format string, _ ...any) { r.lines = append(r.lines, format) }
func (r *nopRep) Progress(int)                 {}

func newTestService(t *testing.T) (*Service, string) {
	t.Helper()
	base := t.TempDir()
	p := Paths{
		Data:   filepath.Join(base, "data"),
		Config: filepath.Join(base, "etc"),
		Edge:   filepath.Join(base, "edge"),
		Run:    filepath.Join(base, "run"),
		Conf:   filepath.Join(base, "edge", "conf"),
		Logs:   filepath.Join(base, "edge", "logs"),
		Sites:  filepath.Join(base, "sites"),
		Stacks: filepath.Join(base, "stacks"),
	}
	for _, d := range []string{p.Data, p.Config, p.Conf, p.Sites, p.Stacks, filepath.Join(base, "other")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(p.Config, "config.yaml"), []byte("secret: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.Conf, "angie.conf"), []byte("events {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return NewService(p), base
}

func TestPolicy(t *testing.T) {
	s, base := newTestService(t)
	cases := map[string]Zone{
		filepath.Join(base, "sites", "a"):          ZoneFree,
		filepath.Join(base, "sites"):               ZoneFree,
		filepath.Join(base, "etc", "config.yaml"):  ZoneProtected,
		filepath.Join(base, "edge", "conf", "x"):   ZoneReadOnly,
		filepath.Join(base, "edge", "logs", "x"):   ZoneReadOnly,
		filepath.Join(base, "edge", "certs", "x"):  ZoneProtected,
		filepath.Join(base, "data", "ingrest.db"):  ZoneProtected,
		filepath.Join(base, "other", "file"):       ZoneSudo,
		"/var/log/syslog":                          ZoneReadOnly,
		filepath.Join(base, "sitesX", "something"): ZoneSudo,
	}
	for p, want := range cases {
		if got := s.Zone(p); got != want {
			t.Errorf("zone(%s) = %s, want %s", p, got, want)
		}
	}
	if _, err := s.Read(filepath.Join(base, "etc", "config.yaml"), true, false); !errors.Is(err, ErrProtected) {
		t.Fatalf("read protected: %v", err)
	}
	if _, err := s.Read(filepath.Join(base, "edge", "conf", "angie.conf"), false, false); err != nil {
		t.Fatalf("read angie conf: %v", err)
	}
	if _, err := s.Write(filepath.Join(base, "edge", "conf", "angie.conf"), "x", "", false, true); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("write angie conf: %v", err)
	}
	if _, err := s.Write(filepath.Join(base, "other", "f.txt"), "x", "", true, false); !errors.Is(err, ErrSudo) {
		t.Fatalf("write outside without sudo: %v", err)
	}
	if err := os.Symlink(filepath.Join(base, "etc"), filepath.Join(base, "sites", "escape")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read(filepath.Join(base, "sites", "escape", "config.yaml"), true, false); !errors.Is(err, ErrProtected) {
		t.Fatalf("read through symlink: %v", err)
	}
	if err := s.Mkdir("/", true); err == nil {
		t.Fatal("mkdir / accepted")
	}
	if _, err := s.Delete([]string{filepath.Join(base, "sites")}, true, true, "t"); err == nil {
		t.Fatal("deleting the sites root accepted")
	}
}

func TestReadWriteMoveCopy(t *testing.T) {
	s, base := newTestService(t)
	sites := filepath.Join(base, "sites")
	f := filepath.Join(sites, "a", "index.html")
	if err := s.Mkdir(filepath.Join(sites, "a"), false); err != nil {
		t.Fatal(err)
	}
	if err := s.Mkdir(filepath.Join(sites, "a"), false); !errors.Is(err, ErrExists) {
		t.Fatalf("mkdir twice: %v", err)
	}
	c, err := s.Write(f, "<h1>hi</h1>\n", "", true, false)
	if err != nil {
		t.Fatal(err)
	}
	if c.Hash == "" || c.Content != "<h1>hi</h1>\n" {
		t.Fatalf("content %+v", c)
	}
	if err := os.Chmod(f, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write(f, "v2", "deadbeef", false, false); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale base: %v", err)
	}
	c2, err := s.Write(f, "v2", c.Hash, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if c2.Mode != "-rw-r-----" {
		t.Fatalf("mode not kept: %s", c2.Mode)
	}
	if err := s.Copy(filepath.Join(sites, "a"), filepath.Join(sites, "b"), false, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Copy(filepath.Join(sites, "a"), filepath.Join(sites, "a", "inner"), false, false); err == nil {
		t.Fatal("copy into itself accepted")
	}
	if err := s.Move(filepath.Join(sites, "b", "index.html"), filepath.Join(sites, "b", "main.html"), false, false); err != nil {
		t.Fatal(err)
	}
	l, err := s.List(filepath.Join(sites, "b"), ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Entries) != 1 || l.Entries[0].Name != "main.html" || l.Entries[0].Perm != "0640" || l.Zone != ZoneFree {
		t.Fatalf("listing %+v", l)
	}
	if err := s.Chmod([]string{filepath.Join(sites, "b")}, "0750", "", true, false); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(filepath.Join(sites, "b", "main.html")); st.Mode().Perm() != 0o750 {
		t.Fatalf("chmod recursive: %v", st.Mode())
	}
	bin := filepath.Join(sites, "bin.dat")
	if err := os.WriteFile(bin, []byte{0, 1, 2, 3}, 0o644); err != nil {
		t.Fatal(err)
	}
	if c, _ := s.Read(bin, false, false); !c.Binary {
		t.Fatal("binary not detected")
	}
	found, _, err := s.Search(context.Background(), sites, "MAIN", 10)
	if err != nil || len(found) != 1 || found[0].Path != filepath.Join(sites, "b", "main.html") {
		t.Fatalf("search %v %+v", err, found)
	}
}

func TestOverwriteKeepsTheSource(t *testing.T) {
	s, base := newTestService(t)
	parent := filepath.Join(base, "sites", "app")
	src := filepath.Join(parent, "public", "index.html")
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	sites := filepath.Join(base, "sites")
	link := filepath.Join(sites, "link")
	if err := os.Symlink(filepath.Dir(src), link); err != nil {
		t.Fatal(err)
	}
	stack := filepath.Join(base, "stacks", "web.yaml")
	if err := os.WriteFile(stack, []byte("services: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	steps := []struct {
		name string
		op   func() error
	}{
		{"copy onto the parent", func() error { return s.Copy(src, parent, true, false) }},
		{"move onto the parent", func() error { return s.Move(src, parent, true, false) }},
		{"copy onto the grandparent dir", func() error { return s.Copy(filepath.Dir(src), parent, true, false) }},
		{"move onto the grandparent dir", func() error { return s.Move(filepath.Dir(src), parent, true, false) }},
		{"copy a link onto its target dir", func() error { return s.Copy(link, parent, true, false) }},
		{"move a link onto its target dir", func() error { return s.Move(link, parent, true, false) }},
		{"copy onto the sites root", func() error { return s.Copy(stack, sites, true, false) }},
		{"move onto the sites root", func() error { return s.Move(stack, sites, true, false) }},
		{"copy onto a dir holding panel data", func() error { return s.Copy(stack, base, true, false) }},
	}
	for _, st := range steps {
		if err := st.op(); err == nil {
			t.Fatalf("%s accepted", st.name)
		}
		if b, err := os.ReadFile(src); err != nil || string(b) != "keep" {
			t.Fatalf("%s: source lost: %v %q", st.name, err, b)
		}
		if _, err := os.Stat(filepath.Join(base, "data")); err != nil {
			t.Fatalf("%s: panel data lost: %v", st.name, err)
		}
	}
	other := filepath.Join(base, "sites", "other.html")
	if err := s.Copy(src, other, false, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Copy(src, other, true, false); err != nil {
		t.Fatalf("plain overwrite: %v", err)
	}
	if err := s.Move(other, filepath.Join(base, "sites", "moved.html"), true, false); err != nil {
		t.Fatalf("plain move: %v", err)
	}
	if b, err := os.ReadFile(src); err != nil || string(b) != "keep" {
		t.Fatalf("source changed: %v %q", err, b)
	}
}

func TestTrash(t *testing.T) {
	s, base := newTestService(t)
	dir := filepath.Join(base, "sites", "app")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "x.txt"), []byte("12345"), 0o644); err != nil {
		t.Fatal(err)
	}
	ids, err := s.Delete([]string{dir}, false, false, "admin")
	if err != nil || len(ids) != 1 {
		t.Fatal(ids, err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("not moved")
	}
	items, err := s.Trash()
	if err != nil || len(items) != 1 || items[0].Size != 5 || items[0].Path != dir || items[0].Type != "dir" {
		t.Fatalf("%v %+v", err, items)
	}
	if _, err := s.Restore(ids[0], false); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "x.txt")); string(b) != "12345" {
		t.Fatal("not restored")
	}
	ids, _ = s.Delete([]string{dir}, false, false, "admin")
	s.now = func() time.Time { return time.Now().Add(8 * 24 * time.Hour) }
	s.PruneTrash()
	if items, _ := s.Trash(); len(items) != 0 {
		t.Fatalf("not pruned: %+v", items)
	}
	if _, err := s.Restore(ids[0], false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("restore pruned: %v", err)
	}
}

func TestArchiveRoundTrip(t *testing.T) {
	for _, format := range []string{"zip", "tar.gz", "tar.zst"} {
		t.Run(format, func(t *testing.T) {
			s, base := newTestService(t)
			src := filepath.Join(base, "sites", "site")
			if err := os.MkdirAll(filepath.Join(src, "assets"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(src, "assets", "app.js"), []byte("console.log(1)"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("assets/app.js", filepath.Join(src, "link.js")); err != nil {
				t.Fatal(err)
			}
			p := ArchiveParams{Paths: []string{src}, Dest: filepath.Join(base, "sites", "site."+format), Format: format}
			if err := s.PrepareArchive(&p, false); err != nil {
				t.Fatal(err)
			}
			if err := s.Archive(context.Background(), &nopRep{}, p); err != nil {
				t.Fatal(err)
			}
			x := ExtractParams{Path: p.Dest, Dest: filepath.Join(base, "sites", "out")}
			if err := s.PrepareExtract(&x, false); err != nil {
				t.Fatal(err)
			}
			if err := s.Extract(context.Background(), &nopRep{}, x); err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(filepath.Join(base, "sites", "out", "site", "link.js"))
			if err != nil || string(b) != "console.log(1)" {
				t.Fatalf("%v %q", err, b)
			}
		})
	}
}

func TestExtractUnsafe(t *testing.T) {
	s, base := newTestService(t)
	zpath := filepath.Join(base, "sites", "evil.zip")
	f, err := os.Create(zpath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for _, name := range []string{"../../escape.txt", "/abs.txt", "ok/file.txt"} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte("x"))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	f.Close()
	x := ExtractParams{Path: zpath, Dest: filepath.Join(base, "sites", "out")}
	if err := s.PrepareExtract(&x, false); err != nil {
		t.Fatal(err)
	}
	rep := &nopRep{}
	if err := s.Extract(context.Background(), rep, x); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(base, "escape.txt")); err == nil {
		t.Fatal("zip slip")
	}
	if _, err := os.Stat(filepath.Join(base, "sites", "out", "ok", "file.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(base, "sites", "out", "abs.txt")); err != nil {
		t.Fatalf("absolute path should be extracted relative: %v", err)
	}
	if !strings.Contains(strings.Join(rep.lines, "\n"), "skip unsafe") {
		t.Fatalf("no skip logged: %v", rep.lines)
	}
}

func TestModeString(t *testing.T) {
	if got := modeString(os.ModeDir | 0o755); got != "drwxr-xr-x" {
		t.Fatal(got)
	}
	if got := modeString(os.ModeSticky | os.ModeDir | 0o777); got != "drwxrwxrwt" {
		t.Fatal(got)
	}
	if got := permString(os.ModeSetuid | 0o755); got != "04755" {
		t.Fatal(got)
	}
}

func TestSudoBoundaries(t *testing.T) {
	s, base := newTestService(t)
	sites := filepath.Join(base, "sites")
	if err := os.WriteFile(filepath.Join(sites, "app.bin"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sites, ".env"), []byte("KEY=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Chown([]string{filepath.Join(sites, "app.bin")}, "0", "", false, false); !errors.Is(err, ErrSudo) {
		t.Fatalf("chown without sudo: %v", err)
	}
	if err := s.Chmod([]string{filepath.Join(sites, "app.bin")}, "4755", "", false, false); !errors.Is(err, ErrSudo) {
		t.Fatalf("setuid without sudo: %v", err)
	}
	if err := s.Chmod([]string{filepath.Join(sites, "app.bin")}, "0755", "", false, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read(filepath.Join(sites, ".env"), false, false); !errors.Is(err, ErrSudo) {
		t.Fatalf("secret read without sudo: %v", err)
	}
	if _, err := s.Read(filepath.Join(sites, ".env"), true, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read("/proc/self/environ", false, false); !errors.Is(err, ErrSudo) {
		t.Fatalf("environ without sudo: %v", err)
	}
	if s.Zone(filepath.Join(base, "stacks", "demo", "compose.yaml")) != ZoneSudo {
		t.Fatal("stacks must need sudo")
	}
	if err := s.Move(base, filepath.Join(base+"-moved"), false, true); err == nil {
		t.Fatal("moved a directory holding panel data")
	}
	if _, err := s.Delete([]string{base}, true, true, "t"); err == nil {
		t.Fatal("deleted a directory holding panel data")
	}
	cfg := filepath.Join(base, "etc", "config.yaml")
	if err := s.Chmod([]string{base}, "0644", "0755", true, true); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(cfg); st.Mode().Perm() != 0o600 {
		t.Fatalf("recursive chmod changed panel data: %v", st.Mode())
	}
}

func TestSymlinkSwaps(t *testing.T) {
	s, base := newTestService(t)
	sites := filepath.Join(base, "sites")
	outside := filepath.Join(base, "other")
	secret := filepath.Join(outside, "shadow")
	if err := os.WriteFile(secret, []byte("root:x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(sites, "dir")); err != nil {
		t.Fatal(err)
	}
	if _, err := openDir(filepath.Join(sites, "dir")); !errors.Is(err, ErrChanged) {
		t.Fatalf("openDir followed a symlink: %v", err)
	}
	if err := os.Symlink(secret, filepath.Join(sites, "link")); err != nil {
		t.Fatal(err)
	}
	r, err := openDir(sites)
	if err != nil {
		t.Fatal(err)
	}
	defer closeRoot(r)
	if err := chmodAt(r, "link", 0o666); err != nil {
		t.Fatal(err)
	}
	if _, _, err := openRegularAt(r, "link"); err == nil {
		t.Fatal("opened a symlink as a regular file")
	}
	if st, _ := os.Stat(secret); st.Mode().Perm() != 0o600 {
		t.Fatalf("chmod followed a symlink: %v", st.Mode())
	}

	arc := filepath.Join(sites, "a.zip")
	if err := s.Archive(context.Background(), &nopRep{}, ArchiveParams{Paths: []string{filepath.Join(sites, "link")}, Dest: arc, Format: "zip"}); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.OpenReader(arc)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range zr.File {
		rc, _ := f.Open()
		b := make([]byte, 64)
		n, _ := rc.Read(b)
		rc.Close()
		if strings.Contains(string(b[:n]), "root:x") {
			t.Fatal("archive followed a symlink")
		}
	}
	_ = zr.Close()

	p := ExtractParams{Path: arc, Dest: filepath.Join(sites, "out")}
	if err := s.PrepareExtract(&p, false); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, p.Dest); err != nil {
		t.Fatal(err)
	}
	if err := s.Extract(context.Background(), &nopRep{}, p); err == nil {
		t.Fatal("extracted through a swapped symlink")
	}
	if _, err := os.Lstat(filepath.Join(outside, "link")); err == nil {
		t.Fatal("extracted outside the target")
	}
}

func TestFetchURL(t *testing.T) {
	s, base := newTestService(t)
	big := []byte(strings.Repeat("x", 2000))
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(big) }))
	defer target.Close()
	open := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer open.Close()
	rep := nopReporter{}
	dest := filepath.Join(base, "sites", "a.bin")
	fetch := func(url string, overwrite bool) (int64, error) {
		p := FetchParams{URL: url, Path: dest, Overwrite: overwrite}
		if err := s.PrepareFetch(&p, true); err != nil {
			return 0, err
		}
		return s.Fetch(t.Context(), rep, p)
	}

	if _, err := fetch(target.URL, false); err == nil || !strings.Contains(err.Error(), errFetchAddress.Error()) {
		t.Fatalf("loopback must be refused: %v", err)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatal("a refused fetch left a file")
	}

	allowed := netip.MustParseAddrPort(strings.TrimPrefix(open.URL, "http://"))
	s.fetchGuard = func(a netip.AddrPort) error {
		if a != allowed {
			return errFetchAddress
		}
		return nil
	}
	if _, err := fetch(open.URL, false); err == nil || !strings.Contains(err.Error(), errFetchAddress.Error()) {
		t.Fatalf("a redirect into a closed address must be refused: %v", err)
	}
	if entries, _ := os.ReadDir(filepath.Dir(dest)); len(entries) != 0 {
		t.Fatalf("leftovers: %v", entries)
	}

	s.fetchGuard = func(netip.AddrPort) error { return nil }
	if n, err := fetch(open.URL, false); err != nil || n != int64(len(big)) {
		t.Fatalf("fetch: %d %v", n, err)
	}
	st, err := os.Stat(dest)
	if err != nil || st.Size() != int64(len(big)) || st.Mode().Perm() != 0o644 {
		t.Fatalf("result: %v %v", st, err)
	}
	if _, err := fetch(target.URL, false); !errors.Is(err, ErrExists) {
		t.Fatalf("existing file: %v", err)
	}
	if _, err := fetch(target.URL, true); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	if entries, _ := os.ReadDir(filepath.Dir(dest)); len(entries) != 1 {
		t.Fatalf("leftovers: %v", entries)
	}
}

func TestFetchChecks(t *testing.T) {
	s, base := newTestService(t)
	for _, raw := range []string{"ftp://example.com/a", "file:///etc/passwd", "https://user:pw@example.com/a", "http://"} {
		p := FetchParams{URL: raw, Path: filepath.Join(base, "sites", "a")}
		if err := s.PrepareFetch(&p, true); err == nil {
			t.Errorf("%s accepted", raw)
		}
	}
	p := FetchParams{URL: "https://example.com/a", Path: filepath.Join(base, "data", "x")}
	if err := s.PrepareFetch(&p, true); !errors.Is(err, ErrProtected) {
		t.Fatalf("protected zone: %v", err)
	}
}

func TestHostAddr(t *testing.T) {
	addrs := []net.Addr{&net.IPNet{IP: net.ParseIP("203.1.2.3"), Mask: net.CIDRMask(24, 32)}, &net.IPNet{IP: net.ParseIP("2606:4700::1"), Mask: net.CIDRMask(64, 128)}}
	for addr, want := range map[string]bool{"203.1.2.3": true, "::ffff:203.1.2.3": true, "2606:4700::1": true, "203.1.2.4": false, "8.8.8.8": false} {
		if got := hostAddr(netip.MustParseAddr(addr), addrs); got != want {
			t.Errorf("%s: %v", addr, got)
		}
	}
}

func TestFetchHidesQuery(t *testing.T) {
	s, base := newTestService(t)
	p := FetchParams{URL: "http://127.0.0.1:1/file?signature=hunter2", Path: filepath.Join(base, "sites", "q.bin")}
	if err := s.PrepareFetch(&p, true); err != nil {
		t.Fatal(err)
	}
	s.fetchGuard = func(netip.AddrPort) error { return nil }
	_, err := s.Fetch(t.Context(), nopReporter{}, p)
	if err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("got %v", err)
	}
}

func TestFetchStall(t *testing.T) {
	s, base := newTestService(t)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("part"))
		w.(http.Flusher).Flush()
		<-release
	}))
	defer srv.Close()
	defer close(release)
	s.fetchGuard = func(netip.AddrPort) error { return nil }
	s.fetchIdle = 100 * time.Millisecond
	dest := filepath.Join(base, "sites", "stall.bin")
	p := FetchParams{URL: srv.URL, Path: dest}
	if err := s.PrepareFetch(&p, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Fetch(t.Context(), nopReporter{}, p); !errors.Is(err, errFetchStalled) {
		t.Fatalf("got %v", err)
	}
	left, err := filepath.Glob(filepath.Join(base, "sites", ".fetch.*"))
	if err != nil || len(left) != 0 {
		t.Fatalf("left %v %v", left, err)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatal("a stalled fetch left a file")
	}
}

func TestFetchSweepsOldTemp(t *testing.T) {
	s, base := newTestService(t)
	dir := filepath.Join(base, "sites")
	old, fresh := filepath.Join(dir, ".fetch.old"), filepath.Join(dir, ".fetch.new")
	for _, f := range []string{old, fresh} {
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-3 * fetchTimeout)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	p := FetchParams{Path: filepath.Join(dir, "swept.bin")}
	if _, err := s.saveFetched(strings.NewReader("x"), 1, nopReporter{}, p); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("old temp stayed")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal("a running download lost its temp")
	}
	if _, err := s.saveFetched(strings.NewReader("x"), 1, nopReporter{}, p); !errors.Is(err, ErrExists) {
		t.Fatalf("second save: %v", err)
	}
}

func TestOverwriteReplacesOnlyAfterTheCopy(t *testing.T) {
	s, base := newTestService(t)
	sites := filepath.Join(base, "sites")
	write := func(p, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	read := func(p string) string {
		b, err := os.ReadFile(p)
		if err != nil {
			return "<" + err.Error() + ">"
		}
		return string(b)
	}
	hidden := func() []string {
		var out []string
		entries, _ := os.ReadDir(sites)
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".") {
				out = append(out, e.Name())
			}
		}
		return out
	}
	reset := func() {
		t.Helper()
		for _, n := range []string{"src", "dir", "file", "moved"} {
			if err := os.RemoveAll(filepath.Join(sites, n)); err != nil {
				t.Fatal(err)
			}
		}
		write(filepath.Join(sites, "src", "index.html"), "new")
		write(filepath.Join(sites, "dir", "old.html"), "old")
		write(filepath.Join(sites, "file"), "old file")
	}
	src, dir, file := filepath.Join(sites, "src"), filepath.Join(sites, "dir"), filepath.Join(sites, "file")
	check := func(name string, op func() error, at, want string, gone ...string) {
		t.Helper()
		reset()
		if err := op(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := read(at); got != want {
			t.Fatalf("%s: %s holds %q, want %q", name, at, got, want)
		}
		for _, g := range gone {
			if _, err := os.Lstat(g); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("%s: %s is still there", name, g)
			}
		}
		if h := hidden(); len(h) != 0 {
			t.Fatalf("%s: leftovers %v", name, h)
		}
	}
	for _, mode := range []string{"exchange", "fallback"} {
		if mode == "fallback" {
			prev := renameExchange
			renameExchange = func(int, string, string) error { return unix.EINVAL }
			t.Cleanup(func() { renameExchange = prev })
		}
		check(mode+": copy a dir onto a dir", func() error { return s.Copy(src, dir, true, false) }, filepath.Join(dir, "index.html"), "new", filepath.Join(dir, "old.html"))
		check(mode+": copy a file onto a dir", func() error { return s.Copy(filepath.Join(src, "index.html"), dir, true, false) }, dir, "new")
		check(mode+": copy a dir onto a file", func() error { return s.Copy(src, file, true, false) }, filepath.Join(file, "index.html"), "new")
		check(mode+": move a dir onto a dir", func() error { return s.Move(src, dir, true, false) }, filepath.Join(dir, "index.html"), "new", src, filepath.Join(dir, "old.html"))
		check(mode+": move a dir onto a file", func() error { return s.Move(src, file, true, false) }, filepath.Join(file, "index.html"), "new", src)
		check(mode+": move a file onto a file", func() error { return s.Move(filepath.Join(src, "index.html"), file, true, false) }, file, "new", filepath.Join(src, "index.html"))
	}
}

func TestFailedOverwriteKeepsTheTarget(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a 000 file")
	}
	s, base := newTestService(t)
	sites := filepath.Join(base, "sites")
	src, dir := filepath.Join(sites, "src"), filepath.Join(sites, "dir")
	for p, body := range map[string]string{filepath.Join(src, "index.html"): "new", filepath.Join(src, "secret.html"): "x", filepath.Join(dir, "old.html"): "old"} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	locked := filepath.Join(src, "secret.html")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o644) })
	if err := s.Copy(src, dir, true, false); err == nil {
		t.Fatal("a copy with an unreadable file passed")
	}
	if b, err := os.ReadFile(filepath.Join(dir, "old.html")); err != nil || string(b) != "old" {
		t.Fatalf("a failed copy lost the target: %q %v", b, err)
	}
	entries, _ := os.ReadDir(sites)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			t.Fatalf("a failed copy left %s", e.Name())
		}
	}
}

func TestBrokenArchiveKeepsOverwrittenFiles(t *testing.T) {
	s, base := newTestService(t)
	out := filepath.Join(base, "sites", "out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"first.html": "old first", "index.html": "old index"} {
		if err := os.WriteFile(filepath.Join(out, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	big := bytes.Repeat([]byte("n"), 64<<10)
	for _, e := range []struct {
		name string
		body []byte
	}{{"first.html", []byte("new first")}, {"index.html", big}} {
		if err := tw.WriteHeader(&tar.Header{Name: e.name, Mode: 0o644, Size: int64(len(e.body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write(e.body)
	}
	_ = tw.Close()
	archive := filepath.Join(base, "sites", "broken.tar")
	if err := os.WriteFile(archive, buf.Bytes()[:buf.Len()-(48<<10)], 0o644); err != nil {
		t.Fatal(err)
	}
	x := ExtractParams{Path: archive, Dest: out, Overwrite: true}
	if err := s.PrepareExtract(&x, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Extract(context.Background(), &nopRep{}, x); err == nil {
		t.Fatal("a cut archive was extracted")
	}
	if b, _ := os.ReadFile(filepath.Join(out, "first.html")); string(b) != "new first" {
		t.Fatalf("complete entry not replaced: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(out, "index.html")); string(b) != "old index" {
		t.Fatalf("a cut entry damaged the file: %d bytes", len(b))
	}
	entries, _ := os.ReadDir(out)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			t.Fatalf("left %s", e.Name())
		}
	}
}

func TestRecursiveChmodKeepsSecrets(t *testing.T) {
	s, base := newTestService(t)
	site := filepath.Join(base, "sites", "shop")
	secrets := []string{filepath.Join(site, ".env"), filepath.Join(site, "app", ".env.local")}
	plain := filepath.Join(site, "app", "index.php")
	envDir := filepath.Join(site, "app", ".env.d")
	if err := os.MkdirAll(envDir, 0o700); err != nil {
		t.Fatal(err)
	}
	inEnvDir := filepath.Join(envDir, "prod")
	for _, f := range append(secrets, plain, inEnvDir) {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	perm := func(p string) os.FileMode {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		return st.Mode().Perm()
	}
	type want struct{ top, nested, envDir, inEnvDir, file os.FileMode }
	steps := []struct {
		paths     []string
		mode      string
		recursive bool
		sudo      bool
		err       error
		want      want
	}{
		{[]string{site}, "0644", true, false, nil, want{0o600, 0o600, 0o700, 0o600, 0o644}},
		{[]string{filepath.Join(site, "app")}, "0666", true, false, nil, want{0o600, 0o600, 0o700, 0o600, 0o666}},
		{[]string{secrets[0]}, "0644", false, false, ErrSudo, want{0o600, 0o600, 0o700, 0o600, 0o666}},
		{[]string{secrets[0]}, "0644", true, false, ErrSudo, want{0o600, 0o600, 0o700, 0o600, 0o666}},
		{[]string{envDir}, "0644", true, false, ErrSudo, want{0o600, 0o600, 0o700, 0o600, 0o666}},
		{[]string{plain, secrets[1]}, "0600", false, false, ErrSudo, want{0o600, 0o600, 0o700, 0o600, 0o666}},
		{[]string{site}, "0640", true, true, nil, want{0o600, 0o600, 0o700, 0o600, 0o640}},
		{[]string{secrets[0]}, "0640", false, true, nil, want{0o640, 0o600, 0o700, 0o600, 0o640}},
		{[]string{envDir}, "0640", true, true, nil, want{0o640, 0o600, 0o755, 0o640, 0o640}},
		{[]string{site}, "0644", true, true, nil, want{0o640, 0o600, 0o755, 0o640, 0o644}},
	}
	for i, st := range steps {
		if err := s.Chmod(st.paths, st.mode, "0755", st.recursive, st.sudo); !errors.Is(err, st.err) {
			t.Fatalf("step %d: %v, want %v", i, err, st.err)
		}
		got := want{perm(secrets[0]), perm(secrets[1]), perm(envDir), perm(inEnvDir), perm(plain)}
		if got != st.want {
			t.Fatalf("step %d: modes %o, want %o", i, got, st.want)
		}
		if got := perm(filepath.Join(site, "app")); got != 0o755 {
			t.Fatalf("step %d: app dir is %v", i, got)
		}
	}
}

func TestChownChecksEveryPathFirst(t *testing.T) {
	s, base := newTestService(t)
	sites := filepath.Join(base, "sites")
	file := filepath.Join(sites, "index.html")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctime := func() unix.Timespec {
		var st unix.Stat_t
		if err := unix.Lstat(file, &st); err != nil {
			t.Fatal(err)
		}
		return st.Ctim
	}
	before := ctime()
	gid := fmt.Sprint(os.Getgid())
	for i, paths := range [][]string{
		{file, filepath.Join(base, "data")},
		{file, filepath.Join(sites, "missing")},
		{file, "/proc/self"},
	} {
		if err := s.Chown(paths, "", gid, false, true); err == nil {
			t.Fatalf("step %d: accepted %v", i, paths)
		}
		if ctime() != before {
			t.Fatalf("step %d: first path changed before the refusal", i)
		}
	}
	if err := s.Chown([]string{file}, "", gid, false, true); err != nil {
		t.Fatal(err)
	}
}

func TestRecursiveChangesSkipReadOnlyZones(t *testing.T) {
	s, base := newTestService(t)
	top := filepath.Join(base, "other")
	logs := filepath.Join(top, "log")
	s.policy.ReadOnly = append(s.policy.ReadOnly, logs)
	if err := os.MkdirAll(logs, 0o750); err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(logs, "syslog")
	plain := filepath.Join(top, "notes.txt")
	for _, f := range []string{logFile, plain} {
		if err := os.WriteFile(f, []byte("x"), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	for i, mode := range []string{"0644", "0600", "0666"} {
		if err := s.Chmod([]string{top}, mode, "0755", true, true); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		if err := s.Chmod([]string{logs}, mode, "0755", true, true); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("step %d: direct chmod of a read-only zone: %v", i, err)
		}
		want, _ := parseMode("mode", mode)
		for p, want := range map[string]os.FileMode{logs: 0o750, logFile: 0o640, plain: want} {
			st, err := os.Stat(p)
			if err != nil {
				t.Fatalf("step %d: %v", i, err)
			}
			if st.Mode().Perm() != want {
				t.Fatalf("step %d: %s is %v, want %v", i, p, st.Mode().Perm(), want)
			}
		}
	}
}

func TestSecretFoldersNeedSudo(t *testing.T) {
	s, base := newTestService(t)
	site := filepath.Join(base, "sites", "shop")
	envDir := filepath.Join(site, "app", ".env.d")
	prod := filepath.Join(envDir, "prod")
	if err := os.MkdirAll(filepath.Join(envDir, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(prod, []byte("KEY=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(site, "index.html"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	archived := func(sudo bool) []string {
		p := ArchiveParams{Paths: []string{site}, Dest: filepath.Join(base, "sites", "shop.zip"), Format: "zip"}
		_ = os.Remove(p.Dest)
		if err := s.PrepareArchive(&p, sudo); err != nil {
			t.Fatal(err)
		}
		if err := s.Archive(context.Background(), &nopRep{}, p); err != nil {
			t.Fatal(err)
		}
		zr, err := zip.OpenReader(p.Dest)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = zr.Close() }()
		var names []string
		for _, f := range zr.File {
			names = append(names, f.Name)
		}
		return names
	}
	for i, sudo := range []bool{false, true, false} {
		want := func(err error) error {
			if sudo {
				return nil
			}
			return err
		}
		if _, err := s.Read(prod, sudo, false); !errors.Is(err, want(ErrSudo)) {
			t.Fatalf("step %d: read: %v", i, err)
		}
		if _, err := s.Write(filepath.Join(envDir, "nested", "new"), "x", "", true, sudo); !errors.Is(err, want(ErrSudo)) && (!sudo || !errors.Is(err, ErrExists)) {
			t.Fatalf("step %d: write: %v", i, err)
		}
		if err := s.Chmod([]string{prod}, "0644", "", false, sudo); !errors.Is(err, want(ErrSudo)) {
			t.Fatalf("step %d: chmod: %v", i, err)
		}
		if err := s.Chmod([]string{filepath.Join(envDir, "nested")}, "0700", "0700", true, sudo); !errors.Is(err, want(ErrSudo)) {
			t.Fatalf("step %d: recursive chmod inside: %v", i, err)
		}
		if err := s.Chmod([]string{prod}, "0600", "", false, true); err != nil {
			t.Fatal(err)
		}
		names := strings.Join(archived(sudo), " ")
		if strings.Contains(names, ".env.d/prod") != sudo || !strings.Contains(names, "index.html") {
			t.Fatalf("step %d: archive (sudo %v) has %s", i, sudo, names)
		}
	}
}

func TestEdgeSecretsInConfVersionsNeedSudo(t *testing.T) {
	s, base := newTestService(t)
	conf := filepath.Join(base, "edge", "conf")
	write := func(rel, body string) string {
		t.Helper()
		path := filepath.Join(conf, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	plain := write("v42/sites/shop.conf", "server {}\n")
	secret := []string{
		write("v42/auth/shop.htpasswd", "admin:$2a$10$hash\n"),
		write("v42/http.d/_shield.conf", "geo $sh_pow_key { default \"k\"; }\n"),
		write("current/auth/blog.htpasswd", "admin:$2a$10$hash\n"),
	}
	if _, err := s.Read(plain, false, false); err != nil {
		t.Fatalf("a site conf needs no sudo: %v", err)
	}
	for _, path := range secret {
		if _, err := s.Read(path, false, false); !errors.Is(err, ErrSudo) {
			t.Errorf("%s read without sudo: %v", path, err)
		}
		if !s.NeedsSudo(path) {
			t.Errorf("%s: NeedsSudo false", path)
		}
		if _, err := s.Read(path, true, false); err != nil {
			t.Errorf("%s with sudo: %v", path, err)
		}
	}
	var tgz bytes.Buffer
	if err := s.WriteTarGz(t.Context(), &tgz, filepath.Join(conf, "v42"), false); err != nil {
		t.Fatal(err)
	}
	gz, err := gzip.NewReader(&tgz)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	var names []string
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		names = append(names, h.Name)
	}
	if !slices.Contains(names, "v42/sites/shop.conf") || slices.ContainsFunc(names, func(n string) bool {
		return strings.Contains(n, "htpasswd") || strings.Contains(n, "_shield.conf")
	}) {
		t.Errorf("download without sudo: %v", names)
	}
	sites := filepath.Join(base, "sites")
	if err := s.Copy(filepath.Join(conf, "v42"), filepath.Join(sites, "leak"), false, false); !errors.Is(err, ErrSudo) {
		t.Errorf("copy of a version without sudo: %v", err)
	}
	if err := s.Copy(filepath.Join(conf, "v42", "sites"), filepath.Join(sites, "plain"), false, false); err != nil {
		t.Errorf("copy of plain confs: %v", err)
	}
	if err := s.Copy(filepath.Join(conf, "v42"), filepath.Join(sites, "full"), false, true); err != nil {
		t.Errorf("copy with sudo: %v", err)
	}
}

func TestPanelDataReadsOnlyInSudo(t *testing.T) {
	s, base := newTestService(t)
	cfg := filepath.Join(base, "etc", "config.yaml")
	data := filepath.Join(base, "data")
	key := filepath.Join(data, "master.key")
	zipped := filepath.Join(data, "old.zip")
	site := filepath.Join(base, "sites", "page.txt")
	for p, body := range map[string]string{key: "k", site: "hello"} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p := ArchiveParams{Paths: []string{site}, Dest: filepath.Join(base, "sites", "page.zip"), Format: "zip"}
	if err := s.PrepareArchive(&p, true); err != nil {
		t.Fatal(err)
	}
	if err := s.Archive(context.Background(), &nopRep{}, p); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(p.Dest, zipped); err != nil {
		t.Fatal(err)
	}
	snapshot := func() string {
		var b strings.Builder
		_ = filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, _ := d.Info()
			b.WriteString(path + " " + info.Mode().String())
			if !d.IsDir() {
				c, _ := os.ReadFile(path)
				b.Write(c)
			}
			b.WriteByte('\n')
			return nil
		})
		return b.String()
	}
	before := snapshot()
	read := func(path string, sudo, panel bool) error {
		_, err := s.Read(path, sudo, panel)
		return err
	}
	download := func(path string, sudo, panel bool) error {
		_, _, f, err := s.PrepareDownload(path, sudo, panel)
		if f != nil {
			_ = f.Close()
		}
		return err
	}
	steps := []struct {
		name string
		run  func() error
		want error
	}{
		{"token read", func() error { return read(cfg, true, false) }, ErrProtected},
		{"session read without sudo", func() error { return read(cfg, false, true) }, ErrSudo},
		{"session read in sudo", func() error { return read(cfg, true, true) }, nil},
		{"session reads the key in sudo", func() error { return read(key, true, true) }, nil},
		{"token download", func() error { return download(key, true, false) }, ErrProtected},
		{"session download without sudo", func() error { return download(key, false, true) }, ErrSudo},
		{"session download in sudo", func() error { return download(key, true, true) }, nil},
		{"directory download in sudo", func() error { return download(data, true, true) }, ErrProtected},
		{"write in sudo", func() error { _, err := s.Write(cfg, "x", "", false, true); return err }, ErrProtected},
		{"create in sudo", func() error { _, err := s.Write(filepath.Join(data, "new"), "x", "", true, true); return err }, ErrProtected},
		{"mkdir in sudo", func() error { return s.Mkdir(filepath.Join(data, "dir"), true) }, ErrProtected},
		{"move out in sudo", func() error { return s.Move(key, filepath.Join(base, "sites", "k"), false, true) }, ErrProtected},
		{"move in in sudo", func() error { return s.Move(site, filepath.Join(data, "page.txt"), true, true) }, ErrProtected},
		{"copy out in sudo", func() error { return s.Copy(key, filepath.Join(base, "sites", "k"), false, true) }, ErrProtected},
		{"copy in in sudo", func() error { return s.Copy(site, filepath.Join(data, "page.txt"), true, true) }, ErrProtected},
		{"delete in sudo", func() error { _, err := s.Delete([]string{key}, true, true, "t"); return err }, ErrProtected},
		{"trash in sudo", func() error { _, err := s.Delete([]string{key}, false, true, "t"); return err }, ErrProtected},
		{"chmod in sudo", func() error { return s.Chmod([]string{key}, "0644", "", false, true) }, ErrProtected},
		{"chown in sudo", func() error { return s.Chown([]string{key}, "0", "", false, true) }, ErrProtected},
		{"archive a file in sudo", func() error {
			return s.PrepareArchive(&ArchiveParams{Paths: []string{key}, Dest: filepath.Join(base, "sites", "k.zip"), Format: "zip"}, true)
		}, ErrProtected},
		{"archive the directory in sudo", func() error {
			return s.PrepareArchive(&ArchiveParams{Paths: []string{data}, Dest: filepath.Join(base, "sites", "d.zip"), Format: "zip"}, true)
		}, ErrProtected},
		{"extract out in sudo", func() error {
			return s.PrepareExtract(&ExtractParams{Path: zipped, Dest: filepath.Join(base, "sites", "out")}, true)
		}, ErrProtected},
		{"fetch in sudo", func() error {
			return s.PrepareFetch(&FetchParams{URL: "https://example.com/a", Path: filepath.Join(data, "a")}, true)
		}, ErrProtected},
	}
	for _, st := range steps {
		if err := st.run(); !errors.Is(err, st.want) || (st.want == nil) != (err == nil) {
			t.Fatalf("%s: %v, want %v", st.name, err, st.want)
		}
		if after := snapshot(); after != before {
			t.Fatalf("%s changed files:\n%s", st.name, after)
		}
	}
	if !s.NeedsSudo(key) {
		t.Fatal("protected reads must be audited as sudo reads")
	}
}

func TestWriteReplyMatchesARead(t *testing.T) {
	s, base := newTestService(t)
	dir := filepath.Join(base, "sites", "shm")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	s.policy.Sensitive = append(s.policy.Sensitive, dir)
	f := filepath.Join(dir, "state.txt")
	big := strings.Repeat("line of text\n", (maxRead/13)+1000)
	steps := []string{"first\n", "bin\x00ary", big, "", "last\n"}
	for i, content := range steps {
		c, err := s.Write(f, content, "", i == 0, false)
		if err != nil {
			t.Fatalf("step %d: write without sudo: %v", i, err)
		}
		if _, err := s.Read(f, false, false); !errors.Is(err, ErrSudo) {
			t.Fatalf("step %d: read without sudo: %v", i, err)
		}
		r, err := s.Read(f, true, false)
		if err != nil {
			t.Fatal(err)
		}
		if *c != *r {
			t.Fatalf("step %d: reply %+v, read %+v", i, trim(c), trim(r))
		}
	}
}

func trim(c *FileContent) FileContent {
	out := *c
	if len(out.Content) > 40 {
		out.Content = out.Content[:40] + "…"
	}
	return out
}

func TestMkdirParents(t *testing.T) {
	s, base := newTestService(t)
	sites := filepath.Join(base, "sites")
	deep := filepath.Join(sites, "portal", "public", "assets")
	if err := s.Mkdir(deep, false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("mkdir without parents: %v", err)
	}
	for i := range 2 {
		if err := s.MkdirParents(deep, false); err != nil {
			t.Fatalf("round %d: %v", i, err)
		}
		if st, err := os.Lstat(deep); err != nil || !st.IsDir() {
			t.Fatalf("round %d: %v %v", i, st, err)
		}
	}
	file := filepath.Join(sites, "portal", "index.html")
	if _, err := s.Write(file, "x", "", true, false); err != nil {
		t.Fatal(err)
	}
	if err := s.MkdirParents(file, false); !errors.Is(err, ErrExists) {
		t.Fatalf("over a file: %v", err)
	}
	if err := s.MkdirParents(filepath.Join(file, "sub"), false); err == nil {
		t.Fatal("under a file accepted")
	}
	dangling := filepath.Join(base, "missing")
	if err := os.Symlink(dangling, filepath.Join(sites, "jump")); err != nil {
		t.Fatal(err)
	}
	if err := s.MkdirParents(filepath.Join(sites, "jump", "a", "b"), true); err == nil {
		t.Fatal("through a dangling symlink accepted")
	}
	if _, err := os.Lstat(dangling); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("created behind the symlink: %v", err)
	}
	if err := s.MkdirParents(filepath.Join(base, "other", "x", "y"), false); !errors.Is(err, ErrSudo) {
		t.Fatalf("outside sites without sudo: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(base, "other", "x")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("refused call left a directory: %v", err)
	}
	if err := s.MkdirParents("/", true); err == nil {
		t.Fatal("mkdir -p / accepted")
	}
	if err := os.Symlink(filepath.Join(sites, "portal"), filepath.Join(sites, "alias")); err != nil {
		t.Fatal(err)
	}
	if err := s.MkdirParents(filepath.Join(sites, "alias", "x", "y"), false); err != nil {
		t.Fatalf("under a linked folder: %v", err)
	}
	if st, err := os.Lstat(filepath.Join(sites, "portal", "x", "y")); err != nil || !st.IsDir() {
		t.Fatalf("linked folder target: %v %v", st, err)
	}
	away := filepath.Join(base, "away")
	if err := os.Mkdir(away, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(away, filepath.Join(sites, "portal", "out")); err != nil {
		t.Fatal(err)
	}
	if err := s.MkdirParents(filepath.Join(sites, "portal", "out", "x", "y"), false); !errors.Is(err, ErrSudo) {
		t.Fatalf("link out of sites without sudo: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(away, "x")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("refused call left a directory behind the link: %v", err)
	}
	var linked *LinkedError
	if err := s.MkdirParents(filepath.Join(sites, "portal", "out", "x", "y"), true); !errors.As(err, &linked) || !slices.Equal(linked.Real, []string{filepath.Join(resolved(away), "x", "y")}) {
		t.Fatalf("link out of sites not confirmed: %v", err)
	}
	if err := s.MkdirParents(filepath.Join(sites, "portal", "out", "x", "y"), true, linked.Real...); err != nil {
		t.Fatalf("link out of sites with sudo: %v", err)
	}
}
