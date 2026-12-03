package rootless

import (
	"os"
	"path/filepath"
	"testing"
)

func TestModuleConfReadableAndAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ingrest-rootless.conf")
	check := func(step string) {
		t.Helper()
		if err := writeModuleConf(path); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		fi, err := os.Stat(path)
		if err != nil || fi.Mode().Perm() != 0o644 {
			t.Fatalf("%s: mode %v %v", step, fi.Mode(), err)
		}
		if b, _ := os.ReadFile(path); string(b) != "br_netfilter\n" {
			t.Fatalf("%s: content %q", step, b)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 1 {
			t.Fatalf("%s: files %v", step, entries)
		}
	}
	check("fresh")
	check("unchanged")
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	check("private file from an older panel")
	if err := os.WriteFile(path, []byte("overlay\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	check("other content")
}
