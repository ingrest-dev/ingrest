package agent

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

type empty struct{}

type agentStatusOut struct {
	Body AgentStatus
}

type joinControllerIn struct {
	Body struct {
		Code string `json:"code" minLength:"8" maxLength:"2048" doc:"Join code from the Nodes page of the controller (igj_...)"`
	}
}

type joinControllerOut struct {
	Body ControllerItem
}

type controllerIn struct {
	ID string `path:"id" format:"uuid"`
}

type endpointOut struct {
	Body NodeEndpointStatus
}

type endpointIn struct {
	Body NodeEndpoint
}

type joinCodeIn struct {
	Body struct {
		Name   string `json:"name,omitempty" maxLength:"64" doc:"Name of the new node"`
		NodeID string `json:"node_id,omitempty" maxLength:"64" doc:"Reconnect this existing node instead, for example after its agent was reinstalled"`
	}
}

type joinCodeOut struct {
	Body NodeJoinCode
}

type removeNodeOut struct {
	Body struct {
		Left bool `json:"left" doc:"The agent confirmed it forgot this controller; when false, revoke the controller on that server"`
	}
}

type nodeIn struct {
	ID string `path:"id" maxLength:"64"`
}

func fieldErr(err error) error {
	var fe *fielderr.Error
	if !errors.As(err, &fe) {
		return err
	}
	return api.Invalid("invalid", "body."+fe.Field, fe.Msg, fe.Error())
}

func Register(r *api.Registry, ag *Agent, ctl *Controller) {
	tag := "Nodes"
	api.Register(r, api.Op{
		ID: "getAgent", Method: http.MethodGet, Path: "/agent", Tag: tag, Scope: "nodes:read", ReadOnly: true,
		Summary: "Controllers this server connects to, with the state of each connection",
	}, func(ctx context.Context, _ *empty) (*agentStatusOut, error) {
		st, err := ag.Status(ctx)
		if err != nil {
			return nil, err
		}
		return &agentStatusOut{Body: *st}, nil
	})

	api.Register(r, api.Op{
		ID: "joinController", Method: http.MethodPost, Path: "/agent/controllers", Tag: tag, Scope: "nodes:write", Sudo: true, NoMCP: true, Destructive: true, External: true,
		Summary:     "Let a controller manage this server",
		Description: "Takes a join code from the Nodes page of the controller. This server connects out to the controller and keeps the connection; it needs no open port.",
	}, func(ctx context.Context, in *joinControllerIn) (*joinControllerOut, error) {
		it, err := ag.Join(ctx, in.Body.Code)
		if err != nil {
			return nil, api.BadRequest("invalid", err.Error())
		}
		audit.SetTarget(ctx, it.ID)
		audit.Detail(ctx, "name", it.Name)
		audit.Detail(ctx, "address", it.Address)
		return &joinControllerOut{Body: it}, nil
	})

	api.Register(r, api.Op{
		ID: "revokeAgentController", Method: http.MethodDelete, Path: "/agent/controllers/{id}", Tag: tag, Scope: "nodes:write", Sudo: true, Destructive: true, Idempotent: true,
		Summary: "Revoke a controller: it can no longer manage this server",
	}, func(ctx context.Context, in *controllerIn) (*empty, error) {
		name, err := ag.Revoke(ctx, in.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, api.NotFound()
		}
		if err != nil {
			return nil, err
		}
		audit.SetTarget(ctx, in.ID)
		audit.Detail(ctx, "name", name)
		return nil, nil
	})

	api.Register(r, api.Op{
		ID: "getNodeEndpoint", Method: http.MethodGet, Path: "/nodes/endpoint", Tag: tag, Scope: "nodes:read", ReadOnly: true,
		Summary: "Endpoint other servers connect to when they join this panel as nodes",
	}, func(ctx context.Context, _ *empty) (*endpointOut, error) {
		return &endpointOut{Body: ctl.EndpointStatus(ctx)}, nil
	})

	api.Register(r, api.Op{
		ID: "updateNodeEndpoint", Method: http.MethodPut, Path: "/nodes/endpoint", Tag: tag, Scope: "nodes:write", Sudo: true, Idempotent: true, Destructive: true,
		Summary:     "Turn the node endpoint on or off and choose its port and address",
		Description: "While it is on, the panel listens on the port with mutual TLS and opens it in its firewall. Turning it off or changing the port cuts every node tunnel and drops unused join codes: remote nodes stay offline until it is back on the port they know.",
	}, func(ctx context.Context, in *endpointIn) (*endpointOut, error) {
		st, err := ctl.SetEndpoint(ctx, in.Body)
		if err != nil {
			return nil, fieldErr(err)
		}
		audit.Detail(ctx, "enabled", st.Enabled)
		audit.Detail(ctx, "port", st.Port)
		audit.Detail(ctx, "host", st.Host)
		return &endpointOut{Body: st}, nil
	})

	api.Register(r, api.Op{
		ID: "createNodeJoinCode", Method: http.MethodPost, Path: "/nodes/join-codes", Tag: tag, Scope: "nodes:write", Sudo: true, NoMCP: true, Destructive: true,
		Summary:     "Create a single-use join code for a new node (valid for one hour)",
		Description: "Run `ingrest node join <code>` on the other server, or paste the code in its Nodes page. With node_id the code reconnects an existing node.",
	}, func(ctx context.Context, in *joinCodeIn) (*joinCodeOut, error) {
		jc, err := ctl.NewJoinCode(ctx, in.Body.Name, in.Body.NodeID)
		switch {
		case errors.Is(err, ErrNodeNotFound):
			return nil, api.NotFound()
		case errors.Is(err, ErrEndpointOff), errors.Is(err, ErrNoHost):
			return nil, api.Conflict("endpoint_off", err.Error())
		case err != nil:
			return nil, fieldErr(err)
		}
		audit.Detail(ctx, "name", jc.Name)
		audit.Detail(ctx, "address", jc.Address)
		if in.Body.NodeID != "" {
			audit.SetTarget(ctx, in.Body.NodeID)
		}
		return &joinCodeOut{Body: *jc}, nil
	})

	api.Register(r, api.Op{
		ID: "removeNode", Method: http.MethodDelete, Path: "/nodes/{id}", Tag: tag, Scope: "nodes:write", Sudo: true, Destructive: true, Idempotent: true, External: true,
		Summary: "Remove a remote node; its agent forgets this controller when connected",
	}, func(ctx context.Context, in *nodeIn) (*removeNodeOut, error) {
		name, left, err := ctl.Remove(ctx, in.ID)
		switch {
		case errors.Is(err, ErrNodeNotFound):
			return nil, api.NotFound()
		case errors.Is(err, ErrLocalNode):
			return nil, api.Conflict("local_node", err.Error())
		case err != nil:
			return nil, err
		}
		audit.SetTarget(ctx, in.ID)
		audit.Detail(ctx, "name", name)
		audit.Detail(ctx, "agent_left", left)
		out := &removeNodeOut{}
		out.Body.Left = left
		return out, nil
	})
}
