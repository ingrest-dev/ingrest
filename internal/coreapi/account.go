package coreapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
)

type downloadLinkIn struct {
	Body struct {
		Path string `json:"path" minLength:"1" maxLength:"8192" doc:"Address of the GET operation with its query, as the browser sends it: /api/v1/files/download?path=…"`
	}
}

type downloadLinkOut struct {
	Body struct {
		URL string `json:"url" doc:"The same address with a ticket. It works for a minute, only for this address and only with the session cookie"`
	}
}

type accountOut struct {
	Body struct {
		Username        string          `json:"username"`
		TOTPEnabled     bool            `json:"totp_enabled"`
		Passkeys        int             `json:"passkeys"`
		RecoveryCodes   int64           `json:"recovery_codes_left"`
		PasskeysEnabled bool            `json:"passkeys_enabled"`
		PasskeyDomain   string          `json:"passkey_domain,omitempty" doc:"Passkeys work only when the panel is opened at this domain"`
		PasskeyOrigins  []string        `json:"passkey_origins,omitempty" doc:"Exact origins where passkeys work"`
		IdleTimeout     int64           `json:"idle_timeout" doc:"Session idle timeout, seconds"`
		AbsoluteTimeout int64           `json:"absolute_timeout" doc:"Session lifetime, seconds"`
		SudoTimeout     int64           `json:"sudo_timeout" doc:"Sudo mode duration, seconds"`
		Defaults        sessionTimeouts `json:"timeout_defaults" doc:"Default timeouts, used after a reset"`
	}
}

type sessionTimeouts struct {
	IdleTimeout     int64 `json:"idle_timeout" minimum:"60" doc:"Session idle timeout, seconds"`
	AbsoluteTimeout int64 `json:"absolute_timeout" minimum:"60" doc:"Session lifetime, seconds"`
	SudoTimeout     int64 `json:"sudo_timeout" minimum:"60" doc:"Sudo mode duration, seconds"`
}

type sessionTimeoutsIO struct {
	Body sessionTimeouts
}

func toSessionTimeouts(t auth.Timeouts) sessionTimeouts {
	return sessionTimeouts{IdleTimeout: int64(t.Idle.Seconds()), AbsoluteTimeout: int64(t.Absolute.Seconds()), SudoTimeout: int64(t.Sudo.Seconds())}
}

type sudoCodeIn struct {
	Body struct {
		Code string `json:"code" minLength:"6" maxLength:"6" pattern:"^[0-9]{6}$"`
	}
}

type sudoPasswordIn struct {
	Body struct {
		Password string `json:"password" minLength:"1" maxLength:"1024"`
	}
}

type totpFinishOut struct {
	Body struct {
		RecoveryCodes []string `json:"recovery_codes,omitempty" doc:"New recovery codes, returned when two-factor authentication was off"`
	}
}

type sudoOut struct {
	Body struct {
		SudoUntil time.Time `json:"sudo_until"`
	}
}

type passwordIn struct {
	Body struct {
		Current   string `json:"current" minLength:"1" maxLength:"1024"`
		New       string `json:"new" minLength:"12" maxLength:"256"`
		RevokeAPI bool   `json:"revoke_api,omitempty" doc:"Also delete every API token and disconnect every OAuth (MCP) client"`
	}
}

type usernameIn struct {
	Body struct {
		Username string `json:"username" minLength:"3" maxLength:"64"`
	}
}

type codesOut struct {
	Body struct {
		RecoveryCodes []string `json:"recovery_codes"`
	}
}

type totpBeginOut struct {
	Body struct {
		Challenge  string `json:"challenge"`
		TOTPSecret string `json:"totp_secret"`
		TOTPURI    string `json:"totp_uri"`
	}
}

type passkeyRegisterIn struct {
	Body struct {
		Challenge  string         `json:"challenge" minLength:"1" maxLength:"128"`
		Name       string         `json:"name" maxLength:"64"`
		Credential map[string]any `json:"credential"`
	}
}

type passkeyItem struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

type passkeyOut struct {
	Body passkeyItem
}

type passkeysOut struct {
	Body struct {
		Items []passkeyItem `json:"items"`
	}
}

type idIn struct {
	ID string `path:"id" format:"uuid"`
}

type passkeyRenameIn struct {
	ID   string `path:"id" format:"uuid"`
	Body struct {
		Name string `json:"name" minLength:"1" maxLength:"64"`
	}
}

