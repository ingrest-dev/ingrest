package rootless

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/jobs"
)

const JobEnable = "rootless.enable"

type rootlessOut struct {
	Body RootlessStatus
}

type rootlessEnableIn struct {
	Body RootlessInput
}

type rootlessIDIn struct {
	ID string `path:"id" maxLength:"64"`
}

type rootlessPortsIn struct {
	Body struct {
		Start int `json:"start" minimum:"0" maximum:"1024" doc:"Lowest port unprivileged users may bind; 1024 is the kernel default"`
	}
}

func apiErr(err error) error {
	var fe *fielderr.Error
	var ce *CmdError
	switch {
	case errors.As(err, &ce):
		return api.NewError(http.StatusUnprocessableEntity, "rootless_failed", ce.Error())
	case errors.Is(err, ErrNotFound):
		return api.NotFound()
	case errors.Is(err, ErrUnavailable):
		return api.Conflict("unavailable", err.Error())
	case errors.As(err, &fe):
		return api.Invalid("invalid", "body."+fe.Field, fe.Msg, fe.Error())
	}
	return err
}

func Register(r *api.Registry, rl *Rootless, runner *jobs.Runner) {
	tag := "Rootless"

	runner.Register(jobs.Kind{Name: JobEnable, Protected: true, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		var in RootlessInput
		if err := run.Params(&in); err != nil {
			return nil, err
		}
		return nil, rl.Enable(ctx, in, run)
	}})

	api.Register(r, api.Op{
		ID: "getRootless", Method: http.MethodGet, Path: "/rootless", Tag: tag, Scope: "containers:read", ReadOnly: true,
		Summary: "Rootless Docker users and host prerequisites",
	}, func(ctx context.Context, _ *struct{}) (*rootlessOut, error) {
		st, err := rl.Status(ctx)
		if err != nil {
			return nil, apiErr(err)
		}
		return &rootlessOut{Body: *st}, nil
	})

	api.Register(r, api.Op{
		ID: "enableRootless", Method: http.MethodPost, Path: "/rootless/users", Tag: tag, Scope: "containers:write", Sudo: true, Status: http.StatusAccepted, Destructive: true, External: true,
		Summary:     "Enable rootless Docker for a user (job)",
		Description: "Installs missing packages, optionally creates the account, adds subordinate uid and gid ranges, enables lingering and starts a Docker daemon for the user. The user's containers and stacks then appear as runtime docker@<user>. For an existing account the first run restarts its systemd user manager, which ends the user's running processes. If the job fails, a daemon the user already had is left in place.",
	}, func(ctx context.Context, in *rootlessEnableIn) (*api.Accepted, error) {
		if err := rl.Check(ctx, in.Body); err != nil {
			return nil, apiErr(err)
		}
		actor := auth.ActorOf(ctx)
		j, err := runner.Submit(ctx, jobs.Spec{Kind: JobEnable, Target: in.Body.Name, LockKey: "rootless", Actor: actor, Params: in.Body})
		if err != nil {
			return nil, err
		}
		audit.SetTarget(ctx, in.Body.Name)
		audit.Detail(ctx, "job", j.ID)
		return api.NewAccepted(j.ID, string(j.Status)), nil
	})

	api.Register(r, api.Op{
		ID: "disableRootless", Method: http.MethodDelete, Path: "/rootless/users/{id}", Tag: tag, Scope: "containers:write", Sudo: true, Destructive: true, ProxyTimeout: disableLimit + time.Minute,
		Summary:     "Disable rootless Docker for a user",
		Description: "Stops the user's Docker daemon and disables lingering, which stops the user's containers. The account, images and volumes are kept.",
	}, func(ctx context.Context, in *rootlessIDIn) (*struct{}, error) {
		name, err := rl.Disable(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, name)
		return nil, nil
	})

	api.Register(r, api.Op{
		ID: "setRootlessPorts", Method: http.MethodPut, Path: "/rootless/ports", Tag: tag, Scope: "containers:write", Sudo: true, Destructive: true,
		Summary:     "Let unprivileged users bind low ports",
		Description: "Sets net.ipv4.ip_unprivileged_port_start now and in " + portSysctl + ". It applies to every user on the host.",
	}, func(ctx context.Context, in *rootlessPortsIn) (*rootlessOut, error) {
		if err := rl.SetPortStart(in.Body.Start); err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "start", in.Body.Start)
		st, err := rl.Status(ctx)
		if err != nil {
			return nil, apiErr(err)
		}
		return &rootlessOut{Body: *st}, nil
	})
}
