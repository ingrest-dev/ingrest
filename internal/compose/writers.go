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
	"github.com/ingrest-dev/ingrest/internal/jobs"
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

const (
	restartWait  = 5 * time.Minute
	shutdownWait = 12 * time.Second
	exitPoll     = 200 * time.Millisecond
	dockerWait   = 20 * time.Second
)

type Stopped struct {
	api      *client.Client
	out      io.Writer
	items    []container.Summary
	stopping bool
	wait     time.Duration
	shutdown time.Duration
	silence  time.Duration
}

func (w *Stopped) Any() bool { return w != nil && len(w.items) > 0 }

func (w *Stopped) Restart(ctx context.Context, check func(paths []string) error) {
	if !w.Any() {
		return
	}
	wait, cancel := jobs.Outlive(ctx, w.wait, w.shutdown)
	defer cancel()
	ctx, stop := jobs.Outlive(ctx, w.wait+w.wait/4, w.shutdown+w.shutdown/4)
	defer stop()
	left := slices.Clone(w.items)
	slices.Reverse(left)
	var last []container.Summary
	if w.stopping {
		last, left = left[:1], left[1:]
	}
	left, errs := w.startAll(ctx, left, check)
	if len(last) > 0 {
		if w.exited(wait, last[0].ID) {
			left = append(last, left...)
		} else {
			_, _ = fmt.Fprintf(w.out, "warning: %s did not stop in time and is not started again\n", canonicalName(last[0]))
		}
		_, errs = w.startAll(ctx, left, check)
	}
	for _, err := range errs {
		_, _ = fmt.Fprintf(w.out, "warning: %v\n", err)
	}
}

func (w *Stopped) exited(ctx context.Context, id string) bool {
	answered := time.Now()
	for {
		res, err := w.api.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
		if cerrdefs.IsNotFound(err) || err == nil && res.Container.State != nil && !res.Container.State.Running {
			return true
		}
		if err == nil {
			answered = time.Now()
		} else if time.Since(answered) > w.silence {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(exitPoll):
		}
	}
}

func (w *Stopped) startAll(ctx context.Context, left []container.Summary, check func(paths []string) error) ([]container.Summary, []error) {
	for {
		var failed []container.Summary
		var errs []error
		for _, c := range left {
			if err := w.start(ctx, c, check); err != nil {
				failed, errs = append(failed, c), append(errs, err)
			}
		}
		if len(failed) == len(left) {
			return failed, errs
		}
		left = failed
	}
}

func (w *Stopped) start(ctx context.Context, c container.Summary, check func(paths []string) error) error {
	name := canonicalName(c)
	var sources []string
	for _, m := range c.Mounts {
		if p := mountSource(ctx, w.api, m); filepath.IsAbs(p) {
			sources = append(sources, p)
		}
	}
	if err := check(sources); err != nil {
		return fmt.Errorf("%s stays off: %w", name, err)
	}
	_, err := w.api.ContainerStart(ctx, c.ID, client.ContainerStartOptions{})
	if cerrdefs.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%s did not start again: %w", name, err)
	}
	_, _ = fmt.Fprintf(w.out, "Started %s again\n", name)
	return nil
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
	w := &Stopped{api: api, out: out, wait: restartWait, shutdown: shutdownWait, silence: dockerWait}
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
		if _, err := api.ContainerStop(ctx, c.ID, client.ContainerStopOptions{}); err != nil && !cerrdefs.IsNotFound(err) && !cerrdefs.IsNotModified(err) {
			w.stopping = ctx.Err() != nil
			return w, fmt.Errorf("stop %s: %w", name, err)
		}
	}
	return w, nil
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
