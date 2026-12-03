package containers

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/textx"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

const (
	maxHealthWait     = 5 * time.Minute
	defaultHCInterval = 30 * time.Second
	defaultHCTimeout  = 30 * time.Second
	defaultHCRetries  = 3
)

var ErrImageRefused = errors.New("the image check refused the image")

type refusedError struct{ err error }

func (e *refusedError) Error() string        { return e.err.Error() }
func (e *refusedError) Unwrap() error        { return e.err }
func (e *refusedError) Is(target error) bool { return target == ErrImageRefused }

func ImageRefused(err error) error { return &refusedError{err: err} }

type verifyError struct{ err error }

func (e *verifyError) Error() string { return e.err.Error() }
func (e *verifyError) Unwrap() error { return e.err }

func verifyFailed(format string, args ...any) error {
	return &verifyError{err: fmt.Errorf(format, args...)}
}

func startFailed(err error) error {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return &verifyError{err: err}
}

func newImageFailed(err error) bool {
	var v *verifyError
	return errors.As(err, &v) || errors.Is(err, ErrImageRefused)
}

func notTheImage(err error) error {
	var v *verifyError
	if errors.As(err, &v) {
		return errors.New(err.Error())
	}
	return err
}

func healthWait(hc *container.HealthConfig) time.Duration {
	interval, timeout, retries := defaultHCInterval, defaultHCTimeout, defaultHCRetries
	var start time.Duration
	if hc != nil {
		if hc.Interval > 0 {
			interval = hc.Interval
		}
		if hc.Timeout > 0 {
			timeout = hc.Timeout
		}
		if hc.Retries > 0 {
			retries = hc.Retries
		}
		start = hc.StartPeriod
	}
	return min(start+(interval+timeout)*time.Duration(retries+1), max(maxHealthWait, start+interval+timeout))
}

func (s *Service) waitUpdated(ctx context.Context, h handle, id string) error {
	ins, err := h.cli.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		return runtimeErr(err)
	}
	if st := ins.Container.State; st != nil && st.Health != nil && st.Health.Status != container.NoHealthcheck && st.Health.Status != "" {
		return s.waitHealthy(ctx, h, id, healthWait(ins.Container.Config.Healthcheck))
	}
	restarts := ins.Container.RestartCount
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(s.settleWait):
	}
	ins, err = h.cli.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		return runtimeErr(err)
	}
	if err := runningErr(ins.Container.State); err != nil {
		return err
	}
	if ins.Container.RestartCount > restarts {
		return verifyFailed("new container restarted %d times within %s", ins.Container.RestartCount-restarts, s.settleWait)
	}
	return nil
}

func runningErr(st *container.State) error {
	if st != nil && st.Running && !st.Restarting {
		return nil
	}
	code := 0
	if st != nil {
		code = st.ExitCode
	}
	return verifyFailed("new container exited with code %d", code)
}

func (s *Service) waitHealthy(ctx context.Context, h handle, id string, limit time.Duration) error {
	deadline := time.Now().Add(limit)
	tick := time.NewTicker(s.healthPoll)
	defer tick.Stop()
	for {
		ins, err := h.cli.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
		if err != nil {
			return runtimeErr(err)
		}
		st := ins.Container.State
		if err := runningErr(st); err != nil {
			return err
		}
		if st.Health == nil {
			return nil
		}
		switch st.Health.Status {
		case container.Healthy:
			return nil
		case container.Unhealthy:
			return verifyFailed("new container is unhealthy: %s", lastProbe(st.Health))
		}
		if time.Now().After(deadline) {
			return verifyFailed("new container did not become healthy within %s", limit.Round(time.Second))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

func lastProbe(h *container.Health) string {
	if h == nil || len(h.Log) == 0 {
		return "no probe output"
	}
	out := strings.ToValidUTF8(textx.Cut(h.Log[len(h.Log)-1].Output, 200), "")
	return fmt.Sprintf("exit %d: %s", h.Log[len(h.Log)-1].ExitCode, out)
}
