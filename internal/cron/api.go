package cron

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

type cronIDIn struct {
	ID string `path:"id" format:"uuid"`
}

type cronJobOut struct {
	Body CronJob
}

type cronListOut struct {
	Body struct {
		Items    []CronJob `json:"items"`
		Timezone string    `json:"timezone" doc:"Schedules run in this server time zone"`
	}
}

type cronCreateIn struct {
	Body CronInput
}

type cronTrialIn struct {
	Body CronTrialInput
}

type cronTrialOut struct {
	Body CronTrial
}

type cronUpdateIn struct {
	ID   string `path:"id" format:"uuid"`
	Body CronInput
}

type cronEnabledIn struct {
	ID   string `path:"id" format:"uuid"`
	Body struct {
		Enabled bool `json:"enabled"`
	}
}

type cronRunsIn struct {
	ID    string `path:"id" format:"uuid"`
	Limit int    `query:"limit" minimum:"1" maximum:"100" default:"50"`
}

type cronRunsOut struct {
	Body struct {
		Items []CronRun `json:"items"`
	}
}

type cronRunOut struct {
	Body CronRun
}

type cronStartedOut struct {
	Body struct {
		RunID string `json:"run_id"`
	}
}

type cronScheduleIn struct {
	Expr  string `query:"expr" maxLength:"128"`
	Count int    `query:"count" minimum:"1" maximum:"20" default:"5"`
}

type cronScheduleOut struct {
	Body struct {
		Valid    bool        `json:"valid"`
		Error    string      `json:"error,omitempty"`
		Next     []time.Time `json:"next"`
		Timezone string      `json:"timezone"`
	}
}

func apiErr(err error) error {
	var fe *fielderr.Error
	switch {
	case errors.Is(err, ErrNotFound):
		return api.NotFound()
	case errors.Is(err, ErrNameTaken):
		return api.ConflictAt("exists", "body.name", err.Error())
	case errors.Is(err, ErrRunning):
		return api.Conflict("running", err.Error())
	case errors.Is(err, ErrReboot):
		return api.ConflictAt("reboot_exists", "body.spec.kind", err.Error())
	case errors.Is(err, ErrFinished):
		return api.Conflict("finished", err.Error())
	case errors.As(err, &fe):
		return api.Invalid("invalid", "body."+fe.Field, fe.Msg, fe.Error())
	}
	return err
}

func rebootSudo(ctx context.Context, svc *Service, id, verb string) error {
	job, err := svc.Get(ctx, id)
	if err != nil {
		return apiErr(err)
	}
	if job.Spec.Kind != "reboot" {
		return nil
	}
	if !auth.Elevated(ctx) {
		return api.Forbidden("sudo_required", verb+" a reboot job needs sudo")
	}
	return nil
}

