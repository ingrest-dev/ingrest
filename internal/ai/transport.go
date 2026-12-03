package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	ChatTimeout   = 90 * time.Second
	DecideTimeout = 30 * time.Second

	anthropicVersion  = "2023-06-01"
	anthropicFallback = "server-side-fallback-2026-07-01"
)

type Question struct {
	Type         string   `json:"type"`
	Instructions string   `json:"instructions"`
	Criteria     []string `json:"criteria,omitempty"`
}

type Answer struct {
	Type          string             `json:"type"`
	Noul          *float64           `json:"noul"`
	Probabilities map[string]float64 `json:"probabilities"`
}

func (s *Service) Chat(ctx context.Context, cfg Config, system, user string, schema map[string]any) (string, string, error) {
	if cfg.Protocol == ProtocolAnthropic {
		model := cfg.Model
		if model == "" {
			model = DefaultClaude
		}
		text, err := s.anthropic(ctx, cfg.BaseURL, model, cfg.Key, system, user, schema)
		return text, model, err
	}
	text, err := s.openAI(ctx, cfg.BaseURL, cfg.Model, cfg.Key, system, user, schema)
	return text, cfg.Model, err
}

func (s *Service) anthropic(ctx context.Context, base, model, key, system, user string, schema map[string]any) (string, error) {
	headers := map[string]string{"X-Api-Key": key, "Anthropic-Version": anthropicVersion}
	body := map[string]any{
		"model":      model,
		"max_tokens": 16000,
		"system":     []map[string]string{{"type": "text", "text": system}},
		"messages": []map[string]any{{
			"role":    "user",
			"content": []map[string]string{{"type": "text", "text": user}},
		}},
		"output_config": map[string]any{
			"effort": "medium",
			"format": map[string]any{"type": "json_schema", "schema": schema},
		},
	}
	if base == "" {
		base = anthropicBase
		headers["Anthropic-Beta"] = anthropicFallback
		body["fallbacks"] = "default"
	}
	url := strings.TrimRight(base, "/") + "/v1/messages?beta=true"
	data, status, err := s.post(ctx, url, headers, body)
	if err == nil && retryable(status) || err != nil && ctx.Err() == nil {
		data, status, err = s.post(ctx, url, headers, body)
	}
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("anthropic API: HTTP %d", status)
	}
	var msg struct {
		StopReason string `json:"stop_reason"`
		Content    []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(data, &msg); err != nil {
		return "", fmt.Errorf("unexpected response: %w", err)
	}
	switch msg.StopReason {
	case "refusal":
		return "", errors.New("the model declined to answer")
	case "max_tokens":
		return "", errors.New("the answer was cut off")
	}
	var text strings.Builder
	for _, b := range msg.Content {
		if b.Type == "text" {
			text.WriteString(b.Text)
		}
	}
	return text.String(), nil
}

func retryable(status int) bool {
	return status == http.StatusTooManyRequests || status >= http.StatusInternalServerError
}

func (s *Service) openAI(ctx context.Context, base, model, key, system, user string, schema map[string]any) (string, error) {
	if base == "" {
		base = openRouter
	}
	body := map[string]any{
		"model": model,
		"messages": []map[string]string{
			{"role": "system", "content": system},
			{"role": "user", "content": user},
		},
		"response_format": map[string]any{
			"type":        "json_schema",
			"json_schema": map[string]any{"name": "verdict", "strict": true, "schema": schema},
		},
	}
	data, status, err := s.post(ctx, base+"/chat/completions", bearer(key), body)
	if err != nil {
		return "", err
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
				Refusal string `json:"refusal"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(data, &out); err != nil && status == http.StatusOK {
		return "", fmt.Errorf("unexpected response: %w", err)
	}
	if status != http.StatusOK || out.Error != nil {
		msg := ""
		if out.Error != nil {
			msg = ": " + textx.Clip(out.Error.Message, 200)
		}
		return "", fmt.Errorf("HTTP %d%s", status, msg)
	}
	if len(out.Choices) == 0 {
		return "", errors.New("empty answer")
	}
	ch := out.Choices[0]
	if ch.Message.Refusal != "" {
		return "", errors.New("the model declined to answer")
	}
	if ch.FinishReason == "length" {
		return "", errors.New("the answer was cut off")
	}
	return ch.Message.Content, nil
}

func decisionEndpoint(base, model string) (string, string) {
	if base == "" {
		base = decisionsURL
	}
	if model == "" {
		model = DefaultDecisions
	}
	return base, model
}

func (s *Service) Decide(ctx context.Context, cfg Config, state map[string]any, questions map[string]Question) (string, map[string]Answer, error) {
	url, model := decisionEndpoint(cfg.BaseURL, cfg.Model)
	data, status, err := s.post(ctx, url, bearer(cfg.Key), map[string]any{"model": model, "state": state, "questions": questions})
	if err != nil {
		return model, nil, err
	}
	var out struct {
		Model   string            `json:"model"`
		Answers map[string]Answer `json:"answers"`
		Message string            `json:"message"`
		Detail  string            `json:"detail"`
		Error   json.RawMessage   `json:"error"`
	}
	jerr := json.Unmarshal(data, &out)
	if status == http.StatusNotFound && cfg.BaseURL != "" {
		return model, nil, fmt.Errorf("HTTP 404%s: check the endpoint URL, it includes the route (/decisions on OpenRouter, /systemone on TypeSafe)", decisionError(out.Error, out.Message, out.Detail))
	}
	if status != http.StatusOK {
		return model, nil, fmt.Errorf("HTTP %d%s", status, decisionError(out.Error, out.Message, out.Detail))
	}
	if jerr != nil {
		return model, nil, fmt.Errorf("unexpected response: %w", jerr)
	}
	if out.Model != "" {
		model = out.Model
	}
	return model, out.Answers, nil
}

func bearer(key string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + key}
}

func (s *Service) post(ctx context.Context, url string, headers map[string]string, body any) ([]byte, int, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := s.d.HTTP.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return data, resp.StatusCode, err
}

func decisionError(raw json.RawMessage, msg, detail string) string {
	var e struct {
		Message string `json:"message"`
	}
	if len(raw) > 0 && json.Unmarshal(raw, &e) != nil {
		var str string
		if json.Unmarshal(raw, &str) == nil {
			e.Message = str
		}
	}
	for _, m := range []string{e.Message, msg, detail} {
		if m != "" {
			return ": " + textx.Clip(m, 200)
		}
	}
	return ""
}
