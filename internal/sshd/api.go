package sshd

import (
	"context"
	"errors"
	"io/fs"
	"net/http"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

type sshEmpty struct{}

type sshStatusOut struct {
	Body Status
}

type sshUpdateIn struct {
	Body Settings
}

type sshUsersOut struct {
	Body struct {
		Items []User `json:"items"`
	}
}

type sshUserIn struct {
	User string `path:"user" maxLength:"32"`
}

type sshKeysOut struct {
	Body struct {
		Items []Key `json:"items"`
	}
}

type sshKeyAddIn struct {
	User string `path:"user" maxLength:"32"`
	Body struct {
		Key string `json:"key" maxLength:"16384" doc:"One line in authorized_keys format"`
	}
}

type sshKeyOut struct {
	Body Key
}

type sshKeyIDIn struct {
	User string `path:"user" maxLength:"32"`
	ID   string `path:"id" maxLength:"16"`
}

func apiErr(err error) error {
	var fe *fielderr.Error
	switch {
	case err == nil:
		return nil
	case errors.As(err, &fe):
		return api.Invalid("invalid_ssh", "body."+fe.Field, fe.Msg, err.Error())
	case errors.Is(err, ErrNotFound):
		return api.NotFound()
	case errors.Is(err, ErrPending):
		return api.Conflict("ssh_port_pending", err.Error())
	case errors.Is(err, ErrNoPending):
		return api.Conflict("no_pending_change", err.Error())
	case errors.Is(err, ErrUnavailable):
		return api.Conflict("ssh_unavailable", err.Error())
	case errors.Is(err, ErrUnchecked):
		return api.Conflict("sudo_unchecked", err.Error())
	case errors.Is(err, ErrOverridden):
		return api.Conflict("ssh_overridden", err.Error())
	case errors.Is(err, ErrNotApplied):
		return api.Conflict("ssh_not_applied", err.Error())
	case errors.Is(err, ErrNoInclude):
		return api.Conflict("ssh_no_include", err.Error())
	case errors.Is(err, fs.ErrPermission):
		return api.Conflict("ssh_permission_denied", "the panel has no access to this file; run it as root to manage SSH")
	}
	return err
}

func Register(r *api.Registry, s *Service) {
	tag := "SSH"
	api.Register(r, api.Op{
		ID: "getSSH", Method: http.MethodGet, Path: "/ssh", Tag: tag, Scope: "ssh:read", ReadOnly: true,
		Summary: "SSH server settings",
	}, func(ctx context.Context, _ *sshEmpty) (*sshStatusOut, error) {
		st, err := s.Status(ctx)
		if err != nil {
			return nil, apiErr(err)
		}
		return &sshStatusOut{Body: *st}, nil
	})

	api.Register(r, api.Op{
		ID: "updateSSH", Method: http.MethodPut, Path: "/ssh", Tag: tag, Scope: "ssh:write", Sudo: true, Idempotent: true, Destructive: true,
		Summary:     "Update SSH server settings",
		Description: "Writes /etc/ssh/sshd_config.d/00-ingrest.conf, validates it with sshd -t, opens the new port in the firewall, reloads sshd and checks the listening sockets. A new port, address list or address family is added next to the previous one and must be confirmed within 3 minutes.",
	}, func(ctx context.Context, in *sshUpdateIn) (*sshStatusOut, error) {
		st, err := s.Update(ctx, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		return &sshStatusOut{Body: *st}, nil
	})

	api.Register(r, api.Op{
		ID: "confirmSSHPort", Method: http.MethodPost, Path: "/ssh/confirm", Tag: tag, Scope: "ssh:write", Sudo: true, Idempotent: true, Destructive: true,
		Summary:     "Confirm the SSH listen change",
		Description: "Stops listening on the previous port and addresses once a login on the new ones works. Without confirmation sshd goes back to the previous ones after 3 minutes.",
	}, func(ctx context.Context, _ *sshEmpty) (*sshStatusOut, error) {
		st, err := s.Confirm(ctx)
		if err != nil {
			return nil, apiErr(err)
		}
		return &sshStatusOut{Body: *st}, nil
	})

	api.Register(r, api.Op{
		ID: "revertSSHPort", Method: http.MethodPost, Path: "/ssh/revert", Tag: tag, Scope: "ssh:write", Sudo: true, Idempotent: true,
		Summary: "Go back to the previous SSH port and addresses",
	}, func(ctx context.Context, _ *sshEmpty) (*sshStatusOut, error) {
		st, err := s.Revert(ctx)
		if err != nil {
			return nil, apiErr(err)
		}
		return &sshStatusOut{Body: *st}, nil
	})

	api.Register(r, api.Op{
		ID: "listSSHUsers", Method: http.MethodGet, Path: "/ssh/users", Tag: tag, Scope: "ssh:read", ReadOnly: true,
		Summary: "System users that can log in over SSH",
	}, func(ctx context.Context, _ *sshEmpty) (*sshUsersOut, error) {
		users, err := s.Users()
		if err != nil {
			return nil, err
		}
		out := &sshUsersOut{}
		out.Body.Items = users
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "listSSHKeys", Method: http.MethodGet, Path: "/ssh/users/{user}/keys", Tag: tag, Scope: "ssh:read", ReadOnly: true,
		Summary: "Authorized keys of a user",
	}, func(ctx context.Context, in *sshUserIn) (*sshKeysOut, error) {
		keys, err := s.Keys(in.User)
		if err != nil {
			return nil, apiErr(err)
		}
		out := &sshKeysOut{}
		out.Body.Items = keys
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "addSSHKey", Method: http.MethodPost, Path: "/ssh/users/{user}/keys", Tag: tag, Scope: "ssh:write", Sudo: true, Destructive: true,
		Status: http.StatusCreated, Summary: "Authorize a public key",
	}, func(ctx context.Context, in *sshKeyAddIn) (*sshKeyOut, error) {
		k, err := s.AddKey(in.User, in.Body.Key)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "fingerprint", k.Fingerprint)
		return &sshKeyOut{Body: *k}, nil
	})

	api.Register(r, api.Op{
		ID: "deleteSSHKey", Method: http.MethodDelete, Path: "/ssh/users/{user}/keys/{id}", Tag: tag, Scope: "ssh:write",
		Sudo: true, Destructive: true, Idempotent: true, Summary: "Remove an authorized key",
	}, func(ctx context.Context, in *sshKeyIDIn) (*sshEmpty, error) {
		return nil, apiErr(s.DeleteKey(ctx, in.User, in.ID))
	})
}
