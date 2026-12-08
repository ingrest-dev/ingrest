package procs

import (
	"context"
	"errors"
	"net/http"
	"regexp"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

type procIDIn struct {
	ID string `path:"id" format:"uuid"`
}

type procOut struct {
	Body Process
}

type procListOut struct {
	Body struct {
		Items []Process `json:"items"`
	}
}

type procCreateIn struct {
	Body ProcInput
}

type procUpdateIn struct {
	ID   string `path:"id" format:"uuid"`
	Body ProcInput
}

type procActionIn struct {
	ID     string `path:"id" format:"uuid"`
	Action string `path:"action" enum:"start,stop,restart"`
}

var journalCursor = regexp.MustCompile(`^(?:[a-z]=[0-9a-f]+;)*[a-z]=[0-9a-f]+$`)

type procLogsIn struct {
	ID    string `path:"id" format:"uuid"`
	Lines int    `query:"lines" minimum:"1" maximum:"5000" default:"300"`
	After string `query:"after" maxLength:"512" doc:"Cursor of the last line seen; returns only newer lines"`
}

type procLogsOut struct {
	Body struct {
		Items []ProcLogLine `json:"items"`
	}
}

type procFilesOut struct {
	Body struct {
		Unit string `json:"unit"`
	}
}

func apiErr(err error) error {
	var fe *fielderr.Error
	switch {
	case errors.Is(err, ErrNotFound):
		return api.NotFound()
	case errors.Is(err, ErrNameTaken):
		return api.ConflictAt("exists", "body.name", err.Error())
	case errors.Is(err, ErrUnit):
		return api.NewError(http.StatusUnprocessableEntity, "unit_failed", err.Error())
	case errors.As(err, &fe):
		return api.Invalid("invalid", "body."+fe.Field, fe.Msg, fe.Error())
	}
	return err
}

func Register(r *api.Registry, svc *Service) {
	tag := "Processes"

	api.Register(r, api.Op{
		ID: "listProcesses", Method: http.MethodGet, Path: "/processes", Tag: tag, Scope: "processes:read", ReadOnly: true,
		Summary: "List processes", Description: "Long-running commands managed as systemd units ingrest-proc-<name>.service, with live status.",
	}, func(ctx context.Context, _ *struct{}) (*procListOut, error) {
		items, err := svc.List(ctx)
		if err != nil {
			return nil, err
		}
		out := &procListOut{}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "createProcess", Method: http.MethodPost, Path: "/processes", Tag: tag, Scope: "processes:write", Sudo: true, Status: http.StatusCreated, Destructive: true,
		Summary:     "Create a process",
		Description: "Writes the unit, its script and env file, reloads systemd, enables it when autostart is set and starts it unless start is false. Secret env values are never returned.",
	}, func(ctx context.Context, in *procCreateIn) (*procOut, error) {
		p, err := svc.Create(ctx, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, p.Name)
		return &procOut{Body: *p}, nil
	})

	api.Register(r, api.Op{
		ID: "getProcess", Method: http.MethodGet, Path: "/processes/{id}", Tag: tag, Scope: "processes:read", ReadOnly: true,
		Summary: "Get a process",
	}, func(ctx context.Context, in *procIDIn) (*procOut, error) {
		p, err := svc.Get(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		return &procOut{Body: *p}, nil
	})

	api.Register(r, api.Op{
		ID: "getProcessFiles", Method: http.MethodGet, Path: "/processes/{id}/files", Tag: tag, Scope: "processes:read", ReadOnly: true,
		Summary: "Generated systemd unit of a process",
	}, func(ctx context.Context, in *procIDIn) (*procFilesOut, error) {
		p, err := svc.Get(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		out := &procFilesOut{}
		out.Body.Unit = string(renderUnit(p.Name, p.Spec, svc.deps.Dir))
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "updateProcess", Method: http.MethodPut, Path: "/processes/{id}", Tag: tag, Scope: "processes:write", Sudo: true, Destructive: true,
		Summary:     "Update a process",
		Description: "Rewrites the unit and restarts the process if it is running unless start is false. env replaces the variable list; entries without value keep the stored one.",
	}, func(ctx context.Context, in *procUpdateIn) (*procOut, error) {
		p, err := svc.Update(ctx, in.ID, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, p.Name)
		return &procOut{Body: *p}, nil
	})

	api.Register(r, api.Op{
		ID: "deleteProcess", Method: http.MethodDelete, Path: "/processes/{id}", Tag: tag, Scope: "processes:write", Destructive: true, Sudo: true,
		Summary: "Delete a process", Description: "Stops and disables the unit and removes its files.",
	}, func(ctx context.Context, in *procIDIn) (*struct{}, error) {
		name, err := svc.Delete(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, name)
		return nil, nil
	})

	api.Register(r, api.Op{
		ID: "processAction", Method: http.MethodPost, Path: "/processes/{id}/{action}", Tag: tag, Scope: "processes:write", Sudo: true, Destructive: true,
		Summary: "Start, stop or restart a process",
	}, func(ctx context.Context, in *procActionIn) (*procOut, error) {
		p, err := svc.Action(ctx, in.ID, in.Action)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, p.Name)
		audit.Detail(ctx, "action", in.Action)
		return &procOut{Body: *p}, nil
	})

	api.Register(r, api.Op{
		ID: "listProcessLogs", Method: http.MethodGet, Path: "/processes/{id}/logs", Tag: tag, Scope: "processes:read", ReadOnly: true,
		Summary: "Journal lines of a process", Description: "Oldest first. Pass the cursor of the last line as after to follow.",
	}, func(ctx context.Context, in *procLogsIn) (*procLogsOut, error) {
		if in.After != "" && !journalCursor.MatchString(in.After) {
			return nil, api.Invalid("invalid", "query.after", "not a journal cursor", "after: not a journal cursor")
		}
		_, items, err := svc.Logs(ctx, in.ID, in.Lines, in.After)
		if err != nil {
			return nil, apiErr(err)
		}
		out := &procLogsOut{}
		out.Body.Items = items
		return out, nil
	})
}
