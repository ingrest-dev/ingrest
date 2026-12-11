package containers

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/systasks"
)

const backupMarker = "-ingrest-old-"

func (s *Service) RecoverTask(locks *jobs.Runner) systasks.Task {
	started := time.Now()
	return systasks.Task{Key: "containers.recover", Every: cmp.Or(s.recovery, time.Minute), Run: func(ctx context.Context, _ bool) error {
		if left := s.recoverPass(ctx, locks, started); left > 0 {
			return fmt.Errorf("%d containers left by an interrupted update or recreate are not restored yet", left)
		}
		return nil
	}}
}

func holdAll(locks *jobs.Runner, keys ...string) (func(), bool) {
	var done []func()
	release := func() {
		for _, f := range done {
			f()
		}
	}
	for _, k := range slices.Compact(slices.Sorted(slices.Values(keys))) {
		f, ok := locks.TryHold(k)
		if !ok {
			release()
			return nil, false
		}
		done = append(done, f)
	}
	return release, true
}

func (s *Service) recoverPass(ctx context.Context, locks *jobs.Runner, started time.Time) int {
	hs := s.runtimes(ctx)
	left := s.recoverSwaps(ctx, locks, hs) + s.recoverTags(ctx, hs, started)
	for _, h := range hs {
		rctx, cancel := context.WithTimeout(ctx, s.limit())
		n, err := s.recoverReplaced(rctx, locks, h, started)
		cancel()
		if err != nil {
			slog.Debug("recover replaced containers", "runtime", h.rt.Name(), "err", err)
		}
		left += n
	}
	return left
}

func (s *Service) recoverSwaps(ctx context.Context, locks *jobs.Runner, hs []handle) int {
	if s.deps.Store == nil {
		return 0
	}
	rows, err := s.deps.Store.Q.ListContainerSwaps(ctx, store.LocalNode)
	if err != nil {
		slog.Warn("read interrupted container swaps", "err", err)
		return 1
	}
	left := 0
	for _, row := range rows {
		h, ok := handleByName(hs, row.Runtime)
		if !ok {
			left++
			continue
		}
		release, ok := holdAll(locks, containerLock(row.Runtime, row.Name), containerLock(row.Runtime, cmp.Or(row.NewName, row.Name)))
		if !ok {
			continue
		}
		rctx, cancel := context.WithTimeout(ctx, s.limit())
		err := s.recoverOpenSwap(rctx, h, row.ID)
		cancel()
		release()
		if err != nil {
			slog.Warn("restore a container left by an interrupted swap", "container", row.Name, "err", err)
			left++
		}
	}
	return left
}

func (s *Service) recoverOpenSwap(ctx context.Context, h handle, id string) error {
	rows, err := s.deps.Store.Q.ListContainerSwaps(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(rows, func(r db.ContainerSwap) bool { return r.ID == id })
	if i < 0 {
		return nil
	}
	return s.recoverSwap(ctx, h, rows[i])
}

func handleByName(hs []handle, name string) (handle, bool) {
	for _, h := range hs {
		if h.rt.Name() == name {
			return h, true
		}
	}
	return handle{}, false
}

func (s *Service) recoverSwap(ctx context.Context, h handle, row db.ContainerSwap) error {
	var old *container.InspectResponse
	res, err := h.cli.ContainerInspect(ctx, row.OldID, client.ContainerInspectOptions{})
	switch {
	case err == nil:
		old = &res.Container
	case !cerrdefs.IsNotFound(err):
		return err
	}
	next, err := swapResults(ctx, h, row.ID)
	if err != nil {
		return err
	}
	if row.Phase != swapDone && len(next) > 0 && (old == nil || row.Phase == swapVerified) {
		if err := s.commitSwap(ctx, row); err != nil {
			return err
		}
		row.Phase = swapDone
	}
	if row.Phase == swapDone {
		if old != nil {
			if _, err := h.cli.ContainerRemove(ctx, old.ID, client.ContainerRemoveOptions{Force: true}); err != nil {
				return err
			}
			slog.Info("removed the previous container of a finished swap", "container", row.Name)
		}
		return s.endSwap(ctx, row.ID)
	}
	if old == nil {
		slog.Warn("an interrupted swap left neither the old nor the new container", "container", row.Name)
		return s.endSwap(ctx, row.ID)
	}
	if err := removeResults(ctx, h, row.ID); err != nil {
		return err
	}
	if trimName(old.Name) != row.Name {
		if _, err := h.cli.ContainerRename(ctx, old.ID, client.ContainerRenameOptions{NewName: row.Name}); err != nil {
			return err
		}
	}
	if row.WasRunning == 1 {
		if _, err := h.cli.ContainerStart(ctx, old.ID, client.ContainerStartOptions{}); err != nil {
			return err
		}
	}
	slog.Info("restored a container after an interrupted swap", "container", row.Name, "running", row.WasRunning == 1)
	return s.endSwap(ctx, row.ID)
}

func (s *Service) recoverReplaced(ctx context.Context, locks *jobs.Runner, h handle, before time.Time) (int, error) {
	res, err := h.cli.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: client.Filters{}.Add("name", backupMarker)})
	if err != nil {
		return 1, err
	}
	swaps, err := s.openSwaps(ctx)
	if err != nil {
		return 1, err
	}
	left := 0
	for _, c := range res.Items {
		if len(c.Names) == 0 || swaps[c.ID] {
			continue
		}
		backup := strings.TrimPrefix(c.Names[0], "/")
		i := strings.LastIndex(backup, backupMarker)
		if i <= 0 {
			continue
		}
		orig, stamp := backup[:i], backup[i+len(backupMarker):]
		sec, err := strconv.ParseInt(stamp, 10, 64)
		if err != nil || !time.Unix(sec, 0).Before(before) {
			continue
		}
		release, ok := locks.TryHold(containerLock(h.rt.Name(), orig))
		if !ok {
			continue
		}
		err = s.restoreBackup(ctx, h, c, backup, orig)
		release()
		if err != nil {
			slog.Warn("restore a container left by an interrupted recreate", "container", backup, "err", err)
			left++
		}
	}
	return left, nil
}

func (s *Service) restoreBackup(ctx context.Context, h handle, c container.Summary, backup, orig string) error {
	cur, err := h.cli.ContainerInspect(ctx, orig, client.ContainerInspectOptions{})
	switch {
	case err == nil && cur.Container.State != nil && cur.Container.State.Running && c.State != container.StateRunning:
		if _, err := h.cli.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{Force: true}); err != nil {
			return err
		}
		slog.Info("removed the previous container of a finished recreate", "container", backup)
		return nil
	case err == nil:
		slog.Warn("a recreate left a backup next to the container; both are kept", "container", orig, "backup", backup)
		return nil
	case !cerrdefs.IsNotFound(err):
		return err
	}
	if _, err := h.cli.ContainerRename(ctx, c.ID, client.ContainerRenameOptions{NewName: orig}); err != nil {
		return err
	}
	if c.State == container.StateRunning {
		return nil
	}
	ins, err := h.cli.ContainerInspect(ctx, c.ID, client.ContainerInspectOptions{})
	if err != nil {
		return err
	}
	if hc := ins.Container.HostConfig; hc == nil || hc.RestartPolicy.Name == "" || hc.RestartPolicy.Name == container.RestartPolicyDisabled {
		slog.Info("restored a container after an interrupted recreate; it stays stopped", "container", orig)
		return nil
	}
	if _, err := h.cli.ContainerStart(ctx, c.ID, client.ContainerStartOptions{}); err != nil {
		return err
	}
	slog.Info("restored and started a container after an interrupted recreate", "container", orig)
	return nil
}
