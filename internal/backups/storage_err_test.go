package backups

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
)

func TestStorageReadErrorsAreBadGateway(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "store")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := s.CreateStorage(ctx, BackupStorageInput{Name: "disk", Kind: KindLocal, Path: dir})
	if err != nil {
		t.Fatal(err)
	}
	set, err := s.CreateSet(ctx, BackupSetInput{Name: "files", Spec: BackupSetSpec{Format: FormatArchive, Sources: []BackupSource{{Kind: SourcePanel}}, Storages: []string{st.ID}, Keep: BackupKeep{Daily: 7}}})
	if err != nil {
		t.Fatal(err)
	}
	status := func(err error) int {
		var ae *api.Error
		if !errors.As(apiErr(err), &ae) {
			return http.StatusInternalServerError
		}
		return ae.Status
	}
	if snaps, err := s.Snapshots(ctx, set.ID, st.ID, time.Time{}); err != nil || len(snaps) != 0 {
		t.Fatalf("reachable empty storage: %v %v", snaps, err)
	}
	if _, _, err := s.Contents(ctx, set.ID, st.ID, "../x", time.Time{}); status(err) != http.StatusUnprocessableEntity {
		t.Fatalf("bad snapshot id: %v", err)
	}
	snap := filepath.Join(dir, set.ID, "20261108T090039Z")
	if err := os.MkdirAll(snap, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(snap, archiveManifest), []byte(`{"items": [`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err = s.Contents(ctx, set.ID, st.ID, "20261108T090039Z", time.Time{})
	if ae := (*api.Error)(nil); !errors.As(apiErr(err), &ae) || ae.Status != http.StatusBadGateway || ae.Code != "snapshot_damaged" {
		t.Fatalf("damaged manifest: %v", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = s.Snapshots(ctx, set.ID, st.ID, time.Time{})
	if status(err) != http.StatusBadGateway || !strings.Contains(err.Error(), "storage disk: ") {
		t.Fatalf("broken storage: %d %v", status(err), err)
	}
	if _, _, err := s.Contents(ctx, set.ID, st.ID, "20261108T090039Z", time.Time{}); status(err) != http.StatusBadGateway {
		t.Fatalf("broken storage contents: %d %v", status(err), err)
	}
	if _, err := s.Snapshots(ctx, set.ID, "01960000-0000-7000-8000-000000000001", time.Time{}); status(err) != http.StatusUnprocessableEntity {
		t.Fatalf("storage outside the set: %d %v", status(err), err)
	}
	if err := s.deps.Store.Q.DeleteBackupStorage(ctx, st.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Snapshots(ctx, set.ID, st.ID, time.Time{}); status(err) != http.StatusNotFound {
		t.Fatalf("storage row gone: %d %v", status(err), err)
	}
}

func TestStorageErrPassesThroughNonStorageErrors(t *testing.T) {
	v := storageView{id: "01960000-0000-7000-8000-000000000002", name: "disk"}
	plain := errors.New("sealed value does not open")
	if err := storageErr(storageView{}, plain); !errors.Is(err, plain) || errors.As(err, new(*StorageError)) {
		t.Fatalf("no view: %v", err)
	}
	if err := storageErr(v, fmt.Errorf("cache: %w", syscall.ENOSPC)); errors.As(err, new(*StorageError)) {
		t.Fatalf("panel disk full: %v", err)
	}
	if err := storageErr(v, invalid("snapshot", "no such snapshot")); errors.As(err, new(*StorageError)) {
		t.Fatalf("field error: %v", err)
	}
	full := storageErr(v, &ResticError{Code: 1, Stderr: "Fatal: unable to save cache: write /cache/x: no space left on device"})
	if !errors.Is(full, syscall.ENOSPC) || errors.As(full, new(*StorageError)) {
		t.Fatalf("restic on a full panel disk: %v", full)
	}
	err := storageErr(v, &ResticError{Code: 1, Stderr: "Fatal: unable to open repository"})
	var se *StorageError
	if !errors.As(err, &se) || se.Storage != "disk" || exitCode(err) != 1 {
		t.Fatalf("restic error: %v", err)
	}
}

type cutStore struct {
	objStore
	data string
}

type cutReader struct{ r io.Reader }

func (c cutReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if err == io.EOF {
		return n, io.ErrUnexpectedEOF
	}
	return n, err
}

func (c cutStore) Open(context.Context, string) (io.ReadCloser, error) {
	return io.NopCloser(cutReader{strings.NewReader(c.data)}), nil
}

func TestArchiveManifestDamage(t *testing.T) {
	ctx := t.Context()
	if _, err := readArchiveManifest(ctx, cutStore{data: `{"items": []}`}, "s", "20261108T090039Z", nil); err == nil || errors.Is(err, ErrDamaged) {
		t.Fatalf("cut read is not damage: %v", err)
	}
	dir := t.TempDir()
	snap := filepath.Join(dir, "s", "20261108T090039Z")
	if err := os.MkdirAll(snap, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"", `{"items": [`, `{"items": 5}`, strings.Repeat(" ", 16<<20+1)} {
		if err := os.WriteFile(filepath.Join(snap, archiveManifest), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := readArchiveManifest(ctx, localStore{root: dir}, "s", "20261108T090039Z", nil)
		if !errors.Is(err, ErrDamaged) {
			t.Fatalf("manifest %.40q: %v", body, err)
		}
		if ae := (*api.Error)(nil); !errors.As(apiErr(err), &ae) || ae.Code != "snapshot_damaged" {
			t.Fatalf("manifest %.40q without storage: %v", body, apiErr(err))
		}
	}
}
