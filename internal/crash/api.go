package crash

import (
	"context"
	"errors"
	"net/http"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
)

const tag = "Panel"

type empty struct{}

type idIn struct {
	ID string `path:"id" format:"uuid"`
}

type listOut struct {
	Body struct {
		Items []CrashEntry `json:"items"`
	}
}

type detailOut struct {
	Body CrashDetail
}

type clearOut struct {
	Body struct {
		Deleted int64 `json:"deleted"`
	}
}

type uiIn struct {
	Body struct {
		Message string `json:"message" minLength:"1" maxLength:"4000"`
		Stack   string `json:"stack,omitempty" maxLength:"12000"`
		Route   string `json:"route,omitempty" maxLength:"200" doc:"Page path without the query"`
	}
}

func apiErr(err error) error {
	if errors.Is(err, ErrNotFound) {
		return api.NotFound()
	}
	return err
}

func Register(r *api.Registry, svc *Service) {
	api.Register(r, api.Op{
		ID: "listCrashes", Method: http.MethodGet, Path: "/panel/crashes", Tag: tag, Scope: "panel:read", ReadOnly: true,
		Summary:     "List panel crashes",
		Description: "Crashes of this panel: fatal errors found after a restart, recovered panics and errors in the browser UI. Repeats of the same crash are counted in one entry.",
	}, func(ctx context.Context, _ *empty) (*listOut, error) {
		list, err := svc.List(ctx)
		if err != nil {
			return nil, err
		}
		out := &listOut{}
		out.Body.Items = list
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "getCrash", Method: http.MethodGet, Path: "/panel/crashes/{id}", Tag: tag, Scope: "panel:read", ReadOnly: true,
		Summary:     "Get a panel crash",
		Description: "The full report and a prefilled GitHub issue link. Issues are public: check the message and the stack before you submit.",
	}, func(ctx context.Context, in *idIn) (*detailOut, error) {
		d, err := svc.Get(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		return &detailOut{Body: d}, nil
	})

	api.Register(r, api.Op{
		ID: "deleteCrash", Method: http.MethodDelete, Path: "/panel/crashes/{id}", Tag: tag, Scope: "panel:write", Status: http.StatusNoContent, Idempotent: true,
		Summary: "Delete a panel crash",
	}, func(ctx context.Context, in *idIn) (*empty, error) {
		audit.SetTarget(ctx, in.ID)
		if err := svc.Delete(ctx, in.ID); err != nil && !errors.Is(err, ErrNotFound) {
			return nil, err
		}
		return &empty{}, nil
	})

	api.Register(r, api.Op{
		ID: "clearCrashes", Method: http.MethodDelete, Path: "/panel/crashes", Tag: tag, Scope: "panel:write", Idempotent: true, Destructive: true,
		Summary: "Clear the crash journal",
	}, func(ctx context.Context, _ *empty) (*clearOut, error) {
		n, err := svc.Clear(ctx)
		if err != nil {
			return nil, err
		}
		out := &clearOut{}
		out.Body.Deleted = n
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "reportUIError", Method: http.MethodPost, Path: "/panel/crashes/ui", Tag: tag, SessionOnly: true, NoMCP: true, NoAudit: true,
		MaxBody: 32 << 10, Status: http.StatusNoContent,
		Summary: "Report an error in the panel UI",
	}, func(ctx context.Context, in *uiIn) (*empty, error) {
		route := in.Body.Route
		if route == "" {
			route = "/"
		}
		if _, err := svc.Record(ctx, Event{Kind: KindUI, Source: "ui:" + route, Message: in.Body.Message, Stack: in.Body.Stack}); err != nil {
			return nil, err
		}
		return &empty{}, nil
	})
}
