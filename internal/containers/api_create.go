package containers

import (
	"context"
	"net/http"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/jobs"
)

type ctrFormIn struct {
	Body ContainerForm
}

type ctrPlanIn struct {
	Replace string `query:"replace" maxLength:"128" pattern:"^[a-zA-Z0-9][a-zA-Z0-9_.-]*$" doc:"Container id or name the form would replace"`
	Body    ContainerForm
}

type ctrPlanOut struct {
	Body FormPlan
}

type ctrRecreateIn struct {
	ctrRuntimeIn
	ID   string `path:"id" minLength:"1" maxLength:"128" pattern:"^[a-zA-Z0-9][a-zA-Z0-9_.-]*$" doc:"Container id or name"`
	Body ContainerForm
}

type ctrFormOut struct {
	Body CtrFormOut
}

func (s *Service) submitCreate(ctx context.Context, runner *jobs.Runner, f ContainerForm, replace string) (*FormPlan, *jobs.Job, error) {
	plan, err := s.Plan(ctx, &f, replace)
	if err != nil {
		return nil, nil, err
	}
	lock := plan.Form.Name
	if replace != "" {
		_, ins, err := s.find(ctx, replace)
		if err != nil {
			return nil, nil, err
		}
		replace, lock = ins.ID, trimName(ins.Name)
	}
	params, err := s.Save(ctx, f, replace)
	if err != nil {
		return nil, nil, err
	}
	j, err := runner.Submit(ctx, jobs.Spec{Kind: JobCreate, Target: plan.Form.Name, LockKey: containerLock(plan.Form.Runtime, lock), Params: params, Actor: auth.ActorOf(ctx)})
	return plan, j, err
}

func registerCreate(r *api.Registry, svc *Service, runner *jobs.Runner) {
	tag := "Containers"
	runner.Register(jobs.Kind{Name: JobCreate, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		var p CreateParams
		if err := run.Params(&p); err != nil {
			return nil, err
		}
		return svc.RunCreate(ctx, run, p)
	}})

	submit := func(ctx context.Context, f ContainerForm, replace string) (*api.Accepted, error) {
		plan, j, err := svc.submitCreate(ctx, runner, f, replace)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, plan.Form.Name)
		audit.Detail(ctx, "image", plan.Form.Image)
		audit.Detail(ctx, "runtime", plan.Form.Runtime)
		audit.Detail(ctx, "job", j.ID)
		return api.NewAccepted(j.ID, string(j.Status)), nil
	}

	api.Register(r, api.Op{
		ID: "planContainer", Method: http.MethodPost, Path: "/containers/plan", Tag: tag, Scope: "containers:read", ReadOnly: true,
		Summary:     "Validate a container form",
		Description: "Normalizes the form and returns the docker-compose equivalent, whether the image is local and warnings. Pass replace to check a recreate.",
	}, func(ctx context.Context, in *ctrPlanIn) (*ctrPlanOut, error) {
		plan, err := svc.Plan(withRuntime(ctx, in.Body.Runtime), &in.Body, in.Replace)
		if err != nil {
			return nil, apiErr(err)
		}
		return &ctrPlanOut{Body: *plan}, nil
	})

	api.Register(r, api.Op{
		ID: "createContainer", Method: http.MethodPost, Path: "/containers", Tag: tag, Scope: "containers:write", Sudo: true, Status: http.StatusAccepted, Destructive: true, External: true,
		Summary:     "Create and start a container",
		Description: "Runs as a job: pulls the image when missing, creates and starts the container and optionally creates a proxy site. Secret variables are stored sealed so the container can be recreated.",
	}, func(ctx context.Context, in *ctrFormIn) (*api.Accepted, error) {
		return submit(ctx, in.Body, "")
	})

	api.Register(r, api.Op{
		ID: "getContainerForm", Method: http.MethodGet, Path: "/containers/{id}/form", Tag: tag, Scope: "containers:write", ReadOnly: true, Sudo: true,
		Summary:     "Form for recreating a container",
		Description: "Containers created by the panel return their stored form with secret values blanked; others get a form derived from inspect.",
	}, func(ctx context.Context, in *ctrIDIn) (*ctrFormOut, error) {
		out, err := svc.Form(in.scoped(ctx), in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, in.ID)
		return &ctrFormOut{Body: *out}, nil
	})

	api.Register(r, api.Op{
		ID: "recreateContainer", Method: http.MethodPut, Path: "/containers/{id}", Tag: tag, Scope: "containers:write", Sudo: true, Status: http.StatusAccepted, Destructive: true, External: true,
		Summary:     "Recreate a container from a form",
		Description: "Runs as a job: renames and stops the current container, creates and starts the new one and removes the old one. If the new container fails to start the old one is restored. The new container is cloned from the current one and only the fields changed in the form differ, so settings the form does not show are kept. Anonymous volumes are carried over by mount path.",
	}, func(ctx context.Context, in *ctrRecreateIn) (*api.Accepted, error) {
		return submit(in.scoped(ctx), in.Body, in.ID)
	})
}
