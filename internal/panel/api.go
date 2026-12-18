package panel

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/doctor"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/httpx"
	"github.com/ingrest-dev/ingrest/internal/server"
	"github.com/ingrest-dev/ingrest/internal/sites"
)

const tag = "Panel"

type doctorOut struct {
	Body struct {
		Items []doctor.Check `json:"items"`
	}
}

type accessOut struct {
	Body *PanelAccessView
}

type accessIn struct {
	Body PanelAccess
}

type systemOut struct {
	Body PanelSystem
}

type updateOut struct {
	Body *PanelUpdate
}

type updateSettingsIn struct {
	Body UpdateSettings
}

type jobOut struct {
	Body struct {
		JobID string `json:"job_id"`
	}
}

type empty struct{}

func apiErr(err error) error {
	var fe *fielderr.Error
	var ce *sites.ConfigError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &fe):
		if errors.Is(fe, sites.ErrInvalid) {
			return api.Invalid("invalid_panel_access", "body.domain", fe.Msg, fe.Msg)
		}
		return api.Invalid("invalid_panel_access", "body."+fe.Field, fe.Msg, err.Error())
	case errors.As(err, &ce):
		return api.NewError(http.StatusUnprocessableEntity, "config_test_failed", fmt.Sprintf("The web server rejected the configuration: %s", ce.Output))
	case errors.Is(err, ErrPanelDomain):
		return api.Conflict("panel_domain", err.Error())
	case errors.Is(err, ErrEdgeOnly):
		return api.Conflict("edge_only", err.Error())
	case errors.Is(err, ErrNoPending):
		return api.Conflict("no_pending", err.Error())
	case errors.Is(err, ErrConfirmFrom), errors.Is(err, ErrConfirmLocal), errors.Is(err, ErrConfirmEdge):
		return api.Conflict("confirm_elsewhere", err.Error())
	case errors.Is(err, ErrNoSystemd):
		return api.Conflict("no_systemd", err.Error())
	case errors.Is(err, ErrNotConfigured):
		return api.Conflict("not_configured", err.Error())
	case errors.Is(err, ErrNoPrevious):
		return api.Conflict("no_previous", err.Error())
	case errors.Is(err, ErrUpdating):
		return api.Conflict("update_running", err.Error())
	case errors.Is(err, ErrRestoring):
		return api.Conflict("restore_running", err.Error())
	}
	return err
}

func (s *Service) doctor(ctx context.Context) []doctor.Check {
	s.doctorMu.Lock()
	defer s.doctorMu.Unlock()
	if s.doctorItems != nil && time.Since(s.doctorAt) < doctorKeep {
		return s.doctorItems
	}
	ctx, cancel := context.WithTimeout(ctx, doctorLimit)
	defer cancel()
	s.doctorItems, s.doctorAt = s.runDoctor(ctx), time.Now()
	return s.doctorItems
}

