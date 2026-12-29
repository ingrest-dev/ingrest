package coreapi

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/httpx"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store"
)

type Deps struct {
	Auth          *auth.Service
	Store         *store.Store
	Jobs          *jobs.Runner
	Broker        *events.Broker
	SessionCookie string
	OnLogin       func(ip, userAgent string, newIP bool)
}

type statusOut struct {
	Body struct {
		SetupRequired   bool       `json:"setup_required"`
		PasskeysEnabled bool       `json:"passkeys_enabled"`
		PasskeyDomain   string     `json:"passkey_domain,omitempty" doc:"Passkeys work only when the panel is opened at this domain"`
		PasskeyOrigins  []string   `json:"passkey_origins,omitempty" doc:"Exact origins where passkeys work"`
		Authenticated   bool       `json:"authenticated"`
		SudoUntil       *time.Time `json:"sudo_until,omitempty"`
		Insecure2FA     bool       `json:"insecure_skip_2fa,omitempty" doc:"Second factor is switched off by dev.insecure_skip_2fa"`
		TOTPEnabled     bool       `json:"totp_enabled,omitempty" doc:"Two-factor authentication is on: sudo needs a code or a passkey, not the password"`
		PasskeyRequired bool       `json:"passkey_required,omitempty" doc:"A passkey is registered and passkeys work: the password alone neither signs in nor confirms sudo"`
		SudoTimeout     int64      `json:"sudo_timeout,omitempty" doc:"Seconds a sudo confirmation lasts"`
		Instance        string     `json:"instance,omitempty" doc:"Random id of the running panel process: it changes on every start"`
	}
}

var instance = rand.Text()

type setupIn struct {
	Body struct {
		Token    string `json:"token" minLength:"1" maxLength:"128"`
		Username string `json:"username" minLength:"3" maxLength:"64"`
		Password string `json:"password" minLength:"12" maxLength:"256"`
	}
}

type loginIn struct {
	Device string `cookie:"__Host-ingrest-device"`
	Body   struct {
		Username string `json:"username" minLength:"1" maxLength:"64"`
		Password string `json:"password" minLength:"1" maxLength:"1024"`
	}
}

type stepOut struct {
	Body struct {
		Challenge string `json:"challenge"`
		Next      string `json:"next" enum:"totp,passkey,none" doc:"none: no second factor is needed (two-factor authentication off, no passkey, a trusted device or dev.insecure_skip_2fa), finish with loginTOTP and any code. passkey: a passkey is registered and TOTP is off, sign in with beginPasskeyLogin; the challenge is empty"`
	}
}

type codeIn struct {
	Body struct {
		Challenge string `json:"challenge" minLength:"1" maxLength:"128"`
		Code      string `json:"code" minLength:"1" maxLength:"32"`
	}
}

type totpIn struct {
	Body struct {
		Challenge string `json:"challenge" minLength:"1" maxLength:"128"`
		Code      string `json:"code" minLength:"1" maxLength:"32"`
		Remember  bool   `json:"remember,omitempty" doc:"Trust this browser for 30 days: the next sign-ins skip the second factor"`
	}
}

type sessionOut struct {
	SetCookie []http.Cookie `header:"Set-Cookie"`
	Body      struct {
		CSRFToken string `json:"csrf_token" doc:"Secret of the session: send it as X-CSRF-Token with every request, the cookie alone is refused. It is shown only here"`
	}
}

type passkeyBeginOut struct {
	Body struct {
		Challenge string `json:"challenge"`
		Options   any    `json:"options"`
	}
}

type passkeyFinishIn struct {
	Body struct {
		Challenge  string         `json:"challenge" minLength:"1" maxLength:"128"`
		Credential map[string]any `json:"credential"`
	}
}

type logoutOut struct {
	SetCookie http.Cookie `header:"Set-Cookie"`
}

type empty struct{}

func reqInfo(ctx context.Context) (string, string) {
	return httpx.ClientIP(ctx).String(), httpx.UserAgent(ctx)
}

