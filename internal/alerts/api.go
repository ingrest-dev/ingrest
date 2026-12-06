package alerts

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

const tag = "Alerts"

type alertIDIn struct {
	ID string `path:"id" format:"uuid"`
}

type alertsOut struct {
	Body struct {
		Firing   []AlertIncident `json:"firing"`
		Resolved []AlertIncident `json:"resolved" doc:"The last 50 resolved incidents"`
		Rules    []AlertRule     `json:"rules"`
		Channels []AlertChannel  `json:"channels"`
		Settings AlertSettings   `json:"settings"`
		Timezone string          `json:"timezone"`
	}
}

type alertServicesOut struct {
	Body struct {
		Services []ChannelService `json:"services"`
	}
}

type alertRuleIn struct {
	Body AlertRuleInput
}

type alertRuleUpdateIn struct {
	ID   string `path:"id" format:"uuid"`
	Body AlertRuleInput
}

type alertRuleOut struct {
	Body AlertRule
}

type alertEnabledIn struct {
	ID   string `path:"id" format:"uuid"`
	Body struct {
		Enabled bool `json:"enabled"`
	}
}

type alertPreviewOut struct {
	Body struct {
		Expression string `json:"expression"`
		Fired      *int   `json:"fired,omitempty" doc:"Times a metric rule would have fired over the stored minute history"`
		Hours      int    `json:"hours,omitempty" doc:"Hours of history the backtest covered"`
	}
}

type alertChannelIn struct {
	Body AlertChannelInput
}

type alertChannelUpdateIn struct {
	ID   string `path:"id" format:"uuid"`
	Body AlertChannelInput
}

type alertChannelOut struct {
	Body AlertChannel
}

type alertChannelTestIn struct {
	Body struct {
		ID      string            `json:"id,omitempty" doc:"Stored channel whose secrets fill the omitted ones"`
		Channel AlertChannelInput `json:"channel"`
	}
}

type alertTestOut struct {
	Body struct {
		OK    bool   `json:"ok"`
		Error string `json:"error,omitempty"`
	}
}

type alertMuteIn struct {
	ID   string `path:"id" format:"uuid"`
	Body struct {
		Minutes int `json:"minutes" minimum:"0" maximum:"10080" doc:"0 unmutes"`
	}
}

type alertIncidentOut struct {
	Body struct {
		ID string `json:"id"`
	}
}

type alertSettingsIn struct {
	Body AlertSettings
}

type alertSettingsOut struct {
	Body AlertSettings
}

func apiErr(err error) error {
	var fe *fielderr.Error
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrNotFound):
		return api.NotFound()
	case errors.Is(err, ErrResolved):
		return api.Conflict("resolved", err.Error())
	case errors.As(err, &fe):
		return api.Invalid("invalid", "body."+fe.Field, fe.Msg, fe.Error())
	}
	return err
}

func testOut(err error) (*alertTestOut, error) {
	var fe *fielderr.Error
	if errors.As(err, &fe) || errors.Is(err, ErrNotFound) {
		return nil, apiErr(err)
	}
	out := &alertTestOut{}
	out.Body.OK = err == nil
	if err != nil {
		out.Body.Error = err.Error()
	}
	return out, nil
}

func (s *Service) Overview(ctx context.Context) (*alertsOut, error) {
	out := &alertsOut{}
	var err error
	if out.Body.Firing, out.Body.Resolved, err = s.Incidents(ctx, 50); err != nil {
		return nil, err
	}
	if out.Body.Rules, err = s.Rules(ctx); err != nil {
		return nil, err
	}
	if out.Body.Channels, err = s.ChannelList(ctx); err != nil {
		return nil, err
	}
	if out.Body.Settings, err = s.Settings(ctx); err != nil {
		return nil, err
	}
	out.Body.Timezone = s.location().String()
	return out, nil
}

type alertRulesChannelsIn struct {
	Body AlertRulesChannelsInput
}

type alertRulesOut struct {
	Body struct {
		Rules []AlertRule `json:"rules"`
	}
}

type notificationsOut struct {
	Body *AlertNotifications
}

type notificationsReadIn struct {
	Body struct {
		IDs []string `json:"ids,omitempty" maxItems:"200" doc:"Incident ids to mark as read"`
		All bool     `json:"all,omitempty" doc:"Mark every listed notification as read"`
	}
}

