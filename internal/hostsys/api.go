package hostsys

import (
	"context"
	"errors"
	"net/http"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/jobs"
)

const tag = "Host"

type servicesOut struct {
	Body *HostServices
}

type swapOut struct {
	Body *HostSwap
}

type swapIn struct {
	Body SwapInput
}

type tuningOut struct {
	Body *HostTuning
}

type tuningIn struct {
	Key  string `path:"key"`
	Body TuningInput
}

type hostnameIn struct {
	Body struct {
		Name string `json:"name" maxLength:"64" doc:"New host name; letters are lowercased"`
	}
}

type hostnameOut struct {
	Body HostnameResult
}

type empty struct{}

func submit(ctx context.Context, runner *jobs.Runner, kind string, params any) (*api.Accepted, error) {
	actor := auth.ActorOf(ctx)
	return runner.Accept(ctx, jobs.Spec{Kind: kind, Target: "swap", LockKey: "host.swap", Actor: actor, Params: params})
}

func tuningErr(err error) error {
	switch {
	case errors.Is(err, ErrTuningKey):
		return api.NewError(http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, ErrTuningUnavailable):
		return api.NewError(http.StatusUnprocessableEntity, "unavailable", err.Error())
	}
	return err
}

func Register(r *api.Registry, svc *Service, runner *jobs.Runner) {
	runner.Register(jobs.Kind{Name: JobSwapSet, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		var in SwapInput
		if err := run.Params(&in); err != nil {
			return nil, err
		}
		return nil, svc.SetSwap(ctx, run, in)
	}})
	runner.Register(jobs.Kind{Name: JobSwapRemove, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		return nil, svc.RemoveSwap(ctx, run)
	}})

	api.Register(r, api.Op{
		ID: "getHostSwap", Method: http.MethodGet, Path: "/system/swap", Tag: tag, Scope: "system:read", ReadOnly: true,
		Summary:     "Swap of this node",
		Description: "The file managed by the panel, every active swap device and the memory state. Partitions and zram are shown read-only.",
	}, func(ctx context.Context, _ *struct{}) (*swapOut, error) {
		return &swapOut{Body: svc.Swap(ctx)}, nil
	})

	api.Register(r, api.Op{
		ID: "setHostSwap", Method: http.MethodPut, Path: "/system/swap", Tag: tag, Scope: "system:write", Sudo: true, Destructive: true, Status: http.StatusAccepted,
		Summary:     "Create or resize the swap file (job)",
		Description: "Writes the new file first, then swaps it in, so a failure leaves the old one working. Works on ext4, XFS and btrfs; refused on ZFS and in containers. Refused when the file does not fit on the disk or the pages in the old file do not fit in memory.",
	}, func(ctx context.Context, in *swapIn) (*api.Accepted, error) {
		if err := svc.CheckSwap(ctx, in.Body.SizeMB); err != nil {
			return nil, api.NewError(http.StatusUnprocessableEntity, "invalid", err.Error())
		}
		return submit(ctx, runner, JobSwapSet, in.Body)
	})

	api.Register(r, api.Op{
		ID: "removeHostSwap", Method: http.MethodDelete, Path: "/system/swap", Tag: tag, Scope: "system:write", Sudo: true, Destructive: true, Status: http.StatusAccepted,
		Summary:     "Remove the swap file (job)",
		Description: "Moves the pages back to memory and deletes the file. Refused when they do not fit.",
	}, func(ctx context.Context, _ *struct{}) (*api.Accepted, error) {
		if !svc.swapManaged() {
			return nil, api.Conflict("no_swap", ErrSwapNone.Error())
		}
		return submit(ctx, runner, JobSwapRemove, nil)
	})

	api.Register(r, api.Op{
		ID: "getHostTuning", Method: http.MethodGet, Path: "/system/tuning", Tag: tag, Scope: "system:read", ReadOnly: true,
		Summary:     "Kernel settings the panel can tune",
		Description: "Current and recommended value of each setting, and whether it is available here. `mismatch` means another sysctl file overrides the panel's value.",
	}, func(ctx context.Context, _ *struct{}) (*tuningOut, error) {
		return &tuningOut{Body: svc.Tuning(ctx)}, nil
	})

	api.Register(r, api.Op{
		ID: "setHostTuning", Method: http.MethodPut, Path: "/system/tuning/{key}", Tag: tag, Scope: "system:write", Sudo: true, Idempotent: true,
		Summary:     "Turn a kernel setting on or off",
		Description: "Turning on applies the value and reads it back; a refused value is undone. Turning off restores the previous value.",
	}, func(ctx context.Context, in *tuningIn) (*tuningOut, error) {
		v, err := svc.SetTuning(ctx, in.Key, in.Body.On)
		if err != nil {
			return nil, tuningErr(err)
		}
		return &tuningOut{Body: v}, nil
	})

	api.Register(r, api.Op{
		ID: "getHostServices", Method: http.MethodGet, Path: "/system/services", Tag: tag, Scope: "system:read", ReadOnly: true,
		Summary:     "Docker engines, running jobs and sites of this node",
		Description: "Read it before rebootHost, controlRuntime or restartPanel: what runs here and what each of them interrupts.",
	}, func(ctx context.Context, _ *struct{}) (*servicesOut, error) {
		return &servicesOut{Body: svc.Services(ctx)}, nil
	})

	api.Register(r, api.Op{
		ID: "setHostname", Method: http.MethodPut, Path: "/system/hostname", Tag: tag, Scope: "system:write", Sudo: true, Idempotent: true,
		Summary:     "Change the host name",
		Description: "Sets the name with hostnamectl and keeps the 127.0.1.1 line of /etc/hosts in step. With cloud-init it also sets preserve_hostname, so a reboot keeps the name. Refused in containers: their host sets the name.",
	}, func(ctx context.Context, in *hostnameIn) (*hostnameOut, error) {
		res, err := svc.SetHostname(ctx, in.Body.Name)
		switch {
		case errors.Is(err, ErrHostnameInvalid):
			return nil, api.Invalid("invalid", "body.name", err.Error(), err.Error())
		case errors.Is(err, ErrHostnameContainer):
			return nil, api.Conflict("container", err.Error())
		case err != nil:
			return nil, err
		}
		return &hostnameOut{Body: res}, nil
	})

	api.Register(r, api.Op{
		ID: "rebootHost", Method: http.MethodPost, Path: "/system/reboot", Tag: tag, Scope: "system:write", Sudo: true, Destructive: true, Status: http.StatusAccepted,
		Summary:     "Reboot the server",
		Description: "Runs after this response. Everything goes down; the panel and Docker start by themselves, containers return by their restart policy. Docker or the panel stopped by hand start too. API and MCP calls fail until the server is back, usually a minute or two. Check getHostServices first.",
	}, func(context.Context, *struct{}) (*empty, error) {
		if err := svc.d.Reboot(); err != nil {
			if errors.Is(err, ErrNoSystemd) {
				return nil, api.Conflict("no_systemd", err.Error())
			}
			return nil, err
		}
		return &empty{}, nil
	})
}
