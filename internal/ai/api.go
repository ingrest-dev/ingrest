package ai

import (
	"context"
	"errors"
	"net/http"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

const tag = "AI"

type aiOut struct {
	Body *AISettings
}

type connIn struct {
	Body AIConnectionInput
}

type connIDIn struct {
	ID string `path:"id" format:"uuid"`
}

type connUpdateIn struct {
	ID   string `path:"id" format:"uuid"`
	Body AIConnectionInput
}

type connOut struct {
	Body *AIConnection
}

type taskKeyIn struct {
	Key string `path:"key" maxLength:"60"`
}

type taskIn struct {
	Key  string `path:"key" maxLength:"60"`
	Body AITaskInput
}

type taskOut struct {
	Body *AITask
}

type aiTestOut struct {
	Body *AITest
}

func apiErr(err error) error {
	var fe *fielderr.Error
	switch {
	case errors.As(err, &fe):
		return api.Invalid("invalid", "body."+fe.Field, fe.Msg, fe.Error())
	case errors.Is(err, ErrNotFound):
		return api.NotFound()
	}
	return err
}

func Register(r *api.Registry, svc *Service) {
	api.Register(r, api.Op{
		ID: "getAI", Method: http.MethodGet, Path: "/ai", Tag: tag, Scope: "ai:read", ReadOnly: true,
		Summary: "AI connections and tasks",
		Description: "Connections to model APIs and the connection and model each panel feature uses. A task without its own connection follows the default task. " +
			"API keys are never returned.",
	}, func(ctx context.Context, _ *struct{}) (*aiOut, error) {
		set, err := svc.Settings(ctx)
		if err != nil {
			return nil, err
		}
		return &aiOut{Body: &set}, nil
	})

	api.Register(r, api.Op{
		ID: "createAIConnection", Method: http.MethodPost, Path: "/ai/connections", Tag: tag, Scope: "ai:write", Sudo: true, Status: http.StatusCreated,
		Summary: "Add an AI connection",
	}, func(ctx context.Context, in *connIn) (*connOut, error) {
		c, err := svc.SaveConnection(ctx, "", in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, c.ID)
		audit.Detail(ctx, "name", c.Name)
		audit.Detail(ctx, "protocol", c.Protocol)
		return &connOut{Body: &c}, nil
	})

	api.Register(r, api.Op{
		ID: "updateAIConnection", Method: http.MethodPut, Path: "/ai/connections/{id}", Tag: tag, Scope: "ai:write", Sudo: true, Idempotent: true,
		Summary: "Update an AI connection", Description: "Changing the protocol or base URL drops the stored key.",
	}, func(ctx context.Context, in *connUpdateIn) (*connOut, error) {
		c, err := svc.SaveConnection(ctx, in.ID, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "name", c.Name)
		audit.Detail(ctx, "protocol", c.Protocol)
		if in.Body.APIKey != "" || in.Body.ClearKey {
			audit.Detail(ctx, "key_changed", true)
		}
		return &connOut{Body: &c}, nil
	})

	api.Register(r, api.Op{
		ID: "deleteAIConnection", Method: http.MethodDelete, Path: "/ai/connections/{id}", Tag: tag, Scope: "ai:write", Sudo: true, Destructive: true, Idempotent: true,
		Summary: "Delete an AI connection", Description: "Tasks that used it follow the default task again.",
	}, func(ctx context.Context, in *connIDIn) (*struct{}, error) {
		name, err := svc.DeleteConnection(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "name", name)
		return nil, nil
	})

	api.Register(r, api.Op{
		ID: "testAIConnection", Method: http.MethodPost, Path: "/ai/connections/{id}/test", Tag: tag, Scope: "ai:write", External: true,
		Summary: "Test an AI connection", Description: "Sends a trivial request with the stored key and the model of the connection, and reports the answer time or the error.",
	}, func(ctx context.Context, in *connIDIn) (*aiTestOut, error) {
		v, err := svc.TestConnection(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		return &aiTestOut{Body: v}, nil
	})

	api.Register(r, api.Op{
		ID: "updateAITask", Method: http.MethodPut, Path: "/ai/tasks/{key}", Tag: tag, Scope: "ai:write", Sudo: true, Idempotent: true,
		Summary: "Choose the connection and model of a task", Description: "An empty connection makes the task follow the default task.",
	}, func(ctx context.Context, in *taskIn) (*taskOut, error) {
		t, err := svc.SaveTask(ctx, in.Key, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, in.Key)
		return &taskOut{Body: &t}, nil
	})

	api.Register(r, api.Op{
		ID: "testAITask", Method: http.MethodPost, Path: "/ai/tasks/{key}/test", Tag: tag, Scope: "ai:write", External: true,
		Summary: "Test the connection of a task", Description: "Sends a trivial request through the connection and model the task resolves to.",
	}, func(ctx context.Context, in *taskKeyIn) (*aiTestOut, error) {
		v, err := svc.TestTask(ctx, in.Key)
		if err != nil {
			return nil, apiErr(err)
		}
		return &aiTestOut{Body: v}, nil
	})
}
