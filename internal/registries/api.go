package registries

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
)

type registryItem struct {
	ID          string    `json:"id"`
	NodeID      string    `json:"node_id"`
	Name        string    `json:"name"`
	Host        string    `json:"host"`
	Username    string    `json:"username"`
	HasPassword bool      `json:"has_password"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type registrySpec struct {
	Name     string  `json:"name" minLength:"1" maxLength:"64"`
	Host     string  `json:"host" minLength:"1" maxLength:"260" example:"ghcr.io"`
	Username string  `json:"username,omitempty" maxLength:"256"`
	Password *string `json:"password,omitempty" maxLength:"4096" doc:"Omit to keep the current password on update; empty string removes it"`
}

type empty struct{}

type idIn struct {
	ID string `path:"id" format:"uuid"`
}

type createIn struct {
	Body registrySpec
}

type updateIn struct {
	ID   string `path:"id" format:"uuid"`
	Body registrySpec
}

type registryOut struct {
	Body registryItem
}

type registriesOut struct {
	Body struct {
		Items []registryItem `json:"items"`
	}
}

func apiErr(err error) error {
	switch {
	case errors.Is(err, ErrNotFound):
		return api.NotFound()
	case errors.Is(err, ErrNameTaken):
		return api.Conflict("name_taken", err.Error())
	case errors.Is(err, ErrInvalid):
		return api.BadRequest("invalid", err.Error())
	}
	return err
}

func (b registrySpec) spec() Spec {
	return Spec(b)
}

func Register(r *api.Registry, svc *Service) {
	tag := "Registries"
	api.Register(r, api.Op{
		ID: "listRegistries", Method: http.MethodGet, Path: "/registries", Tag: tag, Scope: "registries:read", ReadOnly: true,
		Summary: "List container registry credentials",
	}, func(ctx context.Context, _ *empty) (*registriesOut, error) {
		list, err := svc.List(ctx)
		if err != nil {
			return nil, err
		}
		out := &registriesOut{}
		out.Body.Items = make([]registryItem, 0, len(list))
		for _, reg := range list {
			out.Body.Items = append(out.Body.Items, registryItem(reg))
		}
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "getRegistry", Method: http.MethodGet, Path: "/registries/{id}", Tag: tag, Scope: "registries:read", ReadOnly: true,
		Summary: "Get a container registry",
	}, func(ctx context.Context, in *idIn) (*registryOut, error) {
		reg, err := svc.Get(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		return &registryOut{Body: registryItem(*reg)}, nil
	})

	api.Register(r, api.Op{
		ID: "createRegistry", Method: http.MethodPost, Path: "/registries", Tag: tag, Scope: "registries:write", Status: http.StatusCreated,
		Summary: "Add container registry credentials",
	}, func(ctx context.Context, in *createIn) (*registryOut, error) {
		reg, err := svc.Create(ctx, in.Body.spec())
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, reg.ID)
		audit.Detail(ctx, "name", reg.Name)
		audit.Detail(ctx, "host", reg.Host)
		return &registryOut{Body: registryItem(*reg)}, nil
	})

	api.Register(r, api.Op{
		ID: "updateRegistry", Method: http.MethodPut, Path: "/registries/{id}", Tag: tag, Scope: "registries:write", Idempotent: true,
		Summary: "Update container registry credentials",
	}, func(ctx context.Context, in *updateIn) (*registryOut, error) {
		before, err := svc.Get(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		reg, err := svc.Update(ctx, in.ID, in.Body.spec())
		if err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "diff", audit.Diff(registryItem(*before), registryItem(*reg), "updated_at"))
		if in.Body.Password != nil {
			audit.Detail(ctx, "password_changed", true)
		}
		return &registryOut{Body: registryItem(*reg)}, nil
	})

	api.Register(r, api.Op{
		ID: "deleteRegistry", Method: http.MethodDelete, Path: "/registries/{id}", Tag: tag, Scope: "registries:write", Destructive: true, Idempotent: true,
		Summary: "Delete container registry credentials",
	}, func(ctx context.Context, in *idIn) (*empty, error) {
		reg, err := svc.Get(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "name", reg.Name)
		return nil, apiErr(svc.Delete(ctx, in.ID))
	})
}
