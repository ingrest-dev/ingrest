package maint

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

type fakeHost struct {
	conf    []byte
	written bool
	vacuum  string
	disk    int64
	failure error
}

func (h *fakeHost) WriteJournalConf(_ context.Context, c []byte) error {
	if h.failure != nil {
		return h.failure
	}
	h.conf, h.written = c, true
	return nil
}

func (h *fakeHost) ManagedDisk(string) int64 { return h.disk }

func (h *fakeHost) JournalVacuum(_ context.Context, size string, _ int, out io.Writer) error {
	h.vacuum = size
	_, _ = io.WriteString(out, "Vacuuming done\n")
	return nil
}

func (h *fakeHost) AptClean(context.Context) error { return nil }

func newService(t *testing.T, now time.Time) (*Service, *fakeHost, *int) {
	t.Helper()
	st := storetest.Open(t)
	host := &fakeHost{}
	reopens := 0
	logs := t.TempDir()
	rec := t.TempDir()
	s := NewService(Deps{Store: st, Host: host, LogDir: logs, Recordings: rec, Reopen: func(context.Context) error {
		reopens++
		return nil
	}, Now: func() time.Time { return now }})
	return s, host, &reopens
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	des, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, d := range des {
		out = append(out, d.Name())
	}
	return out
}

func TestValidate(t *testing.T) {
	ok := DefaultSettings()
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, mut := range []func(*MaintSettings){
		func(s *MaintSettings) { s.Web.MaxSizeMB = 0 },
		func(s *MaintSettings) { s.Web.Keep = 1001 },
		func(s *MaintSettings) { s.Web.KeepMB = -1 },
		func(s *MaintSettings) { s.Containers.Driver = "journald" },
		func(s *MaintSettings) { s.Containers.MaxSize = "7m" },
		func(s *MaintSettings) { s.Containers.MaxFile = 0 },
		func(s *MaintSettings) { s.Journal.MaxUse = "1T" },
		func(s *MaintSettings) { s.Journal.MaxUse = "0M" },
		func(s *MaintSettings) { s.Journal.MaxAgeDays = -1 },
	} {
		s := DefaultSettings()
		mut(&s)
		if err := s.Validate(); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%+v: want invalid, got %v", s, err)
		}
	}
}

func TestValidateSmallServer(t *testing.T) {
	s := DefaultSettings()
	s.Web.MaxSizeMB, s.Web.Keep = 10, 1
	s.Containers.MaxSize, s.Containers.MaxFile = "5m", 1
	s.Journal.MaxUse = "64M"
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestJournalConf(t *testing.T) {
	if journalConf(JournalSettings{}) != nil {
		t.Fatal("empty settings must remove the drop-in")
	}
	got := string(journalConf(JournalSettings{MaxUse: "1G", MaxAgeDays: 30}))
	if got != "[Journal]\nSystemMaxUse=1G\nMaxRetentionSec=30day\n" {
		t.Fatalf("conf %q", got)
	}
}

func TestSaveSettingsWritesJournalOnChange(t *testing.T) {
	s, host, _ := newService(t, time.Now())
	st := DefaultSettings()
	if err := s.SaveSettings(t.Context(), st); err != nil {
		t.Fatal(err)
	}
	if host.written {
		t.Fatal("unchanged journal settings must not touch journald")
	}
	st.Journal.MaxUse = "512M"
	if err := s.SaveSettings(t.Context(), st); err != nil {
		t.Fatal(err)
	}
	if !host.written || !strings.Contains(string(host.conf), "SystemMaxUse=512M") {
		t.Fatalf("conf %q", host.conf)
	}
	got, err := s.Settings(t.Context())
	if err != nil || got != st {
		t.Fatalf("settings %+v %v", got, err)
	}
}

func TestRotate(t *testing.T) {
	s, _, reopens := newService(t, time.Now())
	dir := s.d.LogDir
	cfg := WebLogSettings{MaxSizeMB: 1, Keep: 3, Compress: true}
	write(t, filepath.Join(dir, "access.log.2.gz.tmp"), "partial")
	for i := range 5 {
		write(t, filepath.Join(dir, "access.log"), strings.Repeat("x", i+1))
		if _, err := s.Rotate(t.Context(), []string{"access.log"}, cfg); err != nil {
			t.Fatal(err)
		}
	}
	got := names(t, dir)
	want := []string{"access.log.1", "access.log.2.gz", "access.log.3.gz"}
	if !slices.Equal(got, want) {
		t.Fatalf("files %v, want %v", got, want)
	}
	if *reopens != 5 {
		t.Fatalf("reopens %d", *reopens)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "access.log.1"))
	if string(b) != "xxxxx" {
		t.Fatalf(".1 = %q", b)
	}
	f, _ := os.Open(filepath.Join(dir, "access.log.3.gz"))
	defer func() { _ = f.Close() }()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	b, _ = io.ReadAll(zr)
	if string(b) != "xxx" {
		t.Fatalf(".3.gz = %q", b)
	}
}

