package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ingrest-dev/ingrest/internal/auth"
)

type Error struct {
	huma.ErrorModel
	Code string `json:"code,omitempty" doc:"Stable machine-readable error code"`
}

func (e *Error) Error() string { return e.Detail }

func NewError(status int, code, msg string) *Error {
	return &Error{
		ErrorModel: huma.ErrorModel{Status: status, Title: http.StatusText(status), Detail: msg},
		Code:       code,
	}
}

func init() {
	huma.DefaultArrayNullable = false
	huma.NewError = func(status int, msg string, errs ...error) huma.StatusError {
		e := NewError(status, "", msg)
		for _, err := range errs {
			if err == nil {
				continue
			}
			var d *huma.ErrorDetail
			if errors.As(err, &d) {
				e.Errors = append(e.Errors, &huma.ErrorDetail{Message: d.Message, Location: d.Location})
				continue
			}
			e.Errors = append(e.Errors, &huma.ErrorDetail{Message: err.Error()})
		}
		if status >= 500 {
			e.Detail = http.StatusText(status)
			e.Errors = nil
		}
		return e
	}
}

func WriteProblem(w http.ResponseWriter, err error) {
	var se huma.StatusError
	if !errors.As(err, &se) {
		se = NewError(http.StatusInternalServerError, "internal", "internal error")
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(se.GetStatus())
	_ = json.NewEncoder(w).Encode(se)
}

func Unauthorized() error {
	return NewError(http.StatusUnauthorized, "unauthorized", "authentication required: send an API token, or the session cookie together with X-CSRF-Token")
}

func Forbidden(code, msg string) error { return NewError(http.StatusForbidden, code, msg) }

func NotFound() error { return NewError(http.StatusNotFound, "not_found", "not found") }

func BadRequest(code, msg string) error { return NewError(http.StatusBadRequest, code, msg) }

func Invalid(code, location, msg, detail string) *Error {
	e := NewError(http.StatusUnprocessableEntity, code, detail)
	e.Errors = []*huma.ErrorDetail{{Location: location, Message: msg}}
	return e
}

func Conflict(code, msg string) error { return NewError(http.StatusConflict, code, msg) }

func ConflictAt(code, location, msg string) *Error {
	e := NewError(http.StatusConflict, code, msg)
	e.Errors = []*huma.ErrorDetail{{Location: location, Message: msg}}
	return e
}

func AuthError(err error) error {
	var locked *auth.LockedError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &locked):
		secs := int(locked.RetryAfter.Seconds()) + 1
		return huma.ErrorWithHeaders(NewError(http.StatusTooManyRequests, "locked", locked.Error()),
			http.Header{"Retry-After": {strconv.Itoa(secs)}})
	case errors.Is(err, auth.ErrInvalidCredentials):
		return NewError(http.StatusUnauthorized, "invalid_credentials", err.Error())
	case errors.Is(err, auth.ErrInvalidCode):
		return NewError(http.StatusUnauthorized, "invalid_code", err.Error())
	case errors.Is(err, auth.ErrInvalidChallenge):
		return NewError(http.StatusUnauthorized, "invalid_challenge", err.Error())
	case errors.Is(err, auth.ErrInvalidSetupToken):
		return NewError(http.StatusUnauthorized, "invalid_setup_token", err.Error())
	case errors.Is(err, auth.ErrAlreadySetUp):
		return Conflict("already_set_up", err.Error())
	case errors.Is(err, auth.ErrPasskeyOrigin):
		return Conflict("passkey_wrong_origin", err.Error())
	case errors.Is(err, auth.ErrPasskeysDisabled):
		return Conflict("passkeys_disabled", err.Error())
	case errors.Is(err, auth.ErrTOTPEnabled):
		return Conflict("totp_enabled", err.Error())
	case errors.Is(err, auth.ErrPasskeyRequired):
		return Conflict("passkey_required", err.Error())
	case errors.Is(err, auth.ErrTOTPOff):
		return Conflict("totp_off", err.Error())
	case errors.Is(err, auth.ErrNotFound):
		return NotFound()
	case errors.Is(err, auth.ErrWeakPassword):
		return BadRequest("weak_password", err.Error())
	case errors.Is(err, auth.ErrInvalidUsername):
		return BadRequest("invalid_username", err.Error())
	case errors.Is(err, auth.ErrInvalidName):
		return BadRequest("invalid_name", err.Error())
	}
	return err
}

type AcceptedBody struct {
	JobID  string `json:"job_id" doc:"Follow it with GET /jobs/{id}/wait (MCP tool jobs_wait)"`
	Status string `json:"status"`
}

type Accepted struct {
	Body AcceptedBody
}

func NewAccepted(jobID, status string) *Accepted {
	return &Accepted{Body: AcceptedBody{JobID: jobID, Status: status}}
}
