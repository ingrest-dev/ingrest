package app

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
)

func TestLiveSecretsCoverPrivateKeys(t *testing.T) {
	a, _ := newTestApp(t)
	secrets := liveSecrets(a.Config, a.Edge.Paths().Certs)
	if err := os.MkdirAll(filepath.Join(a.Edge.Paths().Certs, "site"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.Edge.Paths().Certs, "site", "privkey.pem"), []byte("PRIVATE KEY"), 0o600); err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, root := range []string{a.Config.Dir(), a.Config.Paths.Data, a.Config.Paths.Edge} {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() {
				return err
			}
			b, err := os.ReadFile(p)
			if err != nil || !bytes.Contains(b, []byte("PRIVATE KEY")) || bytes.HasPrefix(b, []byte("SQLite format")) {
				return err
			}
			found[filepath.Base(filepath.Dir(p))] = true
			if !slices.ContainsFunc(secrets, func(s string) bool { return s != "" && fsutil.Within(s, p) }) {
				t.Errorf("%s is not among the live secrets", p)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []string{"agent", "controller", "site"} {
		if !found[want] {
			t.Errorf("no key found in %s: %v", want, found)
		}
	}
}
