package backups

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/fielderr"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
	"github.com/ingrest-dev/ingrest/internal/tools"
	"golang.org/x/sys/unix"
)

type testLog struct {
	t     *testing.T
	lines []string
}

func (l *testLog) Logf(format string, args ...any) {
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *testLog) Write(p []byte) (int, error) {
	l.lines = append(l.lines, strings.TrimRight(string(p), "\n"))
	return len(p), nil
}

func newTestService(t *testing.T) *Service {
	t.Helper()
	dir := t.TempDir()
	st := storetest.OpenAt(t, filepath.Join(dir, "db"))
	box, err := secrets.New(make([]byte, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	s := NewService(Deps{Store: st, Box: box, Tools: tools.New(filepath.Join(dir, "tools")), Data: filepath.Join(dir, "data")})
	s.delay = nil
	return s
}

func fieldOf(err error) string {
	var fe *fielderr.Error
	if errors.As(err, &fe) {
		return fe.Field
	}
	return ""
}

func ptr[T any](v T) *T { return &v }

func TestNormalizeStorage(t *testing.T) {
	cases := []struct {
		in    BackupStorageInput
		field string
	}{
		{BackupStorageInput{Name: "local", Kind: KindLocal, Path: "/srv/backups"}, ""},
		{BackupStorageInput{Name: "root", Kind: KindLocal, Path: "/"}, "path"},
		{BackupStorageInput{Name: "rel", Kind: KindLocal, Path: "backups"}, "path"},
		{BackupStorageInput{Name: "s3", Kind: KindS3, Endpoint: "https://s3.example.com", Bucket: "bucket/prefix"}, ""},
		{BackupStorageInput{Name: "s3", Kind: KindS3, Endpoint: "ftp://s3.example.com", Bucket: "bucket"}, "endpoint"},
		{BackupStorageInput{Name: "s3", Kind: KindS3, Endpoint: "https://s3.example.com", Bucket: "B"}, "bucket"},
		{BackupStorageInput{Name: "sftp", Kind: KindSFTP, Host: "backup.example.com", User: "u1", Path: "repos"}, ""},
		{BackupStorageInput{Name: "sftp", Kind: KindSFTP, Host: "bad host", User: "u1", Path: "repos"}, "host"},
		{BackupStorageInput{Name: "sftp", Kind: KindSFTP, Host: "h", User: "u1", Path: "a:b"}, "path"},
		{BackupStorageInput{Name: "rest", Kind: KindREST, Endpoint: "https://rest.example.com:8000"}, ""},
		{BackupStorageInput{Name: "rest", Kind: KindREST, Endpoint: "https://u:p@rest.example.com"}, "endpoint"},
		{BackupStorageInput{Name: "", Kind: KindLocal, Path: "/srv"}, "name"},
		{BackupStorageInput{Name: "x", Kind: "ftp"}, "kind"},
	}
	for _, c := range cases {
		if got := fieldOf(normalizeStorage(&c.in)); got != c.field {
			t.Errorf("%+v: field %q, want %q", c.in, got, c.field)
		}
	}
}

func TestNormalizeSet(t *testing.T) {
	ok := BackupSetSpec{Sources: []BackupSource{{Kind: SourcePath, Path: "/srv/data"}}, Storages: []string{"b", "a", "b"}, Schedule: " 0  3 * * * ", Keep: BackupKeep{Daily: 7}, Excludes: []string{" *.tmp ", ""}}
	in := BackupSetInput{Name: "daily", Spec: ok}
	if err := normalizeSet(&in); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(in.Spec.Storages, []string{"a", "b"}) || in.Spec.Schedule != "0 3 * * *" || !slices.Equal(in.Spec.Excludes, []string{"*.tmp"}) {
		t.Fatalf("normalized %+v", in.Spec)
	}
	bad := []struct {
		mut   func(*BackupSetSpec)
		field string
	}{
		{func(s *BackupSetSpec) { s.Sources = nil }, "spec.sources"},
		{func(s *BackupSetSpec) { s.Sources = []BackupSource{{Kind: SourcePath, Path: "/"}} }, "spec.sources[0]"},
		{func(s *BackupSetSpec) {
			s.Sources = []BackupSource{{Kind: SourcePG, Instance: "x", Database: "Bad-Name"}}
		}, "spec.sources[0]"},
		{func(s *BackupSetSpec) { s.Sources = []BackupSource{{Kind: SourceVolume, Runtime: "lxc", Volume: "v"}} }, "spec.sources[0]"},
		{func(s *BackupSetSpec) {
			s.Sources = []BackupSource{{Kind: SourcePath, Path: "/a"}, {Kind: SourcePath, Path: "/a"}}
		}, "spec.sources[1]"},
		{func(s *BackupSetSpec) { s.Storages = nil }, "spec.storages"},
		{func(s *BackupSetSpec) { s.Schedule = "every day" }, "spec.schedule"},
		{func(s *BackupSetSpec) { s.Keep = BackupKeep{} }, "spec.keep"},
	}
	for i, b := range bad {
		sp := ok
		sp.Sources = slices.Clone(ok.Sources)
		sp.Storages = slices.Clone(ok.Storages)
		b.mut(&sp)
		in := BackupSetInput{Name: "x", Spec: sp}
		if got := fieldOf(normalizeSet(&in)); got != b.field {
			t.Errorf("case %d: field %q, want %q", i, got, b.field)
		}
	}
}

func TestKeepArgs(t *testing.T) {
	got := keepArgs(BackupKeep{Hourly: 24, Weekly: 4})
	if !slices.Equal(got, []string{"--keep-hourly", "24", "--keep-weekly", "4"}) {
		t.Fatal(got)
	}
}

func TestProgressWriter(t *testing.T) {
	l := &testLog{t: t}
	p := &progressWriter{log: l, last: -5}
	input := `{"message_type":"status","percent_done":0.5,"bytes_done":1048576}
{"message_type":"error","error":{"message":"permission denied"},"during":"archival","item":"/srv/x"}
{"message_type":"summary","snapshot_id":"0123456789abcdef","data_added":42,"total_bytes_processed":100,"total_files_processed":3}
`
	_, _ = p.Write([]byte(input[:30]))
	_, _ = p.Write([]byte(input[30:]))
	if p.summary.SnapshotID != "0123456789abcdef" || p.summary.DataAdded != 42 || p.summary.TotalFiles != 3 {
		t.Fatalf("summary %+v", p.summary)
	}
	if len(p.warnings) != 1 || p.warnings[0] != "/srv/x: permission denied" {
		t.Fatalf("warnings %v", p.warnings)
	}
	if !slices.Contains(l.lines, "50% · 1.0 MiB") {
		t.Fatalf("log %v", l.lines)
	}
}

func TestRepoURLs(t *testing.T) {
	s := newTestService(t)
	key, err := generateKey()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		v    storageView
		url  string
		env  string
		args bool
	}{
		{storageView{kind: KindLocal, cfg: storageConfig{Path: "/srv/backups"}}, "/srv/backups/set1", "", false},
		{storageView{kind: KindS3, cfg: storageConfig{Endpoint: "https://s3.example.com", Bucket: "b/p", Region: "eu"}, secret: storageSecret{AccessKey: "AK", SecretKey: "SK"}}, "s3:https://s3.example.com/b/p/set1", "AWS_SECRET_ACCESS_KEY=SK", false},
		{storageView{id: "st1", kind: KindSFTP, cfg: storageConfig{Host: "h", Port: 2222, User: "u", Path: "/abs"}, secret: storageSecret{PrivateKey: key}}, "sftp://u@h:2222//abs/set1", "", true},
		{storageView{kind: KindREST, cfg: storageConfig{Endpoint: "https://r:8000", Path: "x", User: "u"}, secret: storageSecret{Password: "pw"}}, "rest:https://r:8000/x/set1", "RESTIC_REST_PASSWORD=pw", false},
	}
	for _, c := range cases {
		r, err := s.repoAt(c.v, "set1", "secret")
		if err != nil {
			t.Fatal(err)
		}
		if r.url != c.url {
			t.Errorf("url %q, want %q", r.url, c.url)
		}
		if c.env != "" && !slices.Contains(r.env, c.env) {
			t.Errorf("env %v lacks %s", r.env, c.env)
		}
		if !slices.Contains(r.env, "RESTIC_PASSWORD=secret") || (len(r.args) > 0) != c.args {
			t.Errorf("env/args %v %v", r.env, r.args)
		}
	}
	if b, err := os.ReadFile(s.keyFile("st1")); err != nil || string(b) != key {
		t.Fatalf("key file: %v", err)
	}
}

func TestStorageAndSetCRUD(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	st, err := s.CreateStorage(ctx, BackupStorageInput{Name: "s3", Kind: KindS3, Endpoint: "https://s3.example.com", Bucket: "bucket", AccessKey: ptr("AKIAEXAMPLE"), SecretKey: ptr("secret")})
	if err != nil {
		t.Fatal(err)
	}
	if st.AccessKey != "AKIA…LE" || !st.HasSecret || st.URL != "s3.example.com/bucket" {
		t.Fatalf("storage %+v", st)
	}
	if f := st.Features; !f.Restic || !f.Archive || !f.Pitr || f.FreeSpace {
		t.Fatalf("s3 features %+v", f)
	}
	if _, err := s.UpdateStorage(ctx, st.ID, BackupStorageInput{Name: "s3b", Kind: KindS3, Endpoint: "https://s3.example.com", Bucket: "bucket2"}); err != nil {
		t.Fatal(err)
	}
	row, _ := s.storageRow(ctx, st.ID)
	v, err := s.open(row)
	if err != nil || v.secret.SecretKey != "secret" || v.cfg.Bucket != "bucket2" {
		t.Fatalf("secret kept: %+v %v", v, err)
	}
	if _, err := s.TestStoredStorage(ctx, st.ID, BackupStorageInput{Name: "s3b", Kind: KindS3, Endpoint: "https://evil.example.com", Bucket: "bucket2"}); fieldOf(err) != "access_key" {
		t.Fatalf("stored keys sent to a new endpoint: %v", err)
	}
	if _, err := s.UpdateStorage(ctx, st.ID, BackupStorageInput{Name: "s3b", Kind: KindLocal, Path: "/srv"}); fieldOf(err) != "kind" {
		t.Fatalf("kind change: %v", err)
	}
	sftp, err := s.CreateStorage(ctx, BackupStorageInput{Name: "sftp", Kind: KindSFTP, Host: "10.0.0.2", User: "backup", Path: "repos"})
	if err != nil {
		t.Fatal(err)
	}
	rest, err := s.CreateStorage(ctx, BackupStorageInput{Name: "rest", Kind: KindREST, Endpoint: "https://rest.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if f := rest.Features; !f.Restic || f.Archive || f.Pitr || f.FreeSpace {
		t.Fatalf("rest features %+v", f)
	}
	if !strings.HasPrefix(sftp.PublicKey, "ssh-ed25519 ") {
		t.Fatalf("public key %q", sftp.PublicKey)
	}
	if _, err := s.CreateStorage(ctx, BackupStorageInput{Name: "sftp", Kind: KindLocal, Path: "/srv/b"}); fieldOf(err) != "name" {
		t.Fatalf("duplicate name: %v", err)
	}

	spec := BackupSetSpec{Sources: []BackupSource{{Kind: SourcePanel}}, Storages: []string{st.ID}, Schedule: "0 3 * * *", Keep: BackupKeep{Daily: 7}}
	if _, err := s.CreateSet(ctx, BackupSetInput{Name: "bad", Spec: BackupSetSpec{Sources: spec.Sources, Storages: []string{uuid.NewString()}, Keep: spec.Keep}}); fieldOf(err) != "spec.storages" {
		t.Fatalf("unknown storage: %v", err)
	}
	set, err := s.CreateSet(ctx, BackupSetInput{Name: "panel", Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	if !set.Enabled || set.NextRun == nil || len(set.Repos) != 1 || set.Repos[0].StorageName != "s3b" {
		t.Fatalf("set %+v", set)
	}
	if _, err := s.DeleteStorage(ctx, st.ID); !errors.Is(err, ErrInUse) {
		t.Fatalf("delete used storage: %v", err)
	}
	if ks := s.KeysState(ctx); !ks.Stale {
		t.Fatal("keys should be stale")
	}
	keys, err := s.ExportKeys(ctx)
	if err != nil || !strings.Contains(string(keys), "RESTIC_REPOSITORY='s3:https://s3.example.com/bucket2/"+set.ID+"'") {
		t.Fatalf("keys %s %v", keys, err)
	}
	if ks := s.KeysState(ctx); ks.Stale || ks.ExportedAt == nil {
		t.Fatalf("keys state %+v", ks)
	}
	spec.Storages = []string{sftp.ID}
	if _, err := s.UpdateSet(ctx, set.ID, BackupSetInput{Name: "panel", Enabled: ptr(false), Spec: spec}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Set(ctx, set.ID)
	if got.Enabled || got.NextRun != nil || got.Repos[0].StorageID != sftp.ID {
		t.Fatalf("updated %+v", got)
	}
	if _, err := s.DeleteStorage(ctx, st.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteSet(ctx, set.ID); err != nil {
		t.Fatal(err)
	}
}

func TestSchedulerDue(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	st, err := s.CreateStorage(ctx, BackupStorageInput{Name: "l", Kind: KindLocal, Path: filepath.Join(t.TempDir(), "repo")})
	if err != nil {
		t.Fatal(err)
	}
	set, err := s.CreateSet(ctx, BackupSetInput{Name: "x", Spec: BackupSetSpec{Sources: []BackupSource{{Kind: SourcePanel}}, Storages: []string{st.ID}, Schedule: "@hourly", Keep: BackupKeep{Hourly: 2}, Check: true}})
	if err != nil {
		t.Fatal(err)
	}
	row, _ := s.setRow(ctx, set.ID)
	sp, _ := setSpec(row)
	next, err := s.nextRun(ctx, row, sp)
	if err != nil || !next.After(row.CreatedAt) || next.Sub(row.CreatedAt) > time.Hour {
		t.Fatalf("next %v %v", next, err)
	}
	now := time.Now().UTC()
	if s.due(ctx, set.ID, "check", checkEvery, now) {
		t.Fatal("check due before any backup")
	}
	_ = s.deps.Store.Q.InsertBackupRun(ctx, db.InsertBackupRunParams{ID: uuid.Must(uuid.NewV7()).String(), SetID: set.ID, Kind: "backup", Trigger: "schedule", Status: "running", StartedAt: now.Add(-time.Hour)})
	act, _ := s.deps.Store.Q.ActiveBackupRuns(ctx)
	_ = s.deps.Store.Q.FinishBackupRun(ctx, db.FinishBackupRunParams{Status: "succeeded", Warnings: "[]", FinishedAt: sql.NullTime{Time: now, Valid: true}, ID: act[0].ID})
	if !s.due(ctx, set.ID, "check", checkEvery, now) {
		t.Fatal("check not due after the first backup")
	}
	if next, _ := s.nextRun(ctx, row, sp); !next.After(now.Add(-time.Hour)) {
		t.Fatalf("next after last run %v", next)
	}
}

func TestResticFlow(t *testing.T) {
	bin := os.Getenv("INGREST_TEST_RESTIC")
	if bin == "" {
		t.Skip("set INGREST_TEST_RESTIC to a restic 0.19 binary")
	}
	s := newTestService(t)
	ctx := t.Context()
	if err := os.MkdirAll(s.deps.Tools.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(bin, s.deps.Tools.Path(Restic)); err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "skip.tmp"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	xattrs := unix.Setxattr(filepath.Join(src, "a.txt"), "user.ingrest", []byte("kept"), 0) == nil
	if err := os.Link(filepath.Join(src, "a.txt"), filepath.Join(src, "b.txt")); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(src, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	put(t, src, map[string]string{"d/c.txt": "deep", "live/master.key": "OLD", "live/note": "n"})
	if err := os.Chmod(src, 0o751); err != nil {
		t.Fatal(err)
	}
	panelFile := filepath.Join(t.TempDir(), "config.yaml")
	_ = os.WriteFile(panelFile, []byte("listen: x"), 0o600)
	s.deps.Panel = []string{panelFile}
	repoDir := filepath.Join(t.TempDir(), "repo")
	st, err := s.CreateStorage(ctx, BackupStorageInput{Name: "local", Kind: KindLocal, Path: repoDir})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.CheckStorage(ctx, st.ID); err != nil || got.CheckError != "" || got.Free == nil {
		t.Fatalf("check %+v %v", got, err)
	}
	set, err := s.CreateSet(ctx, BackupSetInput{Name: "files", Spec: BackupSetSpec{Sources: []BackupSource{{Kind: SourcePath, Path: src}, {Kind: SourcePanel}, {Kind: SourcePath, Path: "/nonexistent-ingrest", Optional: true}}, Storages: []string{st.ID}, Keep: BackupKeep{Daily: 1}, Excludes: []string{"*.tmp"}}})
	if err != nil {
		t.Fatal(err)
	}
	run := func(kind string, restore *BackupRestoreInput) *BackupRun {
		t.Helper()
		id := uuid.Must(uuid.NewV7()).String()
		if err := s.deps.Store.Q.InsertBackupRun(ctx, db.InsertBackupRunParams{ID: id, SetID: set.ID, Kind: kind, Trigger: "manual", Status: "running", StartedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
		l := &testLog{t: t}
		err := s.Handle(ctx, l, RunParams{Run: id, Set: set.ID, Restore: restore})
		r, _ := s.deps.Store.Q.GetBackupRun(ctx, id)
		if err != nil {
			t.Fatalf("%s: %v\n%s", kind, err, strings.Join(l.lines, "\n"))
		}
		return runView(r)
	}
	first := run("backup", nil)
	if first.Status != "succeeded" || first.Snapshot == "" || first.Files < 2 || len(first.Warnings) != 1 {
		t.Fatalf("first run %+v", first)
	}
	run("backup", nil)
	snaps, err := s.Snapshots(ctx, set.ID, st.ID, time.Time{})
	if err != nil || len(snaps) != 1 || snaps[0].Added < 0 {
		t.Fatalf("retention keeps one daily snapshot: %+v %v", snaps, err)
	}
	got, _ := s.Set(ctx, set.ID)
	if got.Repos[0].Snapshots != 1 || got.Repos[0].Size == 0 {
		t.Fatalf("repo stats %+v", got.Repos[0])
	}
	items, _, err := s.Contents(ctx, set.ID, st.ID, snaps[0].ShortID, time.Time{})
	if err != nil || len(items) != 2 || items[0].Key != "path:"+src || items[1].Key != SourcePanel {
		t.Fatalf("items %+v %v", items, err)
	}
	if c := run("check", nil); c.Status != "succeeded" {
		t.Fatalf("check %+v", c)
	}
	if v := run("test", nil); v.Status != "succeeded" {
		t.Fatalf("test %+v", v)
	}
	got, _ = s.Set(ctx, set.ID)
	if got.Repos[0].CheckedAt == nil || got.Repos[0].VerifiedSnapshot != snaps[0].ShortID {
		t.Fatalf("verified %+v", got.Repos[0])
	}
	target := filepath.Join(t.TempDir(), "out")
	in := &BackupRestoreInput{Storage: st.ID, Snapshot: snaps[0].ShortID, Items: []string{"path:" + src}, Mode: "directory", Target: target}
	if err := s.PrepareRestore(ctx, set.ID, in); err != nil {
		t.Fatal(err)
	}
	run("restore", in)
	if b, err := os.ReadFile(filepath.Join(target, src, "a.txt")); err != nil || string(b) != "hello" {
		t.Fatalf("restored %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(target, src, "skip.tmp")); err == nil {
		t.Fatal("excluded file restored")
	}
	if _, err := os.Stat(filepath.Join(target, panelFile)); err == nil {
		t.Fatal("unselected item restored")
	}
	panelDir := filepath.Join(t.TempDir(), "panel-out")
	in = &BackupRestoreInput{Storage: st.ID, Snapshot: snaps[0].ShortID, Items: []string{SourcePanel}, Mode: "directory", Target: panelDir}
	if err := s.PrepareRestore(ctx, set.ID, in); err != nil {
		t.Fatal(err)
	}
	run("restore", in)
	if fi, err := os.Stat(filepath.Join(panelDir, s.backupsDir("stage", set.ID), "panel", "ingrest.db")); err != nil || fi.Size() == 0 {
		t.Fatalf("panel database in a directory restore: %v", err)
	}
	if err := os.Chmod(src, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.txt")
	_ = os.WriteFile(outside, []byte("not yours"), 0o600)
	_ = os.Remove(filepath.Join(src, "a.txt"))
	if err := os.Symlink(outside, filepath.Join(src, "a.txt")); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(src, "added.txt"), []byte("new"), 0o600)
	in = &BackupRestoreInput{Storage: st.ID, Snapshot: snaps[0].ID, Items: []string{"path:" + src}, Mode: "original"}
	if err := s.PrepareRestore(ctx, set.ID, in); err != nil {
		t.Fatal(err)
	}
	run("restore", in)
	if b, _ := os.ReadFile(filepath.Join(src, "a.txt")); string(b) != "hello" {
		t.Fatalf("original restore %q", b)
	}
	if fi, err := os.Lstat(filepath.Join(src, "a.txt")); err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("restored a.txt is not a file: %v", err)
	}
	if b, _ := os.ReadFile(outside); string(b) != "not yours" {
		t.Fatalf("the restore wrote through a link planted in the folder: %q", b)
	}
	if fi, err := os.Stat(src); err != nil || fi.Mode().Perm() != 0o751 {
		t.Fatalf("restored folder mode: %v %v", fi.Mode(), err)
	}
	if xattrs {
		buf := make([]byte, 16)
		n, err := unix.Getxattr(filepath.Join(src, "a.txt"), "user.ingrest", buf)
		if err != nil || string(buf[:n]) != "kept" {
			t.Fatalf("extended attribute after the restore: %v", err)
		}
	}
	if _, err := os.Stat(filepath.Join(src, "added.txt")); err == nil {
		t.Fatal("a file added after the snapshot survived the restore")
	}
	if ov, err := s.Safety(ctx); err != nil || len(ov.Snapshots) != 1 || !strings.HasPrefix(ov.Snapshots[0].Reason, "restore") {
		t.Fatalf("safety snapshot of the replaced state: %+v %v", ov, err)
	}

	saved := stableDir
	stableDir = func(*unix.Stat_t) bool { return true }
	t.Cleanup(func() { stableDir = saved })
	s.deps.MasterKey = filepath.Join(src, "live", "master.key")
	put(t, src, map[string]string{"live/master.key": "KEY", "added.txt": "new"})
	outsideDir := t.TempDir()
	for name, to := range map[string]string{"a.txt": outside, "d": outsideDir} {
		_ = os.RemoveAll(filepath.Join(src, name))
		if err := os.Symlink(to, filepath.Join(src, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(src, 0o700); err != nil {
		t.Fatal(err)
	}
	in = &BackupRestoreInput{Storage: st.ID, Snapshot: snaps[0].ID, Items: []string{"path:" + src}, Mode: "original"}
	if err := s.PrepareRestore(ctx, set.ID, in); err != nil {
		t.Fatal(err)
	}
	run("restore", in)
	if b, _ := os.ReadFile(outside); string(b) != "not yours" {
		t.Fatalf("staged restore wrote through a planted link: %q", b)
	}
	if entries, _ := os.ReadDir(outsideDir); len(entries) != 0 {
		t.Fatalf("staged restore wrote into a planted folder link: %v", entries)
	}
	for name, want := range map[string]string{"a.txt": "hello", "d/c.txt": "deep", "live/master.key": "KEY", "live/note": "n"} {
		if b, err := os.ReadFile(filepath.Join(src, name)); err != nil || string(b) != want {
			t.Fatalf("staged restore: %s = %q %v", name, b, err)
		}
	}
	var sa, sb unix.Stat_t
	if unix.Lstat(filepath.Join(src, "a.txt"), &sa) != nil || unix.Lstat(filepath.Join(src, "b.txt"), &sb) != nil || sa.Ino != sb.Ino {
		t.Fatal("staged restore lost the hard link")
	}
	if fi, err := os.Lstat(filepath.Join(src, "pipe")); err != nil || fi.Mode()&fs.ModeNamedPipe == 0 {
		t.Fatalf("staged restore lost the FIFO: %v", err)
	}
	if fi, err := os.Stat(src); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("staged restore changed the mode of a folder that holds the key: %v %v", fi.Mode(), err)
	}
	if _, err := os.Stat(filepath.Join(src, "added.txt")); err == nil {
		t.Fatal("staged restore kept a file added after the snapshot")
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(src), ".ingrest-restore-*")); len(left) != 0 {
		t.Fatalf("staging folder left: %v", left)
	}
	if err := s.PrepareRestore(ctx, set.ID, &BackupRestoreInput{Storage: st.ID, Snapshot: snaps[0].ID, Items: []string{SourcePanel}, Mode: "original"}); fieldOf(err) != "items" {
		t.Fatalf("panel in place: %v", err)
	}

	row, _ := s.setRow(ctx, set.ID)
	pw, _ := s.setPassword(row)
	root := t.TempDir()
	journalAt(t, filepath.Join(root, s.deps.Data), swapSwapped)
	if _, err := RestorePanel(ctx, PanelRestore{Restic: bin, Repo: filepath.Join(repoDir, set.ID), Target: root, Env: []string{"RESTIC_PASSWORD=" + pw, "HOME=" + root}}); !errors.Is(err, errSwapUnfinished) {
		t.Fatalf("restored over an unfinished swap: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, panelFile)); err == nil {
		t.Fatal("a refused restore wrote panel files")
	}
	journalAt(t, filepath.Join(root, s.deps.Data), swapConfirmed)
	if _, err := RestorePanel(ctx, PanelRestore{Restic: bin, Repo: filepath.Join(repoDir, set.ID), Target: root, Env: []string{"RESTIC_PASSWORD=" + pw, "HOME=" + root}}); !errors.Is(err, ErrSwapUndoable) {
		t.Fatalf("restored over a swap that can be undone: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, panelFile)); err == nil {
		t.Fatal("a refused restore wrote panel files")
	}
	if _, err := RestorePanel(ctx, PanelRestore{ForgetUndo: true, Restic: bin, Repo: filepath.Join(repoDir, set.ID), Target: root, Env: []string{"RESTIC_PASSWORD=wrong", "HOME=" + root}}); err == nil {
		t.Fatal("restored with a wrong password")
	}
	if st := journalState(t, filepath.Join(root, s.deps.Data)); st != swapConfirmed {
		t.Fatalf("a restore that failed before changing files dropped the undo: %s", st)
	}
	if os.Geteuid() != 0 {
		blocked := filepath.Join(root, filepath.Dir(panelFile))
		if err := os.MkdirAll(blocked, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(blocked, 0o500); err != nil {
			t.Fatal(err)
		}
		if _, err := RestorePanel(ctx, PanelRestore{ForgetUndo: true, Restic: bin, Repo: filepath.Join(repoDir, set.ID), Target: root, Env: []string{"RESTIC_PASSWORD=" + pw, "HOME=" + root}}); err == nil {
			t.Fatal("restored into a read-only folder")
		}
		if st := journalState(t, filepath.Join(root, s.deps.Data)); st != swapConfirmed {
			t.Fatalf("a restore that failed before the database dropped the undo: %s", st)
		}
		if err := os.Chmod(blocked, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	swapData := filepath.Join(root, s.deps.Data)
	sw := newSwapper(swapData)
	j, _ := sw.load()
	keptLive := filepath.Join(t.TempDir(), "kept")
	j.Dirs, j.Database = []SwapDir{{Path: keptLive}}, filepath.Join(s.deps.Data, "ingrest.db")
	if err := sw.save(j); err != nil {
		t.Fatal(err)
	}
	writeTree(t, filepath.Dir(keptLive), map[string]string{"kept.pre-restore/a": "host"})
	writeTree(t, filepath.Join(root, filepath.Dir(keptLive)), map[string]string{"kept.pre-restore/a": "a", "kept.post-restore/b": "b"})
	writeTree(t, swapData, map[string]string{"ingrest.db.post-restore": "x", "restore/updates-previous.post-restore/release.json": "{}"})
	res, err := RestorePanel(ctx, PanelRestore{ForgetUndo: true, Restic: bin, Repo: filepath.Join(repoDir, set.ID), Target: root, Env: []string{"RESTIC_PASSWORD=" + pw, "HOME=" + root}})
	if err != nil {
		t.Fatal(err)
	}
	if st := journalState(t, filepath.Join(root, s.deps.Data)); st != swapEnded {
		t.Fatalf("the restore left the swap journal %s", st)
	}
	for _, p := range []string{filepath.Join(root, keptLive+".pre-restore"), filepath.Join(root, keptLive+".post-restore"), filepath.Join(swapData, "ingrest.db.post-restore"), sw.prevPost()} {
		if exists(p) {
			t.Fatalf("%s kept after the undo was dropped", p)
		}
	}
	if !exists(keptLive + ".pre-restore/a") {
		t.Fatal("a restore into a target removed a copy of this host")
	}
	if res.Database != filepath.Join(root, s.deps.Data, "ingrest.db") || res.Set != "files" || res.SetID != set.ID || slices.ContainsFunc(res.Paths, stagePath) {
		t.Fatalf("panel restore %+v", res)
	}
	if fi, err := os.Stat(res.Database); err != nil || fi.Size() == 0 {
		t.Fatalf("database: %v", err)
	}
	rst, err := store.Open(ctx, res.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer rst.Close()
	if act, err := rst.Q.ActiveBackupRuns(ctx); err != nil || len(act) != 0 {
		t.Fatalf("restored runs still running: %v %v", act, err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, panelFile)); string(b) != "listen: x" {
		t.Fatalf("config %q", b)
	}
	if _, err := os.Stat(filepath.Join(root, s.backupsDir())); err == nil {
		t.Fatal("staging dir left behind")
	}
	if h, err := rst.Q.GetSetting(ctx, restoreHoldSetting); err != nil || !strings.Contains(h, set.ID) {
		t.Fatalf("restored hold %q %v", h, err)
	}
	if _, err := s.deps.Store.DB.ExecContext(ctx, noHoldTrigger); err != nil {
		t.Fatal(err)
	}
	run("backup", nil)
	held := t.TempDir()
	heldDB := filepath.Join(held, s.deps.Data, "ingrest.db")
	if err := os.MkdirAll(filepath.Dir(heldDB), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(heldDB, []byte("current"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := RestorePanel(ctx, PanelRestore{Restic: bin, Repo: filepath.Join(repoDir, set.ID), Target: held, Env: []string{"RESTIC_PASSWORD=" + pw, "HOME=" + held}}); err == nil || !strings.Contains(err.Error(), "nothing was changed") {
		t.Fatalf("restored without the hold: %v", err)
	}
	var heldFiles []string
	_ = filepath.WalkDir(held, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && !strings.HasPrefix(p, filepath.Join(held, ".cache")) {
			heldFiles = append(heldFiles, p)
		}
		return nil
	})
	if b, _ := os.ReadFile(heldDB); len(heldFiles) != 1 || string(b) != "current" {
		t.Fatalf("a restore without the hold changed %v: %q", heldFiles, b)
	}
	if _, err := s.deps.Store.DB.ExecContext(ctx, "DROP TRIGGER no_hold"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.deps.Store.DB.ExecContext(ctx, "PRAGMA user_version = 0"); err != nil {
		t.Fatal(err)
	}
	run("backup", nil)
	foreign := t.TempDir()
	live := filepath.Join(foreign, s.deps.Data, "ingrest.db")
	if err := os.MkdirAll(filepath.Dir(live), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(live, []byte("current"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := RestorePanel(ctx, PanelRestore{Restic: bin, Repo: filepath.Join(repoDir, set.ID), Target: foreign, Env: []string{"RESTIC_PASSWORD=" + pw, "HOME=" + foreign}}); err == nil || !strings.Contains(err.Error(), "of a chain from before the November 2026 squash") {
		t.Fatalf("a database from before the squash was restored: %v", err)
	}
	var files []string
	_ = filepath.WalkDir(foreign, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && !strings.HasPrefix(p, filepath.Join(foreign, ".cache")) {
			files = append(files, p)
		}
		return nil
	})
	if len(files) != 1 || files[0] != live {
		t.Fatalf("the refused restore wrote %v", files)
	}
	if b, _ := os.ReadFile(live); string(b) != "current" {
		t.Fatalf("the refused restore replaced the database: %q", b)
	}

	if err := os.RemoveAll(repoDir); err != nil {
		t.Fatal(err)
	}
	s.deps.Drift = drift.New()
	lostID := uuid.Must(uuid.NewV7()).String()
	if err := s.deps.Store.Q.InsertBackupRun(ctx, db.InsertBackupRunParams{ID: lostID, SetID: set.ID, Kind: "backup", Trigger: "manual", Status: "running", StartedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	_ = s.Handle(ctx, &testLog{t: t}, RunParams{Run: lostID, Set: set.ID})
	if lost, _ := s.deps.Store.Q.GetBackupRun(ctx, lostID); lost.Status != "failed" || !strings.Contains(lost.Error, "missing although it held 1 snapshots") || len(s.deps.Drift.List()) != 1 {
		t.Fatalf("lost repository was re-created: %+v", lost)
	}
	if _, err := os.Stat(filepath.Join(repoDir, set.ID, "config")); err == nil {
		t.Fatal("repository initialized without a request")
	}
	id := uuid.Must(uuid.NewV7()).String()
	if err := s.deps.Store.Q.InsertBackupRun(ctx, db.InsertBackupRunParams{ID: id, SetID: set.ID, Kind: "backup", Trigger: "manual", Status: "running", StartedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if err := s.Handle(ctx, &testLog{t: t}, RunParams{Run: id, Set: set.ID, NewRepo: true}); err != nil {
		t.Fatal(err)
	}
	if r, _ := s.deps.Store.Q.GetBackupRun(ctx, id); r.Status != "succeeded" || len(s.deps.Drift.List()) != 0 {
		t.Fatalf("new repository run %+v", r)
	}
}

func TestProbeLocal(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "a", "b")
	if err := probeLocal(missing); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "a")); err == nil {
		t.Fatal("probe created a directory")
	}
	if err := probeLocal(dir); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "f")
	_ = os.WriteFile(file, nil, 0o600)
	if err := probeLocal(filepath.Join(file, "x")); err == nil {
		t.Fatal("a file accepted as a parent")
	}
}