func TestRotateDue(t *testing.T) {
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	s, _, _ := newService(t, now)
	dir := s.d.LogDir
	write(t, filepath.Join(dir, "access.log"), "a")
	write(t, filepath.Join(dir, "error.log"), "")
	s.rotateDue(t.Context())
	if slices.Contains(names(t, dir), "access.log.1") {
		t.Fatal("first run only records the time")
	}
	s.d.Now = func() time.Time { return now.Add(24 * time.Hour) }
	s.rotateDue(t.Context())
	got := names(t, dir)
	if !slices.Contains(got, "access.log.1") || slices.Contains(got, "error.log.1") {
		t.Fatalf("files %v", got)
	}
	big := bytes.Repeat([]byte("y"), 2<<20)
	if err := os.WriteFile(filepath.Join(dir, "stream.log"), big, 0o644); err != nil {
		t.Fatal(err)
	}
	st := DefaultSettings()
	st.Web.MaxSizeMB = 1
	if err := s.SaveSettings(t.Context(), st); err != nil {
		t.Fatal(err)
	}
	s.rotateDue(t.Context())
	if !slices.Contains(names(t, dir), "stream.log.1") {
		t.Fatalf("size rotation missing: %v", names(t, dir))
	}
}

func TestCleanupFiles(t *testing.T) {
	now := time.Now()
	s, host, _ := newService(t, now)
	dir := s.d.LogDir
	for _, n := range []string{"access.log", "access.log.1", "access.log.2.gz", "error.log.3", "other.log.2"} {
		write(t, filepath.Join(dir, n), "data")
	}
	old := filepath.Join(s.d.Recordings, "old.cast")
	fresh := filepath.Join(s.d.Recordings, "new.cast")
	write(t, old, "rec")
	write(t, fresh, "rec")
	past := now.Add(-40 * 24 * time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	prev := s.Preview(t.Context())
	byKey := map[string]CleanupTask{}
	for _, p := range prev {
		byKey[p.Key] = p
	}
	if byKey[TaskWebLogs].Count != 2 || byKey[TaskRecordings].Count != 1 || len(prev) != len(Tasks) {
		t.Fatalf("preview %+v", prev)
	}
	var out bytes.Buffer
	res, err := s.Cleanup(t.Context(), []string{TaskRecordings, TaskWebLogs, TaskJournal}, &out)
	if err != nil {
		t.Fatal(err)
	}
	got := names(t, dir)
	if !slices.Equal(got, []string{"access.log", "access.log.1", "other.log.2"}) {
		t.Fatalf("files %v", got)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("old recording kept")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal("fresh recording removed")
	}
	if host.vacuum != defaultVacuum || res.Tasks[TaskWebLogs] == 0 || !strings.Contains(out.String(), "Total freed") {
		t.Fatalf("res %+v vacuum %q out %s", res, host.vacuum, out.String())
	}
	if _, err := s.Cleanup(t.Context(), []string{"nope"}, &out); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown task: %v", err)
	}
}

func TestDirs(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "big", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, "big", "sub", "f"), strings.Repeat("z", 64<<10))
	write(t, filepath.Join(root, "small"), "s")
	s, _, _ := newService(t, time.Now())
	d, err := s.Dirs(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Entries) != 2 || d.Entries[0].Name != "big" || !d.Entries[0].Dir || d.Entries[0].Size < 64<<10 {
		t.Fatalf("dirs %+v", d)
	}
	if _, err := s.Dirs(t.Context(), "relative"); !errors.Is(err, ErrInvalid) {
		t.Fatal("relative path accepted")
	}
}

func TestParseSize(t *testing.T) {
	for in, want := range map[string]int64{"256M": 256 << 20, "2G": 2 << 30, "10K": 10 << 10, "": 0} {
		if got := parseSize(in); got != want {
			t.Fatalf("%s: %d", in, got)
		}
	}
}

func TestSettingsForDisk(t *testing.T) {
	const gib = int64(1) << 30
	for _, tc := range []struct {
		total     int64
		web, keep int
		size      string
		files     int
		journal   string
	}{
		{5 * gib, 10, 3, "5m", 2, "64M"},
		{10*gib - 1, 10, 3, "5m", 2, "64M"},
		{10 * gib, 25, 5, "10m", 3, "128M"},
		{40*gib - 1, 25, 5, "10m", 3, "128M"},
		{40 * gib, 50, 7, "10m", 3, "256M"},
		{160*gib - 1, 50, 7, "10m", 3, "256M"},
		{160 * gib, 100, 7, "10m", 3, "512M"},
		{1 << 45, 100, 7, "10m", 3, "512M"},
	} {
		s := SettingsForDisk(tc.total)
		if err := s.Validate(); err != nil {
			t.Fatal(tc.total, err)
		}
		if s.Web.MaxSizeMB != tc.web || s.Web.KeepMB != tc.web*tc.keep || s.Web.Keep != keepFiles || s.Containers.MaxSize != tc.size || s.Containers.MaxFile != tc.files || s.Journal.MaxUse != tc.journal {
			t.Fatalf("%d: %+v", tc.total, s)
		}
		if !s.Web.Daily || !s.Web.Compress || s.Containers.Driver != "json-file" {
			t.Fatalf("%d: %+v", tc.total, s)
		}
	}
}

