package backups

import (
	"testing"
)

func TestStorageReadErrorsAreNotEmpty(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	st, err := s.CreateStorage(ctx, BackupStorageInput{Name: "s3", Kind: KindS3, Endpoint: "https://s3.example.com", Bucket: "bkt", Region: "eu", AccessKey: new("AK"), SecretKey: new("s3-secret")})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.MarkStorageAccessExported(ctx); err != nil {
		t.Fatal(err)
	}
	if got := s.StorageAccessState(ctx); got.Stale || !got.Needed {
		t.Fatalf("exported: %+v", got)
	}
	rename := func(from, to string) {
		t.Helper()
		if _, err := s.deps.Store.DB.ExecContext(ctx, "ALTER TABLE "+from+" RENAME TO "+to); err != nil {
			t.Fatal(err)
		}
	}
	rename("backup_repos", "backup_repos_gone")
	if v, err := s.Storage(ctx, st.ID); err == nil {
		t.Fatalf("storage with unreadable repos: %+v", v)
	}
	rename("backup_repos_gone", "backup_repos")
	rename("backup_storages", "backup_storages_gone")
	if got := s.StorageAccessState(ctx); !got.Stale || !got.Needed {
		t.Fatalf("unreadable storages hide the export warning: %+v", got)
	}
}
