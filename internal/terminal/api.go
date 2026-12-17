package terminal

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/sshd"
)

type termShellsOut struct {
	Body HostShells
}

type termOpenIn struct {
	Body struct {
		Shell string `json:"shell,omitempty" maxLength:"128" doc:"Login shell from /etc/shells; empty uses the default"`
		Cwd   string `json:"cwd,omitempty" maxLength:"4096" doc:"Absolute start directory; empty or missing falls back to the home directory"`
		User  string `json:"user,omitempty" maxLength:"36" doc:"Id of a terminal user: a login session with their own shell, starting in cwd when they can enter it. Empty runs the panel user's shell, which works only while the root shell is turned on"`
	}
}

type termOpenOut struct {
	Body struct {
		Ticket    string    `json:"ticket"`
		ExpiresAt time.Time `json:"expires_at"`
		Shell     string    `json:"shell"`
		User      string    `json:"user"`
		Path      string    `json:"path" doc:"WebSocket path"`
	}
}

type termRecordingsIn struct {
	Limit int `query:"limit" minimum:"1" maximum:"500" default:"100"`
}

type termRecordingsOut struct {
	Body struct {
		Items []Recording `json:"items"`
	}
}

type termRecordingIn struct {
	ID string `path:"id" minLength:"36" maxLength:"36" doc:"Recording id"`
}

type termUsersOut struct {
	Body struct {
		Items []TermUser `json:"items"`
	}
}

type termCandidatesOut struct {
	Body struct {
		Items []TermCandidate `json:"items"`
	}
}

type termUserCreateIn struct {
	Body TermUserCreate
}

type termUserCreatedOut struct {
	Body struct {
		User       TermUser `json:"user"`
		PrivateKey string   `json:"private_key,omitempty" doc:"Generated private key in OpenSSH format. Shown once; the panel does not keep it"`
	}
}

type termUserConnectIn struct {
	Body TermUserConnect
}

type termUserOut struct {
	Body TermUser
}

type termSettingsOut struct {
	Body TermSettings
}

type termSettingsIn struct {
	Body TermSettings
}

type termUserIDIn struct {
	ID string `path:"id" minLength:"36" maxLength:"36" doc:"Terminal user id"`
}

func usersErr(err error) error {
	var sfe *fielderr.Error
	switch {
	case err == nil:
		return nil
	case errors.As(err, &sfe):
		return api.Invalid("invalid_terminal_user", "body."+sfe.Field, sfe.Msg, err.Error())
	case errors.Is(err, ErrUserNotFound):
		return api.NotFound()
	case errors.Is(err, ErrUserListed):
		return api.Conflict("terminal_user_listed", err.Error())
	case errors.Is(err, ErrUserGone):
		return api.Conflict("terminal_user_gone", err.Error())
	case errors.Is(err, sshd.ErrNoSudo):
		return api.Conflict("sudo_unavailable", err.Error())
	case errors.Is(err, sshd.ErrLastAdmin):
		return api.Conflict("last_terminal_admin", err.Error())
	case errors.Is(err, sshd.ErrUnchecked):
		return api.Conflict("sudo_unchecked", err.Error())
	}
	return err
}

type termCastOut struct {
	ContentType        string `header:"Content-Type"`
	ContentDisposition string `header:"Content-Disposition"`
	Body               []byte
}

