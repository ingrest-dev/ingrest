package compose

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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
	shutdownWait = 15 * time.Second
	dockerWait   = 2 * time.Minute
	inspectWait  = 10 * time.Second
	restartPoll  = 200 * time.Millisecond
)

type Stopped struct {
	api      *client.Client
	out      io.Writer
	items    []container.Summary
	stopping bool
	limits   restartLimits
	answered time.Time
}

type restartLimits struct {
	total, shutdown, docker, inspect, start time.Duration
}

func (w *Stopped) Any() bool { return w != nil && len(w.items) > 0 }

func (w *Stopped) Restart(ctx context.Context, check func(paths []string) error) {
	if !w.Any() {
		return
	}
	ctx, cancel := jobs.Outlive(ctx, w.limits.total, w.limits.shutdown)
	defer cancel()
	left := slices.Clone(w.items)
	slices.Reverse(left)
	var busy []container.Summary
	if w.stopping {
		busy, left = left[:1], left[1:]
	}
	second := *w
	second.out = &lockedWriter{out: w.out}
	w.out = second.out
	var late []container.Summary
	var errs, lateErrs []error
	stopped := true
	var wg sync.WaitGroup
	if len(busy) > 0 {
		wg.Go(func() {
			if stopped = second.ended(ctx, busy[0].ID); stopped {
				late, lateErrs = second.bringUp(ctx, busy, check)
			}
		})
	}
	left, errs = w.bringUp(ctx, left, check)
	wg.Wait()
	errs = append(lateErrs, errs...)
	if len(busy) > 0 && stopped && len(errs) > 0 && ctx.Err() == nil {
		_, errs = w.bringUp(ctx, append(late, left...), check)
	}
	if !stopped {
		_, _ = fmt.Fprintf(w.out, "warning: %s did not stop in time and is not started again\n", canonicalName(busy[0]))
	}
	for _, err := range errs {
		_, _ = fmt.Fprintf(w.out, "warning: %v\n", err)
	}
}

type lockedWriter struct {
	mu  sync.Mutex
	out io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.out.Write(p)
}

func (w *Stopped) bringUp(ctx context.Context, left []container.Summary, check func(paths []string) error) ([]container.Summary, []error) {
	w.answered = time.Now()
	for {
		rest, errs, retry := w.startAll(ctx, left, check)
		if left = rest; !retry || !w.again(ctx) {
			return left, errs
		}
	}
}

func (w *Stopped) ended(ctx context.Context, id string) bool {
	w.answered = time.Now()
	for {
		running, err := w.running(ctx, id)
		w.heard(err)
		if err == nil && !running {
			return true
		}
		if !w.again(ctx) {
			return false
		}
	}
}

func (w *Stopped) again(ctx context.Context) bool {
	return time.Since(w.answered) <= w.limits.docker && pause(ctx)
}

func (w *Stopped) heard(err error) bool {
	if unreachable(err) {
		return false
	}
	w.answered = time.Now()
	return true
}

func (w *Stopped) alive(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, w.limits.inspect)
	defer cancel()
	_, err := w.api.Ping(ctx, client.PingOptions{})
	return w.heard(err)
}

func pause(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(restartPoll):
		return true
	}
}

func (w *Stopped) running(ctx context.Context, id string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, w.limits.inspect)
	defer cancel()
	res, err := w.api.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if cerrdefs.IsNotFound(err) {
		return false, nil
	}
	return err == nil && (res.Container.State == nil || res.Container.State.Running), err
}

func (w *Stopped) startAll(ctx context.Context, left []container.Summary, check func(paths []string) error) ([]container.Summary, []error, bool) {
	for {
		var failed []container.Summary
		var errs []error
		slow := false
		for i, c := range left {
			err := w.start(ctx, c, check)
			heard := w.heard(err)
			if err == nil {
				continue
			}
			failed, errs = append(failed, c), append(errs, err)
			if heard {
				continue
			}
			if !errors.Is(err, context.DeadlineExceeded) || !w.alive(ctx) {
				return append(failed, left[i+1:]...), append(errs, silent(left[i+1:])...), true
			}
			slow = true
		}
		if slow || len(failed) == len(left) {
			return failed, errs, slow
		}
		left = failed
	}
}

func silent(left []container.Summary) []error {
	errs := make([]error, 0, len(left))
	for _, c := range left {
		errs = append(errs, fmt.Errorf("%s did not start again: no answer from Docker in time", canonicalName(c)))
	}
	return errs
}

func unreachable(err error) bool {
	_, transport := errors.AsType[*url.Error](err)
	return transport || client.IsErrConnectionFailed(err) || cerrdefs.IsUnavailable(err)
}

func (w *Stopped) start(ctx context.Context, c container.Summary, check func(paths []string) error) error {
	ctx, cancel := context.WithTimeout(ctx, w.limits.start)
	defer cancel()
	name := canonicalName(c)
	var sources []string
	for _, m := range c.Mounts {
		p, err := mountSource(ctx, w.api, m)
		if err != nil && !cerrdefs.IsNotFound(err) {
			return fmt.Errorf("%s did not start again: %w", name, err)
		}
		if filepath.IsAbs(p) {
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
	w := &Stopped{api: api, out: out, limits: restartLimits{total: restartWait, shutdown: shutdownWait, docker: dockerWait, inspect: inspectWait, start: dockerWait}}
	var writers []container.Summary
	for _, c := range res.Items {
		if c.State == container.StateExited || c.State == container.StateCreated || c.State == container.StateDead {
			continue
		}
		writes, err := writesTo(ctx, api, c, paths)
		if err != nil {
			return nil, err
		}
		if writes {
			writers = append(writers, c)
		}
	}
	for _, c := range writers {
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

func writesTo(ctx context.Context, api *client.Client, c container.Summary, paths []string) (bool, error) {
	var unread error
	for _, m := range c.Mounts {
		if !m.RW {
			continue
		}
		source, err := mountSource(ctx, api, m)
		if err != nil && !cerrdefs.IsNotFound(err) {
			unread = fmt.Errorf("find the folder of volume %s in %s: %w", m.Name, canonicalName(c), err)
		} else if holds(source, paths) {
			return true, nil
		}
	}
	return false, unread
}

func holds(dir string, paths []string) bool {
	return dir != "" && slices.ContainsFunc(paths, func(p string) bool {
		rel, err := filepath.Rel(dir, p)
		return err == nil && rel != "." && filepath.IsLocal(rel)
	})
}

func mountSource(ctx context.Context, api *client.Client, m container.MountPoint) (string, error) {
	if m.Type != mount.TypeVolume || m.Name == "" || m.Driver != "" && m.Driver != "local" {
		return m.Source, nil
	}
	v, err := api.VolumeInspect(ctx, m.Name, client.VolumeInspectOptions{})
	if err != nil {
		return m.Source, err
	}
	return cmp.Or(v.Volume.Options["device"], m.Source), nil
}
