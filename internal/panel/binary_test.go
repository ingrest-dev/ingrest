package panel

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/version"
)

func afterRestart(t *testing.T, svc *Service, v string, fn func(*Service)) {
	t.Helper()
	oldV := version.Version
	version.Version = v
	defer func() { version.Version = oldV }()
	fn(NewService(svc.d))
}

func TestBinaryFirstSeenSequence(t *testing.T) {
	svc, _, _, _ := newTest(t)
	dir := t.TempDir()
	bin, self := filepath.Join(dir, "ingrest"), filepath.Join(dir, "self")
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(bin, "build one")
	write(self, "build one")
	svc.d.Binary = bin
	oldSelf, oldV, oldBuilt := selfExe, version.Version, version.Built
	selfExe, version.Version, version.Built = self, "1.0.0-dev.5.gabc.dirty", "100"
	t.Cleanup(func() { selfExe, version.Version, version.Built = oldSelf, oldV, oldBuilt })
	check := func(step string, want bool) {
		t.Helper()
		st, err := svc.CheckBinary(t.Context())
		if err != nil || st.Changed != want || st.Version != version.Version {
			t.Fatalf("%s: %+v %v, want changed %v", step, st, err, want)
		}
	}
	check("first start trusts the running binary", false)
	check("unchanged", false)
	write(bin, "build one, patched")
	check("the file on disk was replaced", true)
	check("still replaced", true)
	write(bin, "build one")
	check("restored", false)

	write(bin, "build two")
	check("a dev deploy before the restart is a change", true)
	write(self, "build two")
	version.Built = "200"
	check("after the restart the same version string with a new build is trusted", false)

	write(self, "running")
	write(bin, "something else")
	version.Version, version.Built = "1.0.1", "300"
	check("first seen compares the running binary, not the file", true)
}
