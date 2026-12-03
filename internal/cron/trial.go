package cron

import (
	"context"
	"errors"
	"time"

	"github.com/ingrest-dev/ingrest/internal/envvars"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const trialTimeout = time.Minute

type CronTrialInput struct {
	ID string `json:"id,omitempty" format:"uuid" doc:"Existing job whose stored env values fill omitted ones"`
	CronInput
}

type CronTrial struct {
	ExitCode   *int   `json:"exit_code,omitempty"`
	DurationMs int64  `json:"duration_ms"`
	Output     string `json:"output"`
	Error      string `json:"error,omitempty"`
}

func (s *Service) Trial(ctx context.Context, in CronTrialInput) (*CronTrial, error) {
	if err := normalize(&in.CronInput); err != nil {
		return nil, err
	}
	switch in.Spec.Kind {
	case "shell", "container", "http":
	default:
		return nil, invalid("spec.kind", "a test run supports shell, container and http jobs")
	}
	var old []envvars.Entry
	if in.ID != "" {
		r, err := s.row(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		if old, err = s.env(r); err != nil {
			return nil, err
		}
	}
	env, err := envvars.Merge(old, in.Env, invalid)
	if err != nil {
		return nil, err
	}
	var secrets []string
	for _, e := range env {
		if e.Secret && len(e.Value) >= 3 {
			secrets = append(secrets, e.Value)
		}
	}
	limit := min(time.Duration(in.Spec.Timeout)*time.Second, trialTimeout)
	rctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	out := &textx.TailWriter{Max: tailSize}
	started := time.Now()
	code, err := s.dispatch(rctx, in.Spec, env, out)
	res := &CronTrial{DurationMs: time.Since(started).Milliseconds(), Output: textx.Hide(out.String(), secrets...)}
	switch {
	case errors.Is(rctx.Err(), context.DeadlineExceeded):
		res.Error = "timed out after " + limit.String()
	case err != nil:
		res.Error = textx.Hide(err.Error(), secrets...)
	}
	if in.Spec.Kind != "http" && code >= 0 && rctx.Err() == nil && (err == nil || code != 0) {
		res.ExitCode = &code
	}
	return res, nil
}