func registerAuth(r *api.Registry, d Deps) {
	tag := "Auth"
	api.Register(r, api.Op{
		ID: "getAuthStatus", Method: http.MethodGet, Path: "/auth/status", Tag: tag, Public: true, ReadOnly: true,
		Summary: "Authentication status and bootstrap info",
	},
		func(ctx context.Context, _ *empty) (*statusOut, error) {
			out := &statusOut{}
			out.Body.Instance = instance
			needs, err := d.Auth.NeedsSetup(ctx)
			if err != nil {
				return nil, err
			}
			out.Body.SetupRequired = needs
			out.Body.PasskeyDomain = d.Auth.PasskeyDomain(ctx)
			out.Body.PasskeysEnabled = out.Body.PasskeyDomain != ""
			out.Body.PasskeyOrigins = d.Auth.PasskeyOrigins(ctx)
			if p := auth.PrincipalFrom(ctx); p != nil && p.IsSession() {
				out.Body.Authenticated = true
				out.Body.Insecure2FA = d.Auth.Insecure2FA()
				if out.Body.TOTPEnabled, err = d.Auth.TOTPEnabled(ctx); err != nil {
					return nil, err
				}
				if out.Body.PasskeyRequired, err = d.Auth.PasskeyRequired(ctx); err != nil {
					return nil, err
				}
				out.Body.SudoTimeout = int64(d.Auth.Timeouts(ctx).Sudo.Seconds())
				if !p.SudoUntil.IsZero() {
					t := p.SudoUntil
					out.Body.SudoUntil = &t
				}
			}
			return out, nil
		})

	api.Register(r, api.Op{
		ID: "setup", Method: http.MethodPost, Path: "/auth/setup", Tag: tag, Public: true,
		Summary: "Create the administrator with a one-time setup token",
	},
		func(ctx context.Context, in *setupIn) (*stepOut, error) {
			ip, _ := reqInfo(ctx)
			step, err := d.Auth.Setup(ctx, ip, in.Body.Token, in.Body.Username, in.Body.Password)
			if err != nil {
				return nil, err
			}
			return toStep(step), nil
		})

	api.Register(r, api.Op{
		ID: "login", Method: http.MethodPost, Path: "/auth/login", Tag: tag, Public: true,
		Summary: "Verify username and password, returns the second factor step",
	},
		func(ctx context.Context, in *loginIn) (*stepOut, error) {
			ip, _ := reqInfo(ctx)
			audit.SetTarget(ctx, in.Body.Username)
			step, err := d.Auth.Password(ctx, ip, in.Body.Username, in.Body.Password, in.Device)
			if err != nil {
				return nil, err
			}
			return toStep(step), nil
		})

	api.Register(r, api.Op{
		ID: "loginTOTP", Method: http.MethodPost, Path: "/auth/login/totp", Tag: tag, Public: true,
		Summary: "Complete login with a TOTP code",
	},
		func(ctx context.Context, in *totpIn) (*sessionOut, error) {
			ip, ua := reqInfo(ctx)
			res, err := d.Auth.TOTP(ctx, ip, ua, in.Body.Challenge, in.Body.Code, in.Body.Remember)
			if err != nil {
				return nil, err
			}
			if res.TrustedDevice != "" {
				audit.Detail(ctx, "method", "trusted_device")
				audit.Detail(ctx, "device", res.TrustedDevice)
			}
			return d.sessionOut(ctx, res), nil
		})

	api.Register(r, api.Op{
		ID: "loginRecovery", Method: http.MethodPost, Path: "/auth/login/recovery", Tag: tag, Public: true,
		Summary: "Complete login with a recovery code",
	},
		func(ctx context.Context, in *codeIn) (*sessionOut, error) {
			ip, ua := reqInfo(ctx)
			res, err := d.Auth.Recovery(ctx, ip, ua, in.Body.Challenge, in.Body.Code)
			if err != nil {
				return nil, err
			}
			audit.Detail(ctx, "method", "recovery_code")
			return d.sessionOut(ctx, res), nil
		})

	api.Register(r, api.Op{
		ID: "beginPasskeyLogin", Method: http.MethodPost, Path: "/auth/passkey/begin", Tag: tag, Public: true, NoAudit: true,
		Summary: "Start passkey sign-in",
	},
		func(ctx context.Context, _ *empty) (*passkeyBeginOut, error) {
			ip, _ := reqInfo(ctx)
			opts, id, err := d.Auth.BeginPasskeyLogin(ctx, ip)
			if err != nil {
				return nil, err
			}
			out := &passkeyBeginOut{}
			out.Body.Challenge, out.Body.Options = id, opts
			return out, nil
		})

	api.Register(r, api.Op{
		ID: "finishPasskeyLogin", Method: http.MethodPost, Path: "/auth/passkey/finish", Tag: tag, Public: true,
		Summary: "Finish passkey sign-in",
	},
		func(ctx context.Context, in *passkeyFinishIn) (*sessionOut, error) {
			ip, ua := reqInfo(ctx)
			raw, err := json.Marshal(in.Body.Credential)
			if err != nil {
				return nil, api.BadRequest("invalid_credential", "invalid credential")
			}
			res, err := d.Auth.FinishPasskeyLogin(ctx, ip, ua, in.Body.Challenge, raw)
			if err != nil {
				return nil, err
			}
			audit.Detail(ctx, "method", "passkey")
			return d.sessionOut(ctx, res), nil
		})

	api.Register(r, api.Op{
		ID: "logout", Method: http.MethodPost, Path: "/auth/logout", Tag: tag, SessionOnly: true,
		Summary: "End the current session",
	},
		func(ctx context.Context, _ *empty) (*logoutOut, error) {
			p := auth.PrincipalFrom(ctx)
			if err := d.Auth.Logout(ctx, p.SessionID); err != nil {
				return nil, err
			}
			return &logoutOut{SetCookie: cookie(d.SessionCookie, "", -1)}, nil
		})
}

func toStep(s *auth.LoginStep) *stepOut {
	out := &stepOut{}
	out.Body.Challenge, out.Body.Next = s.Challenge, s.Next
	return out
}

func (d Deps) sessionOut(ctx context.Context, res *auth.LoginResult) *sessionOut {
	out := &sessionOut{SetCookie: []http.Cookie{cookie(d.SessionCookie, res.Session.Token, int(d.Auth.Timeouts(ctx).Absolute.Seconds()))}}
	if res.DeviceToken != "" {
		out.SetCookie = append(out.SetCookie, cookie(auth.DeviceCookie, res.DeviceToken, int(auth.TrustedDeviceTTL.Seconds())))
		audit.Detail(ctx, "remember_device", true)
	}
	out.Body.CSRFToken = res.Session.Session.CsrfToken
	audit.SetActor(ctx, string(auth.SourceUI), auth.AdminActor)
	audit.Detail(ctx, "session", res.Session.Session.ID)
	if res.Session.NewIP {
		audit.Detail(ctx, "new_ip", true)
	}
	if d.OnLogin != nil {
		d.OnLogin(res.Session.Session.IP, res.Session.Session.UserAgent, res.Session.NewIP)
	}
	return out
}

func cookie(name, value string, maxAge int) http.Cookie {
	return http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	}
}

func Register(r *api.Registry, d Deps) {
	registerAuth(r, d)
	registerAccount(r, d)
	registerTokens(r, d)
	registerAudit(r, d)
	registerJobs(r, d)
}
