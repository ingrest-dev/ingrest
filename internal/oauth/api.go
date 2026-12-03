package oauth

import (
	"context"
	"errors"
	"net/http"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
)

const tag = "MCP"

type requestIn struct {
	ID string `path:"id" maxLength:"64"`
}

type requestOut struct {
	Body *Request
}

type approveIn struct {
	ID   string `path:"id" maxLength:"64"`
	Body struct {
		Access      string `json:"access" enum:"read,write"`
		Destructive bool   `json:"destructive,omitempty" doc:"Also allow destructive tools (needs write access)"`
		Sudo        bool   `json:"sudo,omitempty" doc:"Also allow operations that ask a signed-in user for a second factor (needs write access)"`
	}
}

type decisionOut struct {
	Body struct {
		Redirect string `json:"redirect" doc:"Send the browser here to finish the sign-in"`
	}
}

type grantsOut struct {
	Body struct {
		Items []Grant `json:"items"`
	}
}

type grantIn struct {
	ID string `path:"id" format:"uuid"`
}

func notFound(err error) error {
	if errors.Is(err, ErrNoRequest) || errors.Is(err, ErrNoGrant) {
		return api.NewError(http.StatusNotFound, "not_found", err.Error())
	}
	return err
}

func (s *Service) Register(r *api.Registry) {
	api.Register(r, api.Op{
		ID: "getOAuthRequest", Method: http.MethodGet, Path: "/oauth/requests/{id}", Tag: tag, SessionOnly: true, ReadOnly: true,
		Summary: "Show a pending MCP sign-in request",
	}, func(_ context.Context, in *requestIn) (*requestOut, error) {
		req, err := s.Request(in.ID)
		if err != nil {
			return nil, notFound(err)
		}
		return &requestOut{Body: req}, nil
	})
	api.Register(r, api.Op{
		ID: "approveOAuthRequest", Method: http.MethodPost, Path: "/oauth/requests/{id}/approve", Tag: tag, SessionOnly: true, Sudo: true,
		Summary: "Allow an MCP client to connect",
	}, func(ctx context.Context, in *approveIn) (*decisionOut, error) {
		req, err := s.Request(in.ID)
		if err != nil {
			return nil, notFound(err)
		}
		scopes := ScopesFor(in.Body.Access, in.Body.Destructive, in.Body.Sudo)
		audit.SetTarget(ctx, req.ClientName)
		audit.Detail(ctx, "scopes", scopes)
		audit.Detail(ctx, "redirect_uri", req.RedirectURI)
		p := auth.PrincipalFrom(ctx)
		redirect, err := s.Decide(in.ID, p.Actor, p.SessionID, true, scopes)
		if err != nil {
			return nil, notFound(err)
		}
		out := &decisionOut{}
		out.Body.Redirect = redirect
		return out, nil
	})
	api.Register(r, api.Op{
		ID: "denyOAuthRequest", Method: http.MethodPost, Path: "/oauth/requests/{id}/deny", Tag: tag, SessionOnly: true,
		Summary: "Refuse an MCP sign-in request",
	}, func(ctx context.Context, in *requestIn) (*decisionOut, error) {
		p := auth.PrincipalFrom(ctx)
		redirect, err := s.Decide(in.ID, p.Actor, p.SessionID, false, nil)
		if err != nil {
			return nil, notFound(err)
		}
		out := &decisionOut{}
		out.Body.Redirect = redirect
		return out, nil
	})
	api.Register(r, api.Op{
		ID: "listOAuthGrants", Method: http.MethodGet, Path: "/oauth/grants", Tag: tag, SessionOnly: true, ReadOnly: true,
		Summary: "List MCP clients connected with OAuth",
	}, func(ctx context.Context, _ *struct{}) (*grantsOut, error) {
		items, err := s.Grants(ctx)
		if err != nil {
			return nil, err
		}
		out := &grantsOut{}
		out.Body.Items = items
		return out, nil
	})
	api.Register(r, api.Op{
		ID: "revokeOAuthGrant", Method: http.MethodDelete, Path: "/oauth/grants/{id}", Tag: tag, SessionOnly: true, Sudo: true, Status: http.StatusNoContent,
		Summary: "Disconnect an MCP client",
	}, func(ctx context.Context, in *grantIn) (*struct{}, error) {
		audit.SetTarget(ctx, in.ID)
		return nil, notFound(s.Revoke(ctx, in.ID))
	})
}
