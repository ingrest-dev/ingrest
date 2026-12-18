package backups

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestExportSavedTracksWhatTheTextHolds(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	st, err := s.CreateStorage(ctx, BackupStorageInput{Name: "s3", Kind: KindS3, Endpoint: "https://s3.example.com", Bucket: "bucket", AccessKey: ptr("AKIAEXAMPLE"), SecretKey: ptr("secret")})
	if err != nil {
		t.Fatal(err)
	}
	spec := BackupSetSpec{Sources: []BackupSource{{Kind: SourcePanel}}, Storages: []string{st.ID}, Keep: BackupKeep{Daily: 7}}
	a, err := s.CreateSet(ctx, BackupSetInput{Name: "a", Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	state := func(step string, stale bool) {
		t.Helper()
		if ks := s.KeysState(ctx); ks.Stale != stale {
			t.Fatalf("%s: keys %+v, want stale %v", step, ks, stale)
		}
	}
	export := func() *BackupExport {
		t.Helper()
		out, err := s.Export(ctx, exportKeys)
		if err != nil || !out.Complete || out.Version == "" {
			t.Fatalf("export %+v %v", out, err)
		}
		return out
	}
	save := func(out *BackupExport) {
		t.Helper()
		if err := s.MarkExportSaved(ctx, exportKeys, out.Version); err != nil {
			t.Fatal(err)
		}
	}
	bump := func(id string) {
		t.Helper()
		if _, err := s.deps.Store.DB.ExecContext(ctx, "UPDATE backup_sets SET spec = spec || ' ' WHERE id = ?", id); err != nil {
			t.Fatal(err)
		}
	}

	state("never exported", true)
	first := export()
	state("shown, not saved", true)
	bump(a.ID)
	save(first)
	state("set changed after the text was read", true)

	second := export()
	save(second)
	state("saved", false)
	if ks := s.KeysState(ctx); ks.ExportedAt == nil || !ks.ExportedAt.Equal(second.GeneratedAt) {
		t.Fatalf("exported_at %+v, want %s", ks, second.GeneratedAt)
	}

	b, err := s.CreateSet(ctx, BackupSetInput{Name: "b", Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	state("new set", true)
	third := export()
	if !strings.Contains(third.Text, b.ID) {
		t.Fatal("new set missing from the text")
	}
	save(third)
	state("saved right after the change", false)
	save(second)
	state("an older text saved later", false)

	if _, err := s.DeleteSet(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	state("set deleted", false)

	if _, err := s.deps.Store.DB.ExecContext(ctx, "UPDATE backup_sets SET spec = '{' WHERE id = ?", a.ID); err != nil {
		t.Fatal(err)
	}
	broken, err := s.Export(ctx, exportKeys)
	if err != nil || broken.Complete {
		t.Fatalf("export with an unreadable set %+v %v", broken, err)
	}
	if err := s.MarkExportSaved(ctx, exportKeys, broken.Version); !errors.Is(err, ErrExportIncomplete) {
		t.Fatalf("incomplete text marked: %v", err)
	}
	if err := s.MarkExportSaved(ctx, exportKeys, "f00d"); !errors.Is(err, ErrExportExpired) {
		t.Fatalf("unknown version: %v", err)
	}
	if err := s.MarkExportSaved(ctx, exportAccess, third.Version); !errors.Is(err, ErrExportExpired) {
		t.Fatalf("version of another kind: %v", err)
	}
	if _, err := s.Export(ctx, "other"); fieldOf(err) != "kind" {
		t.Fatalf("unknown kind: %v", err)
	}
	if err := s.MarkExportSaved(ctx, "other", third.Version); fieldOf(err) != "kind" {
		t.Fatalf("unknown kind: %v", err)
	}
}

func TestExportStorageAccessAndDownloads(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	st, err := s.CreateStorage(ctx, BackupStorageInput{Name: "s3", Kind: KindS3, Endpoint: "https://s3.example.com", Bucket: "bucket", AccessKey: ptr("AKIAEXAMPLE"), SecretKey: ptr("secret")})
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.Export(ctx, exportAccess)
	if err != nil || !strings.Contains(out.Text, "secret_access_key") {
		t.Fatalf("access %+v %v", out, err)
	}
	if as := s.StorageAccessState(ctx); !as.Stale || !as.Needed || as.ExportedAt != nil {
		t.Fatalf("shown, not saved: %+v", as)
	}
	if err := s.MarkExportSaved(ctx, exportAccess, out.Version); err != nil {
		t.Fatal(err)
	}
	if as := s.StorageAccessState(ctx); as.Stale || as.ExportedAt == nil {
		t.Fatalf("saved: %+v", as)
	}
	if _, err := s.deps.Store.DB.ExecContext(ctx, "UPDATE backup_storages SET name = name || 'x' WHERE id = ?", st.ID); err != nil {
		t.Fatal(err)
	}
	if as := s.StorageAccessState(ctx); !as.Stale {
		t.Fatalf("storage changed: %+v", as)
	}

	if _, err := s.CreateSet(ctx, BackupSetInput{Name: "a", Spec: BackupSetSpec{Sources: []BackupSource{{Kind: SourcePanel}}, Storages: []string{st.ID}, Keep: BackupKeep{Daily: 7}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ExportKeys(ctx); err != nil {
		t.Fatal(err)
	}
	if ks := s.KeysState(ctx); ks.Stale || ks.ExportedAt == nil {
		t.Fatalf("download marks with what it holds: %+v", ks)
	}

	for _, k := range []string{keysSetting, keysInputsSetting} {
		if err := s.deps.Store.Q.DeleteSetting(ctx, k); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.deps.Store.Q.SetSetting(ctx, db.SetSettingParams{Key: keysSetting, Value: time.Now().Add(time.Hour).UTC().Format(time.RFC3339), UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if ks := s.KeysState(ctx); ks.Stale || ks.ExportedAt == nil {
		t.Fatalf("a mark from an older panel is read by time: %+v", ks)
	}
}

func TestExportRegistryKeepsTheNewest(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	base := time.Now()
	var versions []string
	for i := range exportKeep + 1 {
		s.now = func() time.Time { return base.Add(time.Duration(i) * time.Second) }
		out, err := s.Export(ctx, exportAccess)
		if err != nil {
			t.Fatal(err)
		}
		versions = append(versions, out.Version)
	}
	if err := s.MarkExportSaved(ctx, exportAccess, versions[0]); !errors.Is(err, ErrExportExpired) {
		t.Fatalf("oldest kept: %v", err)
	}
	if err := s.MarkExportSaved(ctx, exportAccess, versions[exportKeep]); err != nil {
		t.Fatalf("newest: %v", err)
	}
	s.now = func() time.Time { return base.Add(exportTTL + time.Hour) }
	if _, err := s.Export(ctx, exportAccess); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkExportSaved(ctx, exportAccess, versions[exportKeep-1]); !errors.Is(err, ErrExportExpired) {
		t.Fatalf("expired text kept: %v", err)
	}
}

func TestExportSavesAtOnceKeepTheNewest(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	older := &exportIssue{kind: exportKeys, at: base, complete: true, inputs: []string{"set:a#1"}}
	newer := &exportIssue{kind: exportKeys, at: base.Add(time.Second), complete: true, inputs: []string{"set:b#2"}}
	for range 40 {
		for _, k := range []string{keysSetting, keysInputsSetting} {
			if err := s.deps.Store.Q.DeleteSetting(ctx, k); err != nil {
				t.Fatal(err)
			}
		}
		errs := make(chan error, 2)
		for _, iss := range []*exportIssue{older, newer} {
			go func() { errs <- s.markExport(ctx, iss) }()
		}
		for range 2 {
			if err := <-errs; err != nil {
				t.Fatal(err)
			}
		}
		at := s.exportedAt(ctx, keysSetting)
		raw, err := s.deps.Store.Q.GetSetting(ctx, keysInputsSetting)
		if err != nil || at == nil || !at.Equal(newer.at) || raw != `["set:b#2"]` {
			t.Fatalf("saved %v %q %v, want the newer text", at, raw, err)
		}
	}
}

func TestExportRegistryHoldsNoText(t *testing.T) {
	s := newTestService(t)
	out, err := s.Export(t.Context(), exportKeys)
	if err != nil || out.Text == "" {
		t.Fatalf("export %+v %v", out, err)
	}
	for _, iss := range s.exports.issued {
		if len(iss.text) != 0 {
			t.Fatal("registry keeps the exported text")
		}
	}
}