type sessionItem struct {
	ID         string    `json:"id"`
	IP         string    `json:"ip"`
	UserAgent  string    `json:"user_agent"`
	CreatedAt  time.Time `json:"created_at"`
	LastSeenAt time.Time `json:"last_seen_at"`
	Current    bool      `json:"current"`
}

type sessionsOut struct {
	Body struct {
		Items []sessionItem `json:"items"`
	}
}

type deviceItem struct {
	ID         string    `json:"id"`
	IP         string    `json:"ip"`
	UserAgent  string    `json:"user_agent"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at"`
	ExpiresAt  time.Time `json:"expires_at"`
	Current    bool      `json:"current" doc:"This browser"`
}

type devicesIn struct {
	Device string `cookie:"__Host-ingrest-device"`
}

type devicesOut struct {
	Body struct {
		Items []deviceItem `json:"items"`
	}
}

func registerAccount(r *api.Registry, d Deps) {
	registerDownloadLink(r)
	tag := "Account"
	api.Register(r, api.Op{
		ID: "getAccount", Method: http.MethodGet, Path: "/account", Tag: tag, SessionOnly: true, ReadOnly: true,
		Summary: "Administrator account and second factors",
	},
		func(ctx context.Context, _ *empty) (*accountOut, error) {
			a, err := d.Auth.Account(ctx)
			if err != nil {
				return nil, err
			}
			out := &accountOut{}
			out.Body.Username, out.Body.TOTPEnabled, out.Body.Passkeys = a.Username, a.TOTPEnabled, a.Passkeys
			out.Body.RecoveryCodes, out.Body.PasskeysEnabled, out.Body.PasskeyDomain = a.RecoveryCodes, a.PasskeysEnabled, a.PasskeyDomain
			out.Body.PasskeyOrigins = a.PasskeyOrigins
			t := toSessionTimeouts(a.Timeouts)
			out.Body.IdleTimeout, out.Body.AbsoluteTimeout, out.Body.SudoTimeout = t.IdleTimeout, t.AbsoluteTimeout, t.SudoTimeout
			out.Body.Defaults = toSessionTimeouts(a.Defaults)
			return out, nil
		})

	api.Register(r, api.Op{
		ID: "setSessionTimeouts", Method: http.MethodPut, Path: "/account/session-timeouts", Tag: tag, SessionOnly: true, Sudo: true, Idempotent: true,
		Summary:     "Change session lifetime, idle and sudo timeouts",
		Description: "Overrides the default session timeouts. Existing sessions follow a shorter lifetime at once; a longer one applies to new sign-ins.",
	},
		func(ctx context.Context, in *sessionTimeoutsIO) (*sessionTimeoutsIO, error) {
			b := in.Body
			t := auth.Timeouts{
				Idle:     time.Duration(b.IdleTimeout) * time.Second,
				Absolute: time.Duration(b.AbsoluteTimeout) * time.Second,
				Sudo:     time.Duration(b.SudoTimeout) * time.Second,
			}
			if err := d.Auth.SetTimeouts(ctx, t); err != nil {
				if _, ok := errors.AsType[*auth.TimeoutsError](err); ok {
					return nil, api.BadRequest("invalid_timeouts", err.Error())
				}
				return nil, err
			}
			audit.Detail(ctx, "timeouts", b)
			return &sessionTimeoutsIO{Body: toSessionTimeouts(t)}, nil
		})

	api.Register(r, api.Op{
		ID: "resetSessionTimeouts", Method: http.MethodDelete, Path: "/account/session-timeouts", Tag: tag, SessionOnly: true, Sudo: true, Idempotent: true,
		Summary: "Return session timeouts to the defaults",
	},
		func(ctx context.Context, _ *empty) (*sessionTimeoutsIO, error) {
			t, err := d.Auth.ResetTimeouts(ctx)
			if err != nil {
				return nil, err
			}
			return &sessionTimeoutsIO{Body: toSessionTimeouts(t)}, nil
		})

	api.Register(r, api.Op{
		ID: "sudoTOTP", Method: http.MethodPost, Path: "/account/sudo/totp", Tag: tag, SessionOnly: true,
		Summary: "Enter sudo mode with a TOTP code",
	},
		func(ctx context.Context, in *sudoCodeIn) (*sudoOut, error) {
			p := auth.PrincipalFrom(ctx)
			until, err := d.Auth.SudoTOTP(ctx, p.SessionID, p.IP.String(), in.Body.Code)
			if err != nil {
				return nil, err
			}
			out := &sudoOut{}
			out.Body.SudoUntil = until
			return out, nil
		})

	api.Register(r, api.Op{
		ID: "sudoPassword", Method: http.MethodPost, Path: "/account/sudo/password", Tag: tag, SessionOnly: true,
		Summary:     "Enter sudo mode with the password",
		Description: "Only while two-factor authentication is off and no passkey is registered; otherwise use a TOTP code or a passkey.",
	},
		func(ctx context.Context, in *sudoPasswordIn) (*sudoOut, error) {
			p := auth.PrincipalFrom(ctx)
			until, err := d.Auth.SudoPassword(ctx, p.SessionID, p.IP.String(), in.Body.Password)
			if err != nil {
				return nil, err
			}
			out := &sudoOut{}
			out.Body.SudoUntil = until
			return out, nil
		})

	api.Register(r, api.Op{
		ID: "beginPasskeySudo", Method: http.MethodPost, Path: "/account/sudo/passkey/begin", Tag: tag, SessionOnly: true, NoAudit: true,
		Summary: "Start sudo confirmation with a passkey",
	},
		func(ctx context.Context, _ *empty) (*passkeyBeginOut, error) {
			p := auth.PrincipalFrom(ctx)
			opts, id, err := d.Auth.BeginPasskeySudo(ctx, p.SessionID, p.IP.String())
			if err != nil {
				return nil, err
			}
			out := &passkeyBeginOut{}
			out.Body.Challenge, out.Body.Options = id, opts
			return out, nil
		})

	api.Register(r, api.Op{
		ID: "finishPasskeySudo", Method: http.MethodPost, Path: "/account/sudo/passkey/finish", Tag: tag, SessionOnly: true,
		Summary: "Finish sudo confirmation with a passkey",
	},
		func(ctx context.Context, in *passkeyFinishIn) (*sudoOut, error) {
			p := auth.PrincipalFrom(ctx)
			raw, err := json.Marshal(in.Body.Credential)
			if err != nil {
				return nil, api.BadRequest("invalid_credential", "invalid credential")
			}
			until, err := d.Auth.FinishPasskeySudo(ctx, p.SessionID, p.IP.String(), in.Body.Challenge, raw)
			if err != nil {
				return nil, err
			}
			out := &sudoOut{}
			out.Body.SudoUntil = until
			return out, nil
		})

	api.Register(r, api.Op{
		ID: "changePassword", Method: http.MethodPost, Path: "/account/password", Tag: tag, SessionOnly: true, Sudo: true,
		Summary: "Change password, end other sessions and forget trusted browsers",
	},
		func(ctx context.Context, in *passwordIn) (*empty, error) {
			p := auth.PrincipalFrom(ctx)
			audit.Detail(ctx, "revoke_api", in.Body.RevokeAPI)
			return nil, d.Auth.ChangePassword(ctx, p.SessionID, p.IP.String(), in.Body.Current, in.Body.New, in.Body.RevokeAPI)
		})

	api.Register(r, api.Op{
		ID: "changeUsername", Method: http.MethodPut, Path: "/account/username", Tag: tag, SessionOnly: true, Sudo: true, Idempotent: true,
		Summary: "Change username",
	},
		func(ctx context.Context, in *usernameIn) (*empty, error) {
			return nil, d.Auth.ChangeUsername(ctx, in.Body.Username)
		})

	api.Register(r, api.Op{
		ID: "regenerateRecoveryCodes", Method: http.MethodPost, Path: "/account/recovery-codes", Tag: tag, SessionOnly: true, Sudo: true,
		Summary: "Replace recovery codes",
	},
		func(ctx context.Context, _ *empty) (*codesOut, error) {
			codes, err := d.Auth.RegenerateRecoveryCodes(ctx)
			if err != nil {
				return nil, err
			}
			out := &codesOut{}
			out.Body.RecoveryCodes = codes
			return out, nil
		})

	api.Register(r, api.Op{
		ID: "beginTOTPReplace", Method: http.MethodPost, Path: "/account/totp/begin", Tag: tag, SessionOnly: true, Sudo: true, NoAudit: true,
		Summary: "Start setting up or replacing the TOTP authenticator",
	},
		func(ctx context.Context, _ *empty) (*totpBeginOut, error) {
			p := auth.PrincipalFrom(ctx)
			e, id, err := d.Auth.BeginTOTPReplace(ctx, p.SessionID, p.IP.String())
			if err != nil {
				return nil, err
			}
			out := &totpBeginOut{}
			out.Body.Challenge, out.Body.TOTPSecret, out.Body.TOTPURI = id, e.Secret, e.URI
			return out, nil
		})

	api.Register(r, api.Op{
		ID: "finishTOTPReplace", Method: http.MethodPost, Path: "/account/totp/finish", Tag: tag, SessionOnly: true, Sudo: true,
		Summary:     "Confirm the new TOTP authenticator",
		Description: "Turns two-factor authentication on when it was off and returns new recovery codes. Forgets trusted browsers.",
	},
		func(ctx context.Context, in *codeIn) (*totpFinishOut, error) {
			p := auth.PrincipalFrom(ctx)
			codes, err := d.Auth.FinishTOTPReplace(ctx, p.SessionID, p.IP.String(), in.Body.Challenge, in.Body.Code)
			if err != nil {
				return nil, err
			}
			audit.Detail(ctx, "replaced", len(codes) == 0)
			out := &totpFinishOut{}
			out.Body.RecoveryCodes = codes
			return out, nil
		})

	api.Register(r, api.Op{
		ID: "disableTOTP", Method: http.MethodDelete, Path: "/account/totp", Tag: tag, SessionOnly: true, Sudo: true, Destructive: true, Idempotent: true,
		Summary:     "Turn two-factor authentication off",
		Description: "Removes the TOTP authenticator, recovery codes and trusted browsers. Sign-in then needs only the password or a passkey.",
	},
		func(ctx context.Context, _ *empty) (*empty, error) {
			return nil, d.Auth.DisableTOTP(ctx)
		})

	api.Register(r, api.Op{
		ID: "listPasskeys", Method: http.MethodGet, Path: "/account/passkeys", Tag: tag, SessionOnly: true, ReadOnly: true,
		Summary: "List passkeys",
	},
		func(ctx context.Context, _ *empty) (*passkeysOut, error) {
			pks, err := d.Auth.ListPasskeys(ctx)
			if err != nil {
				return nil, err
			}
			out := &passkeysOut{}
			out.Body.Items = make([]passkeyItem, 0, len(pks))
			for _, pk := range pks {
				out.Body.Items = append(out.Body.Items, passkeyItem(pk))
			}
			return out, nil
		})

	api.Register(r, api.Op{
		ID: "beginPasskeyRegistration", Method: http.MethodPost, Path: "/account/passkeys/begin", Tag: tag, SessionOnly: true, Sudo: true, NoAudit: true,
		Summary: "Start passkey registration",
	},
		func(ctx context.Context, _ *empty) (*passkeyBeginOut, error) {
			p := auth.PrincipalFrom(ctx)
			opts, id, err := d.Auth.BeginPasskeyRegistration(ctx, p.SessionID, p.IP.String())
			if err != nil {
				return nil, err
			}
			out := &passkeyBeginOut{}
			out.Body.Challenge, out.Body.Options = id, opts
			return out, nil
		})

	api.Register(r, api.Op{
		ID: "finishPasskeyRegistration", Method: http.MethodPost, Path: "/account/passkeys/finish", Tag: tag, SessionOnly: true, Sudo: true,
		Summary: "Finish passkey registration",
	},
		func(ctx context.Context, in *passkeyRegisterIn) (*passkeyOut, error) {
			p := auth.PrincipalFrom(ctx)
			raw, err := json.Marshal(in.Body.Credential)
			if err != nil {
				return nil, api.BadRequest("invalid_credential", "invalid credential")
			}
			pk, err := d.Auth.FinishPasskeyRegistration(ctx, p.SessionID, p.IP.String(), in.Body.Challenge, in.Body.Name, raw)
			if err != nil {
				return nil, err
			}
			audit.Detail(ctx, "name", pk.Name)
			return &passkeyOut{Body: passkeyItem(*pk)}, nil
		})

	api.Register(r, api.Op{
		ID: "renamePasskey", Method: http.MethodPatch, Path: "/account/passkeys/{id}", Tag: tag, SessionOnly: true, Idempotent: true,
		Summary: "Rename a passkey",
	},
		func(ctx context.Context, in *passkeyRenameIn) (*empty, error) {
			return nil, d.Auth.RenamePasskey(ctx, in.ID, in.Body.Name)
		})

	api.Register(r, api.Op{
		ID: "deletePasskey", Method: http.MethodDelete, Path: "/account/passkeys/{id}", Tag: tag, SessionOnly: true, Sudo: true, Destructive: true, Idempotent: true,
		Summary: "Delete a passkey",
	},
		func(ctx context.Context, in *idIn) (*empty, error) {
			return nil, d.Auth.DeletePasskey(ctx, in.ID)
		})

	api.Register(r, api.Op{
		ID: "listSessions", Method: http.MethodGet, Path: "/account/sessions", Tag: tag, SessionOnly: true, ReadOnly: true,
		Summary: "List active sessions",
	},
		func(ctx context.Context, _ *empty) (*sessionsOut, error) {
			p := auth.PrincipalFrom(ctx)
			rows, err := d.Auth.ListSessions(ctx)
			if err != nil {
				return nil, err
			}
			out := &sessionsOut{}
			out.Body.Items = make([]sessionItem, 0, len(rows))
			for _, s := range rows {
				out.Body.Items = append(out.Body.Items, sessionItem{
					ID: s.ID, IP: s.IP, UserAgent: s.UserAgent, CreatedAt: s.CreatedAt, LastSeenAt: s.LastSeenAt, Current: s.ID == p.SessionID,
				})
			}
			return out, nil
		})

	api.Register(r, api.Op{
		ID: "revokeSession", Method: http.MethodDelete, Path: "/account/sessions/{id}", Tag: tag, SessionOnly: true, Destructive: true, Idempotent: true,
		Summary: "End a session",
	},
		func(ctx context.Context, in *idIn) (*empty, error) {
			return nil, d.Auth.RevokeSession(ctx, in.ID)
		})

	api.Register(r, api.Op{
		ID: "revokeOtherSessions", Method: http.MethodPost, Path: "/account/sessions/revoke-others", Tag: tag, SessionOnly: true, Destructive: true, Idempotent: true,
		Summary: "End all other sessions",
	},
		func(ctx context.Context, _ *empty) (*empty, error) {
			return nil, d.Auth.RevokeOtherSessions(ctx, auth.PrincipalFrom(ctx).SessionID)
		})

	api.Register(r, api.Op{
		ID: "listTrustedDevices", Method: http.MethodGet, Path: "/account/devices", Tag: tag, SessionOnly: true, ReadOnly: true,
		Summary: "List browsers trusted to skip the second factor",
	},
		func(ctx context.Context, in *devicesIn) (*devicesOut, error) {
			rows, err := d.Auth.ListTrustedDevices(ctx)
			if err != nil {
				return nil, err
			}
			current := d.Auth.TrustedDeviceID(ctx, in.Device)
			out := &devicesOut{}
			out.Body.Items = make([]deviceItem, 0, len(rows))
			for _, t := range rows {
				out.Body.Items = append(out.Body.Items, deviceItem{
					ID: t.ID, IP: t.IP, UserAgent: t.UserAgent, CreatedAt: t.CreatedAt, LastUsedAt: t.LastUsedAt, ExpiresAt: t.ExpiresAt, Current: t.ID == current,
				})
			}
			return out, nil
		})

	api.Register(r, api.Op{
		ID: "forgetTrustedDevice", Method: http.MethodDelete, Path: "/account/devices/{id}", Tag: tag, SessionOnly: true, Destructive: true, Idempotent: true,
		Summary: "Stop trusting a browser",
	},
		func(ctx context.Context, in *idIn) (*empty, error) {
			return nil, d.Auth.ForgetTrustedDevice(ctx, in.ID)
		})

	api.Register(r, api.Op{
		ID: "forgetAllTrustedDevices", Method: http.MethodPost, Path: "/account/devices/forget-all", Tag: tag, SessionOnly: true, Destructive: true, Idempotent: true,
		Summary: "Stop trusting every browser",
	},
		func(ctx context.Context, _ *empty) (*empty, error) {
			return nil, d.Auth.ForgetAllTrustedDevices(ctx)
		})
}

func registerDownloadLink(r *api.Registry) {
	api.Register(r, api.Op{
		ID: "createDownloadLink", Method: http.MethodPost, Path: "/account/download-link", Tag: "Account", SessionOnly: true, NoAudit: true,
		Summary: "Sign an address for a download the browser makes itself",
	},
		func(ctx context.Context, in *downloadLinkIn) (*downloadLinkOut, error) {
			if !strings.HasPrefix(in.Body.Path, "/api/") {
				return nil, api.Invalid("invalid_path", "body.path", "must start with /api/", "the address is not an API address")
			}
			out := &downloadLinkOut{}
			out.Body.URL = auth.PrincipalFrom(ctx).SignLink(in.Body.Path, time.Now())
			return out, nil
		})
}
