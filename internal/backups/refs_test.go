package backups

import (
	"errors"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestHeldRefsKeepStorageDeleteWaiting(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	st, err := s.CreateStorage(ctx, BackupStorageInput{Name: "rest", Kind: KindREST, Endpoint: "https://rest.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	release := s.HoldRefs()
	deleted := make(chan error, 1)
	go func() {
		_, err := s.DeleteStorage(ctx, st.ID)
		deleted <- err
	}()
	select {
	case err := <-deleted:
		release()
		t.Fatalf("storage delete ran while refs were held: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	now := store.Now()
	if err := s.deps.Store.Q.InsertBackupSet(ctx, db.InsertBackupSetParams{
		ID: "01a16e00-0000-7000-8000-0000000000b1", NodeID: store.LocalNode, Name: "late",
		Spec: `{"sources":[{"kind":"panel"}],"storages":["` + st.ID + `"],"keep":{"weekly":4}}`, Password: []byte("x"), Enabled: 1, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	release()
	if err := <-deleted; !errors.Is(err, ErrInUse) {
		t.Fatalf("delete after a set took the storage: %v", err)
	}
}
