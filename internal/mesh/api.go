package mesh

import (
	"context"
	"net/http"

	"github.com/ingrest-dev/ingrest/internal/api"
)

const tag = "Private network"

type meshStatusOut struct {
	Body *MeshStatus
}

type meshPeersOut struct {
	Body struct {
		Items []MeshPeer `json:"items" doc:"Online peers first"`
	}
}

func Register(r *api.Registry, svc *Service) {
	api.Register(r, api.Op{
		ID: "getMesh", Method: http.MethodGet, Path: "/mesh", Tag: tag, Scope: "mesh:read", ReadOnly: true,
		Summary: "Private network interfaces and clients",
		Description: "Interfaces named tailscale*, wt* (NetBird) and wg* with their addresses; installed tailscale and netbird clients with their state. " +
			"The panel port follows the interfaces chosen in getPanelAccess.",
	}, func(ctx context.Context, _ *struct{}) (*meshStatusOut, error) {
		st, err := svc.Status(ctx)
		if err != nil {
			return nil, err
		}
		return &meshStatusOut{Body: st}, nil
	})

	api.Register(r, api.Op{
		ID: "listMeshPeers", Method: http.MethodGet, Path: "/mesh/peers", Tag: tag, Scope: "mesh:read", ReadOnly: true,
		Summary: "Private network peers", Description: "Peers from tailscale status --json and netbird status --json, for picking upstream addresses.",
	}, func(ctx context.Context, _ *struct{}) (*meshPeersOut, error) {
		out := &meshPeersOut{}
		out.Body.Items = svc.Peers(ctx)
		return out, nil
	})
}
