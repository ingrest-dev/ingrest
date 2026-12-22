package backups

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/jobs"
)

type fakeVolumes struct {
	vols     []containers.VolumeItem
	root     string
	fail     map[string]error
	calls    []string
	onAction func(id, action string)
	listErr  error
}

func (f *fakeVolumes) ListVolumes(context.Context) ([]containers.VolumeItem, error) {
	return f.vols, f.listErr
}

func (f *fakeVolumes) Action(_ context.Context, id, action string) (*containers.ContainerSummary, error) {
	f.calls = append(f.calls, action+":"+id)
	if f.onAction != nil {
		f.onAction(id, action)
	}
	if err := f.fail[action+":"+id]; err != nil {
		return nil, err
	}
	return &containers.ContainerSummary{}, nil
}

func (f *fakeVolumes) CreateVolume(_ context.Context, kind, name string) (containers.VolumeItem, error) {
	v := containers.VolumeItem{Name: name, Runtime: kind, Mountpoint: filepath.Join(f.root, name)}
	f.vols = append(f.vols, v)
	return v, os.MkdirAll(v.Mountpoint, 0o700)
}

func (f *fakeVolumes) RemoveVolume(_ context.Context, kind, name string) (containers.VolumeItem, error) {
	f.calls = append(f.calls, "rmvol:"+name)
	if err := f.fail["rmvol:"+name]; err != nil {
		return containers.VolumeItem{}, err
	}
	for i, v := range f.vols {
		if v.Runtime == kind && v.Name == name {
			f.vols = append(f.vols[:i], f.vols[i+1:]...)
			return v, os.RemoveAll(v.Mountpoint)
		}
	}
	return containers.VolumeItem{}, nil
}

