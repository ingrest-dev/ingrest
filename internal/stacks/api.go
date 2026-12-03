package stacks

import (
	"context"
	"errors"
	"net/http"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/jobs"
)

type stackIDIn struct {
	ID string `path:"id" format:"uuid"`
}

type stackListOut struct {
	Body struct {
		Items   []StackSummary `json:"items"`
		Root    string         `json:"root" doc:"Directory for new stacks"`
		Compose string         `json:"compose,omitempty" doc:"Version of the system docker compose plugin the panel runs; empty when it is missing or too old"`
	}
}

type stackDetailOut struct {
	Body StackDetail
}

type stackCreateIn struct {
	Body StackCreate
}

type stackCreateOut struct {
	Body struct {
		Stack StackDetail `json:"stack"`
		JobID string      `json:"job_id,omitempty"`
	}
}

type stackImportIn struct {
	Body StackImport
}

type stackFilesOut struct {
	Body StackFiles
}

type stackPlanIn struct {
	ID   string `path:"id" format:"uuid"`
	Body StackBundle
}

type stackPlanOut struct {
	Body StackPlan
}

type stackApplyIn struct {
	ID   string `path:"id" format:"uuid"`
	Body StackApply
}

type stackDownIn struct {
	ID      string `path:"id" format:"uuid"`
	Volumes bool   `query:"volumes" doc:"Also remove named volumes declared in the compose file"`
}

type stackDeleteIn struct {
	ID      string `path:"id" format:"uuid"`
	Volumes bool   `query:"volumes" doc:"Also remove named volumes declared in the compose file"`
	Purge   bool   `query:"purge" doc:"Remove the stack directory; only for stacks created by the panel"`
}

type stackSeparationOut struct {
	Body StackSeparation
}

type stackVersionsOut struct {
	Body struct {
		Items []StackVersionItem `json:"items"`
	}
}

type stackVersionIn struct {
	ID      string `path:"id" format:"uuid"`
	Version string `path:"version" format:"uuid"`
}

type stackVersionOut struct {
	Body StackVersion
}

func apiErr(err error) error {
	var fe *fielderr.Error
	switch {
	case errors.Is(err, ErrNotFound):
		return api.NotFound()
	case errors.Is(err, ErrConflict):
		return api.Conflict("stale", err.Error())
	case errors.Is(err, ErrExists):
		return api.Conflict("exists", err.Error())
	case errors.As(err, &fe):
		return api.Invalid("invalid", "body."+fe.Field, fe.Msg, fe.Error())
	}
	return err
}

