package containers

import (
	"os"
	"os/user"
	"path/filepath"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/engine"
)

func TestRootlessOwnership(t *testing.T) {
	me, err := user.Current()
	if err != nil || me.Uid == "0" {
		t.Skip("needs a non-root user")
	}
	dir := t.TempDir()
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !ownedBy("docker", fi) || !ownedBy("docker@"+me.Username, fi) || ownedBy("docker@nobody", fi) {
		t.Fatal("ownership check")
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink("/etc", link); err != nil {
		t.Fatal(err)
	}
	if got := mountpoint("docker@"+me.Username, link); got != "" {
		t.Fatalf("mountpoint through a symlink = %q", got)
	}
	if got := mountpoint("docker@"+me.Username, dir); got != dir {
		t.Fatalf("own mountpoint = %q", got)
	}
	if got := mountpoint("docker", "/etc"); got != "/etc" {
		t.Fatalf("rootful mountpoint = %q", got)
	}
	sub := filepath.Join(dir, "subuid")
	if err := os.WriteFile(sub, []byte("other:1:5\n"+me.Username+":100000:65536\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := engine.SubRanges(sub, me.Username, me.Uid); len(r) != 1 || r[0].Start != 100000 || r[0].Count != 65536 {
		t.Fatalf("ranges = %+v", r)
	}
}
