package backups

import (
	"archive/tar"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestPanelSourceStaysOffPlainArchives(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	mk := func(in BackupStorageInput) string {
		t.Helper()
		st, err := s.CreateStorage(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return st.ID
	}
	local := mk(BackupStorageInput{Name: "disk", Kind: KindLocal, Path: "/srv/bk"})
	s3 := mk(BackupStorageInput{Name: "s3", Kind: KindS3, Endpoint: "https://s3.example.com", Bucket: "bucket", AccessKey: ptr("AK"), SecretKey: ptr("SK")})
	sftp := mk(BackupStorageInput{Name: "sftp", Kind: KindSFTP, Host: "10.0.0.2", User: "backup", Path: "repos"})
	crypt := mk(BackupStorageInput{Name: "dav-crypt", Kind: KindRclone, Provider: "webdav", Path: "a", Encrypt: ptr(true), Options: map[string]string{"url": "https://dav.example.com"}})
	open := mk(BackupStorageInput{Name: "dav-open", Kind: KindRclone, Provider: "webdav", Path: "b", Encrypt: ptr(false), Options: map[string]string{"url": "https://dav.example.com"}})

	panel := []BackupSource{{Kind: SourcePanel}}
	files := []BackupSource{{Kind: SourcePath, Path: "/srv/data"}}
	spec := func(format string, src []BackupSource, storages ...string) BackupSetSpec {
		return BackupSetSpec{Format: format, Sources: src, Storages: storages, Keep: BackupKeep{Daily: 1}}
	}
	set, err := s.CreateSet(ctx, BackupSetInput{Name: "panel", Spec: spec(FormatArchive, panel, local, crypt)})
	if err != nil {
		t.Fatal(err)
	}
	steps := []struct {
		name  string
		spec  BackupSetSpec
		field string
	}{
		{"add s3", spec(FormatArchive, panel, local, s3), "spec.sources[0]"},
		{"sftp only", spec(FormatArchive, panel, sftp), "spec.sources[0]"},
		{"open rclone", spec(FormatArchive, panel, crypt, open), "spec.sources[0]"},
		{"files on s3", spec(FormatArchive, files, local, s3), ""},
		{"panel after files", spec(FormatArchive, append(files, panel...), local, s3), "spec.sources[1]"},
		{"opt on s3 leaves only the key out", spec(FormatArchive, []BackupSource{{Kind: SourcePath, Path: "/opt"}}, local, s3), ""},
		{"panel next to opt on sftp", spec(FormatArchive, append([]BackupSource{{Kind: SourcePath, Path: "/opt/ingrest/etc"}}, panel...), sftp), "spec.sources[1]"},
		{"back to local and crypt", spec(FormatArchive, panel, local, crypt), ""},
	}
	for _, st := range steps {
		_, err := s.UpdateSet(ctx, set.ID, BackupSetInput{Name: "panel", Spec: st.spec})
		if got := fieldOf(err); got != st.field {
			t.Fatalf("%s: field %q (%v), want %q", st.name, got, err, st.field)
		}
		if st.field != "" && !strings.Contains(err.Error(), "master key") {
			t.Fatalf("%s: message %v", st.name, err)
		}
		got, _ := s.Set(ctx, set.ID)
		for _, r := range got.Repos {
			if (r.StorageID == s3 || r.StorageID == sftp || r.StorageID == open) && hasPanel(got.Spec) {
				t.Fatalf("%s: panel source stored next to plain storage %s", st.name, r.StorageName)
			}
		}
	}
	if _, err := s.CreateSet(ctx, BackupSetInput{Name: "restic", Spec: spec("", panel, s3, sftp, open)}); err != nil {
		t.Fatalf("restic set with the panel source: %v", err)
	}

	row, err := s.setRow(ctx, set.ID)
	if err != nil {
		t.Fatal(err)
	}
	staged, err := s.stage(ctx, &testLog{t: t}, row, spec(FormatArchive, panel, local, s3))
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range staged.items {
		if it.Kind == SourcePanel {
			t.Fatal("an old plain archive set still stages the panel and its master key")
		}
	}
	if len(staged.missing) != 1 || !strings.Contains(staged.missing[0], "master key") {
		t.Fatalf("missing %v", staged.missing)
	}
}

func tarNames(t *testing.T, hide *hiddenFiles, src string) []string {
	t.Helper()
	var buf bytes.Buffer
	if err := writeTar(t.Context(), &buf, []tarSource{{src: src, name: "x"}}, nil, hide, &tarStats{}); err != nil {
		t.Fatal(err)
	}
	var out []string
	tr := tar.NewReader(&buf)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, h.Name)
	}
}

func hasSuffix(names []string, suffix string) bool {
	return slices.ContainsFunc(names, func(n string) bool { return strings.HasSuffix(n, suffix) })
}