func Register(r *api.Registry, svc *Service, runner *jobs.Runner) {
	tag := "Stacks"
	handler := func(fn func(context.Context, *jobs.Run, JobParams) error) jobs.Handler {
		return func(ctx context.Context, run *jobs.Run) (any, error) {
			var p JobParams
			if err := run.Params(&p); err != nil {
				return nil, err
			}
			return nil, fn(ctx, run, p)
		}
	}
	runner.Register(jobs.Kind{Name: JobApply, Handler: handler(func(ctx context.Context, run *jobs.Run, p JobParams) error { return svc.RunApply(ctx, run, p) })})
	runner.Register(jobs.Kind{Name: JobPull, Handler: handler(func(ctx context.Context, run *jobs.Run, p JobParams) error { return svc.RunPull(ctx, run, p) })})
	runner.Register(jobs.Kind{Name: JobDown, Handler: handler(func(ctx context.Context, run *jobs.Run, p JobParams) error { return svc.RunDown(ctx, run, p) })})
	runner.Register(jobs.Kind{Name: JobDelete, Handler: handler(func(ctx context.Context, run *jobs.Run, p JobParams) error { return svc.RunDelete(ctx, run, p) })})
	runner.Register(jobs.Kind{Name: JobSeparate, Handler: handler(func(ctx context.Context, run *jobs.Run, p JobParams) error {
		return svc.RunSeparate(ctx, run, p, run.Actor())
	})})

	svc.runner = runner
	submit := func(ctx context.Context, kind, id, name string, p JobParams) (string, error) {
		jid, err := svc.submit(ctx, kind, id, name, p, auth.ActorOf(ctx))
		if err != nil {
			return "", err
		}
		audit.SetTarget(ctx, name)
		audit.Detail(ctx, "job", jid)
		return jid, nil
	}
	accept := func(ctx context.Context, kind, id string, p JobParams) (*api.Accepted, error) {
		row, err := svc.Stack(ctx, id)
		if err != nil {
			return nil, apiErr(err)
		}
		p.StackID = row.ID
		jid, err := submit(ctx, kind, row.ID, row.Name, p)
		if err != nil {
			return nil, err
		}
		return api.NewAccepted(jid, string(jobs.StatusQueued)), nil
	}

	api.Register(r, api.Op{
		ID: "listStacks", Method: http.MethodGet, Path: "/stacks", Tag: tag, Scope: "containers:read", ReadOnly: true,
		Summary:     "List compose stacks",
		Description: "Stacks managed by the panel and compose projects found on the runtimes (source external, read-only until imported).",
	}, func(ctx context.Context, _ *struct{}) (*stackListOut, error) {
		items, err := svc.List(ctx)
		if err != nil {
			return nil, err
		}
		out := &stackListOut{}
		out.Body.Items, out.Body.Root, out.Body.Compose = items, svc.Root(), svc.ComposeVersion(ctx)
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "createStack", Method: http.MethodPost, Path: "/stacks", Tag: tag, Scope: "containers:write", Sudo: true, Status: http.StatusCreated, Destructive: true, External: true,
		Summary:     "Create a stack",
		Description: "Validates the compose file, writes compose.yml and .env into a new directory under the stacks root and optionally starts it with docker compose up (returned job_id). Bind volumes inside the stack directory get the numeric user: of their service as owner before compose up; missing folders are created.",
	}, func(ctx context.Context, in *stackCreateIn) (*stackCreateOut, error) {
		d, vid, err := svc.Create(ctx, in.Body, auth.ActorOf(ctx))
		if err != nil {
			return nil, apiErr(err)
		}
		out := &stackCreateOut{}
		out.Body.Stack = *d
		audit.SetTarget(ctx, d.Name)
		audit.Detail(ctx, "runtime", d.Runtime)
		if in.Body.Deploy {
			if out.Body.JobID, err = submit(ctx, JobApply, d.ID, d.Name, JobParams{StackID: d.ID, VersionID: vid}); err != nil {
				return nil, err
			}
		}
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "importStack", Method: http.MethodPost, Path: "/stacks/import", Tag: tag, Scope: "containers:write", Sudo: true,
		Summary:     "Import a compose project",
		Description: "Takes over a compose project found on a runtime. Its files stay in the original directory; nothing is restarted.",
	}, func(ctx context.Context, in *stackImportIn) (*stackDetailOut, error) {
		d, err := svc.Import(ctx, in.Body, auth.ActorOf(ctx))
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, d.Name)
		return &stackDetailOut{Body: *d}, nil
	})

	api.Register(r, api.Op{
		ID: "getStack", Method: http.MethodGet, Path: "/stacks/{id}", Tag: tag, Scope: "containers:read", ReadOnly: true,
		Summary: "Stack with services and containers",
	}, func(ctx context.Context, in *stackIDIn) (*stackDetailOut, error) {
		d, err := svc.Get(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		return &stackDetailOut{Body: *d}, nil
	})

	api.Register(r, api.Op{
		ID: "getStackFiles", Method: http.MethodGet, Path: "/stacks/{id}/files", Tag: tag, Scope: "containers:write", ReadOnly: true, Sudo: true,
		Summary:     "Read the stack files",
		Description: "Returns every compose and env file of the stack as it is on disk, the setup compose runs with and their hash for optimistic concurrency.",
	}, func(ctx context.Context, in *stackIDIn) (*stackFilesOut, error) {
		f, err := svc.Files(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, in.ID)
		return &stackFilesOut{Body: *f}, nil
	})

	api.Register(r, api.Op{
		ID: "planStack", Method: http.MethodPost, Path: "/stacks/{id}/plan", Tag: tag, Scope: "containers:write", ReadOnly: true, Sudo: true,
		Summary:     "Validate and diff stack files",
		Description: "Validates the files against the compose schema and returns the diff against the files on disk and the per-service changes, and lists the volume folders that will get a new owner in owners. Nothing is written.",
	}, func(ctx context.Context, in *stackPlanIn) (*stackPlanOut, error) {
		p, err := svc.Plan(ctx, in.ID, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		return &stackPlanOut{Body: *p}, nil
	})

	api.Register(r, api.Op{
		ID: "applyStack", Method: http.MethodPost, Path: "/stacks/{id}/apply", Tag: tag, Scope: "containers:write", Sudo: true, Status: http.StatusAccepted, Destructive: true, External: true,
		Summary:     "Save files and run docker compose up",
		Description: "Writes the files, records a version and runs docker compose up --detach --remove-orphans as a job. Unchanged files just run up. Bind volumes inside the stack directory get the numeric user: of their service as owner before compose up; missing folders are created.",
	}, func(ctx context.Context, in *stackApplyIn) (*api.Accepted, error) {
		name, vid, err := svc.Save(ctx, in.ID, in.Body, auth.ActorOf(ctx))
		if err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "changed", vid != "")
		jid, err := submit(ctx, JobApply, in.ID, name, JobParams{StackID: in.ID, VersionID: vid, Snapshot: in.Body.Snapshot})
		if err != nil {
			return nil, err
		}
		return api.NewAccepted(jid, string(jobs.StatusQueued)), nil
	})

	api.Register(r, api.Op{
		ID: "pullStack", Method: http.MethodPost, Path: "/stacks/{id}/pull", Tag: tag, Scope: "containers:write", Status: http.StatusAccepted, External: true,
		Summary: "Pull stack images", Description: "Runs docker compose pull as a job; containers are not recreated until the next apply.",
	}, func(ctx context.Context, in *stackIDIn) (*api.Accepted, error) {
		return accept(ctx, JobPull, in.ID, JobParams{})
	})

	api.Register(r, api.Op{
		ID: "downStack", Method: http.MethodPost, Path: "/stacks/{id}/down", Tag: tag, Scope: "containers:write", Sudo: true, Destructive: true, Status: http.StatusAccepted,
		Summary: "Stop and remove stack containers", Description: "Runs docker compose down --remove-orphans as a job. Files and named volumes are kept unless volumes is set. Refused for a stack that still shares its compose project with other directories: separate it first.",
	}, func(ctx context.Context, in *stackDownIn) (*api.Accepted, error) {
		audit.Detail(ctx, "volumes", in.Volumes)
		if err := svc.CheckStop(ctx, in.ID, false, in.Volumes, false); err != nil {
			return nil, apiErr(err)
		}
		return accept(ctx, JobDown, in.ID, JobParams{Volumes: in.Volumes})
	})

	api.Register(r, api.Op{
		ID: "deleteStack", Method: http.MethodDelete, Path: "/stacks/{id}", Tag: tag, Scope: "containers:write", Sudo: true, Destructive: true, Status: http.StatusAccepted,
		Summary: "Delete a stack", Description: "Runs docker compose down and forgets the stack and its history. Files are kept unless purge is set. A stack that still shares its compose project with other directories is only forgotten: its containers keep running, volumes and purge are refused.",
	}, func(ctx context.Context, in *stackDeleteIn) (*api.Accepted, error) {
		audit.Detail(ctx, "volumes", in.Volumes)
		audit.Detail(ctx, "purge", in.Purge)
		if err := svc.CheckStop(ctx, in.ID, true, in.Volumes, in.Purge); err != nil {
			return nil, apiErr(err)
		}
		return accept(ctx, JobDelete, in.ID, JobParams{Volumes: in.Volumes, Purge: in.Purge})
	})

	api.Register(r, api.Op{
		ID: "getStackSeparation", Method: http.MethodGet, Path: "/stacks/{id}/separation", Tag: tag, Scope: "containers:write", ReadOnly: true, Sudo: true,
		Summary:     "Preview the separation of a stack",
		Description: "For a stack that still runs under a compose project shared with other directories: the compose file edits that give it a project of its own (name: and the names of existing named volumes) and what happens to its containers and networks.",
	}, func(ctx context.Context, in *stackIDIn) (*stackSeparationOut, error) {
		sp, err := svc.Separation(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		return &stackSeparationOut{Body: *sp}, nil
	})

	api.Register(r, api.Op{
		ID: "separateStack", Method: http.MethodPost, Path: "/stacks/{id}/separate", Tag: tag, Scope: "containers:write", Sudo: true, Destructive: true, Status: http.StatusAccepted,
		Summary:     "Give a stack a compose project of its own",
		Description: "Writes name: (and the names of existing named volumes) to the compose file, records a version, removes the stack's containers from the shared compose project and runs docker compose up under the stack name as a job. Containers of the other directories are not touched. A failed start is rolled back to the shared project.",
	}, func(ctx context.Context, in *stackIDIn) (*api.Accepted, error) {
		if err := svc.CheckSeparate(ctx, in.ID); err != nil {
			return nil, apiErr(err)
		}
		return accept(ctx, JobSeparate, in.ID, JobParams{})
	})

	api.Register(r, api.Op{
		ID: "listStackVersions", Method: http.MethodGet, Path: "/stacks/{id}/versions", Tag: tag, Scope: "containers:read", ReadOnly: true,
		Summary: "Stack file history",
	}, func(ctx context.Context, in *stackIDIn) (*stackVersionsOut, error) {
		items, err := svc.Versions(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		out := &stackVersionsOut{}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "getStackVersion", Method: http.MethodGet, Path: "/stacks/{id}/versions/{version}", Tag: tag, Scope: "containers:write", ReadOnly: true, Sudo: true,
		Summary: "Files of a stack version",
	}, func(ctx context.Context, in *stackVersionIn) (*stackVersionOut, error) {
		v, err := svc.Version(ctx, in.ID, in.Version)
		if err != nil {
			return nil, apiErr(err)
		}
		return &stackVersionOut{Body: *v}, nil
	})
}
