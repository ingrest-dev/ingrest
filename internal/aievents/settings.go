package aievents

import (
	"context"
	"errors"
	"slices"

	"github.com/ingrest-dev/ingrest/internal/ai"
	"github.com/ingrest-dev/ingrest/internal/alerts"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/store"
)

const (
	TaskExplain = "alerts.explain"
	settingKey  = "alerts.ai"
)

var (
	ExplainKinds = []string{
		alerts.KindSiteDown, alerts.KindSite5xx, alerts.KindSiteP95, alerts.KindRestarts, alerts.KindUnhealthy, alerts.KindOOM,
		alerts.KindDeploy, alerts.KindUpstream, alerts.KindMetric, alerts.KindDisk, alerts.KindProcess, alerts.KindBackup, alerts.KindCron,
	}
	explainAllowed = []string{
		alerts.KindMetric, alerts.KindDisk, alerts.KindCert, alerts.KindSiteDown, alerts.KindSite5xx, alerts.KindSiteP95, alerts.KindNewCountry,
		alerts.KindRestarts, alerts.KindUnhealthy, alerts.KindOOM, alerts.KindBackup, alerts.KindCron, alerts.KindDeploy, alerts.KindAutoban,
		alerts.KindProcess, alerts.KindMeshPeer, alerts.KindNodeOffline, alerts.KindUpstream, alerts.KindVuln, alerts.KindVulnAction, alerts.KindDrift,
		alerts.KindEgressNew, alerts.KindEgressNoDNS, alerts.KindEgressBlock, alerts.KindDNSNXDomain, alerts.KindDNSEntropy, alerts.KindTimeSync,
		alerts.KindHostUnits,
	}
)

func invalid(field, msg string) error { return &fielderr.Error{Field: field, Msg: msg} }

var (
	ErrNotFound = errors.New("not found")
	ErrOff      = errors.New("AI explanations are off")
	ErrKind     = errors.New("incidents of this alert kind cannot be explained")
	ErrLimit    = errors.New("too many AI requests: wait for the running ones or try again within an hour")
)

type AlertAISettings struct {
	Explain      bool     `json:"explain" doc:"Explain new incidents of explain_kinds through the AI task alerts.explain"`
	ExplainKinds []string `json:"explain_kinds" maxItems:"40" doc:"Alert kinds whose new incidents get an explanation"`
}

type AlertAI struct {
	Settings       AlertAISettings `json:"settings"`
	ExplainTask    ai.AIEffective  `json:"explain_task" readOnly:"true"`
	ExplainAllowed []string        `json:"explain_allowed" readOnly:"true" doc:"Alert kinds that can be explained"`
}

func defaults() AlertAISettings {
	return AlertAISettings{ExplainKinds: slices.Clone(ExplainKinds)}
}

func (s *Service) load(ctx context.Context) (AlertAISettings, error) {
	v := defaults()
	if _, err := store.LoadJSON(ctx, s.d.Store.Q, settingKey, &v); err != nil {
		return defaults(), err
	}
	v.ExplainKinds = slices.DeleteFunc(v.ExplainKinds, func(k string) bool { return !slices.Contains(explainAllowed, k) })
	if v.ExplainKinds == nil {
		v.ExplainKinds = []string{}
	}
	return v, nil
}

func (s *Service) Settings(ctx context.Context) (AlertAI, error) {
	v, err := s.load(ctx)
	if err != nil {
		return AlertAI{}, err
	}
	return AlertAI{
		Settings: v, ExplainTask: s.d.AI.Effective(ctx, TaskExplain), ExplainAllowed: explainAllowed,
	}, nil
}

func kindsOf(field string, in []string, allowed []string) ([]string, error) {
	out := []string{}
	for _, k := range in {
		if !slices.Contains(allowed, k) {
			return nil, invalid(field, "unknown or unsupported alert kind "+k)
		}
		if !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out, nil
}

func (s *Service) SaveSettings(ctx context.Context, in AlertAISettings) (AlertAI, error) {
	var err error
	if in.ExplainKinds, err = kindsOf("explain_kinds", in.ExplainKinds, explainAllowed); err != nil {
		return AlertAI{}, err
	}
	if in.Explain && !s.d.AI.Ready(ctx, TaskExplain) {
		return AlertAI{}, invalid("explain", "configure an AI connection with a key for the task "+TaskExplain+" first")
	}
	if err := store.SaveJSON(ctx, s.d.Store.Q, settingKey, in); err != nil {
		return AlertAI{}, err
	}
	return s.Settings(ctx)
}

func (s *Service) Wants(ctx context.Context, kind string) alerts.AIPlan {
	v, err := s.load(ctx)
	if err != nil {
		return alerts.AIPlan{}
	}
	return alerts.AIPlan{
		Explain: v.Explain && slices.Contains(v.ExplainKinds, kind) && s.d.AI.Ready(ctx, TaskExplain),
	}
}
