package backups

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/containers"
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
	if _, err := s.PrepareSafetyRestore(ctx, stack.ID, &in); fieldOf(err) != "volume" {
		t.Fatalf("volume not in snapshot: %v", err)
	}
	if _, err := s.PrepareSafetyRestore(ctx, last.ID, &in); err != nil || in.Name != "other-restored-"+last.ID[:8] {
		t.Fatalf("prepare %+v %v", in, err)
	}
	if err := s.RunSafetyRestore(ctx, l, SafetyParams{Snapshot: last.ID, Input: in}); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(l.lines, "\n"))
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
	if _, err := s.PrepareSafetyRestore(ctx, stack.ShortID, &orig); err != nil || orig.Name != "" {
		t.Fatalf("prepare original %+v %v", orig, err)
	}
	if err := s.RunSafetyRestore(ctx, l, SafetyParams{Snapshot: stack.ShortID, Input: orig}); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(l.lines, "\n"))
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
