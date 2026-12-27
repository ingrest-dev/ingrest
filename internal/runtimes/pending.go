package runtimes

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const pendingKey = "runtimes.docker_restart"

const retryHint = "check the Docker log, change the settings here if they are the cause and restart again"

var errEdited = errors.New("daemon.json was edited during the restart")

var errNoResult = errors.New("the result of the last Docker restart was not recorded; check that Docker runs")

var restartLimit = 15 * time.Minute

func (s *Service) pendingSince(ctx context.Context) time.Time {
	ctx = context.WithoutCancel(ctx)
	raw, err := s.d.Store.Q.GetSetting(ctx, pendingKey)
	if err != nil {
		return time.Time{}
	}
	since, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil || s.startedSince(ctx, since) {
		return time.Time{}
	}
	return since
}

func (s *Service) markPending(ctx context.Context, since time.Time) error {
	return s.d.Store.Q.SetSetting(context.WithoutCancel(ctx), db.SetSettingParams{Key: pendingKey, Value: since.UTC().Format(time.RFC3339Nano), UpdatedAt: store.Now()})
}

func (s *Service) clearPending(ctx context.Context) {
	store.LogErr("clear the Docker restart mark", s.d.Store.Q.DeleteSetting(context.WithoutCancel(ctx), pendingKey))
}

func (s *Service) resetPending(ctx context.Context, since time.Time) {
	if since.IsZero() {
		s.clearPending(ctx)
		return
	}
	store.LogErr("restore the Docker restart mark", s.markPending(ctx, since))
}

func (s *Service) startedSince(ctx context.Context, since time.Time) bool {
	props, err := s.dockerUnit(ctx)
	if err != nil {
		return false
	}
	process, ready := unitTime(props["ExecMainStartTimestamp"]), unitTime(props["ActiveEnterTimestamp"])
	return !process.IsZero() && !process.Before(since) && !ready.Before(process)
}

func unitTime(v string) time.Time {
	sec, err := strconv.ParseInt(strings.TrimPrefix(strings.TrimSpace(v), "@"), 10, 64)
	if err != nil || sec <= 0 {
		return time.Time{}
	}
	return time.Unix(sec, 0)
}

func (s *Service) restartDocker(ctx context.Context, w io.Writer, c *daemonChange) error {
	restart := func(ctx context.Context) error {
		ctx, cancel := context.WithTimeoutCause(ctx, restartLimit, fmt.Errorf("no answer in %s", restartLimit))
		defer cancel()
		_, _ = s.d.Host.Output(ctx, "systemctl", "reset-failed", "docker.service")
		err := s.d.Host.Run(ctx, w, "systemctl", "restart", "docker")
		if err == nil {
			err = s.waitActive(ctx)
		}
		if err != nil && ctx.Err() != nil {
			return context.Cause(ctx)
		}
		return err
	}
	err := restart(ctx)
	if err == nil {
		s.clearPending(ctx)
		return nil
	}
	if len(c.changed) == 0 {
		if ctx.Err() != nil {
			return fmt.Errorf("stopped waiting for the Docker restart: %w", ctx.Err())
		}
		return fmt.Errorf("docker did not start: %v; %s", err, retryHint) //nolint:errorlint
	}
	kept := "the previous daemon.json, which is restored"
	if liveIn(c.next) && !liveIn(c.old) {
		kept += " with live restore on"
	}
	rerr := s.rollBack(c)
	switch {
	case errors.Is(rerr, errEdited):
		kept = "the daemon.json edited during the restart, which is kept"
	case rerr != nil:
		return fmt.Errorf("docker did not start with the new configuration and the previous daemon.json was not restored (%w): %v", rerr, err) //nolint:errorlint
	}
	store.LogErr("mark the Docker restart", s.markPending(ctx, s.now()))
	if berr := restart(context.WithoutCancel(ctx)); berr != nil {
		return fmt.Errorf("docker did not start with the new configuration (%v) nor with %s: %v; %s", err, kept, berr, retryHint) //nolint:errorlint
	}
	s.clearPending(ctx)
	return fmt.Errorf("docker did not start with the new configuration, it runs with %s: %v", kept, err) //nolint:errorlint
}

func (s *Service) rollBack(c *daemonChange) error {
	file := s.path(c.file)
	cur, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if !bytes.Equal(cur, c.next) {
		return errEdited
	}
	old := c.old
	if liveIn(c.next) && !liveIn(old) {
		if old, err = withLive(old); err != nil {
			return err
		}
	}
	if old != nil {
		return writeConfig(file, old, c.access)
	}
	return os.Remove(file)
}

func (s *Service) dockerFailed(ctx context.Context) bool {
	props, err := s.dockerUnit(ctx)
	return err == nil && props["ActiveState"] == "failed"
}
