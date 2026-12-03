package backups

import (
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/backups/rclone"
)

func TestReadAsOf(t *testing.T) {
	f := newFakeS3()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	f.set(func(f *fakeS3) {
		f.versioning = "Enabled"
		f.lifecycle = lifecycleXML(ruleXML("hist", "", keepHidden30+abortUploads))
		f.allow = map[string]bool{"GetBucketVersioning": true, "GetLifecycleConfiguration": true, "GetBucketPolicy": true, "ListBucketVersions": true}
	})
	s := newTestService(t)
	ctx := t.Context()
	on, off := true, false
	s3in := func(protected *bool) BackupStorageInput {
		return BackupStorageInput{Name: "vault", Kind: KindS3, Provider: "s3-minio", Endpoint: srv.URL, Bucket: "bkt/backups", Region: "us-east-1", AccessKey: new("a"), SecretKey: new("b"), Protected: protected}
	}
	loc, err := s.CreateStorage(ctx, BackupStorageInput{Name: "loc", Kind: KindLocal, Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	vault, err := s.CreateStorage(ctx, s3in(&on))
	if err != nil {
		t.Fatal(err)
	}
	set, err := s.CreateSet(ctx, BackupSetInput{Name: "files", Spec: BackupSetSpec{Sources: []BackupSource{{Kind: SourcePanel}}, Storages: []string{loc.ID, vault.ID}, Keep: BackupKeep{Daily: 7}}})
	if err != nil {
		t.Fatal(err)
	}
	arch, err := s.CreateSet(ctx, BackupSetInput{Name: "arch", Spec: BackupSetSpec{Format: FormatArchive, Sources: []BackupSource{{Kind: SourcePath, Path: "/srv/data"}}, Storages: []string{vault.ID}, Keep: BackupKeep{Daily: 7}}})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Hour)
	stamp := at.UTC().Truncate(time.Second).Format(time.RFC3339)
	name := rclone.RemoteName(vault.ID)
	open := func(setID, storage string, at time.Time) (target, error) {
		t.Helper()
		row, err := s.setRow(ctx, setID)
		if err != nil {
			t.Fatal(err)
		}
		sp, err := setSpec(row)
		if err != nil {
			t.Fatal(err)
		}
		return s.targetOf(ctx, row, sp, storage, at)
	}
	history := func(step string, want map[string]bool) {
		t.Helper()
		w, err := s.WalgStorage(ctx, vault.ID, "pitr/pg1")
		if err != nil {
			t.Fatal(err)
		}
		if hides := slices.Contains(w.Env, "S3_ENABLE_VERSIONING=disabled"); w.History != want[vault.ID] || hides != want[vault.ID] {
			t.Fatalf("%s: wal-g history %v, hides instead of deleting versions %v", step, w.History, hides)
		}
		v, err := s.Set(ctx, set.ID)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]bool{}
		for _, r := range v.Repos {
			got[r.StorageID] = r.History
		}
		if got[loc.ID] != want[loc.ID] || got[vault.ID] != want[vault.ID] {
			t.Fatalf("%s: history %v", step, got)
		}
	}
	rejected := func(step, storage string, at time.Time) {
		t.Helper()
		if _, err := s.Snapshots(ctx, set.ID, storage, at); fieldOf(err) != "at" {
			t.Fatalf("%s: snapshots: %v", step, err)
		}
		in := BackupRestoreInput{Storage: storage, Snapshot: "0123abcd", Items: []string{SourcePanel}, Mode: "directory", At: &at}
		if err := s.PrepareRestore(ctx, set.ID, &in); fieldOf(err) != "at" {
			t.Fatalf("%s: restore: %v", step, err)
		}
	}
	live := func(step string) {
		t.Helper()
		tg, err := open(set.ID, vault.ID, time.Time{})
		defer tg.close()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(tg.repo.url, "s3:") || tg.repo.readOnly || slices.Contains(tg.repo.head(), "--no-lock") {
			t.Fatalf("%s: live repo %s %v", step, tg.repo.url, tg.repo.head())
		}
	}

	history("protected", map[string]bool{vault.ID: true})
	rejected("local storage", loc.ID, at)
	rejected("future", vault.ID, time.Now().Add(time.Hour))
	live("protected, now")

	tg, err := open(set.ID, vault.ID, at)
	if err != nil {
		t.Fatal(err)
	}
	r := tg.repo
	switch {
	case r.url != "rclone:"+name+":bkt/backups/"+set.ID:
		t.Fatalf("view url %s", r.url)
	case !r.rclone || !r.readOnly || !slices.Contains(r.head(), "--no-lock"):
		t.Fatalf("view repo is writable: %+v %v", r, r.head())
	case !slices.Contains(r.env, "RCLONE_CONFIG_"+strings.ToUpper(name)+"_VERSION_AT="+stamp):
		t.Fatalf("view env has no version_at: %v", r.env)
	case !slices.Contains(r.env, "RESTIC_CACHE_DIR="+s.backupsDir("cache-at")):
		t.Fatalf("view shares the live cache: %v", r.env)
	}
	tg.close()

	if err := os.MkdirAll(s.deps.Tools.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.deps.Tools.Path(CurrentRclone()), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	tg, err = open(arch.ID, vault.ID, at)
	if err != nil {
		t.Fatal(err)
	}
	rs, ok := tg.obj.(*rcloneStore)
	if !ok || rs.root != name+":bkt/backups/" || !slices.Contains(rs.env, "RCLONE_CONFIG_"+strings.ToUpper(name)+"_VERSION_AT="+stamp) {
		t.Fatalf("archive view: %T %+v", tg.obj, tg.obj)
	}
	tg.close()
	tg, err = open(arch.ID, vault.ID, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := tg.obj.(*s3Store); !ok {
		t.Fatalf("live archive store %T", tg.obj)
	}
	tg.close()

	if _, err := s.UpdateStorage(ctx, vault.ID, s3in(&off)); err != nil {
		t.Fatal(err)
	}
	history("protection off", map[string]bool{})
	rejected("protection off", vault.ID, at)
	live("protection off, now")
	if _, err := s.UpdateStorage(ctx, vault.ID, s3in(&on)); err != nil {
		t.Fatal(err)
	}
	history("protection on again", map[string]bool{vault.ID: true})
	if _, err := open(set.ID, vault.ID, at); err != nil {
		t.Fatalf("protection on again: %v", err)
	}
}