func Register(r *api.Registry, svc *Service) {
	tag := "Cron"

	api.Register(r, api.Op{
		ID: "listCronJobs", Method: http.MethodGet, Path: "/cron", Tag: tag, Scope: "cron:read", ReadOnly: true,
		Summary: "List scheduled jobs",
	}, func(ctx context.Context, _ *struct{}) (*cronListOut, error) {
		items, err := svc.List(ctx)
		if err != nil {
			return nil, err
		}
		out := &cronListOut{}
		out.Body.Items, out.Body.Timezone = items, Timezone()
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "previewCronSchedule", Method: http.MethodGet, Path: "/cron/schedule", Tag: tag, Scope: "cron:read", ReadOnly: true,
		Summary: "Next run times of a schedule", Description: "valid is false with an error when the expression cannot be parsed.",
	}, func(_ context.Context, in *cronScheduleIn) (*cronScheduleOut, error) {
		out := &cronScheduleOut{}
		out.Body.Timezone, out.Body.Next = Timezone(), []time.Time{}
		next, err := NextRuns(in.Expr, time.Now(), in.Count)
		var fe *fielderr.Error
		switch {
		case errors.As(err, &fe):
			out.Body.Error = fe.Msg
		case err != nil:
			return nil, err
		default:
			out.Body.Valid, out.Body.Next = true, next
		}
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "createCronJob", Method: http.MethodPost, Path: "/cron", Tag: tag, Scope: "cron:write", Sudo: true, Status: http.StatusCreated, Destructive: true,
		Summary:     "Create a scheduled job",
		Description: "kind shell runs a command on the host as the given user, container runs it inside a running container, http sends a request. Secret env values are never returned and are masked in run output.",
	}, func(ctx context.Context, in *cronCreateIn) (*cronJobOut, error) {
		j, err := svc.Create(ctx, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, j.Name)
		return &cronJobOut{Body: *j}, nil
	})

	api.Register(r, api.Op{
		ID: "testCronJob", Method: http.MethodPost, Path: "/cron/test", Tag: tag, Scope: "cron:write", Sudo: true, Destructive: true, External: true, ProxyTimeout: 90 * time.Second,
		Summary:     "Test run of a job form",
		Description: "Runs a shell, container or http job once without saving it and returns the result. The run is limited to the job timeout and at most one minute.",
	}, func(ctx context.Context, in *cronTrialIn) (*cronTrialOut, error) {
		audit.SetTarget(ctx, in.Body.Name)
		res, err := svc.Trial(ctx, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		return &cronTrialOut{Body: *res}, nil
	})

	api.Register(r, api.Op{
		ID: "getCronJob", Method: http.MethodGet, Path: "/cron/{id}", Tag: tag, Scope: "cron:read", ReadOnly: true,
		Summary: "Get a cron job",
	}, func(ctx context.Context, in *cronIDIn) (*cronJobOut, error) {
		j, err := svc.Get(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		return &cronJobOut{Body: *j}, nil
	})

	api.Register(r, api.Op{
		ID: "updateCronJob", Method: http.MethodPut, Path: "/cron/{id}", Tag: tag, Scope: "cron:write", Sudo: true, Destructive: true,
		Summary: "Update a scheduled job", Description: "env replaces the variable list; entries without value keep the stored one.",
	}, func(ctx context.Context, in *cronUpdateIn) (*cronJobOut, error) {
		j, err := svc.Update(ctx, in.ID, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, j.Name)
		return &cronJobOut{Body: *j}, nil
	})

	api.Register(r, api.Op{
		ID: "setCronJobEnabled", Method: http.MethodPut, Path: "/cron/{id}/enabled", Tag: tag, Scope: "cron:write", SudoIf: "enabling a reboot job",
		Summary: "Pause or resume a scheduled job",
	}, func(ctx context.Context, in *cronEnabledIn) (*cronJobOut, error) {
		if in.Body.Enabled {
			if err := rebootSudo(ctx, svc, in.ID, "enabling"); err != nil {
				return nil, err
			}
		}
		j, err := svc.SetEnabled(ctx, in.ID, in.Body.Enabled)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, j.Name)
		audit.Detail(ctx, "enabled", in.Body.Enabled)
		return &cronJobOut{Body: *j}, nil
	})

	api.Register(r, api.Op{
		ID: "deleteCronJob", Method: http.MethodDelete, Path: "/cron/{id}", Tag: tag, Scope: "cron:write", Destructive: true,
		Summary: "Delete a scheduled job", Description: "Active runs are canceled and the run history is removed.",
	}, func(ctx context.Context, in *cronIDIn) (*struct{}, error) {
		name, err := svc.Delete(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, name)
		return nil, nil
	})

	api.Register(r, api.Op{
		ID: "runCronJob", Method: http.MethodPost, Path: "/cron/{id}/run", Tag: tag, Scope: "cron:write", Status: http.StatusAccepted, Destructive: true, External: true, SudoIf: "the job reboots the server",
		Summary: "Run a job now", Description: "Starts a manual run. Fails with 409 while a run is active and overlap is skip. A reboot job notifies, waits its lead time and reboots the server.",
	}, func(ctx context.Context, in *cronIDIn) (*cronStartedOut, error) {
		if err := rebootSudo(ctx, svc, in.ID, "running"); err != nil {
			return nil, err
		}
		id, name, err := svc.Trigger(ctx, in.ID, auth.ActorOf(ctx))
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, name)
		audit.Detail(ctx, "run", id)
		out := &cronStartedOut{}
		out.Body.RunID = id
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "listCronRuns", Method: http.MethodGet, Path: "/cron/{id}/runs", Tag: tag, Scope: "cron:read", ReadOnly: true,
		Summary: "Run history of a job", Description: "Newest first; the last 100 runs are kept.",
	}, func(ctx context.Context, in *cronRunsIn) (*cronRunsOut, error) {
		items, err := svc.Runs(ctx, in.ID, in.Limit)
		if err != nil {
			return nil, apiErr(err)
		}
		out := &cronRunsOut{}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "getCronRun", Method: http.MethodGet, Path: "/cron/runs/{id}", Tag: tag, Scope: "cron:read", ReadOnly: true,
		Summary: "Run with its output", Description: "While the run is active the output is the live tail.",
	}, func(ctx context.Context, in *cronIDIn) (*cronRunOut, error) {
		run, _, err := svc.RunDetail(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		return &cronRunOut{Body: *run}, nil
	})

	api.Register(r, api.Op{
		ID: "cancelCronRun", Method: http.MethodPost, Path: "/cron/runs/{id}/cancel", Tag: tag, Scope: "cron:write",
		Summary: "Cancel an active run", Description: "Kills the process group of the run.",
	}, func(ctx context.Context, in *cronIDIn) (*struct{}, error) {
		name, err := svc.Cancel(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, name)
		audit.Detail(ctx, "run", in.ID)
		return nil, nil
	})
}
