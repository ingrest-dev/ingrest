package systasks

import (
	"context"
	"errors"
	"net/http"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
)

type systemTasksOut struct {
	Body struct {
		Items []SystemTask `json:"items"`
	}
}

type systemTaskKeyIn struct {
	Key string `path:"key" maxLength:"64"`
}

type systemTaskPauseIn struct {
	Key  string `path:"key" maxLength:"64"`
	Body struct {
		Paused bool `json:"paused"`
	}
}

type systemTaskOut struct {
	Body SystemTask
}

type systemTaskEmpty struct{}

func apiErr(err error) error {
	switch {
	case errors.Is(err, ErrNotFound):
		return api.NotFound()
	case errors.Is(err, ErrNotPausable):
		return api.Conflict("not_pausable", err.Error())
	case errors.Is(err, ErrRunning):
		return api.Conflict("running", err.Error())
	}
	return err
}

func Register(r *api.Registry, s *Service) {
	tag := "Cron"
	api.Register(r, api.Op{
		ID: "listSystemTasks", Method: http.MethodGet, Path: "/cron/system", Tag: tag, Scope: "cron:read", ReadOnly: true,
		Summary: "Panel system tasks", Description: "Periodic tasks of the panel itself. Run state is kept since the last restart.",
	}, func(ctx context.Context, _ *struct{}) (*systemTasksOut, error) {
		out := &systemTasksOut{}
		out.Body.Items = s.List(ctx)
		return out, nil
	})
	api.Register(r, api.Op{
		ID: "setSystemTaskPaused", Method: http.MethodPut, Path: "/cron/system/{key}", Tag: tag, Scope: "cron:write", Idempotent: true, SudoIf: "paused is true, or the task installs updates",
		Summary: "Pause or resume a system task", Description: "Paused tasks skip scheduled runs but can still be run manually. Pausing needs sudo, and so does resuming a task that installs updates.",
	}, func(ctx context.Context, in *systemTaskPauseIn) (*systemTaskOut, error) {
		audit.SetTarget(ctx, in.Key)
		if (in.Body.Paused || s.Installs(in.Key)) && !auth.Elevated(ctx) {
			return nil, api.Forbidden("sudo_required", "pausing a system task, or resuming one that installs updates, needs sudo")
		}
		v, err := s.SetPaused(ctx, in.Key, in.Body.Paused)
		if err != nil {
			return nil, apiErr(err)
		}
		return &systemTaskOut{Body: v}, nil
	})
	api.Register(r, api.Op{
		ID: "runSystemTask", Method: http.MethodPost, Path: "/cron/system/{key}/run", Tag: tag, Scope: "cron:write", Status: http.StatusAccepted, Destructive: true, External: true,
		SudoIf:  "the task installs updates",
		Summary: "Run a system task now", Description: "Starts the task in the background; its last run shows in cron_list_system_tasks.",
	}, func(ctx context.Context, in *systemTaskKeyIn) (*systemTaskEmpty, error) {
		audit.SetTarget(ctx, in.Key)
		if s.RunNowInstalls(in.Key) && !auth.Elevated(ctx) {
			return nil, api.Forbidden("sudo_required", "running a system task that installs updates needs sudo")
		}
		if err := s.RunNow(in.Key); err != nil {
			return nil, apiErr(err)
		}
		return nil, nil
	})
}
