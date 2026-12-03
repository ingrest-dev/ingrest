package fail2ban

import (
	"context"
	"errors"
	"net/http"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/jobs"
)

type statusOut struct {
	Body Fail2banStatus
}

type settingsIn struct {
	Body Fail2banSettings
}

type controlIn struct {
	Body struct {
		Action string `json:"action" enum:"start,stop,restart"`
	}
}

type unbanIn struct {
	Jail string `path:"jail" maxLength:"64"`
	IP   string `path:"ip" maxLength:"45"`
}

func apiErr(err error) error {
	var fe *fielderr.Error
	switch {
	case err == nil:
		return nil
	case errors.As(err, &fe):
		return api.Invalid("invalid_fail2ban", "body."+fe.Field, fe.Msg, err.Error())
	case errors.Is(err, ErrNoJail):
		return api.NotFound()
	case errors.Is(err, ErrNotInstalled):
		return api.Conflict("fail2ban_not_installed", err.Error())
	case errors.Is(err, ErrNotRunning):
		return api.Conflict("fail2ban_not_running", err.Error())
	}
	return err
}

func Register(r *api.Registry, s *Service, runner *jobs.Runner) {
	tag := "fail2ban"
	runner.Register(jobs.Kind{Name: JobInstall, Protected: true, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		return nil, s.Install(ctx, run)
	}})

	api.Register(r, api.Op{
		ID: "getFail2ban", Method: http.MethodGet, Path: "/fail2ban", Tag: tag, Scope: "firewall:read", ReadOnly: true,
		Summary: "fail2ban state, SSH jail settings, jails and banned addresses",
	}, func(ctx context.Context, _ *struct{}) (*statusOut, error) {
		st, err := s.Status(ctx)
		if err != nil {
			return nil, apiErr(err)
		}
		return &statusOut{Body: *st}, nil
	})

	api.Register(r, api.Op{
		ID: "installFail2ban", Method: http.MethodPost, Path: "/fail2ban/install", Tag: tag, Scope: "firewall:write", Sudo: true, External: true,
		Summary:     "Install fail2ban (job)",
		Description: "Installs the distribution package and enables the SSH jail.",
	}, func(ctx context.Context, _ *struct{}) (*api.Accepted, error) {
		if st, err := s.Status(ctx); err != nil {
			return nil, apiErr(err)
		} else if !st.CanInstall {
			return nil, api.NewError(http.StatusUnprocessableEntity, "unsupported", ErrUnsupported.Error())
		}
		actor := auth.ActorOf(ctx)
		return runner.Accept(ctx, jobs.Spec{Kind: JobInstall, Target: "fail2ban", LockKey: "fail2ban", Actor: actor})
	})

	api.Register(r, api.Op{
		ID: "updateFail2ban", Method: http.MethodPut, Path: "/fail2ban/settings", Tag: tag, Scope: "firewall:write", Sudo: true, Idempotent: true, Destructive: true,
		Summary:     "Update the SSH jail",
		Description: "Writes /etc/fail2ban/jail.d/90-ingrest.local, tests the configuration and reloads fail2ban. Addresses of panel sessions and the firewall allowlist are never banned.",
	}, func(ctx context.Context, in *settingsIn) (*statusOut, error) {
		if err := s.Update(ctx, in.Body); err != nil {
			return nil, apiErr(err)
		}
		st, err := s.Status(ctx)
		if err != nil {
			return nil, apiErr(err)
		}
		return &statusOut{Body: *st}, nil
	})

	api.Register(r, api.Op{
		ID: "controlFail2ban", Method: http.MethodPost, Path: "/fail2ban/service", Tag: tag, Scope: "firewall:write", Sudo: true, Destructive: true,
		Summary: "Start, stop or restart fail2ban",
	}, func(ctx context.Context, in *controlIn) (*statusOut, error) {
		if err := s.Control(ctx, in.Body.Action); err != nil {
			return nil, apiErr(err)
		}
		st, err := s.Status(ctx)
		if err != nil {
			return nil, apiErr(err)
		}
		return &statusOut{Body: *st}, nil
	})

	api.Register(r, api.Op{
		ID: "unbanFail2ban", Method: http.MethodDelete, Path: "/fail2ban/jails/{jail}/bans/{ip}", Tag: tag, Scope: "firewall:write",
		Summary: "Remove an address from a jail",
	}, func(ctx context.Context, in *unbanIn) (*struct{}, error) {
		return nil, apiErr(s.Unban(ctx, in.Jail, in.IP))
	})
}