func TestInitSizesRotationOnce(t *testing.T) {
	s, host, _ := newService(t, time.Now())
	host.disk = 5 << 30
	s.Init(t.Context())
	first, err := s.Settings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if first.Web.MaxSizeMB != 10 || first.Journal.MaxUse != "64M" || !strings.Contains(string(host.conf), "SystemMaxUse=64M") {
		t.Fatalf("%+v %s", first, host.conf)
	}
	host.disk = 500 << 30
	host.written = false
	s.Init(t.Context())
	again, _ := s.Settings(t.Context())
	if again != first || host.written {
		t.Fatalf("restart changed settings: %+v", again)
	}
	edited := first
	edited.Web.MaxSizeMB = 77
	edited.Web.KeepMB = 200
	edited.Journal.MaxUse = ""
	if err := s.SaveSettings(t.Context(), edited); err != nil {
		t.Fatal(err)
	}
	s.Init(t.Context())
	if got, _ := s.Settings(t.Context()); got != edited {
		t.Fatalf("saved settings changed: %+v", got)
	}
}

func TestInitLeavesUnmanagedDiskAlone(t *testing.T) {
	s, host, _ := newService(t, time.Now())
	s.Init(t.Context())
	if _, err := s.d.Store.Q.GetSetting(t.Context(), settingsKey); !errors.Is(err, sql.ErrNoRows) || host.written {
		t.Fatal(err, host.written)
	}
}

func TestInitRetriesAfterFailure(t *testing.T) {
	s, host, _ := newService(t, time.Now())
	host.disk = 20 << 30
	host.failure = errors.New("read-only file system")
	s.Init(t.Context())
	if _, err := s.d.Store.Q.GetSetting(t.Context(), settingsKey); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("settings saved after a failed journald write")
	}
	host.failure = nil
	s.Init(t.Context())
	if got, _ := s.Settings(t.Context()); got.Web.MaxSizeMB != 25 {
		t.Fatalf("%+v", got)
	}
}

func TestRotateKeepsHistoryWithinBudget(t *testing.T) {
	s, _, _ := newService(t, time.Now())
	dir := s.d.LogDir
	path := filepath.Join(dir, "access.log")
	line := strings.Repeat("GET /index.html 200\n", 20000)
	cfg := WebLogSettings{MaxSizeMB: 1, Keep: 365, KeepMB: 1, Compress: true}
	for i := range 40 {
		write(t, path, line)
		if _, err := s.Rotate(t.Context(), []string{"access.log"}, cfg); err != nil {
			t.Fatal(i, err)
		}
		var total int64
		files := rotated(path)
		for _, p := range files {
			fi, _ := os.Stat(p)
			total += fi.Size()
		}
		if _, ok := files[1]; !ok {
			t.Fatalf("rotation %d: newest file pruned", i)
		}
		if total > 1<<20+int64(len(line)) {
			t.Fatalf("rotation %d: %d bytes kept", i, total)
		}
		if want := i + 1; len(files) != want {
			t.Fatalf("rotation %d: %d files, want %d: compressed copies should fit the budget", i, len(files), want)
		}
	}
	cfg.Compress = false
	for i := range 4 {
		write(t, path, line)
		if _, err := s.Rotate(t.Context(), []string{"access.log"}, cfg); err != nil {
			t.Fatal(i, err)
		}
	}
	var total int64
	for _, p := range rotated(path) {
		fi, _ := os.Stat(p)
		total += fi.Size()
	}
	if total > 1<<20 {
		t.Fatalf("plain files over the budget: %d bytes", total)
	}
	cfg.KeepMB = 0
	cfg.Keep = 3
	write(t, path, line)
	if _, err := s.Rotate(t.Context(), []string{"access.log"}, cfg); err != nil {
		t.Fatal(err)
	}
	if n := len(rotated(path)); n != 3 {
		t.Fatalf("count limit: %d files", n)
	}
}