func TestPlainArchiveLeavesOutTheMasterKey(t *testing.T) {
	s := newTestService(t)
	root := t.TempDir()
	etc := filepath.Join(root, "opt", "ingrest", "etc")
	s.deps.Data = filepath.Join(root, "opt", "ingrest", "data")
	s.deps.MasterKey = filepath.Join(etc, "master.key")
	disk := filepath.Join(root, "srv", "bk")
	put(t, root, map[string]string{
		"opt/ingrest/etc/master.key":                     "KEY",
		"opt/ingrest/etc/config.yaml":                    "cfg",
		"opt/ingrest/etc/tls/panel.pem":                  "pem",
		"opt/ingrest/data/ingrest.db":                    "db",
		"opt/ingrest/data/backups/ingrest-1.tar.gz":      "KEY copy",
		"opt/ingrest/data/backups/stage/s/panel.tar.zst": "KEY copy",
		"srv/bk/set/snap/panel.tar.zst":                  "KEY copy",
		"srv/site/index.html":                            "site",
	})
	if _, err := s.CreateStorage(t.Context(), BackupStorageInput{Name: "disk", Kind: KindLocal, Path: disk}); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(s.deps.MasterKey, filepath.Join(root, "srv", "copy.key")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(etc, filepath.Join(root, "srv", "etc-link")); err != nil {
		t.Fatal(err)
	}
	for _, src := range []string{root, etc, filepath.Join(root, "srv")} {
		hide, err := s.keyCopies(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		got := tarNames(t, hide, src)
		if hasSuffix(got, ".key") || slices.ContainsFunc(got, func(n string) bool { return strings.Contains(n, "backups/") || strings.Contains(n, "bk/") }) {
			t.Fatalf("%s: plain archive keeps a copy of the key: %v", src, got)
		}
		if hide.hits == 0 || len(hide.roots) != 0 {
			t.Fatalf("%s: hits %d roots %v", src, hide.hits, hide.roots)
		}
		if kept := tarNames(t, nil, src); !hasSuffix(kept, ".key") {
			t.Fatalf("%s: a safe storage loses the key: %v", src, kept)
		}
	}
	hide, _ := s.keyCopies(t.Context())
	got := tarNames(t, hide, root)
	for _, want := range []string{"config.yaml", "panel.pem", "ingrest.db", "index.html", "etc-link"} {
		if !hasSuffix(got, want) {
			t.Fatalf("%s is gone: %v", want, got)
		}
	}
	if len(hide.left) != 2 {
		t.Fatalf("left out %v, want data/backups and the local storage", hide.left)
	}
	for _, src := range []string{s.deps.MasterKey, filepath.Join(root, "srv", "copy.key"), disk} {
		hide, _ := s.keyCopies(t.Context())
		if got := tarNames(t, hide, src); len(got) != 0 || len(hide.roots) != 1 {
			t.Fatalf("%s: entries %v roots %v", src, got, hide.roots)
		}
	}

	locked := filepath.Join(root, "locked")
	put(t, locked, map[string]string{"master.key": "KEY"})
	s.deps.MasterKey = filepath.Join(locked, "master.key")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	if _, err := os.Stat(s.deps.MasterKey); err != nil {
		if _, err := s.keyCopies(t.Context()); err == nil {
			t.Fatal("an unreadable master key path lets every file through")
		}
	}
	s.deps.MasterKey = filepath.Join(root, "missing")
	if h, err := s.keyCopies(t.Context()); h != nil || err != nil {
		t.Fatalf("no key: %v %v", h, err)
	}
}

func TestPlainArchiveLeavesOutPanelRestoreCopies(t *testing.T) {
	s := newTestService(t)
	root := t.TempDir()
	etc := filepath.Join(root, "ingrest", "etc")
	s.deps.Data = filepath.Join(root, "ingrest", "data")
	s.deps.MasterKey = filepath.Join(etc, "master.key")
	s.deps.Panel = []string{etc, filepath.Join(root, "ingrest", "certs")}
	put(t, root, map[string]string{
		"ingrest/etc/master.key":                            "KEY",
		"ingrest/etc/config.yaml":                           "cfg",
		"ingrest/certs/a.pem":                               "pem",
		"ingrest/data/ingrest.db":                           "db",
		"ingrest/data/ingrest.db.pre-restore":               "old",
		"ingrest/data/ingrest.db-wal.post-restore":          "old",
		"ingrest/data/ingrest.db.restore-new-wal":           "old",
		"ingrest/data/restore/stage/tree/etc/old.key":       "ANOTHER KEY",
		"ingrest/data/restore/updates-previous.pre-restore": "old",
		"ingrest/etc.pre-restore/old.key":                   "ANOTHER KEY",
		"ingrest/etc.post-restore/old.key":                  "ANOTHER KEY",
		"ingrest/etc.restore-new/old.key":                   "ANOTHER KEY",
		"ingrest/certs.pre-restore/old.key":                 "ANOTHER KEY",
		"restored/etc/master.key":                           "KEY",
		"restored/etc/other":                                "YEK",
	})
	hide, err := s.keyCopies(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got := tarNames(t, hide, root)
	for _, n := range got {
		if strings.HasSuffix(n, ".key") || strings.Contains(n, "-restore") || strings.Contains(n, "restore-new") || strings.Contains(n, "data/restore") {
			t.Errorf("kept %s", n)
		}
	}
	for _, want := range []string{"config.yaml", "a.pem", "ingrest.db", "restored/etc/other"} {
		if !hasSuffix(got, want) {
			t.Errorf("%s is gone: %v", want, got)
		}
	}
	if hide.hits != 2 || len(hide.left) != 8 {
		t.Errorf("hits %d, left out %v", hide.hits, hide.left)
	}
}

func TestRestoreKeepsTheLiveMasterKey(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"opt/ingrest/etc/master.key":  "KEY",
		"opt/ingrest/etc/config.yaml": "cfg",
		"opt/ingrest/bin/ingrest":     "bin",
		"opt/other/file":              "x",
	}
	key := filepath.Join(root, "opt", "ingrest", "etc", "master.key")
	if err := os.Symlink(filepath.Join(root, "opt", "ingrest", "etc"), filepath.Join(root, "etc-link")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		dir  string
		key  string
		want []string
	}{
		{"opt", key, []string{"ingrest/etc/master.key"}},
		{"opt/ingrest/etc", filepath.Join(root, "etc-link", "master.key"), []string{"master.key"}},
		{"opt/other", key, nil},
		{"opt", filepath.Join(root, "missing"), nil},
	} {
		put(t, root, files)
		dir := filepath.Join(root, c.dir)
		if err := clearDir(dir, keyChain(c.key)); err != nil {
			t.Fatal(err)
		}
		var left []string
		for n := range tree(t, dir) {
			if !strings.HasSuffix(n, "/") {
				left = append(left, n)
			}
		}
		slices.Sort(left)
		if !slices.Equal(left, c.want) {
			t.Fatalf("clear %s keeping %s: left %v, want %v", c.dir, c.key, left, c.want)
		}
	}
}

func TestKeepsKey(t *testing.T) {
	for _, c := range []struct {
		v    storageView
		want bool
	}{
		{storageView{kind: KindLocal}, true},
		{storageView{kind: KindRclone, cfg: storageConfig{Encrypt: true}}, true},
		{storageView{kind: KindRclone}, false},
		{storageView{kind: KindS3}, false},
		{storageView{kind: KindSFTP}, false},
		{storageView{kind: KindREST}, false},
	} {
		if got := keepsKey(c.v); got != c.want {
			t.Errorf("keepsKey(%s, encrypt=%v) = %v", c.v.kind, c.v.cfg.Encrypt, got)
		}
	}
}

func hasPanel(sp BackupSetSpec) bool {
	for _, src := range sp.Sources {
		if src.Kind == SourcePanel {
			return true
		}
	}
	return false
}

func TestPlainArchiveRunWithoutTheKey(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	root := t.TempDir()
	etc := filepath.Join(root, "etc")
	s.deps.MasterKey = filepath.Join(etc, "master.key")
	put(t, etc, map[string]string{"master.key": "KEY", "config.yaml": "cfg"})
	st, err := s.CreateStorage(ctx, BackupStorageInput{Name: "s3", Kind: KindS3, Endpoint: "https://s3.example.com", Bucket: "bucket", AccessKey: ptr("AK"), SecretKey: ptr("SK")})
	if err != nil {
		t.Fatal(err)
	}
	view, err := s.open(mustStorageRow(t, s, st.ID))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		src        string
		incomplete bool
	}{
		{etc, false},
		{s.deps.MasterKey, true},
	} {
		spec := BackupSetSpec{Format: FormatArchive, Sources: []BackupSource{{Kind: SourcePath, Path: c.src}}, Storages: []string{st.ID}, Keep: BackupKeep{Daily: 1}}
		set, err := s.CreateSet(ctx, BackupSetInput{Name: "s" + strings.ReplaceAll(filepath.Base(c.src), ".", "-"), Spec: spec})
		if err != nil {
			t.Fatal(err)
		}
		row, err := s.setRow(ctx, set.ID)
		if err != nil {
			t.Fatal(err)
		}
		staged, err := s.stage(ctx, &testLog{t: t}, row, spec)
		if err != nil {
			t.Fatal(err)
		}
		out, err := s.archiveTo(ctx, &testLog{t: t}, row, spec, staged, target{view: view, obj: localStore{root: t.TempDir()}, set: set.ID}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(out.warnings, func(w string) bool { return strings.Contains(w, "master key") }) {
			t.Fatalf("%s: warnings %v", c.src, out.warnings)
		}
		if (len(out.incomplete) > 0) != c.incomplete {
			t.Fatalf("%s: incomplete %v, want %v", c.src, out.incomplete, c.incomplete)
		}
	}
}

func mustStorageRow(t *testing.T, s *Service, id string) db.BackupStorage {
	t.Helper()
	r, err := s.storageRow(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
