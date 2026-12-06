package alerts

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	aiWaitDefault = 15 * time.Second
	aiTimeout     = 2 * time.Minute
	aiInFlight    = 3
	aiPerHour     = 60
	aiReuse       = 6 * time.Hour
	ErrAILimit    = "limit"
)

type AIPlan struct {
	Explain bool
}

type IncidentFacts struct {
	ID        string
	RuleID    string
	Kind      string
	Key       string
	Severity  string
	Title     string
	Detail    string
	Link      string
	StartedAt time.Time
	Lang      string
	Plan      AIPlan
	Prev      *IncidentAI
}

type AlertExplain struct {
	Summary string   `json:"summary"`
	Cause   string   `json:"cause,omitempty"`
	Checks  []string `json:"checks,omitempty"`
}

type IncidentAI struct {
	Model   string        `json:"model,omitempty"`
	At      time.Time     `json:"at"`
	Explain *AlertExplain `json:"explain,omitempty"`
	Error   string        `json:"error,omitempty" doc:"Why there is no answer; limit means the hourly or parallel cap was reached"`
}

func parseAI(raw string) *IncidentAI {
	if raw == "" {
		return nil
	}
	var v IncidentAI
	if json.Unmarshal([]byte(raw), &v) != nil {
		return nil
	}
	return &v
}

func (s *Service) aiPlan(ctx context.Context, kind string) AIPlan {
	if s.deps.AIWants == nil || s.deps.Assess == nil {
		return AIPlan{}
	}
	return s.deps.AIWants(ctx, kind)
}

func (s *Service) facts(r AlertRule, inc db.AlertIncident, lang string, plan AIPlan) IncidentFacts {
	return IncidentFacts{ID: inc.ID, RuleID: r.ID, Kind: r.Kind, Key: inc.Key, Severity: inc.Severity, Title: inc.Title, Detail: inc.Detail, Link: inc.Link, StartedAt: inc.StartedAt, Lang: lang, Plan: plan, Prev: parseAI(inc.Ai)}
}

func (s *Service) storeAI(ctx context.Context, id string, v *IncidentAI) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	if err := s.deps.Store.Q.SetIncidentAI(ctx, db.SetIncidentAIParams{Ai: string(raw), ID: id}); err != nil {
		slog.Warn("store incident AI", "err", err)
		return ""
	}
	return string(raw)
}

func (s *Service) reuse(ctx context.Context, r AlertRule, inc db.AlertIncident, plan AIPlan) string {
	raw, err := s.deps.Store.Q.LatestIncidentAI(ctx, db.LatestIncidentAIParams{RuleID: r.ID, Key: inc.Key, ID: inc.ID, StartedAt: inc.StartedAt.Add(-aiReuse)})
	if err != nil {
		return ""
	}
	if v := parseAI(raw); v == nil || v.Error != "" || plan.Explain && v.Explain == nil {
		return ""
	}
	if err := s.deps.Store.Q.SetIncidentAI(ctx, db.SetIncidentAIParams{Ai: raw, ID: inc.ID}); err != nil {
		return ""
	}
	return raw
}

func (s *Service) Reserve() (func(), bool) {
	if !s.take(s.now()) {
		return nil, false
	}
	return s.release, true
}

func (s *Service) take(now time.Time) bool {
	s.aiMu.Lock()
	defer s.aiMu.Unlock()
	keep := s.aiCalls[:0]
	for _, t := range s.aiCalls {
		if now.Sub(t) < time.Hour {
			keep = append(keep, t)
		}
	}
	s.aiCalls = keep
	if s.aiBusy >= aiInFlight || len(s.aiCalls) >= aiPerHour {
		return false
	}
	s.aiBusy++
	s.aiCalls = append(s.aiCalls, now)
	return true
}

func (s *Service) release() {
	s.aiMu.Lock()
	s.aiBusy--
	s.aiMu.Unlock()
}

func (s *Service) consider(ctx context.Context, r AlertRule, inc *db.AlertIncident, ec evalCtx, event bool) bool {
	plan := s.aiPlan(ctx, r.Kind)
	if !plan.Explain {
		return false
	}
	if raw := s.reuse(ctx, r, *inc, plan); raw != "" {
		inc.Ai = raw
		return false
	}
	if !s.take(ec.now) {
		inc.Ai = s.storeAI(ctx, inc.ID, &IncidentAI{At: ec.now, Error: ErrAILimit})
		return false
	}
	hold := plan.Explain && !event && len(targets(r, inc.Severity, ec.channels)) > 0
	if hold {
		s.thinking[inc.ID] = true
	}
	base := s.aiCtx
	if base == nil {
		base = context.WithoutCancel(ctx)
	}
	go s.think(base, r, *inc, s.facts(r, *inc, ec.lang, plan), hold)
	return hold
}

