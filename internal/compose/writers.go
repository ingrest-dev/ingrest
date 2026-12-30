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
	"time"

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

const writerWait = 5 * time.Minute

type Stopped struct {
	api   *client.Client
	out   io.Writer
	items []container.Summary
}

func (w *Stopped) Any() bool { return w != nil && len(w.items) > 0 }

func (w *Stopped) Restart(ctx context.Context, check func() error) {
	if !w.Any() {
		return
	}
	if err := check(); err != nil {
		_, _ = fmt.Fprintf(w.out, "warning: the stopped containers stay off: %v\n", err)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writerWait)
	defer cancel()
	for _, c := range w.items {
		name := canonicalName(c)
		_, err := w.api.ContainerStart(ctx, c.ID, client.ContainerStartOptions{})
		switch {
		case err == nil:
			_, _ = fmt.Fprintf(w.out, "Started %s again\n", name)
		case !cerrdefs.IsNotFound(err) && !cerrdefs.IsNotModified(err):
			_, _ = fmt.Fprintf(w.out, "warning: %s did not start again: %v\n", name, err)
		}
	}
}

func StopWriters(ctx context.Context, out io.Writer, rt engine.Runtime, project string, paths []string) (*Stopped, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	api, err := engine.APIOf(rt)
	if err != nil {
		return nil, err
	}
	res, err := api.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: client.Filters{}.Add("label", labelProject+"="+project)})
	if err != nil {
		return nil, fmt.Errorf("list the containers of %s: %w", project, err)
	}
	w := &Stopped{api: api, out: out}
	for _, c := range res.Items {
		if c.State == container.StateExited || c.State == container.StateCreated || c.State == container.StateDead {
			continue
		}
		if !slices.ContainsFunc(c.Mounts, func(m container.MountPoint) bool { return m.RW && holds(mountSource(ctx, api, m), paths) }) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return w, err
		}
		name := canonicalName(c)
		_, _ = fmt.Fprintf(out, "Stopping %s: it can change folders that the next containers mount\n", name)
		w.items = append(w.items, c)
		if err := stopWriter(ctx, api, c.ID); err != nil {
			return w, fmt.Errorf("stop %s: %w", name, err)
		}
	}
	return w, nil
}

func stopWriter(ctx context.Context, api *client.Client, id string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writerWait)
	defer cancel()
	_, err := api.ContainerStop(ctx, id, client.ContainerStopOptions{})
	if cerrdefs.IsNotFound(err) || cerrdefs.IsNotModified(err) {
		return nil
	}
	return err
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
