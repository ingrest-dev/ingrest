package aievents

import (
	"context"
	"errors"
	"net/http"

	"github.com/ingrest-dev/ingrest/internal/alerts"
	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

const tag = "Alerts"

type aiOut struct {
	Body *AlertAI
}

type aiIn struct {
	Body AlertAISettings
}

type incidentIn struct {
	ID string `path:"id" format:"uuid"`
}

type incidentOut struct {
	Body *alerts.AlertIncident
}

func apiErr(err error) error {
	var fe *fielderr.Error
	switch {
	case errors.As(err, &fe):
		return api.Invalid("invalid", "body."+fe.Field, fe.Msg, fe.Error())
	case errors.Is(err, ErrNotFound):
		return api.NotFound()
	case errors.Is(err, ErrOff):
		return api.Conflict("ai_off", err.Error())
	case errors.Is(err, ErrKind):
		return api.Conflict("unsupported_kind", err.Error())
	case errors.Is(err, ErrLimit):
		return api.NewError(http.StatusTooManyRequests, "ai_limit", err.Error())
	}
	return err
}

func Register(r *api.Registry, svc *Service) {
	api.Register(r, api.Op{
		ID: "getAlertAI", Method: http.MethodGet, Path: "/alerts/ai", Tag: tag, Scope: "alerts:read", ReadOnly: true,
		Summary: "AI on alerts",
		Description: "Which new incidents get an explanation from the AI task " + TaskExplain + ". The model receives the incident, host and site metrics of the last 15 minutes, " +
			"the masked tail of the related container log, recent releases, panel changes (operation, target, actor) and out-of-band changes. Delivery never waits more than 15 seconds for it.",
	}, func(ctx context.Context, _ *struct{}) (*aiOut, error) {
		v, err := svc.Settings(ctx)
		if err != nil {
			return nil, err
		}
		return &aiOut{Body: &v}, nil
	})

	api.Register(r, api.Op{
		ID: "updateAlertAI", Method: http.MethodPut, Path: "/alerts/ai", Tag: tag, Scope: "alerts:write", Sudo: true, Idempotent: true,
		Summary: "Turn AI on alerts on or off", Description: "Turning a feature on needs an AI connection with a key (createAIConnection) assigned to its task (updateAITask).",
	}, func(ctx context.Context, in *aiIn) (*aiOut, error) {
		v, err := svc.SaveSettings(ctx, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "explain", v.Settings.Explain)
		return &aiOut{Body: &v}, nil
	})

	api.Register(r, api.Op{
		ID: "explainAlertIncident", Method: http.MethodPost, Path: "/alerts/incidents/{id}/explain", Tag: tag, Scope: "alerts:write", External: true,
		Summary: "Explain an incident now", Description: "Asks the AI task " + TaskExplain + " about this incident and stores the answer on it. Needs AI explanations to be on and an alert kind listed in explain_allowed. Shares the limit of 3 parallel and 60 hourly AI requests with new incidents (429 ai_limit). " +
			"A failed answer keeps the previous explanation. Metrics are those of the last 15 minutes, not of the incident start.",
	}, func(ctx context.Context, in *incidentIn) (*incidentOut, error) {
		inc, err := svc.ExplainNow(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, in.ID)
		return &incidentOut{Body: &inc}, nil
	})
}
