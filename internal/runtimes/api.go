package runtimes

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/jobs"
)

const JobInstall = "runtimes.install"

type statusOut struct {
	Body *RuntimesStatus
}

type controlIn struct {
	Body ControlInput
}

type installIn struct {
	Kind Kind `path:"kind" enum:"docker"`
}

type InstallParams struct {
	Want string `json:"want,omitempty"`
}

func (s *Service) Install(ctx context.Context, run io.Writer) error {
	return s.install(ctx, run, "")
}

func (s *Service) install(ctx context.Context, run io.Writer, want string) error {
	err := s.installDocker(ctx, run, want)
	if err == nil {
		s.ensureAppArmor(ctx, run)
	}
	s.changed()
	return err
}

type engineConfigsOut struct {
	Body struct {
		Items []EngineConfig `json:"items"`
	}
}

type engineUpdateIn struct {
	Kind Kind `path:"kind" enum:"docker"`
	Body EngineUpdate
}

type socketUpdateIn struct {
	Body SocketUpdate
}

type engineUpdateOut struct {
	Body *EngineResult
}

func engineErr(err error) error {
	var fe *fielderr.Error
	if errors.As(err, &fe) {
		return api.Invalid("invalid", "body."+fe.Field, fe.Msg, fe.Error())
	}
	if errors.Is(err, ErrBusy) {
		return api.Conflict("busy", err.Error())
	}
	return err
}

var dockerGate = jobs.OthersWait{Wait: 30 * time.Minute, Poll: 5 * time.Second, Stuck: 6 * time.Hour, Before: "before Docker restarts", Refused: "Docker was not changed"}

func (s *Service) exclusive(ctx context.Context, run *jobs.Run) (func(), error) {
	release, err := run.Exclusive(ctx, dockerGate)
	if err != nil {
		return nil, err
	}
	s.mark(1)
	return sync.OnceFunc(func() {
		s.mark(-1)
		release()
	}), nil
}

func (s *Service) mark(d int) {
	if d > 0 {
		s.apply.Lock()
		defer s.apply.Unlock()
	}
	s.mu.Lock()
	s.changing += d
	s.mu.Unlock()
}

func (s *Service) runInstall(ctx context.Context, run *jobs.Run, after func()) error {
	release, err := s.exclusive(ctx, run)
	if err != nil {
		return err
	}
	defer release()
	var p InstallParams
	if err := run.Params(&p); err != nil {
		return err
	}
	before := s.dockerVersion(ctx)
	err = s.install(ctx, run, p.Want)
	s.recordInstall(ctx, run, before, err)
	if after != nil {
		after()
	}
	return err
}

func (s *Service) runControl(ctx context.Context, run *jobs.Run) error {
	var in ControlInput
	if err := run.Params(&in); err != nil {
		return err
	}
	if in.Action != "start" {
		release, err := s.exclusive(ctx, run)
		if err != nil {
			return err
		}
		defer release()
	}
	return s.Control(ctx, run, in)
}

func registerSettings(svc *Service, runner *jobs.Runner) {
	runner.Register(jobs.Kind{Name: JobSettings, Protected: true, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		return nil, svc.runSettings(ctx, run)
	}})
}

