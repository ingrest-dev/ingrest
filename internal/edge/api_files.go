package edge

import (
	"cmp"
	"context"
	"errors"
	"net/http"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

type EdgeFiles struct {
	Hidden   EdgeHidden `json:"hidden"`
	Symlinks string     `json:"symlinks" enum:"owner,strict,off" doc:"owner: a symbolic link below the site root works only when it and its target have the same owner; strict: no symbolic links below the site root; off: links are followed"`
}

type filesOut struct {
	Body struct {
		EdgeFiles
		Groups []EdgeHiddenGroup `json:"groups" doc:"Built-in pattern groups and their default state"`
	}
}

type filesIn struct {
	DryRun bool `query:"dry_run" doc:"Return the configuration diff without applying it"`
	Body   EdgeFiles
}

func (m *Manager) Files(ctx context.Context) (EdgeFiles, error) {
	s, err := m.Settings(ctx)
	if err != nil {
		return EdgeFiles{}, err
	}
	return EdgeFiles{Hidden: s.Hidden, Symlinks: cmp.Or(s.Symlinks, SymlinksOwner)}, nil
}

func (m *Manager) SetFiles(ctx context.Context, f EdgeFiles, meta Meta, dryRun bool) (string, error) {
	return m.change(ctx, func(s *Settings) {
		s.Hidden = f.Hidden
		s.Symlinks = f.Symlinks
		if s.Symlinks == SymlinksOwner {
			s.Symlinks = ""
		}
	}, meta, dryRun)
}

func RegisterFiles(r *api.Registry, m *Manager) {
	tag := "Web server"
	api.Register(r, api.Op{
		ID: "getWebServerFiles", Method: http.MethodGet, Path: "/webserver/files", Tag: tag, Scope: "webserver:read", ReadOnly: true,
		Summary:     "Hidden files and symbolic links policy for sites",
		Description: "Paths that match an enabled group or an own pattern get 404 on every site; a site can list its own exceptions.",
	}, func(ctx context.Context, _ *empty) (*filesOut, error) {
		f, err := m.Files(ctx)
		if err != nil {
			return nil, err
		}
		out := &filesOut{}
		out.Body.EdgeFiles = f
		out.Body.Groups = HiddenGroupList()
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "updateWebServerFiles", Method: http.MethodPut, Path: "/webserver/files", Tag: tag, Scope: "webserver:write", Idempotent: true, Destructive: true,
		Summary:     "Change the hidden files and symbolic links policy",
		Description: "Applies the configuration right away when the web server is running.",
	}, func(ctx context.Context, in *filesIn) (*edgeChangeOut, error) {
		before, err := m.Files(ctx)
		if err != nil {
			return nil, err
		}
		diff, err := m.SetFiles(ctx, in.Body, Meta{Actor: auth.ActorOf(ctx), Message: "hidden files"}, in.DryRun)
		if err != nil {
			var fe *fielderr.Error
			if errors.As(err, &fe) {
				return nil, api.Invalid("invalid", "body."+fe.Field, fe.Msg, err.Error())
			}
			return nil, apiErr(err)
		}
		if !in.DryRun {
			audit.SetTarget(ctx, ContainerName)
			audit.Detail(ctx, "diff", audit.Diff(before, in.Body))
		}
		return &edgeChangeOut{Body: edgeChangeBody{DryRun: in.DryRun, Diff: diff}}, nil
	})
}
