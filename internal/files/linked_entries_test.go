package files

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func mkLink(t *testing.T, to, path string) {
	t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.RemoveAll(path), os.Symlink(to, path)); err != nil {
		t.Fatal(err)
	}
}

func asks(err error, reals ...string) bool {
	var le *LinkedError
	return errors.As(err, &le) && slices.Contains(reals, le.Real)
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
		_ = os.Remove(resolved(typed))
	}
	if _, err := s.Write(at("a/file"), "y", "", false, false); !asks(err, filepath.Join(resolved(sites), "b/pub/x")) {
		t.Errorf("a linked file: %v", err)
	}
}