func Register(r *api.Registry, svc *Service) {
	api.Register(r, api.Op{
		ID: "listNotifications", Method: http.MethodGet, Path: "/notifications", Tag: tag, SessionOnly: true, ReadOnly: true,
		Summary: "Incidents of the last 7 days with the read state of the signed-in user",
	}, func(ctx context.Context, _ *struct{}) (*notificationsOut, error) {
		n, err := svc.Notifications(ctx, auth.PrincipalFrom(ctx).Actor)
		if err != nil {
			return nil, err
		}
		return &notificationsOut{Body: n}, nil
	})
	api.Register(r, api.Op{
		ID: "readNotifications", Method: http.MethodPost, Path: "/notifications/read", Tag: tag, SessionOnly: true, NoAudit: true, Status: http.StatusNoContent,
		Summary: "Mark notifications as read",
	}, func(ctx context.Context, in *notificationsReadIn) (*struct{}, error) {
		return nil, svc.MarkRead(ctx, auth.PrincipalFrom(ctx).Actor, in.Body.IDs, in.Body.All)
	})
	api.Register(r, api.Op{
		ID: "getAlerts", Method: http.MethodGet, Path: "/alerts", Tag: tag, Scope: "alerts:read", ReadOnly: true,
		Summary:     "Incidents, rules, channels and settings",
		Description: "Rules are evaluated every 30 seconds. Firing incidents repeat their notification while not acknowledged; warning and info notifications wait for the end of quiet hours.",
	}, func(ctx context.Context, _ *struct{}) (*alertsOut, error) {
		return svc.Overview(ctx)
	})

	api.Register(r, api.Op{
		ID: "createAlertRule", Method: http.MethodPost, Path: "/alerts/rules", Tag: tag, Scope: "alerts:write", Status: http.StatusCreated,
		Summary: "Create an alert rule",
	}, func(ctx context.Context, in *alertRuleIn) (*alertRuleOut, error) {
		rule, err := svc.CreateRule(ctx, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, rule.Expression)
		return &alertRuleOut{Body: *rule}, nil
	})

	api.Register(r, api.Op{
		ID: "previewAlertRule", Method: http.MethodPost, Path: "/alerts/rules/preview", Tag: tag, Scope: "alerts:read", ReadOnly: true, NoAudit: true,
		Summary: "Expression of a rule and, for metric rules, how often it would have fired",
	}, func(ctx context.Context, in *alertRuleIn) (*alertPreviewOut, error) {
		body := in.Body
		chans, err := svc.channelIDs(ctx)
		if err != nil {
			return nil, err
		}
		body.Channels = nil
		if err := normalizeRule(&body, chans); err != nil {
			return nil, apiErr(err)
		}
		out := &alertPreviewOut{}
		out.Body.Expression = expression(body.Kind, body.Params)
		if body.Kind == KindMetric && svc.deps.Metrics != nil {
			fired, hours, err := svc.deps.Metrics.Backtest(ctx, body.Params.Metric, body.Params.Op, body.Params.Threshold, time.Duration(body.Params.Window)*time.Second)
			if err == nil && hours > 0 {
				out.Body.Fired, out.Body.Hours = &fired, hours
			}
		}
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "updateAlertRule", Method: http.MethodPut, Path: "/alerts/rules/{id}", Tag: tag, Scope: "alerts:write",
		Summary: "Update an alert rule",
	}, func(ctx context.Context, in *alertRuleUpdateIn) (*alertRuleOut, error) {
		rule, err := svc.UpdateRule(ctx, in.ID, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, rule.Expression)
		return &alertRuleOut{Body: *rule}, nil
	})

	api.Register(r, api.Op{
		ID: "setAlertRulesChannels", Method: http.MethodPost, Path: "/alerts/rules/channels", Tag: tag, Scope: "alerts:write", Idempotent: true,
		Summary:     "Add or remove channels on several rules at once",
		Description: "Adds and removes the given channel ids on every listed rule and optionally sets channels_only; other rule fields stay as they are. All rules change or none.",
	}, func(ctx context.Context, in *alertRulesChannelsIn) (*alertRulesOut, error) {
		rules, err := svc.SetRulesChannels(ctx, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, fmt.Sprintf("%d rules", len(rules)))
		audit.Detail(ctx, "rules", in.Body.IDs)
		out := &alertRulesOut{}
		out.Body.Rules = rules
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "setAlertRuleEnabled", Method: http.MethodPut, Path: "/alerts/rules/{id}/enabled", Tag: tag, Scope: "alerts:write", Idempotent: true,
		Summary: "Enable or disable a rule; disabling resolves its incidents",
	}, func(ctx context.Context, in *alertEnabledIn) (*alertRuleOut, error) {
		rule, err := svc.SetRuleEnabled(ctx, in.ID, in.Body.Enabled)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, rule.Expression)
		return &alertRuleOut{Body: *rule}, nil
	})

	api.Register(r, api.Op{
		ID: "deleteAlertRule", Method: http.MethodDelete, Path: "/alerts/rules/{id}", Tag: tag, Scope: "alerts:write", Destructive: true, Status: http.StatusNoContent,
		Summary: "Delete a rule and its incidents",
	}, func(ctx context.Context, in *alertIDIn) (*struct{}, error) {
		rule, err := svc.DeleteRule(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, rule.Expression)
		return nil, nil
	})

	api.Register(r, api.Op{
		ID: "listAlertChannelServices", Method: http.MethodGet, Path: "/alerts/channels/services", Tag: tag, Scope: "alerts:read", ReadOnly: true,
		Summary:     "List the services a Shoutrrr channel can send to",
		Description: "Fields per service with their keys for createAlertChannel; secret fields are never returned on channels.",
	}, func(context.Context, *struct{}) (*alertServicesOut, error) {
		out := &alertServicesOut{}
		out.Body.Services = ChannelServices()
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "createAlertChannel", Method: http.MethodPost, Path: "/alerts/channels", Tag: tag, Scope: "alerts:write", Sudo: true, Status: http.StatusCreated,
		Summary:     "Add a notification channel",
		Description: "A Shoutrrr service (Telegram, email, ntfy, Slack, Discord, Matrix and others, see listAlertChannelServices) built from fields or a pasted service URL; generic posts JSON with the alert to any http or https address. Secrets are stored sealed and never returned.",
	}, func(ctx context.Context, in *alertChannelIn) (*alertChannelOut, error) {
		ch, err := svc.CreateChannel(ctx, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, ch.Name)
		return &alertChannelOut{Body: *ch}, nil
	})

	api.Register(r, api.Op{
		ID: "testAlertChannel", Method: http.MethodPost, Path: "/alerts/channels/test", Tag: tag, Scope: "alerts:write", Sudo: true, Idempotent: true, External: true, NoMCP: true,
		Summary: "Send a test notification through unsaved channel settings",
	}, func(ctx context.Context, in *alertChannelTestIn) (*alertTestOut, error) {
		body := in.Body.Channel
		return testOut(svc.TestChannel(ctx, in.Body.ID, &body))
	})

	api.Register(r, api.Op{
		ID: "updateAlertChannel", Method: http.MethodPut, Path: "/alerts/channels/{id}", Tag: tag, Scope: "alerts:write", Sudo: true,
		Summary: "Update a channel; omitted secrets keep their stored values",
	}, func(ctx context.Context, in *alertChannelUpdateIn) (*alertChannelOut, error) {
		ch, err := svc.UpdateChannel(ctx, in.ID, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, ch.Name)
		return &alertChannelOut{Body: *ch}, nil
	})

	api.Register(r, api.Op{
		ID: "testStoredAlertChannel", Method: http.MethodPost, Path: "/alerts/channels/{id}/test", Tag: tag, Scope: "alerts:write", External: true,
		Summary: "Send a test notification through a channel",
	}, func(ctx context.Context, in *alertIDIn) (*alertTestOut, error) {
		return testOut(svc.TestChannel(ctx, in.ID, nil))
	})

	api.Register(r, api.Op{
		ID: "deleteAlertChannel", Method: http.MethodDelete, Path: "/alerts/channels/{id}", Tag: tag, Scope: "alerts:write", Sudo: true, Destructive: true, Status: http.StatusNoContent,
		Summary: "Delete a channel and remove it from rules",
	}, func(ctx context.Context, in *alertIDIn) (*struct{}, error) {
		ch, err := svc.DeleteChannel(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, ch.Name)
		return nil, nil
	})

	incidentOp := func(id, path, summary string, fn func(ctx context.Context, in *alertIDIn) (string, error)) {
		api.Register(r, api.Op{ID: id, Method: http.MethodPost, Path: path, Tag: tag, Scope: "alerts:write", Summary: summary},
			func(ctx context.Context, in *alertIDIn) (*alertIncidentOut, error) {
				title, err := fn(ctx, in)
				if err != nil {
					return nil, apiErr(err)
				}
				audit.SetTarget(ctx, title)
				out := &alertIncidentOut{}
				out.Body.ID = in.ID
				return out, nil
			})
	}
	incidentOp("ackAlertIncident", "/alerts/incidents/{id}/ack", "Acknowledge an incident: no repeated notifications", func(ctx context.Context, in *alertIDIn) (string, error) {
		actor := auth.ActorOf(ctx)
		inc, err := svc.Ack(ctx, in.ID, actor)
		return inc.Title, err
	})
	incidentOp("resolveAlertIncident", "/alerts/incidents/{id}/resolve", "Close an incident; it opens again if the condition still holds", func(ctx context.Context, in *alertIDIn) (string, error) {
		inc, err := svc.Resolve(ctx, in.ID)
		return inc.Title, err
	})

	api.Register(r, api.Op{
		ID: "muteAlertIncident", Method: http.MethodPost, Path: "/alerts/incidents/{id}/mute", Tag: tag, Scope: "alerts:write",
		Summary: "Silence the notifications of an incident for a while",
	}, func(ctx context.Context, in *alertMuteIn) (*alertIncidentOut, error) {
		inc, err := svc.Mute(ctx, in.ID, in.Body.Minutes)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, inc.Title)
		audit.Detail(ctx, "minutes", in.Body.Minutes)
		out := &alertIncidentOut{}
		out.Body.ID = in.ID
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "updateAlertSettings", Method: http.MethodPut, Path: "/alerts/settings", Tag: tag, Scope: "alerts:write", Idempotent: true,
		Summary: "Repeat interval, resolve notifications, quiet hours and language",
	}, func(ctx context.Context, in *alertSettingsIn) (*alertSettingsOut, error) {
		st, err := svc.SetSettings(ctx, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		return &alertSettingsOut{Body: st}, nil
	})
}
