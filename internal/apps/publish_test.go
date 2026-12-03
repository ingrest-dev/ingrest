package apps

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestPublishTreeReplay(t *testing.T) {
	base := t.TempDir()
	final := filepath.Join(base, "7-abc")
	tmp := filepath.Join(base, ".7-abc")
	stage := func(content string, link string) {
		t.Helper()
		if err := os.MkdirAll(tmp, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tmp, "index.html"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if link != "" {
			if err := os.Symlink(link, filepath.Join(tmp, "l")); err != nil {
				t.Fatal(err)
			}
		}
	}
	check := func(step, want string) {
		t.Helper()
		if _, err := os.Lstat(tmp); !os.IsNotExist(err) {
			t.Fatalf("%s: the staging folder stayed: %v", step, err)
		}
		got, err := os.ReadFile(filepath.Join(final, "index.html"))
		if want == "" {
			if !os.IsNotExist(err) {
				t.Fatalf("%s: a release appeared: %q %v", step, got, err)
			}
			return
		}
		if err != nil || string(got) != want {
			t.Fatalf("%s: release has %q %v", step, got, err)
		}
		fi, err := os.Stat(filepath.Join(final, "index.html"))
		if err != nil || fi.Mode().Perm()&0o044 != 0o044 {
			t.Fatalf("%s: release file is not readable: %v %v", step, fi.Mode(), err)
		}
	}
	steps := []struct {
		name, content, link, want string
		fail                      bool
	}{
		{"link outside on the first build", "v0", "/etc/passwd", "", true},
		{"first build", "v1", "", "v1", false},
		{"link outside keeps the release", "v2", "../../outside", "v1", true},
		{"inner link", "v3", "index.html", "v3", false},
		{"rebuild of the same release", "v4", "", "v4", false},
	}
	for _, st := range steps {
		stage(st.content, st.link)
		err := publishTree(tmp, final)
		if (err != nil) != st.fail {
			t.Fatalf("%s: %v", st.name, err)
		}
		check(st.name, st.want)
	}
	left, _ := os.ReadDir(base)
	names := []string{}
	for _, e := range left {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{"7-abc"}) {
		t.Fatalf("left in releases: %v", names)
	}
}