func TestRotationBudgetSettings(t *testing.T) {
	s, _, _ := newService(t, time.Now())
	ctx := t.Context()
	dir := s.d.LogDir
	path := filepath.Join(dir, "stream.log")
	write(t, path, "")
	for n := 1; n <= 6; n++ {
		write(t, path+"."+strconv.Itoa(n), strings.Repeat("x", 600<<10))
	}
	st := DefaultSettings()
	st.Web.MaxSizeMB = 1
	steps := []struct {
		name      string
		keep, mb  int
		valid     bool
		wantFiles int
	}{
		{"count only", 365, 0, true, 6},
		{"budget below twice the rotation size", 365, 1, false, 6},
		{"budget", 365, 2, true, 3},
		{"count lowered", 2, 0, true, 2},
	}
	for _, step := range steps {
		st.Web.Keep, st.Web.KeepMB = step.keep, step.mb
		err := s.SaveSettings(ctx, st)
		if step.valid != (err == nil) {
			t.Fatalf("%s: %v", step.name, err)
		}
		if n := len(rotated(path)); n != step.wantFiles {
			t.Fatalf("%s: %d rotated files of a quiet log, want %d", step.name, n, step.wantFiles)
		}
		got, err := s.Settings(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if step.valid && (got.Web.KeepMB != step.mb || got.Web.Keep != step.keep) {
			t.Fatalf("%s: read back %+v", step.name, got.Web)
		}
	}
}

func TestSettingsCacheFollowsStore(t *testing.T) {
	now := time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC)
	s, host, _ := newService(t, now)
	check := func(step string) {
		t.Helper()
		cached, err := s.Settings(t.Context())
		if err != nil {
			t.Fatal(step, err)
		}
		stored, err := StoredSettings(t.Context(), s.d.Store.Q)
		if err != nil {
			t.Fatal(step, err)
		}
		fresh := NewService(s.d)
		reloaded, _ := fresh.Settings(t.Context())
		if cached != stored || reloaded != stored {
			t.Fatalf("%s: cached %+v, stored %+v, reloaded %+v", step, cached, stored, reloaded)
		}
		if got, want := s.lastRotation(t.Context()), fresh.lastRotation(t.Context()); !got.Equal(want) {
			t.Fatalf("%s: last rotation %v, stored %v", step, got, want)
		}
	}
	check("initial")
	st := DefaultSettings()
	st.Web.MaxSizeMB = 42
	if err := s.SaveSettings(t.Context(), st); err != nil {
		t.Fatal(err)
	}
	check("save")
	bad := st
	bad.Web.Keep = 0
	if err := s.SaveSettings(t.Context(), bad); err == nil {
		t.Fatal("invalid settings saved")
	}
	check("invalid save")
	host.failure = errors.New("read-only file system")
	journal := st
	journal.Journal.MaxUse = "128M"
	if err := s.SaveSettings(t.Context(), journal); err == nil {
		t.Fatal("journald failure ignored")
	}
	check("failed journald write")
	host.failure = nil
	if err := s.SaveSettings(t.Context(), journal); err != nil {
		t.Fatal(err)
	}
	check("journald retry")
	s.rotateDue(t.Context())
	check("first rotation check")
	s.d.Now = func() time.Time { return now.Add(24 * time.Hour) }
	s.rotateDue(t.Context())
	check("next day")
	if got := s.lastRotation(t.Context()); !got.Equal(now.Add(24 * time.Hour)) {
		t.Fatalf("last rotation %v", got)
	}
	if _, err := s.RotateNow(t.Context()); err != nil {
		t.Fatal(err)
	}
	check("rotate now")
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	s.setLastRotation(gone, now.Add(48*time.Hour))
	if got := s.lastRotation(t.Context()); !got.Equal(now.Add(48 * time.Hour)) {
		t.Fatalf("failed save: last rotation %v, want the attempted time so rotation does not repeat", got)
	}
	s.d.Now = func() time.Time { return now.Add(48*time.Hour + time.Minute) }
	write(t, filepath.Join(s.d.LogDir, "access.log"), "fresh")
	before := names(t, s.d.LogDir)
	s.rotateDue(t.Context())
	if after := names(t, s.d.LogDir); !slices.Equal(before, after) {
		t.Fatalf("rotation repeated after a failed save: %v -> %v", before, after)
	}
}

func TestWithDaysMarksTrackedFilesystems(t *testing.T) {
	fss := []DiskFilesystem{{Mount: "/"}, {Mount: "/data"}, {Mount: "/var/lib/docker"}}
	withDays(fss, map[string]float64{"/": 12.5, "/data": 0})
	b, err := json.Marshal(fss)
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	for _, want := range []string{`"mount":"/","device":"","fstype":"","total":0,"used":0,"free":0,"parts":null,"days":12.5`, `"mount":"/data","device":"","fstype":"","total":0,"used":0,"free":0,"parts":null,"days":0,"uncounted":0}`, `"mount":"/var/lib/docker","device":"","fstype":"","total":0,"used":0,"free":0,"parts":null,"uncounted":0}`} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %s in %s", want, got)
		}
	}
}
