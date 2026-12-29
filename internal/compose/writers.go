package compose

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/engine"
)

func LinkIn(root *os.Root, rel string) (string, error) {
	cur := ""
	for part := range strings.SplitSeq(filepath.ToSlash(rel), "/") {
		cur = path.Join(cur, part)
		fi, err := root.Lstat(cur)
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			return cur, nil
		}
	}
	return "", nil
}

func StopWriters(ctx context.Context, out io.Writer, rt engine.Runtime, project string, paths []string) (bool, error) {
	if len(paths) == 0 {
		return false, nil
	}
	api, err := engine.APIOf(rt)
	if err != nil {
		return false, err
	}
	res, err := api.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: client.Filters{}.Add("label", labelProject+"="+project)})
	if err != nil {
		return false, fmt.Errorf("list the containers of %s: %w", project, err)
	}
	stopped := false
	for _, c := range res.Items {
		if c.State == container.StateExited || c.State == container.StateCreated || c.State == container.StateDead {
			continue
		}
		if !slices.ContainsFunc(c.Mounts, func(m container.MountPoint) bool { return m.RW && holds(mountSource(ctx, api, m), paths) }) {
			continue
		}
		name := canonicalName(c)
		_, _ = fmt.Fprintf(out, "Stopping %s: it can change folders that the next containers mount\n", name)
		if _, err := api.ContainerStop(ctx, c.ID, client.ContainerStopOptions{}); err != nil && !cerrdefs.IsNotFound(err) && !cerrdefs.IsNotModified(err) {
			return stopped, fmt.Errorf("stop %s: %w", name, err)
		}
		stopped = true
	}
	return stopped, nil
}

func holds(dir string, paths []string) bool {
	return dir != "" && slices.ContainsFunc(paths, func(p string) bool {
		rel, err := filepath.Rel(dir, p)
		return err == nil && rel != "." && filepath.IsLocal(rel)
	})
}

func mountSource(ctx context.Context, api *client.Client, m container.MountPoint) string {
	if m.Type != mount.TypeVolume || m.Name == "" {
		return m.Source
	}
	v, err := api.VolumeInspect(ctx, m.Name, client.VolumeInspectOptions{})
	if err != nil {
		return m.Source
	}
	return cmp.Or(v.Volume.Options["device"], m.Source)
}
