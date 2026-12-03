package storetest

import (
	"path/filepath"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/store"
)

func TestCopiesAreMigratedAndIndependent(t *testing.T) {
	a, b := Open(t), Open(t)
	for _, st := range []*store.Store{a, b} {
		v, err := st.SchemaVersion(t.Context())
		if err != nil || v != store.NewestMigration() {
			t.Fatalf("schema %d, want %d: %v", v, store.NewestMigration(), err)
		}
	}
	if _, err := a.DB.ExecContext(t.Context(), "INSERT INTO settings (key, value, updated_at) VALUES ('storetest', '1', CURRENT_TIMESTAMP)"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := b.DB.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM settings WHERE key = 'storetest'").Scan(&n); err != nil || n != 0 {
		t.Fatalf("copy sees another copy's row: %d %v", n, err)
	}
	if err := a.DB.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM settings WHERE key = 'storetest'").Scan(&n); err != nil || n != 1 {
		t.Fatalf("own row lost: %d %v", n, err)
	}
}

func TestSeedReopensWithoutMigrating(t *testing.T) {
	path := filepath.Join(t.TempDir(), "panel.db")
	Seed(t, path)
	st, err := store.OpenMigrated(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var fk int
	if err := st.DB.QueryRowContext(t.Context(), "PRAGMA foreign_keys").Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("foreign keys %d: %v", fk, err)
	}
}
