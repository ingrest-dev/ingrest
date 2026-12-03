package cron

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/envvars"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

type fakeReport struct {
	mu     sync.Mutex
	check  error
	fail   error
	ran    []CronSpec
	checks int
}

func (f *fakeReport) Check(context.Context, CronSpec) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checks++
	return f.check
}

func (f *fakeReport) Run(_ context.Context, sp CronSpec, out io.Writer) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ran = append(f.ran, sp)
	_, _ = io.WriteString(out, "report sent\n")
	return f.fail
}

func TestAIReportJobSequence(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	ch := "01a1a198-4071-755f-9a1d-94f3b7512912"
	base := CronSpec{Kind: "ai", Schedule: "0 8 * * 1", Prompt: "  What changed this week?  ", Sources: []string{"alerts", "alerts", "deploys"}, Channels: []string{ch, ch}}

	if _, err := s.Create(ctx, CronInput{Name: "weekly", Spec: base}); fieldOf(err) != "spec.kind" {
		t.Fatalf("without the AI report service: %v", err)
	}
	f := &fakeReport{}
	s.deps.AIReport = f
	for field, sp := range map[string]CronSpec{
		"spec.prompt":   {Kind: "ai", Schedule: "@daily", Prompt: " ", Sources: []string{"alerts"}, Channels: []string{ch}},
		"spec.period":   {Kind: "ai", Schedule: "@daily", Prompt: "x", Period: "1h", Sources: []string{"alerts"}, Channels: []string{ch}},
		"spec.sources":  {Kind: "ai", Schedule: "@daily", Prompt: "x", Sources: []string{"secrets"}, Channels: []string{ch}},
		"spec.channels": {Kind: "ai", Schedule: "@daily", Prompt: "x", Sources: []string{"alerts"}},
	} {
		if _, err := s.Create(ctx, CronInput{Name: "bad", Spec: sp}); fieldOf(err) != field {
			t.Fatalf("%s: %v", field, err)
		}
	}
	if f.checks != 0 {
		t.Fatalf("invalid specs reached the check: %d", f.checks)
	}
	f.check = &fielderr.Error{Field: "spec.channels", Msg: "no such alert channel"}
	if _, err := s.Create(ctx, CronInput{Name: "weekly", Spec: base}); fieldOf(err) != "spec.channels" {
		t.Fatalf("deleted channel: %v", err)
	}
	f.check = nil

	sp := base
	sp.Command, sp.Timeout, sp.Overlap = "rm -rf /", 5, "parallel"
	j, err := s.Create(ctx, CronInput{Name: "weekly", Spec: sp, Env: []envvars.EnvVarInput{{Key: "A", Value: ptr("1")}}})
	if err != nil {
		t.Fatal(err)
	}
	if g := j.Spec; g.Prompt != "What changed this week?" || g.Period != "24h" || len(g.Sources) != 2 || len(g.Channels) != 1 || g.Command != "" || g.Timeout != aiTimeout || g.Overlap != "skip" || len(j.Env) != 0 {
		t.Fatalf("normalized %+v env %+v", g, j.Env)
	}
	other, err := s.Update(ctx, j.ID, CronInput{Name: "weekly", Spec: CronSpec{Kind: "shell", Schedule: "@daily", Command: "true", Prompt: "x", Sources: []string{"alerts"}, Channels: []string{ch}}})
	if err != nil || other.Spec.Prompt != "" || other.Spec.Sources != nil || other.Spec.Channels != nil {
		t.Fatalf("shell job keeps AI fields: %+v %v", other.Spec, err)
	}
	long := base
	long.Prompt = strings.Repeat("ж", 4000)
	if g, err := s.Update(ctx, j.ID, CronInput{Name: "weekly", Spec: long}); err != nil || g.Spec.Prompt != long.Prompt {
		t.Fatalf("a prompt of 4000 Cyrillic characters: %v", err)
	}
	long.Prompt += "ж"
	if _, err := s.Update(ctx, j.ID, CronInput{Name: "weekly", Spec: long}); fieldOf(err) != "spec.prompt" {
		t.Fatalf("a prompt of 4001 characters: %v", err)
	}
	if _, err := s.Update(ctx, j.ID, CronInput{Name: "weekly", Spec: base}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Trial(ctx, CronTrialInput{CronInput: CronInput{Name: "try", Spec: base}}); fieldOf(err) != "spec.kind" {
		t.Fatalf("trial of an AI report: %v", err)
	}

	id, _, err := s.Trigger(ctx, j.ID, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if r := wait(t, s, id); r.Status != "succeeded" || !strings.Contains(*r.Output, "report sent") {
		t.Fatalf("run %+v", r)
	}
	f.mu.Lock()
	f.fail = errors.New("the report reached no channel")
	f.mu.Unlock()
	id, _, err = s.Trigger(ctx, j.ID, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if r := wait(t, s, id); r.Status != "failed" || r.Error != "the report reached no channel" {
		t.Fatalf("failed run %+v", r)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.ran) != 2 || f.ran[0].Prompt != "What changed this week?" {
		t.Fatalf("runs %+v", f.ran)
	}
}