func TestSafetyFlow(t *testing.T) {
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
	root := t.TempDir()
	fv := &fakeVolumes{root: root}
	for _, name := range []string{"app_data", "other"} {
		v, _ := fv.CreateVolume(ctx, "docker", name)
		if err := os.WriteFile(filepath.Join(v.Mountpoint, "file.txt"), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fv.vols[0].Stack = "app"
	s.deps.Containers = fv

	ov, err := s.Safety(ctx)
	if err != nil || len(ov.Snapshots) != 0 {
		t.Fatalf("empty overview %+v %v", ov, err)
	}
	l := &testLog{t: t}
	if err := s.SnapshotStack(ctx, l, "docker", "app", nil); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(l.lines, "\n"))
	}
	if err := s.SnapshotVolumes(ctx, l, "update:web", "docker", []string{"other"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SnapshotVolumes(ctx, l, "update:none", "docker", []string{"other", "missing"}); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("unknown volume: %v", err)
	}
	if err := s.SnapshotVolumes(ctx, l, "update:none", "docker@alice", []string{"other"}); err == nil {
		t.Fatal("volume of another runtime accepted")
	}
	ov, err = s.Safety(ctx)
	if err != nil || len(ov.Snapshots) != 2 || ov.Size == 0 {
		t.Fatalf("overview %+v %v", ov, err)
	}
	last := ov.Snapshots[0]
	if last.Reason != "update:web" || len(last.Volumes) != 1 || last.Volumes[0].Name != "other" {
		t.Fatalf("latest snapshot %+v", last)
	}
	stack := ov.Snapshots[1]
	if stack.Reason != "stack:app" || stack.Volumes[0].Name != "app_data" {
		t.Fatalf("stack snapshot %+v", stack)
	}

	in := SafetyRestoreInput{Volume: "docker/other", Mode: "new"}
	if _, _, err := s.PrepareSafetyRestore(ctx, stack.ID, &in); fieldOf(err) != "volume" {
		t.Fatalf("volume not in snapshot: %v", err)
	}
	if target, lock, err := s.PrepareSafetyRestore(ctx, last.ID, &in); err != nil || in.Name != "other-restored-"+last.ID[:8] || target != "docker/other" || lock != "volume:docker/other" || in.Item != lock {
		t.Fatalf("prepare %+v %v", in, err)
	}
	if res, err := s.RunSafetyRestore(ctx, l, "job", SafetyParams{Snapshot: last.ID, Input: in}); err != nil || res.Action != "new" || res.Target != in.Name {
		t.Fatalf("%+v %v\n%s", res, err, strings.Join(l.lines, "\n"))
	}
	if got, _ := os.ReadFile(filepath.Join(root, in.Name, "file.txt")); string(got) != "other" {
		t.Fatalf("restored %q", got)
	}

	if err := os.WriteFile(filepath.Join(root, "app_data", "file.txt"), []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "app_data", "added.txt"), []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	orig := SafetyRestoreInput{Volume: "docker/app_data", Mode: "original", Name: "ignored"}
	if _, _, err := s.PrepareSafetyRestore(ctx, stack.ShortID, &orig); err != nil || orig.Name != "" {
		t.Fatalf("prepare original %+v %v", orig, err)
	}
	if res, err := s.RunSafetyRestore(ctx, l, "job", SafetyParams{Snapshot: stack.ShortID, Input: orig}); err != nil || res.Action != "replace" || res.Safety == "" || res.Target != "docker/app_data" {
		t.Fatalf("%+v %v\n%s", res, err, strings.Join(l.lines, "\n"))
	}
	if got, _ := os.ReadFile(filepath.Join(root, "app_data", "file.txt")); string(got) != "app_data" {
		t.Fatalf("restored in place %q", got)
	}
	if _, err := os.Stat(filepath.Join(root, "app_data", "added.txt")); err == nil {
		t.Fatal("the restored tree differs from the snapshot")
	}

	if err := s.DeleteSafety(ctx, stack.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteSafety(ctx, stack.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted twice: %v", err)
	}
	if ov, _ = s.Safety(ctx); len(ov.Snapshots) != 2 {
		t.Fatalf("after delete %+v", ov.Snapshots)
	}

	stage := s.backupsDir("stage", safetySet)
	if err := os.MkdirAll(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stage, "manifest.json"), []byte(`{"items": [`), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := s.safetyTarget(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := s.restic(ctx, st.repo, &out, discard{}, "backup", "--json", "--quiet", "--tag", safetyTag, stage); err != nil {
		t.Fatal(err)
	}
	var sum struct {
		ID string `json:"snapshot_id"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &sum); err != nil || sum.ID == "" {
		t.Fatalf("damaged snapshot %q: %v", out.String(), err)
	}
	if _, _, err := s.safetySnapshot(ctx, sum.ID); !errors.Is(err, ErrDamaged) {
		t.Fatalf("damaged safety snapshot: %v", err)
	}
	if err := s.DeleteSafety(ctx, sum.ID); err != nil {
		t.Fatalf("delete damaged: %v", err)
	}
	if ov, _ = s.Safety(ctx); len(ov.Snapshots) != 2 {
		t.Fatalf("after deleting the damaged one %+v", ov.Snapshots)
	}
}

func TestStackVolumeMatchesPinnedNames(t *testing.T) {
	match := stackVolume("docker", "river", []string{"index_data"})
	cases := []struct {
		v    containers.VolumeItem
		want bool
	}{
		{containers.VolumeItem{Name: "river_cache", Runtime: "docker", Stack: "river"}, true},
		{containers.VolumeItem{Name: "index_data", Runtime: "docker", Stack: "index"}, true},
		{containers.VolumeItem{Name: "index_logs", Runtime: "docker", Stack: "index"}, false},
		{containers.VolumeItem{Name: "index_data", Runtime: "docker@alice", Stack: "index"}, false},
	}
	for _, c := range cases {
		if got := match(c.v); got != c.want {
			t.Errorf("%+v: %v", c.v, got)
		}
	}
}

func TestSafetyRestoresFolders(t *testing.T) {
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
	l := &testLog{t: t}
	site := filepath.Join(t.TempDir(), "site")
	first := map[string]string{"index.html": "v1", "sub/a.txt": "a"}
	put(t, site, first)
	page := filepath.Join(site, "index.html")
	job := safetyJob{reason: "restore:" + site, pinned: true}
	job.add(BackupSource{Kind: SourcePath, Path: site}, site, site)
	job.add(BackupSource{Kind: SourcePath, Path: page}, page, page)
	saved, err := s.safetyBackup(ctx, l, job)
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(l.lines, "\n"))
	}
	ov, err := s.Safety(ctx)
	if err != nil || len(ov.Snapshots) != 1 {
		t.Fatalf("overview %+v %v", ov, err)
	}
	if sn := ov.Snapshots[0]; sn.ShortID != saved || len(sn.Volumes) != 0 || !slices.Equal(sn.Paths, []string{site, page}) || sn.Reason != "restore:"+site {
		t.Fatalf("folder snapshot %+v", sn)
	}

	bad := SafetyRestoreInput{Item: "path:" + filepath.Join(site, "sub"), Mode: "new"}
	if _, _, err := s.PrepareSafetyRestore(ctx, saved, &bad); fieldOf(err) != "item" {
		t.Fatalf("a path the snapshot lacks: %v", err)
	}
	in := SafetyRestoreInput{Item: "path:" + site, Volume: "docker/other", Mode: "new", Name: "ignored"}
	target, lock, err := s.PrepareSafetyRestore(ctx, saved, &in)
	if err != nil || target != site || lock != "safety-restore:path:"+site || in.Volume != "" || in.Name != "" {
		t.Fatalf("prepare %+v %q %q %v", in, target, lock, err)
	}
	jobID := uuid.Must(uuid.NewV7()).String()
	res, err := s.RunSafetyRestore(ctx, l, jobID, SafetyParams{Snapshot: saved, Input: in})
	copyDir := filepath.Join(s.copiesDir(jobID), stripRoot(site))
	if err != nil || res.Action != "files" || res.Target != copyDir || res.Safety != "" {
		t.Fatalf("into a copy %+v %v\n%s", res, err, strings.Join(l.lines, "\n"))
	}
	if got := tree(t, copyDir); !same(got, first) {
		t.Fatalf("copy %v", got)
	}

	changed := map[string]string{"index.html": "v2", "sub/a.txt": "a", "extra.txt": "new"}
	put(t, site, changed)
	in = SafetyRestoreInput{Item: "path:" + site, Mode: "original"}
	if _, _, err := s.PrepareSafetyRestore(ctx, saved, &in); err != nil {
		t.Fatal(err)
	}
	res, err = s.RunSafetyRestore(ctx, l, "job", SafetyParams{Snapshot: saved, Input: in})
	if err != nil || res.Action != "replace" || res.Target != site || res.Safety == "" {
		t.Fatalf("over the folder %+v %v\n%s", res, err, strings.Join(l.lines, "\n"))
	}
	if got := tree(t, site); !same(got, first) {
		t.Fatalf("folder after the restore %v", got)
	}

	undo := SafetyRestoreInput{Item: "path:" + site, Mode: "original"}
	if _, _, err := s.PrepareSafetyRestore(ctx, res.Safety, &undo); err != nil {
		t.Fatal(err)
	}
	if res, err := s.RunSafetyRestore(ctx, l, "job", SafetyParams{Snapshot: res.Safety, Input: undo}); err != nil || res.Safety == "" {
		t.Fatalf("undo %+v %v", res, err)
	}
	if got := tree(t, site); !same(got, changed) {
		t.Fatalf("folder after the undo %v", got)
	}

	if err := os.WriteFile(page, []byte("v3"), 0o640); err != nil {
		t.Fatal(err)
	}
	one := SafetyRestoreInput{Item: "path:" + page, Mode: "original"}
	if _, _, err := s.PrepareSafetyRestore(ctx, saved, &one); err != nil {
		t.Fatal(err)
	}
	if res, err := s.RunSafetyRestore(ctx, l, "job", SafetyParams{Snapshot: saved, Input: one}); err != nil || res.Target != page {
		t.Fatalf("one file %+v %v", res, err)
	}
	want := maps.Clone(changed)
	want["index.html"] = "v1"
	if got := tree(t, site); !same(got, want) {
		t.Fatalf("after the file restore %v", got)
	}
}

func TestSafetyFolderRestoreWaitsForOverlappingRestores(t *testing.T) {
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
	runner := jobs.NewRunner(s.deps.Store, events.NewBroker(), 4)
	s.deps.Runner = runner
	root := t.TempDir()
	site := filepath.Join(root, "sites", "x")
	sub := filepath.Join(site, "sub")
	put(t, site, map[string]string{"sub/a.txt": "v1", "keep.txt": "k"})
	st, err := s.CreateStorage(ctx, BackupStorageInput{Name: "local", Kind: KindLocal, Path: filepath.Join(t.TempDir(), "repo")})
	if err != nil {
		t.Fatal(err)
	}
	for name, src := range map[string]string{"site": site, "parent": filepath.Join(root, "sites"), "sibling": filepath.Join(root, "sites", "x2"), "deeper": filepath.Join(sub, "deep")} {
		if _, err := s.CreateSet(ctx, BackupSetInput{Name: name, Spec: BackupSetSpec{Sources: []BackupSource{{Kind: SourcePath, Path: src}}, Storages: []string{st.ID}, Keep: BackupKeep{Daily: 1}}}); err != nil {
			t.Fatal(err)
		}
	}
	keys, err := s.itemHolds(ctx, BackupItem{Key: "path:" + sub, Kind: SourcePath, Paths: []string{sub}})
	slices.Sort(keys)
	want := []string{"path:" + filepath.Join(root, "sites"), "path:" + site, "path:" + sub, "path:" + filepath.Join(sub, "deep")}
	slices.Sort(want)
	if err != nil || !slices.Equal(keys, want) {
		t.Fatalf("holds %v %v, want %v", keys, err, want)
	}

	l := &lockedLog{}
	job := safetyJob{reason: "restore:" + site, pinned: true}
	job.add(BackupSource{Kind: SourcePath, Path: sub}, sub, sub)
	saved, err := s.safetyBackup(ctx, l, job)
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(l.snapshot(), "\n"))
	}
	put(t, site, map[string]string{"sub/a.txt": "v2"})
	in := SafetyRestoreInput{Item: "path:" + sub, Mode: "original"}
	if _, lock, err := s.PrepareSafetyRestore(ctx, saved, &in); err != nil || lock != "safety-restore:path:"+sub {
		t.Fatalf("prepare %q %v", lock, err)
	}
	release, ok := runner.TryHold("path:" + site)
	if !ok {
		t.Fatal("hold")
	}
	done := make(chan error, 1)
	go func() {
		_, err := s.RunSafetyRestore(ctx, l, "job", SafetyParams{Snapshot: saved, Input: in})
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the restore ran while a restore of %s held it: %v", site, err)
	case <-time.After(1500 * time.Millisecond):
	}
	if got := tree(t, site); got["sub/a.txt"] != "v2" {
		t.Fatalf("files changed while waiting: %v", got)
	}
	if !slices.ContainsFunc(l.snapshot(), func(line string) bool { return strings.Contains(line, "Waiting for another job that uses path:"+site) }) {
		t.Fatalf("no wait line: %v", l.snapshot())
	}
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Minute):
		t.Fatal("the restore never started after the hold ended")
	}
	if got := tree(t, site); got["sub/a.txt"] != "v1" || got["keep.txt"] != "k" {
		t.Fatalf("after the restore %v", got)
	}
}

type lockedLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *lockedLog) Logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, strings.TrimRight(string(p), "\n"))
	return len(p), nil
}

func (l *lockedLog) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.lines)
}

func TestRestoreHoldsMeetOnlyOnOverlap(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	s.deps.Runner = jobs.NewRunner(s.deps.Store, events.NewBroker(), 1)
	st, err := s.CreateStorage(ctx, BackupStorageInput{Name: "local", Kind: KindLocal, Path: filepath.Join(t.TempDir(), "repo")})
	if err != nil {
		t.Fatal(err)
	}
	sources := []string{"/srv/data/sub/deep", "/srv/other", "/var/www"}
	for i, src := range sources {
		if _, err := s.CreateSet(ctx, BackupSetInput{Name: fmt.Sprintf("s%d", i), Spec: BackupSetSpec{Sources: []BackupSource{{Kind: SourcePath, Path: src}}, Storages: []string{st.ID}, Keep: BackupKeep{Daily: 1}}}); err != nil {
			t.Fatal(err)
		}
	}
	item := func(p string) BackupItem { return BackupItem{Key: "path:" + p, Kind: SourcePath, Paths: []string{p}} }
	waits := func(held, next string) bool {
		l := &lockedLog{}
		release, err := s.holdRestore(ctx, l, item(held))
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancel()
		other, err := s.holdRestore(short, l, item(next))
		if err != nil {
			return true
		}
		other()
		return false
	}
	paths := []string{"/", "/srv", "/srv/data", "/srv/data/sub", "/srv/data/sub/deep", "/srv/data/sub2", "/srv/data2", "/srv/other/x", "/var"}
	for _, a := range paths {
		for _, b := range paths {
			if got := waits(a, b); got != pathsOverlap(a, b) {
				t.Errorf("restore of %s waits for a restore of %s: %v", b, a, got)
			}
		}
		keys, err := s.itemHolds(ctx, item(a))
		if err != nil {
			t.Fatal(err)
		}
		for _, src := range sources {
			if got := slices.Contains(keys, "path:"+src); got != pathsOverlap(a, src) {
				t.Errorf("restore of %s holds the backup key of %s: %v", a, src, got)
			}
		}
	}
	l := &lockedLog{}
	release, err := s.holdRestore(ctx, l, item("/srv/data"))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		r, err := s.holdRestore(ctx, l, item("/srv/data/sub2"))
		if err == nil {
			r()
		}
		done <- err
	}()
	time.Sleep(100 * time.Millisecond)
	if !slices.Contains(l.snapshot(), "Waiting for another restore of /srv/data") {
		t.Fatalf("log %v", l.snapshot())
	}
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(s.restoring.paths) != 0 {
		t.Fatalf("paths left %v", s.restoring.paths)
	}
	vol := BackupItem{Key: "volume:docker/x", Kind: SourceVolume, Paths: []string{"/var/lib/docker/volumes/x/_data"}}
	if keys, err := s.itemHolds(ctx, vol); err != nil || !slices.Equal(keys, []string{vol.Key}) {
		t.Fatalf("volume holds %v %v", keys, err)
	}
}
