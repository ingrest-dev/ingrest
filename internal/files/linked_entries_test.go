package files

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func mkLink(t *testing.T, to, path string) {
	t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.RemoveAll(path), os.Symlink(to, path)); err != nil {
		t.Fatal(err)
	}
}

func asks(err error, reals ...string) bool {
	var le *LinkedError
	return errors.As(err, &le) && slices.Equal(le.Real, reals)
}

type fileState struct {
	mode  uint32
	ctime unix.Timespec
	ino   uint64
}

func stateOf(t *testing.T, path string) fileState {
	t.Helper()
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return fileState{st.Mode, st.Ctim, st.Ino}
}

func present(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func TestEntriesBehindLinksNeedTheRealFolder(t *testing.T) {
	gid := strconv.Itoa(os.Getgid())
	ops := []struct {
		name string
		gone bool
		run  func(s *Service, path, site string, sudo bool, ok ...string) error
	}{
		{"trash", true, func(s *Service, path, _ string, sudo bool, ok ...string) error {
			_, err := s.Delete([]string{path}, false, sudo, "admin", ok...)
			return err
		}},
		{"delete", true, func(s *Service, path, _ string, sudo bool, ok ...string) error {
			_, err := s.Delete([]string{path}, true, sudo, "admin", ok...)
			return err
		}},
		{"chmod", false, func(s *Service, path, _ string, sudo bool, ok ...string) error {
			return s.Chmod([]string{path}, "0600", "", false, sudo, ok...)
		}},
		{"chmod recursive", false, func(s *Service, path, _ string, sudo bool, ok ...string) error {
			return s.Chmod([]string{path}, "0600", "0700", true, sudo, ok...)
		}},
		{"chown", false, func(s *Service, path, _ string, _ bool, ok ...string) error {
			return s.Chown([]string{path}, "", gid, false, true, ok...)
		}},
		{"chown recursive", false, func(s *Service, path, _ string, _ bool, ok ...string) error {
			return s.Chown([]string{path}, "", gid, true, true, ok...)
		}},
		{"move", true, func(s *Service, path, site string, sudo bool, ok ...string) error {
			return s.Move(path, filepath.Join(site, "moved"), false, sudo, ok...)
		}},
	}
	for _, target := range []struct {
		name string
		dir  []string
		sudo bool
	}{{"outside", []string{"other"}, true}, {"another site", []string{"sites", "b"}, false}} {
		for _, op := range ops {
			t.Run(op.name+" "+target.name, func(t *testing.T) {
				s, base := newTestService(t)
				site := filepath.Join(base, "sites", "a")
				real, second := filepath.Join(append([]string{base}, target.dir...)...), filepath.Join(base, "sites", "c")
				file, wrong := filepath.Join(real, "f"), filepath.Join(second, "f")
				mkFile(t, file)
				mkFile(t, wrong)
				link := filepath.Join(site, "link")
				typed := filepath.Join(link, "f")
				before, other := stateOf(t, file), stateOf(t, wrong)

				mkLink(t, real, link)
				if err := op.run(s, typed, site, target.sudo); !asks(err, resolved(real)) {
					t.Fatalf("first call: %v", err)
				}
				mkLink(t, second, link)
				if err := op.run(s, typed, site, target.sudo, resolved(real)); !asks(err, resolved(second)) {
					t.Fatalf("after the link moved: %v", err)
				}
				if stateOf(t, file) != before || stateOf(t, wrong) != other {
					t.Fatal("changed without an answer")
				}
				mkLink(t, real, link)
				if err := op.run(s, typed, site, target.sudo, resolved(real)); err != nil {
					t.Fatalf("confirmed: %v", err)
				}
				if present(file) == op.gone {
					t.Fatalf("present after the call: %v", present(file))
				}
				if !op.gone && stateOf(t, file) == before {
					t.Fatal("nothing changed")
				}
				if stateOf(t, wrong) != other || !present(link) {
					t.Fatal("something else changed")
				}
			})
		}
	}
}

func TestLinksThemselvesNeedNoConfirmation(t *testing.T) {
	gid := strconv.Itoa(os.Getgid())
	for _, where := range [][]string{{"sites", "a", "link"}, {"sites", "link"}} {
		for _, target := range [][]string{{"other"}, {"sites", "b"}, {"missing"}} {
			s, base := newTestService(t)
			dir := filepath.Join(append([]string{base}, target...)...)
			link := filepath.Join(append([]string{base}, where...)...)
			if target[0] != "missing" {
				mkFile(t, filepath.Join(dir, "f"))
			}
			mkLink(t, dir, link)
			renamed := link + "2"
			for i, step := range []struct {
				at  string
				run func() error
			}{
				{link, func() error { return s.Chmod([]string{link}, "0600", "0700", true, false) }},
				{link, func() error { return s.Chown([]string{link}, "", gid, true, true) }},
				{renamed, func() error { return s.Move(link, renamed, false, false) }},
				{link, func() error { return s.Move(renamed, link, false, false) }},
				{renamed, func() error { return s.Copy(link, renamed, false, true) }},
				{link, func() error { return s.Move(renamed, link, true, false) }},
				{"", func() error {
					ids, err := s.Delete([]string{link}, false, false, "admin")
					if err != nil {
						return err
					}
					if present(link) {
						return errors.New("still there")
					}
					_, err = s.Restore(ids[0], false)
					return err
				}},
				{"", func() error {
					_, err := s.Delete([]string{link}, true, false, "admin")
					return err
				}},
			} {
				if err := step.run(); err != nil {
					t.Fatalf("%v to %v, step %d: %v", where, target, i, err)
				}
				if step.at != "" {
					if to, err := os.Readlink(step.at); err != nil || to != dir {
						t.Fatalf("%v to %v, step %d: %q %v", where, target, i, to, err)
					}
				}
				if target[0] != "missing" {
					if st, err := os.Stat(filepath.Join(dir, "f")); err != nil || st.Mode().Perm() != 0o644 {
						t.Fatalf("%v to %v, step %d: the target changed: %v", where, target, i, err)
					}
				}
			}
			if present(link) {
				t.Fatalf("%v to %v: the link stays", where, target)
			}
		}
	}
}

func TestRecursiveChangesStayInTheTree(t *testing.T) {
	s, base := newTestService(t)
	site := filepath.Join(base, "sites", "a")
	inside := filepath.Join(site, "dir", "in")
	outside := []string{filepath.Join(base, "other"), filepath.Join(base, "other", "f"), filepath.Join(base, "sites", "b"), filepath.Join(base, "sites", "b", "f")}
	mkFile(t, inside)
	mkFile(t, outside[1])
	mkFile(t, outside[3])
	for i, to := range outside {
		mkLink(t, to, filepath.Join(site, "dir", "link"+strconv.Itoa(i)))
	}
	before := []fileState{}
	for _, p := range outside {
		before = append(before, stateOf(t, p))
	}
	if err := s.Chmod([]string{site}, "0600", "0700", true, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Chown([]string{site}, "", strconv.Itoa(os.Getgid()), true, true); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(inside); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("inside: %v %v", st, err)
	}
	for i, p := range outside {
		if stateOf(t, p) != before[i] {
			t.Errorf("%s changed", p)
		}
	}
}

func TestLinkPathShapes(t *testing.T) {
	s, base := newTestService(t)
	sites := filepath.Join(base, "sites")
	at := func(rel string) string { return filepath.Join(sites, rel) }
	for _, f := range []string{"a/releases/2/index", "a/shared/storage/x", "b/releases/7/index", "b/shared/storage/x", "b/pub/x"} {
		mkFile(t, at(f))
	}
	mkFile(t, filepath.Join(base, "disk", "pub", "x"))
	for link, to := range map[string]string{
		"a/current":            "releases/2",
		"a/releases/2/storage": "../../shared/storage",
		"a/self":               at("a"),
		"a/pub":                at("b/pub"),
		"a/rel":                "../b/pub",
		"a/root":               "..",
		"a/hop":                "self/pub",
		"a/file":               at("b/pub/x"),
		"b/current":            "releases/7",
		"b/releases/7/storage": "../../shared/storage",
		"b/home":               at("a/shared"),
		"b/away":               at("a/releases"),
		"alias":                at("b"),
		"live":                 "b/current",
		"moved":                at("b/away"),
		"disk":                 filepath.Join(base, "disk"),
	} {
		mkLink(t, to, at(link))
	}
	mkLink(t, at("a/shared"), filepath.Join(base, "disk", "back"))
	for _, c := range []struct{ typed, real string }{
		{"new", ""},
		{"a/new", ""},
		{"a/shared/new", ""},
		{"a/current/new", ""},
		{"a/current/storage/new", ""},
		{"a/self/shared/new", ""},
		{"a/root/a/new", ""},
		{"a/pub/../new", ""},
		{"alias/new", ""},
		{"alias/current/storage/new", ""},
		{"live/new", ""},
		{"live/storage/new", ""},
		{"disk/new", ""},
		{"disk/pub/new", ""},
		{"a/pub/new", "b/pub/new"},
		{"a/rel/new", "b/pub/new"},
		{"a/self/pub/new", "b/pub/new"},
		{"a/hop/new", "b/pub/new"},
		{"a/root/new", "new"},
		{"a/root/b/new", "b/new"},
		{"b/home/new", "a/shared/new"},
		{"alias/home/new", "a/shared/new"},
		{"moved/new", "a/releases/new"},
		{"disk/back/new", "a/shared/new"},
	} {
		want := []string{}
		if c.real != "" {
			want = append(want, filepath.Join(resolved(sites), c.real))
		}
		typed, sudo := sites+"/"+c.typed, strings.HasPrefix(c.typed, "disk/")
		check := func(op string, err error) {
			t.Helper()
			if c.real == "" && err != nil || c.real != "" && !asks(err, want...) {
				t.Errorf("%s %s: %v", op, c.typed, err)
			}
		}
		check("mkdir", s.Mkdir(typed, sudo))
		_ = os.Remove(resolved(typed))
		_, err := s.Write(typed, "x", "", true, sudo)
		check("write", err)
		if c.real != "" {
			mkFile(t, want[0])
			want[0] = filepath.Dir(want[0])
		}
		_, err = s.Delete([]string{typed}, true, sudo, "admin")
		check("delete", err)
		_ = os.Remove(resolved(typed))
	}
	if _, err := s.Write(at("a/file"), "y", "", false, false); !asks(err, filepath.Join(resolved(sites), "b/pub/x")) {
		t.Errorf("a linked file: %v", err)
	}
	if _, err := s.Delete([]string{at("a/file")}, true, false, "admin"); err != nil {
		t.Errorf("the link to a file: %v", err)
	}
}

func TestQuestionsComeTogetherAndLast(t *testing.T) {
	s, base := newTestService(t)
	a, b, other := filepath.Join(base, "sites", "a"), filepath.Join(base, "sites", "b"), filepath.Join(base, "other")
	for _, f := range []string{filepath.Join(a, "f"), filepath.Join(a, ".env"), filepath.Join(b, "one"), filepath.Join(b, "two"), filepath.Join(b, "sub", "x"), filepath.Join(other, "o")} {
		mkFile(t, f)
	}
	mkLink(t, b, filepath.Join(a, "b"))
	mkLink(t, other, filepath.Join(a, "o"))
	in := func(rel ...string) []string {
		out := []string{}
		for _, r := range rel {
			out = append(out, filepath.Join(a, r))
		}
		return out
	}
	rb, ro := resolved(b), resolved(other)
	all := in("f", "b/one", "b/two", "b/sub/x", "o/o")
	folders := []string{rb, filepath.Join(rb, "sub"), ro}
	for i, c := range []struct {
		paths []string
		sudo  bool
		ok    []string
		is    error
		ask   []string
	}{
		{in("b/one", ".env"), false, nil, ErrSudo, nil},
		{in("b/one", "o/o"), false, nil, ErrSudo, nil},
		{in("b/one", "gone"), true, nil, ErrNotFound, nil},
		{all, true, nil, nil, folders},
		{all, true, folders[:1], nil, folders[1:]},
		{all, true, []string{"/", base, filepath.Join(rb, "one")}, nil, folders},
	} {
		if _, err := s.Delete(c.paths, true, c.sudo, "admin", c.ok...); c.is != nil && !errors.Is(err, c.is) || c.is == nil && !asks(err, c.ask...) {
			t.Fatalf("step %d: %v", i, err)
		}
		for _, p := range all {
			if !present(p) {
				t.Fatalf("step %d: %s is gone", i, p)
			}
		}
	}
	if _, err := s.Delete(all, true, true, "admin", folders...); err != nil {
		t.Fatal(err)
	}
	for _, p := range all {
		if present(p) {
			t.Fatalf("%s stays", p)
		}
	}

	mkFile(t, filepath.Join(b, "one"))
	from, to := filepath.Join(a, "b", "one"), filepath.Join(a, "o", "two")
	target := filepath.Join(ro, "two")
	if err := s.Move(from, to, false, false); !errors.Is(err, ErrSudo) {
		t.Fatalf("move without sudo: %v", err)
	}
	if err := s.Move(from, to, false, true); !asks(err, rb, target) {
		t.Fatalf("move: %v", err)
	}
	if err := s.Move(from, to, false, true, target); !asks(err, rb) {
		t.Fatalf("move with one answer: %v", err)
	}
	if err := s.Move(from, to, false, true, rb, target); err != nil || !present(target) || present(from) {
		t.Fatalf("move confirmed: %v", err)
	}
	if err := s.Copy(filepath.Join(a, "o", "two"), filepath.Join(a, "copy"), false, true); err != nil {
		t.Fatalf("copy from behind a link: %v", err)
	}
	if err := s.PrepareArchive(&ArchiveParams{Paths: []string{filepath.Join(a, "o", "two")}, Dest: filepath.Join(a, "x.zip"), Format: "zip"}, true); err != nil {
		t.Fatalf("archive from behind a link: %v", err)
	}
}

func TestFileManagerStepsThroughALink(t *testing.T) {
	s, base := newTestService(t)
	a, b := filepath.Join(base, "sites", "a"), filepath.Join(base, "sites", "b")
	mkFile(t, filepath.Join(a, "own"))
	mkFile(t, filepath.Join(b, "f"))
	link := filepath.Join(a, "link")
	mkLink(t, b, link)
	real := resolved(b)
	names := func(dir string) []string {
		des, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for _, d := range des {
			out = append(out, d.Name())
		}
		return out
	}
	var trashed string
	for i, step := range []struct {
		name      string
		run       func(ok ...string) error
		ask       []string
		inA, inB  []string
		trashSize int
	}{
		{
			"new folder", func(ok ...string) error { return s.Mkdir(filepath.Join(link, "d"), false, ok...) },
			[]string{filepath.Join(real, "d")},
			[]string{"link", "own"},
			[]string{"d", "f"},
			0,
		},
		{"rename", func(ok ...string) error {
			return s.Move(filepath.Join(link, "f"), filepath.Join(link, "g"), false, false, ok...)
		}, []string{real, filepath.Join(real, "g")}, []string{"link", "own"}, []string{"d", "g"}, 0},
		{"permissions", func(ok ...string) error {
			return s.Chmod([]string{filepath.Join(link, "d"), filepath.Join(link, "g")}, "0640", "0750", true, false, ok...)
		}, []string{real}, []string{"link", "own"}, []string{"d", "g"}, 0},
		{"move out", func(ok ...string) error {
			return s.Move(filepath.Join(link, "g"), filepath.Join(a, "g"), false, false, ok...)
		}, []string{real}, []string{"g", "link", "own"}, []string{"d"}, 0},
		{"move in", func(ok ...string) error {
			return s.Move(filepath.Join(a, "own"), filepath.Join(link, "own"), false, false, ok...)
		}, []string{filepath.Join(real, "own")}, []string{"g", "link"}, []string{"d", "own"}, 0},
		{"trash", func(ok ...string) error {
			ids, err := s.Delete([]string{filepath.Join(link, "own")}, false, false, "admin", ok...)
			if err == nil {
				trashed = ids[0]
			}
			return err
		}, []string{real}, []string{"g", "link"}, []string{"d"}, 1},
		{"restore", func(...string) error {
			_, err := s.Restore(trashed, false)
			return err
		}, nil, []string{"g", "link"}, []string{"d", "own"}, 0},
		{"delete the link", func(...string) error {
			_, err := s.Delete([]string{link}, false, false, "admin")
			return err
		}, nil, []string{"g"}, []string{"d", "own"}, 1},
		{"empty the trash", func(...string) error {
			_, err := s.EmptyTrashFor(false)
			return err
		}, nil, []string{"g"}, []string{"d", "own"}, 0},
	} {
		if step.ask != nil {
			wasA, wasB := names(a), names(b)
			if err := step.run(); !asks(err, step.ask...) {
				t.Fatalf("step %d, %s: %v", i, step.name, err)
			}
			if !slices.Equal(names(a), wasA) || !slices.Equal(names(b), wasB) {
				t.Fatalf("step %d, %s: changed before the answer", i, step.name)
			}
		}
		if err := step.run(step.ask...); err != nil {
			t.Fatalf("step %d, %s: %v", i, step.name, err)
		}
		items, err := s.Trash()
		if err != nil || !slices.Equal(names(a), step.inA) || !slices.Equal(names(b), step.inB) || len(items) != step.trashSize {
			t.Fatalf("step %d, %s: %v %v, %d in the trash (%v)", i, step.name, names(a), names(b), len(items), err)
		}
	}
	if st, err := os.Stat(filepath.Join(a, "g")); err != nil || st.Mode().Perm() != 0o640 {
		t.Fatalf("mode: %v %v", st, err)
	}
	if st, err := os.Stat(filepath.Join(b, "d")); err != nil || st.Mode() != fs.ModeDir|0o750 {
		t.Fatalf("folder mode: %v %v", st, err)
	}
}
