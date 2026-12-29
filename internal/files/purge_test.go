package files

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func mkFile(t *testing.T, path string) {
	t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(filepath.Base(path)), 0o644)); err != nil {
		t.Fatal(err)
	}
}

func TestPurgingSecretsNeedsSudo(t *testing.T) {
	s, base := newTestService(t)
	site := filepath.Join(base, "sites", "a")
	for i, rel := range []string{".env", ".env.local", ".env.d/key", "config/.env"} {
		plain, secret := filepath.Join(site, "note"), filepath.Join(site, rel)
		mkFile(t, plain)
		mkFile(t, secret)
		if _, err := s.Delete([]string{secret}, false, false, "admin"); !errors.Is(err, ErrSudo) {
			t.Fatalf("round %d: deleted without sudo: %v", i, err)
		}
		ids, err := s.Delete([]string{plain, secret}, false, true, "admin")
		if err != nil {
			t.Fatal(err)
		}
		left := func(want int) {
			t.Helper()
			if items, err := s.Trash(); err != nil || len(items) != want {
				t.Fatalf("%s: %d items left, want %d (%v)", rel, len(items), want, err)
			}
		}
		if _, err := s.EmptyTrashFor(false); !errors.Is(err, ErrSudo) {
			t.Fatalf("%s: emptied without sudo: %v", rel, err)
		}
		left(2)
		if err := s.Purge(ids[1], false); !errors.Is(err, ErrSudo) {
			t.Fatalf("%s: purged without sudo: %v", rel, err)
		}
		left(2)
		if err := s.Purge(ids[0], false); err != nil {
			t.Fatalf("%s: a plain file: %v", rel, err)
		}
		left(1)
		if i%2 == 0 {
			err = s.Purge(ids[1], true)
		} else {
			_, err = s.EmptyTrash()
		}
		if err != nil {
			t.Fatalf("%s with sudo: %v", rel, err)
		}
		left(0)
		if n, err := s.EmptyTrashFor(false); err != nil || n != 0 {
			t.Fatalf("%s: empty trash: %d %v", rel, n, err)
		}
	}
}