func Register(r *api.Registry, svc *Service) {
	api.Register(r, api.Op{
		ID: "getPanelDoctor", Method: http.MethodGet, Path: "/panel/doctor", Tag: tag, Scope: "panel:read", Sudo: true, ReadOnly: true,
		Summary:     "Check the panel and the host",
		Description: "Same checks as `ingrest doctor`: configuration, keys, TLS, test settings under `dev`, database, service, listen address, container runtime, web server and nftables. A failing check is reported with status fail, the call itself succeeds. Results are kept for 30 seconds, a run stops after 20.",
	}, func(ctx context.Context, _ *struct{}) (*doctorOut, error) {
		out := &doctorOut{}
		out.Body.Items = svc.doctor(ctx)
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "getPanelAccess", Method: http.MethodGet, Path: "/panel/access", Tag: tag, Scope: "panel:read", ReadOnly: true,
		Summary:     "Panel domain, port and allowlist",
		Description: "The domain is served by the web server and proxied to the panel over a local socket; the port and the allowlist are server settings.",
	}, func(ctx context.Context, _ *struct{}) (*accessOut, error) {
		v, err := svc.Access(ctx, httpx.ClientIP(ctx))
		if err != nil {
			return nil, err
		}
		return &accessOut{Body: v}, nil
	})

	api.Register(r, api.Op{
		ID: "updatePanelAccess", Method: http.MethodPut, Path: "/panel/access", Tag: tag, Scope: "panel:write", Sudo: true, Idempotent: true, Destructive: true,
		Summary: "Change the panel domain, port or allowlist",
		Description: "A new domain is applied to the web server at once. The allowlist must contain the caller's address. A new port, entry path " +
			"or public.path is saved and the panel restarts with it; the old port or path stops answering. Interfaces or IP versions that would cut off the caller are not applied: " +
			"the answer carries pending with URLs on the new addresses; confirm from one of them with confirmPanelAccess within 3 minutes, " +
			"or the change is dropped. edge_only closes the panel port the same way: from elsewhere than the panel domain it waits for a " +
			"confirmation on the domain. Recovery: ingrest panel listen-reset on the server.",
	}, func(ctx context.Context, in *accessIn) (*accessOut, error) {
		p := auth.PrincipalFrom(ctx)
		local := p == nil || p.Source == auth.SourceCLI || p.Remote
		actor := "local"
		if p != nil {
			actor = p.Actor
		}
		v, err := svc.Update(ctx, in.Body, httpx.ClientIP(ctx), local, actor)
		if err != nil {
			return nil, apiErr(err)
		}
		return &accessOut{Body: v}, nil
	})

	api.Register(r, api.Op{
		ID: "confirmPanelAccess", Method: http.MethodPost, Path: "/panel/access/confirm", Tag: tag, Scope: "panel:write", Sudo: true, Destructive: true,
		Summary: "Confirm a pending panel access change",
		Description: "Must arrive on an address the pending interfaces and IP versions keep, which proves the panel is reachable there; " +
			"then the change is saved and the other sockets close. Closing the port (edge_only) is confirmed on the panel domain through the web server. " +
			"Fails over the local socket and stdio MCP, which cannot prove it.",
	}, func(ctx context.Context, _ *struct{}) (*accessOut, error) {
		v, err := svc.Confirm(ctx, server.LocalAddr(ctx), httpx.ClientIP(ctx))
		if err != nil {
			return nil, apiErr(err)
		}
		return &accessOut{Body: v}, nil
	})

	api.Register(r, api.Op{
		ID: "cancelPanelAccess", Method: http.MethodDelete, Path: "/panel/access/pending", Tag: tag, Scope: "panel:write", Sudo: true, Idempotent: true,
		Summary: "Drop a pending panel access change", Description: "The panel keeps listening as before. Nothing happens without a pending change.",
	}, func(ctx context.Context, _ *struct{}) (*accessOut, error) {
		v, err := svc.Cancel(ctx, httpx.ClientIP(ctx))
		if err != nil {
			return nil, apiErr(err)
		}
		return &accessOut{Body: v}, nil
	})

	api.Register(r, api.Op{
		ID: "getPanelSystem", Method: http.MethodGet, Path: "/panel/system", Tag: tag, Scope: "panel:read", ReadOnly: true,
		Summary: "Panel version, paths and disk use",
	}, func(context.Context, *struct{}) (*systemOut, error) {
		return &systemOut{Body: svc.System()}, nil
	})

	api.Register(r, api.Op{
		ID: "restartPanel", Method: http.MethodPost, Path: "/panel/restart", Tag: tag, Scope: "panel:write", Sudo: true, Destructive: true, Status: http.StatusAccepted,
		Summary:     "Restart the panel",
		Description: "Runs after this response. API and MCP calls, terminals and log streams fail for a few seconds and running jobs are interrupted (getHostServices lists them). Sites keep working.",
	}, func(context.Context, *struct{}) (*empty, error) {
		return &empty{}, apiErr(svc.d.Restart())
	})

	api.Register(r, api.Op{
		ID: "stopPanel", Method: http.MethodPost, Path: "/panel/stop", Tag: tag, Scope: "panel:write", Sudo: true, Destructive: true, NoMCP: true, Status: http.StatusAccepted,
		Summary:     "Stop the panel",
		Description: "Runs after this response. Sites and DNS keep working; cron, backups, alerts, certificate renewal, auto deploy and metrics stop until `systemctl start ingrest` or the next boot.",
	}, func(context.Context, *struct{}) (*empty, error) {
		return &empty{}, apiErr(svc.d.Stop())
	})

	api.Register(r, api.Op{
		ID: "getPanelUpdate", Method: http.MethodGet, Path: "/panel/update", Tag: tag, Scope: "panel:read", ReadOnly: true,
		Summary:     "Panel version, channel and the latest release",
		Description: "Releases come as a minisign-signed manifest per channel; the panel checks every hour.",
	}, func(ctx context.Context, _ *struct{}) (*updateOut, error) {
		st, err := svc.UpdateStatus(ctx)
		if err != nil {
			return nil, err
		}
		return &updateOut{Body: st}, nil
	})

	api.Register(r, api.Op{
		ID: "updatePanelUpdateSettings", Method: http.MethodPut, Path: "/panel/update", Tag: tag, Scope: "panel:write", Sudo: true, Idempotent: true,
		Summary: "Choose the release channel and automatic updates",
	}, func(ctx context.Context, in *updateSettingsIn) (*updateOut, error) {
		if err := svc.SaveUpdateSettings(ctx, in.Body); err != nil {
			return nil, apiErr(err)
		}
		st, err := svc.UpdateStatus(ctx)
		if err != nil {
			return nil, err
		}
		return &updateOut{Body: st}, nil
	})

	api.Register(r, api.Op{
		ID: "checkPanelUpdate", Method: http.MethodPost, Path: "/panel/update/check", Tag: tag, Scope: "panel:write", External: true,
		Summary: "Check for a panel release now",
	}, func(ctx context.Context, _ *struct{}) (*updateOut, error) {
		st, err := svc.CheckUpdate(ctx)
		if err != nil {
			return nil, apiErr(err)
		}
		return &updateOut{Body: st}, nil
	})

	api.Register(r, api.Op{
		ID: "applyPanelUpdate", Method: http.MethodPost, Path: "/panel/update/apply", Tag: tag, Scope: "panel:write", Sudo: true, Status: http.StatusAccepted, External: true,
		Summary: "Install the latest release",
		Description: "A job downloads the binary, checks its SHA-256 from the signed manifest and that it starts, saves the current binary and a database snapshot, " +
			"replaces the binary and restarts the panel.",
	}, func(ctx context.Context, _ *struct{}) (*jobOut, error) {
		id, err := svc.SubmitUpdate(ctx, auth.ActorOf(ctx), "")
		if err != nil {
			return nil, apiErr(err)
		}
		out := &jobOut{}
		out.Body.JobID = id
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "rollbackPanelUpdate", Method: http.MethodPost, Path: "/panel/update/rollback", Tag: tag, Scope: "panel:write", Sudo: true, Destructive: true, Status: http.StatusAccepted,
		Summary:     "Return to the version before the last update",
		Description: "Restores the previous binary and restarts the panel, which ends this connection. The database stays as it is unless the update changed its schema; then the snapshot taken before the update comes back with the current passwords, keys and nodes, and other changes made since are lost. Same as ingrest rollback.",
	}, func(ctx context.Context, _ *struct{}) (*empty, error) {
		if err := svc.Rollback(ctx, auth.ActorOf(ctx)); err != nil {
			return nil, apiErr(err)
		}
		return &empty{}, nil
	})
}
