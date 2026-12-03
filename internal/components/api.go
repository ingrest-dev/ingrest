package components

import (
	"context"
	"errors"
	"net/http"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/updlog"
)

type nameIn struct {
	Name string `path:"name" maxLength:"40" pattern:"^[a-z0-9-]+$" doc:"Component name, such as trivy, tetragon or restic"`
}

type nameParams struct {
	Name string `json:"name"`
	Auto bool   `json:"auto,omitempty"`
	Want string `json:"want,omitempty"`
}

func apiErr(err error) error {
	switch {
	case errors.Is(err, ErrUnknown):
		return api.NotFound()
	case errors.Is(err, ErrInstance):
		return api.Conflict("per_instance", err.Error())
	case errors.Is(err, ErrNoUpdate):
		return api.Conflict("no_update", err.Error())
	case errors.Is(err, ErrNoPrevious):
		return api.Conflict("no_previous", err.Error())
	}
	return err
}

func (s *Service) submit(ctx context.Context, runner *jobs.Runner, kind, name string, check func(context.Context, string) (string, error)) (*api.Accepted, error) {
	want, err := check(ctx, name)
	if err != nil {
		return nil, apiErr(err)
	}
	j, err := runner.Submit(ctx, jobs.Spec{Kind: kind, Target: name, LockKey: LockKey, Actor: auth.ActorOf(ctx), Params: nameParams{Name: name, Want: want}})
	if err != nil {
		return nil, err
	}
	audit.SetTarget(ctx, name)
	audit.Detail(ctx, "job", j.ID)
	return api.NewAccepted(j.ID, string(j.Status)), nil
}

func (s *Service) SubmitUpdate(ctx context.Context, runner *jobs.Runner, name, want, actor string) (string, error) {
	j, err := runner.Submit(ctx, jobs.Spec{Kind: JobUpdate, Target: name, LockKey: LockKey, Actor: actor, Params: nameParams{Name: name, Auto: true, Want: want}})
	if err != nil {
		return "", err
	}
	return j.ID, nil
}

func (s *Service) runJob(ctx context.Context, run *jobs.Run, rollback bool) (any, error) {
	var p nameParams
	if err := run.Params(&p); err != nil {
		return nil, err
	}
	logf := func(f string, a ...any) { run.Logf(f, a...) }
	if rollback {
		from, to, err := s.Rollback(ctx, p.Name, logf)
		s.record(ctx, run.Actor(), run.ID(), p.Name, from, to, updlog.ResultRollback, err)
		return nil, err
	}
	from, to, err := s.update(ctx, updateReq{Name: p.Name, Auto: p.Auto, Want: p.Want, JobID: run.ID(), Actor: run.Actor()}, logf)
	s.record(ctx, run.Actor(), run.ID(), p.Name, from, to, updlog.ResultOK, err)
	return nil, err
}

func RegisterAPI(r *api.Registry, s *Service, runner *jobs.Runner, tag string) {
	runner.Register(jobs.Kind{Name: JobUpdate, Protected: true, Handler: func(ctx context.Context, run *jobs.Run) (any, error) { return s.runJob(ctx, run, false) }})
	runner.Register(jobs.Kind{Name: JobRollback, Protected: true, Handler: func(ctx context.Context, run *jobs.Run) (any, error) { return s.runJob(ctx, run, true) }})

	api.Register(r, api.Op{
		ID: "updateComponent", Method: http.MethodPost, Path: "/updates/components/{name}/update", Tag: tag, Scope: "updates:write", Status: http.StatusAccepted, Sudo: true, External: true,
		Summary:     "Install the newest channel version of a panel container or host tool",
		Description: "Runs as a job: the new version is checked first (pulled, started or run once), then the panel switches to it and restarts what uses it. On failure the previous version comes back and automatic updates skip the failed one. PostgreSQL and PgBouncer update per instance instead.",
	}, func(ctx context.Context, in *nameIn) (*api.Accepted, error) {
		return s.submit(ctx, runner, JobUpdate, in.Name, s.CanUpdate)
	})

	api.Register(r, api.Op{
		ID: "rollbackComponent", Method: http.MethodPost, Path: "/updates/components/{name}/rollback", Tag: tag, Scope: "updates:write", Status: http.StatusAccepted, Sudo: true,
		Summary:     "Return a panel container or host tool to its previous version",
		Description: "Runs as a job. Automatic updates skip the version rolled back from; installing it by hand still works.",
	}, func(ctx context.Context, in *nameIn) (*api.Accepted, error) {
		return s.submit(ctx, runner, JobRollback, in.Name, func(ctx context.Context, name string) (string, error) { return "", s.CanRollback(ctx, name) })
	})
}
