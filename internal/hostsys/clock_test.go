package hostsys

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTimeServiceIn(t *testing.T) {
	etc, lib := t.TempDir(), t.TempDir()
	dirs := []string{etc, lib}
	if timeServiceIn(dirs) {
		t.Fatal("empty dirs report a service")
	}
	if err := os.WriteFile(filepath.Join(lib, "systemd-timedated.service"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if timeServiceIn(dirs) {
		t.Fatal("timedated is not a sync service")
	}
	if err := os.WriteFile(filepath.Join(lib, "chrony.service"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if !timeServiceIn(dirs) {
		t.Fatal("chrony not found")
	}
}
