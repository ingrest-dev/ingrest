package containers

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/storage"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/mounts"
)

type infoRuntime struct {
	fakeRuntime
	info engine.Info
}

func (r infoRuntime) Info(context.Context) (engine.Info, error) { return r.info, nil }

func TestRootFSWithContainerdSnapshotter(t *testing.T) {
	r := newRig(t)
	root := t.TempDir()
	info := engine.Info{RootDir: root, ContainerdImages: true}
	r.eng.set(infoRuntime{fakeRuntime{name: "docker", cli: r.docker.cli}, info})
	ctr := r.docker.add(container.InspectResponse{Name: "web", Driver: "overlayfs"})
	dir := filepath.Join(root, "rootfs", "overlayfs", ctr.ID)
	mountinfo := filepath.Join(t.TempDir(), "mountinfo")
	prev := mounts.MountinfoPath
	mounts.MountinfoPath = mountinfo
	t.Cleanup(func() { mounts.MountinfoPath = prev })
	write := func(lines string) {
		t.Helper()
		if err := os.WriteFile(mountinfo, []byte(lines), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(step, want string, wantErr error) {
		t.Helper()
		got, err := r.s.RootFS(t.Context(), ctr.ID)
		if got != want || !errors.Is(err, wantErr) && (wantErr != nil || err != nil) {
			t.Fatalf("%s: %q %v, want %q %v", step, got, err, want, wantErr)
		}
	}
	write("22 1 0:20 / /proc rw - proc proc rw\n")
	check("not mounted", "", ErrNoRootFS)
	write("22 1 0:20 / /proc rw - proc proc rw\n90 22 0:55 / " + dir + " rw - overlay overlay rw\n")
	check("mounted", dir, nil)
	r.eng.set(infoRuntime{fakeRuntime{name: "docker", cli: r.docker.cli}, engine.Info{RootDir: root}})
	check("classic store", "", ErrNoRootFS)
	r.eng.set(infoRuntime{fakeRuntime{name: "docker", cli: r.docker.cli}, info})
	ctr.Driver = "../.."
	check("driver escaping the root", "", ErrNoRootFS)
	ctr.Driver = "overlay2"
	ctr.GraphDriver = &storage.DriverData{Name: "overlay2", Data: map[string]string{"MergedDir": "/var/lib/docker/overlay2/x/merged"}}
	check("graph driver wins", "/var/lib/docker/overlay2/x/merged", nil)
	ctr.GraphDriver, ctr.Driver = nil, "overlayfs"
	ctr.State = &container.State{Status: container.StateExited}
	if _, err := r.s.RootFS(t.Context(), ctr.ID); err == nil {
		t.Fatal("stopped container has a root")
	}
}

func TestMountedAtUnescapes(t *testing.T) {
	p := filepath.Join(t.TempDir(), "mountinfo")
	if err := os.WriteFile(p, []byte(`36 35 98:0 / /mnt/with\040space rw - ext4 /dev/x rw`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	prev := mounts.MountinfoPath
	mounts.MountinfoPath = p
	t.Cleanup(func() { mounts.MountinfoPath = prev })
	if !mountedAt("/mnt/with space") || mountedAt("/mnt/with") || mountedAt(`/mnt/with\040space`) {
		t.Fatal("mountinfo escapes")
	}
}
