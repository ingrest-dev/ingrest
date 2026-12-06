package netifs

import (
	"context"
	"net/http"

	"github.com/ingrest-dev/ingrest/internal/api"
)

type hostInterfacesOut struct {
	Body struct {
		Items []HostInterface `json:"items" doc:"Physical interfaces first, then private network, virtual and loopback ones"`
	}
}

func Register(r *api.Registry, src Source) {
	api.Register(r, api.Op{
		ID: "getHostInterfaces", Method: http.MethodGet, Path: "/system/interfaces", Tag: "Host", Scope: "system:read", ReadOnly: true,
		Summary: "Network interfaces of this node",
		Description: "Interfaces with their kind, state and addresses, for choosing where the panel, the public port, sshd, sites and firewall rules listen. " +
			"Container links (docker, br-, veth and similar) and link-local addresses are left out.",
	}, func(_ context.Context, _ *struct{}) (*hostInterfacesOut, error) {
		out := &hostInterfacesOut{}
		out.Body.Items = src()
		return out, nil
	})
}
