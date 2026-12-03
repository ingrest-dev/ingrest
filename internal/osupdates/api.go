package osupdates

import (
	"context"
	"errors"
	"net/http"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/jobs"
)

const tag = "OS updates"

type osUpdatesOut struct {
	Body *OSUpdates
}

type osAutoOut struct {
	Body *OSAutoStatus
}

type osAutoIn struct {
	Body OSAutoSettings
}

func autoErr(err error) error {
	if errors.Is(err, ErrAutoUnsupported) || errors.Is(err, ErrAutoOff) {
		return api.NewError(http.StatusUnprocessableEntity, "unsupported", err.Error())
	}
	return err
}

func submit(ctx context.Context, runner *jobs.Runner, kind string, params any) (*api.Accepted, error) {
	actor := ""
	if p := auth.PrincipalFrom(ctx); p != nil {
		actor = p.Actor
	}
	return runner.Accept(ctx, jobs.Spec{Kind: kind, Target: "auto-updates", LockKey: "osupdates.auto", Actor: actor, Params: params})
}

func Register(r *api.Registry, svc *Service, runner *jobs.Runner) {
	runner.Register(jobs.Kind{Name: JobAutoSave, Protected: true, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		var in OSAutoSettings
		if err := run.Params(&in); err != nil {
			return nil, err
		}
		return nil, svc.SaveAuto(ctx, run, in)
	}})
	runner.Register(jobs.Kind{Name: JobAutoRun, Protected: true, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		return nil, svc.RunAuto(ctx, run)
	}})

	api.Register(r, api.Op{
		ID: "getOSUpdates", Method: http.MethodGet, Path: "/system/updates", Tag: tag, Scope: "system:read", ReadOnly: true,
		Summary:     "Pending OS package updates",
		Description: "Result of the last check with apt (Debian, Ubuntu) or dnf. The panel checks every 12 hours; automatic updates are set up at /system/updates/auto.",
	}, func(ctx context.Context, _ *struct{}) (*osUpdatesOut, error) {
		st, err := svc.Status(ctx)
		if err != nil {
			return nil, err
		}
		return &osUpdatesOut{Body: st}, nil
	})

	api.Register(r, api.Op{
		ID: "checkOSUpdates", Method: http.MethodPost, Path: "/system/updates/check", Tag: tag, Scope: "system:write", External: true,
		Summary: "Check for OS updates now", Description: "Refreshes the package lists (apt-get update) and lists upgradable packages. Takes up to a few minutes.",
	}, func(ctx context.Context, _ *struct{}) (*osUpdatesOut, error) {
		st, err := svc.Check(ctx)
		if errors.Is(err, ErrBusy) {
			return nil, api.Conflict("busy", err.Error())
		}
		if err != nil {
			return nil, err
		}
		return &osUpdatesOut{Body: st}, nil
	})

	api.Register(r, api.Op{
		ID: "getOSAutoUpdates", Method: http.MethodGet, Path: "/system/updates/auto", Tag: tag, Scope: "system:read", ReadOnly: true,
		Summary:     "Automatic OS updates",
		Description: "Settings, the effective apt state and the last unattended-upgrades run.",
	}, func(ctx context.Context, _ *struct{}) (*osAutoOut, error) {
		st, err := svc.AutoStatus(ctx)
		if err != nil {
			return nil, err
		}
		return &osAutoOut{Body: st}, nil
	})

	api.Register(r, api.Op{
		ID: "updateOSAutoUpdates", Method: http.MethodPut, Path: "/system/updates/auto", Tag: tag, Scope: "system:write", Sudo: true, Destructive: true, External: true,
		Summary:     "Set up automatic OS updates (job)",
		Description: "Installs unattended-upgrades when needed, writes " + AutoFile + " and checks it with a dry run; a failed check restores the previous file. Debian 12, 13 and Ubuntu 24.04, 26.04.",
	}, func(ctx context.Context, in *osAutoIn) (*api.Accepted, error) {
		if err := ValidateAuto(in.Body); err != nil {
			return nil, api.NewError(http.StatusUnprocessableEntity, "invalid", err.Error())
		}
		st, err := svc.AutoStatus(ctx)
		if err != nil {
			return nil, err
		}
		if !st.Supported {
			return nil, autoErr(ErrAutoUnsupported)
		}
		return submit(ctx, runner, JobAutoSave, in.Body)
	})

	api.Register(r, api.Op{
		ID: "runOSAutoUpdates", Method: http.MethodPost, Path: "/system/updates/auto/run", Tag: tag, Scope: "system:write", Sudo: true, Destructive: true, External: true,
		Summary:     "Install OS updates now (job)",
		Description: "Runs unattended-upgrades with the current settings, then checks for updates again.",
	}, func(ctx context.Context, _ *struct{}) (*api.Accepted, error) {
		st, err := svc.AutoStatus(ctx)
		if err != nil {
			return nil, err
		}
		if !st.Supported {
			return nil, autoErr(ErrAutoUnsupported)
		}
		if !st.Active {
			return nil, autoErr(ErrAutoOff)
		}
		return submit(ctx, runner, JobAutoRun, nil)
	})
}