func Register(r *api.Registry, svc *Service, runner *jobs.Runner, after func()) {
	tag := "Container runtimes"
	svc.runner = runner
	registerSettings(svc, runner)

	runner.Register(jobs.Kind{Name: JobInstall, Protected: true, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		return nil, svc.runInstall(ctx, run, after)
	}})

	api.Register(r, api.Op{
		ID: "getRuntimes", Method: http.MethodGet, Path: "/system/runtimes", Tag: tag, Scope: "system:read", ReadOnly: true,
		Summary:     "Docker installation state",
		Description: "Installed version and source of Docker and how the panel installs it on this OS (get.docker.com).",
	}, func(ctx context.Context, _ *struct{}) (*statusOut, error) {
		st, err := svc.Status(ctx)
		if err != nil {
			return nil, err
		}
		return &statusOut{Body: st}, nil
	})

	api.Register(r, api.Op{
		ID: "getEngineConfigs", Method: http.MethodGet, Path: "/system/runtimes/config", Tag: tag, Scope: "system:read", ReadOnly: true,
		Summary:     "Managed daemon settings of Docker",
		Description: "Docker settings live in the daemon.json the running daemon reads (see `layout.config_file`); the panel changes only its own keys and keeps the rest.",
	}, func(ctx context.Context, _ *struct{}) (*engineConfigsOut, error) {
		items, err := svc.EngineConfigs(ctx)
		if err != nil {
			return nil, err
		}
		out := &engineConfigsOut{}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "setDockerSocket", Method: http.MethodPut, Path: "/system/runtimes/docker/socket", Tag: tag, Scope: "system:write", Sudo: true, Destructive: true,
		Summary:     "Set the Docker socket",
		Description: "Pins the socket of the system Docker daemon. Without it the panel reads the socket from the running daemon, then falls back to the default paths. An empty value returns to automatic detection. The socket must answer as Docker and be served by root.",
	}, func(ctx context.Context, in *socketUpdateIn) (*struct{}, error) {
		if err := svc.SetSocket(ctx, in.Body.Socket); err != nil {
			return nil, engineErr(err)
		}
		audit.Detail(ctx, "socket", in.Body.Socket)
		return nil, nil
	})

	api.Register(r, api.Op{
		ID: "updateEngineConfig", Method: http.MethodPut, Path: "/system/runtimes/{kind}/config", Tag: tag, Scope: "system:write", Sudo: true, Destructive: true,
		Summary:     "Change the daemon settings of a runtime",
		Description: "Docker: the new daemon.json is checked with `dockerd --validate`, the old one is kept as daemon.json.ingrest-bak, and the daemon reloads. DNS, address pools, log limits and removing all mirrors need a restart: pass `restart` to start a job (`job_id`) that waits for running jobs, writes the file and restarts Docker; when the daemon does not come back, the daemon.json from before this change is restored, with live restore on if the change turned it on; settings saved earlier without a restart stay in it. Live restore turns on and off without a restart, but only in a running Docker. A cancel stops the job only before the file is written. `restarting` in GET /system/runtimes/config shows the job, `restart_error` tells why it failed, and another change meanwhile gets 409 `busy`.",
	}, func(ctx context.Context, in *engineUpdateIn) (*engineUpdateOut, error) {
		var log bytes.Buffer
		res, err := svc.UpdateDocker(ctx, in.Body, auth.ActorOf(ctx), &log)
		if err != nil {
			if log.Len() > 0 {
				err = fmt.Errorf("%w\n%s", err, log.String())
			}
			return nil, engineErr(err)
		}
		audit.Detail(ctx, "changed", res.Changed)
		if res.Restarted {
			audit.Detail(ctx, "restarted", true)
		}
		if res.JobID != "" {
			audit.Detail(ctx, "job", res.JobID)
		}
		return &engineUpdateOut{Body: res}, nil
	})

	api.Register(r, api.Op{
		ID: "checkRuntimes", Method: http.MethodPost, Path: "/system/runtimes/check", Tag: tag, Scope: "system:write", External: true,
		Summary: "Look up the newest Docker release now",
	}, func(ctx context.Context, _ *struct{}) (*statusOut, error) {
		st, err := svc.Check(ctx)
		if err != nil {
			return nil, err
		}
		return &statusOut{Body: st}, nil
	})

	runner.Register(jobs.Kind{Name: JobControl, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		return nil, svc.runControl(ctx, run)
	}})

	api.Register(r, api.Op{
		ID: "controlRuntime", Method: http.MethodPost, Path: "/system/runtimes/control", Tag: tag, Scope: "system:write", Sudo: true, Destructive: true, Status: http.StatusAccepted,
		Summary:     "Start, stop or restart Docker (job)",
		Description: "`runtime` is `docker`, `docker@<user>` or `all`. Stopping root Docker covers docker.socket too, so the next API call cannot start it again. A stopped engine stays stopped until it is started here, and starts again at the next boot. getHostServices lists the sites and jobs that depend on each engine.",
	}, func(ctx context.Context, in *controlIn) (*api.Accepted, error) {
		if err := svc.ValidateControl(ctx, in.Body); err != nil {
			return nil, api.NewError(http.StatusUnprocessableEntity, "invalid", err.Error())
		}
		actor := auth.ActorOf(ctx)
		return runner.Accept(ctx, jobs.Spec{Kind: JobControl, Target: in.Body.Runtime, LockKey: "runtimes", Actor: actor, Params: in.Body})
	})

	api.Register(r, api.Op{
		ID: "installRuntime", Method: http.MethodPost, Path: "/system/runtimes/{kind}/install", Tag: tag, Scope: "system:write", Sudo: true, Destructive: true, Status: http.StatusAccepted, External: true,
		Summary:     "Install, switch or update a container runtime (job)",
		Description: "Installs the runtime, replaces a distribution package with the recommended source, or updates it to the newest release, depending on `action` in GET /system/runtimes. Containers, images and volumes are kept; running containers restart with the daemon.",
	}, func(ctx context.Context, in *installIn) (*api.Accepted, error) {
		st, err := svc.Status(ctx)
		if err != nil {
			return nil, err
		}
		var p InstallParams
		for _, it := range st.Items {
			if it.Kind == in.Kind && it.Method == "" {
				return nil, api.NewError(http.StatusUnprocessableEntity, "unsupported", errors.Join(ErrUnsupported, errors.New(it.Reason)).Error())
			}
			if it.Kind == in.Kind && it.Action == ActionUpdate {
				p.Want = it.Latest
			}
		}
		actor := auth.ActorOf(ctx)
		return runner.Accept(ctx, jobs.Spec{Kind: JobInstall, Target: string(in.Kind), LockKey: "runtimes", Actor: actor, Params: p})
	})
}