func (s *Service) think(base context.Context, r AlertRule, inc db.AlertIncident, f IncidentFacts, hold bool) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer s.release()
		ctx, cancel := context.WithTimeout(base, aiTimeout)
		v := s.deps.Assess(ctx, f)
		cancel()
		if base.Err() != nil {
			return
		}
		if v == nil {
			v = &IncidentAI{Error: "no answer"}
		}
		if v.At.IsZero() {
			v.At = s.now()
		}
		s.storeAI(base, inc.ID, v)
		s.changed("alertIncidentAI", inc.ID)
	}()
	if !hold {
		return
	}
	t := time.NewTimer(s.aiWait)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
	case <-base.Done():
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.thinking, inc.ID)
	cur, err := s.deps.Store.Q.GetAlertIncident(base, inc.ID)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			slog.Warn("read held incident", "err", err)
		}
		return
	}
	if cur.Status != StatusFiring || cur.NotifiedAt.Valid || cur.AckedAt.Valid || cur.Digest == 1 {
		return
	}
	rule, err := s.Rule(base, r.ID)
	if err != nil || !rule.Enabled {
		return
	}
	settings, _ := s.Settings(base)
	ec := s.newEvalCtx(base, settings)
	if s.notify(base, *rule, cur, "firing", ec) {
		s.changed("evaluateAlerts", "")
	}
}

func withAI(lang, detail, raw string) (string, string) {
	v := parseAI(raw)
	if v == nil || v.Explain == nil || v.Explain.Summary == "" {
		return detail, ""
	}
	var b strings.Builder
	b.WriteString(v.Explain.Summary)
	if v.Explain.Cause != "" {
		b.WriteString(" " + v.Explain.Cause)
	}
	if len(v.Explain.Checks) > 0 {
		b.WriteString("\n" + tr(lang, "ai.checks") + " " + strings.Join(v.Explain.Checks, "; "))
	}
	text := b.String()
	if detail == "" {
		return tr(lang, "ai.prefix") + " " + text, text
	}
	return detail + "\n\n" + tr(lang, "ai.prefix") + " " + text, text
}

func (s *Service) Facts(ctx context.Context, id string) (IncidentFacts, error) {
	inc, err := s.incident(ctx, id)
	if err != nil {
		return IncidentFacts{}, err
	}
	r, err := s.Rule(ctx, inc.RuleID)
	if err != nil {
		return IncidentFacts{}, err
	}
	settings, _ := s.Settings(ctx)
	return s.facts(*r, inc, settings.Language, AIPlan{}), nil
}

func (s *Service) SetAI(ctx context.Context, id string, v *IncidentAI) (AlertIncident, error) {
	if v.At.IsZero() {
		v.At = s.now()
	}
	if s.storeAI(ctx, id, v) == "" {
		return AlertIncident{}, errors.New("the AI answer could not be stored")
	}
	inc, err := s.incident(ctx, id)
	if err != nil {
		return AlertIncident{}, err
	}
	r, err := s.Rule(ctx, inc.RuleID)
	if err != nil {
		return AlertIncident{}, err
	}
	s.changed("alertIncidentAI", id)
	return incidentView(inc, map[string]string{r.ID: r.Kind}), nil
}

func (s *Service) MissingChannels(ctx context.Context, ids []string) ([]string, error) {
	have, err := s.channelIDs(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, id := range ids {
		if !have[id] {
			out = append(out, id)
		}
	}
	return out, nil
}

func (s *Service) Language(ctx context.Context) string {
	settings, _ := s.Settings(ctx)
	return settings.Language
}

func (s *Service) SendReport(ctx context.Context, channels []string, title, text, link string) (int, error) {
	settings, _ := s.Settings(ctx)
	msg := Message{Event: "report", Severity: SeverityInfo, Title: title, Text: text, Link: settings.link(link), Host: s.deps.Hostname(), At: s.now()}
	var errs []error
	sent := 0
	for _, id := range channels {
		row, err := s.channelRow(ctx, id)
		if err != nil {
			errs = append(errs, fmt.Errorf("channel %s: %w", id, err))
			continue
		}
		if row.Enabled != 1 {
			errs = append(errs, fmt.Errorf("channel %s is off", row.Name))
			continue
		}
		err = s.deliver(ctx, row, msg)
		s.recordSend(ctx, id, err)
		if err != nil {
			errs = append(errs, fmt.Errorf("channel %s: %w", row.Name, err))
			continue
		}
		sent++
	}
	if sent == 0 {
		return 0, errors.Join(append([]error{errors.New("the report reached no channel")}, errs...)...)
	}
	if len(errs) > 0 {
		slog.Warn("send AI report", "err", errors.Join(errs...))
	}
	return sent, nil
}
