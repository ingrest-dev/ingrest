package fsutil

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func mode(t *testing.T, p string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

func TestMkdirUnderSequence(t *testing.T) {
	old := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(old) })
	root := filepath.Join(t.TempDir(), "acme")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	well := filepath.Join(root, ".well-known")
	dir := filepath.Join(well, "acme-challenge")
	expect := func(step string) {
		t.Helper()
		for _, p := range []string{well, dir} {
			if m := mode(t, p); m != 0o755 {
				t.Fatalf("%s: %s is %o", step, p, m)
			}
		}
		if m := mode(t, root); m != 0o700 {
			t.Fatalf("%s: root changed to %o", step, m)
		}
	}
	steps := []struct {
		name   string
		before func()
	}{
		{"fresh", func() {}},
		{"again", func() {}},
		{"left private by an old build", func() {
			_ = os.Chmod(well, 0o700)
			_ = os.Chmod(dir, 0o700)
		}},
		{"inner removed", func() { _ = os.Remove(dir) }},
		{"all removed", func() { _ = os.RemoveAll(well) }},
	}
	for _, s := range steps {
		s.before()
		if err := MkdirUnder(root, dir, 0o755); err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		expect(s.name)
	}
}

func TestMkdirUnderRefusesOutside(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{root, filepath.Dir(root), filepath.Join(root, "..", "x"), "/etc"} {
		if err := MkdirUnder(root, d, 0o755); err == nil {
			t.Fatalf("%s: accepted", d)
		}
	}
}

func TestWithin(t *testing.T) {
	for _, c := range []struct {
		root, p string
		want    bool
	}{
		{"/srv", "/srv", true},
		{"/srv", "/srv/a", true},
		{"/srv/", "/srv/a", true},
		{"/srv", "/srv/a/", true},
		{"/srv", "/srv2", false},
		{"/srv", "/sr", false},
		{"/srv", "/srv/../etc", false},
		{"/srv/a/..", "/srv/b", true},
		{"/", "/x", true},
		{"/", "/", true},
		{"/", "x", false},
		{"", "/x", false},
		{"/x", "", false},
	} {
		if got := Within(c.root, c.p); got != c.want {
			t.Errorf("Within(%q, %q) = %v, want %v", c.root, c.p, got, c.want)
		}
	}
}