func Register(r *api.Registry, m *Manager, users *Users, hostname func() string) {
	const tag = "Terminal"

	api.Register(r, api.Op{
		ID: "getTerminalShells", Method: http.MethodGet, Path: "/terminal/shells", Tag: tag, Scope: "terminal:read", ReadOnly: true, NoMCP: true,
		Summary: "Login shells available for the host terminal",
	}, func(context.Context, *struct{}) (*termShellsOut, error) {
		return &termShellsOut{Body: Shells()}, nil
	})

	api.Register(r, api.Op{
		ID: "openTerminal", Method: http.MethodPost, Path: "/terminal", Tag: tag, Scope: "terminal:write", Sudo: true, SessionOnly: true,
		Summary:     "Open a shell on the host",
		Description: "Returns a one-time ticket valid for 30 seconds. Connect to " + Path + "?ticket=…&cols=…&rows=… with a WebSocket: binary frames carry terminal data, text frames carry JSON control messages (resize from the client; ready, exit and error from the server). The shell runs as the panel user or as a terminal user; sessions are recorded in asciinema format.",
	}, func(ctx context.Context, in *termOpenIn) (*termOpenOut, error) {
		var spec Spec
		var err error
		if in.Body.User != "" {
			a, aerr := users.Account(ctx, in.Body.User)
			if aerr != nil {
				return nil, usersErr(aerr)
			}
			spec = HostAs(hostname(), a, in.Body.Cwd)
		} else {
			on, rerr := users.RootShell(ctx)
			if rerr != nil {
				return nil, rerr
			}
			if !on {
				return nil, api.Conflict("root_shell_disabled", "the root shell is turned off; open the terminal as a terminal user or turn the root shell on in the terminal settings")
			}
			spec, err = Host(hostname(), in.Body.Shell, in.Body.Cwd)
		}
		if errors.Is(err, ErrShell) {
			e := api.Invalid("invalid", "body.shell", err.Error(), err.Error())
			e.Errors[0].Value = in.Body.Shell
			return nil, e
		}
		if err != nil {
			return nil, err
		}
		audit.SetTarget(ctx, hostname())
		audit.Detail(ctx, "shell", spec.Shell)
		audit.Detail(ctx, "user", spec.User)
		id, exp := m.Issue(auth.PrincipalFrom(ctx), spec)
		out := &termOpenOut{}
		out.Body.Ticket, out.Body.ExpiresAt, out.Body.Shell, out.Body.User, out.Body.Path = id, exp, spec.Shell, spec.User, Path
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "listTerminalRecordings", Method: http.MethodGet, Path: "/terminal/recordings", Tag: tag, Scope: "terminal:read", ReadOnly: true,
		Summary:     "Recorded terminal sessions",
		Description: "Host shells and container exec sessions, newest first. Recordings older than 90 days are removed.",
	}, func(_ context.Context, in *termRecordingsIn) (*termRecordingsOut, error) {
		items, err := m.Recordings(in.Limit)
		if err != nil {
			return nil, err
		}
		out := &termRecordingsOut{}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "getTerminalRecording", Method: http.MethodGet, Path: "/terminal/recordings/{id}", Tag: tag, Scope: "terminal:read", ReadOnly: true, Sudo: true, NoMCP: true,
		Summary:     "Download a session recording",
		Description: "asciicast v2: a JSON header line followed by [time, type, data] events.",
	}, func(ctx context.Context, in *termRecordingIn) (*termCastOut, error) {
		_, b, err := m.Recording(in.ID)
		if errors.Is(err, ErrNoRecording) {
			return nil, api.NotFound()
		}
		if err != nil {
			return nil, err
		}
		return &termCastOut{ContentType: "application/x-asciicast", ContentDisposition: `attachment; filename="` + in.ID + `.cast"`, Body: b}, nil
	})

	api.Register(r, api.Op{
		ID: "deleteTerminalRecording", Method: http.MethodDelete, Path: "/terminal/recordings/{id}", Tag: tag, Scope: "terminal:write", Sudo: true, Destructive: true, Status: http.StatusNoContent, NoMCP: true,
		Summary: "Delete a session recording",
	}, func(ctx context.Context, in *termRecordingIn) (*struct{}, error) {
		audit.SetTarget(ctx, in.ID)
		if err := m.DeleteRecording(in.ID); errors.Is(err, ErrNoRecording) {
			return nil, api.NotFound()
		} else if err != nil {
			return nil, err
		}
		return nil, nil
	})

	api.Register(r, api.Op{
		ID: "listTerminalUsers", Method: http.MethodGet, Path: "/terminal/users", Tag: tag, Scope: "terminal:read", ReadOnly: true,
		Summary:     "Terminal users",
		Description: "Named host users the terminal can open a shell as. With root SSH login off, at least one of them must be in the sudo group, have a password and be able to log in over SSH.",
	}, func(ctx context.Context, _ *struct{}) (*termUsersOut, error) {
		items, err := users.List(ctx)
		if err != nil {
			return nil, err
		}
		out := &termUsersOut{}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "listTerminalCandidates", Method: http.MethodGet, Path: "/terminal/users/candidates", Tag: tag, Scope: "terminal:read", ReadOnly: true,
		Summary: "Existing login users that are not terminal users yet",
	}, func(ctx context.Context, _ *struct{}) (*termCandidatesOut, error) {
		items, err := users.Candidates(ctx)
		if err != nil {
			return nil, err
		}
		out := &termCandidatesOut{}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "createTerminalUser", Method: http.MethodPost, Path: "/terminal/users", Tag: tag, Scope: "terminal:write", Sudo: true, Destructive: true,
		Status: http.StatusCreated, Summary: "Create a host user for the terminal",
		Description: "Runs useradd with a home directory, sets the password with chpasswd and authorizes the key. If a step fails, the new user is removed again. For key login API tokens and MCP must pass key; only a panel session may leave it empty and get a generated private key once.",
	}, func(ctx context.Context, in *termUserCreateIn) (*termUserCreatedOut, error) {
		if p := auth.PrincipalFrom(ctx); in.Body.Login == "key" && strings.TrimSpace(in.Body.Key) == "" && (p == nil || !p.IsSession()) {
			msg := "pass a public key: a generated private key is returned only to a panel session"
			return nil, api.Invalid("key_required", "body.key", msg, msg)
		}
		audit.SetTarget(ctx, in.Body.Name)
		audit.Detail(ctx, "login", in.Body.Login)
		audit.Detail(ctx, "sudo", in.Body.Sudo)
		u, private, err := users.Create(ctx, in.Body, hostname())
		if err != nil {
			return nil, usersErr(err)
		}
		out := &termUserCreatedOut{}
		out.Body.User, out.Body.PrivateKey = *u, private
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "connectTerminalUser", Method: http.MethodPost, Path: "/terminal/users/connect", Tag: tag, Scope: "terminal:write", Sudo: true, Destructive: true,
		Status: http.StatusCreated, Summary: "Add an existing login user to the terminal",
		Description: "Takes a host user from listTerminalCandidates under panel management, so the terminal can run its shell. sudo adds it to the sudo group; nothing else about the account changes.",
	}, func(ctx context.Context, in *termUserConnectIn) (*termUserOut, error) {
		audit.SetTarget(ctx, in.Body.Name)
		audit.Detail(ctx, "sudo", in.Body.Sudo)
		u, err := users.Connect(ctx, in.Body)
		if err != nil {
			return nil, usersErr(err)
		}
		return &termUserOut{Body: *u}, nil
	})

	api.Register(r, api.Op{
		ID: "disconnectTerminalUser", Method: http.MethodDelete, Path: "/terminal/users/{id}", Tag: tag, Scope: "terminal:write", Sudo: true, Destructive: true,
		Status: http.StatusNoContent, Summary: "Remove a user from the terminal",
		Description: "Only drops the user from the list: the host user, its home and keys stay.",
	}, func(ctx context.Context, in *termUserIDIn) (*struct{}, error) {
		name, err := users.Disconnect(ctx, in.ID)
		if err != nil {
			return nil, usersErr(err)
		}
		audit.SetTarget(ctx, name)
		return nil, nil
	})

	api.Register(r, api.Op{
		ID: "getTerminalSettings", Method: http.MethodGet, Path: "/terminal/settings", Tag: tag, Scope: "terminal:read", ReadOnly: true,
		Summary: "Terminal settings",
	}, func(ctx context.Context, _ *struct{}) (*termSettingsOut, error) {
		on, err := users.RootShell(ctx)
		if err != nil {
			return nil, err
		}
		return &termSettingsOut{Body: TermSettings{RootShell: on}}, nil
	})

	api.Register(r, api.Op{
		ID: "updateTerminalSettings", Method: http.MethodPut, Path: "/terminal/settings", Tag: tag, Scope: "terminal:write", Sudo: true, Destructive: true, Idempotent: true,
		Summary:     "Update terminal settings",
		Description: "root_shell lets the terminal open a shell as the panel user (root). Off by default: shells open as terminal users, who reach root through sudo.",
	}, func(ctx context.Context, in *termSettingsIn) (*termSettingsOut, error) {
		audit.Detail(ctx, "root_shell", in.Body.RootShell)
		if err := users.SetRootShell(ctx, in.Body.RootShell); err != nil {
			return nil, err
		}
		return &termSettingsOut{Body: in.Body}, nil
	})
}
