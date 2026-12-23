package hostaddr

import (
	"context"
	"errors"
	"net/http"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

type viewOut struct {
	Body ExternalAddress
}

type setIn struct {
	Body ExternalAddressInput
}

func Register(r *api.Registry, svc *Service) {
	api.Register(r, api.Op{
		ID: "getExternalAddress", Method: http.MethodGet, Path: "/system/external-address", Tag: "Host", Scope: "system:read", ReadOnly: true,
		Summary: "External address of this node",
		Description: "The public IPv4 address that leads to this server when its network interfaces hold only private ones, as behind a provider's NAT. " +
			"suggested is a guess for a person to confirm.",
	}, func(ctx context.Context, _ *struct{}) (*viewOut, error) {
		return &viewOut{Body: svc.View(ctx)}, nil
	})

	api.Register(r, api.Op{
		ID: "setExternalAddress", Method: http.MethodPut, Path: "/system/external-address", Tag: "Host", Scope: "system:write", Sudo: true, Idempotent: true,
		Summary: "Set the external address of this node",
		Description: "The dashboard, panel links, the node endpoint and the DNS check use it, and PostgreSQL replication offers it. Ports and firewall rules keep the addresses of the network interfaces. " +
			"The value is tied to the current interface address: once the server gets another one, it is no longer used.",
	}, func(ctx context.Context, in *setIn) (*viewOut, error) {
		v, err := svc.Set(ctx, in.Body)
		if fe, ok := errors.AsType[*fielderr.Error](err); ok {
			return nil, api.Invalid("invalid", "body."+fe.Field, fe.Msg, err.Error())
		}
		if err != nil {
			return nil, err
		}
		return &viewOut{Body: v}, nil
	})
}
