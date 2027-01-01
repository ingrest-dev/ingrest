package pairing

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
)

const (
	tag    = "Tokens"
	Path   = "/pair"
	scheme = "ingrest"
)

type PairingCodeInput struct {
	Backups bool   `json:"backups,omitempty" doc:"Let the app keep backups of this server and its nodes on that computer: it can then read everything in them"`
	Origin  string `json:"origin,omitempty" maxLength:"300" doc:"Origin the panel is open at; used while the public address is off"`
}

type createIn struct {
	Body PairingCodeInput
}

type PairingCode struct {
	ID        string    `json:"id"`
	Link      string    `json:"link" doc:"Opens Ingrest Desktop; holds the one-time code"`
	Address   string    `json:"address" doc:"Address the app will use"`
	ExpiresAt time.Time `json:"expires_at"`
}

type createOut struct {
	Body *PairingCode
}

type codeIn struct {
	ID string `path:"id" format:"uuid"`
}

type PairingStatus struct {
	Status string `json:"status" enum:"pending,used,expired"`
	Name   string `json:"name,omitempty" doc:"Name of the computer that used the code"`
}

type statusOut struct {
	Body *PairingStatus
}

type PairingRequest struct {
	Name     string `json:"name" minLength:"1" maxLength:"64" doc:"Name of the computer"`
	Platform string `json:"platform" enum:"darwin,windows,linux"`
}

type exchangeIn struct {
	Authorization string `header:"Authorization" doc:"Bearer with the one-time code"`
	Body          PairingRequest
}

type PairingResult struct {
	Key    string   `json:"key" doc:"API token, shown only once"`
	Scopes []string `json:"scopes"`
}

type exchangeOut struct {
	Body *PairingResult
}

func problem(err error) error {
	switch {
	case errors.Is(err, ErrExpired):
		return api.NewError(http.StatusGone, "pairing_expired", err.Error())
	case errors.Is(err, ErrUsed):
		return api.NewError(http.StatusGone, "pairing_used", err.Error())
	case errors.Is(err, ErrUnknown):
		return api.NewError(http.StatusNotFound, "not_found", err.Error())
	}
	return err
}

func link(base, code, cert string) (string, string, error) {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return "", "", errors.New("bad panel address")
	}
	q := "v=1&code=" + url.QueryEscape(code)
	if cert != "" {
		q += "&cert=" + cert
	}
	return (&url.URL{Scheme: scheme, Host: u.Host, Path: Path, RawQuery: q}).String(), u.Host, nil
}

func (s *Service) Register(r *api.Registry) {
	api.Register(r, api.Op{
		ID: "createPairingCode", Method: http.MethodPost, Path: Path + "/codes", Tag: tag, SessionOnly: true, Sudo: true, Status: http.StatusCreated,
		Summary:     "Create a link that connects Ingrest Desktop",
		Description: "The link holds a one-time code for 10 minutes. The app exchanges it for its own token with read access to servers, alerts, metrics and events. A new link cancels the previous unused one.",
	}, func(ctx context.Context, in *createIn) (*createOut, error) {
		base, cert, err := s.d.Link(ctx, in.Body.Origin)
		if err != nil {
			return nil, err
		}
		p := auth.PrincipalFrom(ctx)
		raw, id, expires := s.Create(p.Actor, p.SessionID, in.Body.Backups)
		l, host, err := link(base, raw, cert)
		if err != nil {
			return nil, api.Conflict("no_address", err.Error())
		}
		audit.SetTarget(ctx, id)
		audit.Detail(ctx, "backups", in.Body.Backups)
		return &createOut{Body: &PairingCode{ID: id, Link: l, Address: host, ExpiresAt: expires}}, nil
	})
	api.Register(r, api.Op{
		ID: "getPairingCode", Method: http.MethodGet, Path: Path + "/codes/{id}", Tag: tag, SessionOnly: true, ReadOnly: true,
		Summary: "Show whether a pairing link has been used",
	}, func(_ context.Context, in *codeIn) (*statusOut, error) {
		status, name, err := s.Status(in.ID)
		if err != nil {
			return nil, problem(err)
		}
		return &statusOut{Body: &PairingStatus{Status: status, Name: name}}, nil
	})
	api.Register(r, api.Op{
		ID: "cancelPairingCode", Method: http.MethodDelete, Path: Path + "/codes/{id}", Tag: tag, SessionOnly: true, Idempotent: true, Status: http.StatusNoContent,
		Summary: "Cancel a pairing link",
	}, func(ctx context.Context, in *codeIn) (*struct{}, error) {
		audit.SetTarget(ctx, in.ID)
		return nil, problem(s.Cancel(in.ID))
	})
	api.Register(r, api.Op{
		ID: "pairApp", Method: http.MethodPost, Path: Path, Tag: tag, Public: true, Status: http.StatusCreated,
		Summary:     "Exchange a pairing code for an app token",
		Description: "Called by Ingrest Desktop with the one-time code of a pairing link as the bearer token.",
	}, func(ctx context.Context, in *exchangeIn) (*exchangeOut, error) {
		raw, ok := bearer(in.Authorization)
		if !ok || !strings.HasPrefix(raw, Prefix) {
			return nil, api.Forbidden("pairing_code", "send the pairing code as the bearer token")
		}
		name := strings.TrimSpace(in.Body.Name)
		if name == "" || strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) {
			return nil, api.Invalid("invalid_name", "body.name", "use printable characters", "the name of the computer is not usable")
		}
		key, t, actor, err := s.Exchange(ctx, raw, name, in.Body.Platform)
		if errors.Is(err, ErrUnknown) {
			return nil, api.Unauthorized()
		}
		if err != nil {
			return nil, problem(err)
		}
		audit.SetActor(ctx, string(auth.SourceUI), actor)
		audit.SetTarget(ctx, t.ID)
		audit.Detail(ctx, "name", t.Name)
		audit.Detail(ctx, "app", t.App)
		audit.Detail(ctx, "scopes", t.Scopes)
		return &exchangeOut{Body: &PairingResult{Key: key, Scopes: t.Scopes}}, nil
	})
}

func bearer(h string) (string, bool) {
	if len(h) < 7 || !strings.EqualFold(h[:7], "bearer ") {
		return "", false
	}
	return strings.TrimSpace(h[7:]), true
}
