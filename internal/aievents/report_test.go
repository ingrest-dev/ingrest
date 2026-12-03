package aievents

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/ai"
	"github.com/ingrest-dev/ingrest/internal/cron"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/metrics"
)

type fakeSeries struct{}

func (fakeSeries) Series(context.Context, string, string) (int64, int64, int64, []metrics.MetricsSeries, error) {
	return 60, 0, 0, []metrics.MetricsSeries{{Name: "host.cpu", Points: [][]float64{{1, 10, 40}, {2}, {3, 30, 95}}}, {Name: "host.swap", Points: [][]float64{{1}}}}, nil
}

func (fakeSeries) Sites(context.Context, string) ([]metrics.MetricsSite, error) {
	return []metrics.MetricsSite{{Site: "shop", Requests: 1200, Errors: 12, P95: 340, Spark: []float64{1, 2}}}, nil
}

func TestReportSequence(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	r.s.d.Series = fakeSeries{}
	r.s.d.Facts = map[string]func(context.Context) (any, error){
		"updates": func(context.Context) (any, error) {
			return map[string]any{"pending": 3, "note": "token=supersecret1"}, nil
		},
	}
	sp := cron.CronSpec{Kind: "ai", Period: "7d", Prompt: "Weekly summary", Sources: []string{"alerts", "metrics", "sites", "updates", "audit"}, Channels: []string{r.chID}}

	field := func(err error) string {
		var fe *fielderr.Error
		if errors.As(err, &fe) {
			return fe.Field
		}
		return ""
	}
	if err := r.s.Check(ctx, sp); field(err) != "spec.kind" {
		t.Fatalf("check without AI: %v", err)
	}
	if err := r.ai.Import(ctx, ai.AIInput{Protocol: ai.ProtocolOpenAI, BaseURL: r.url, Model: "m1", APIKey: "sk-test"}); err != nil {
		t.Fatal(err)
	}
	if err := r.s.Check(ctx, sp); err != nil {
		t.Fatalf("check: %v", err)
	}
	gone := sp
	gone.Channels = []string{"01900000-0000-7000-8000-000000000000"}
	if err := r.s.Check(ctx, gone); field(err) != "spec.channels" {
		t.Fatalf("missing channel: %v", err)
	}

	r.fire("app1")
	r.message("incident for the report")
	r.model.answer = `{"title":"Week on ingrest","text":"- CPU peaked at 95%.\n- shop served 1200 requests."}`
	var out strings.Builder
	if err := r.s.Run(ctx, sp, &out); err != nil {
		t.Fatalf("run: %v\n%s", err, out.String())
	}
	m := r.message("report")
	if m.Event != "report" || m.Title != "Week on ingrest" || !strings.Contains(m.Text, "CPU peaked") {
		t.Fatalf("report message %+v", m)
	}
	sent := r.model.last()
	for _, want := range []string{"Owner's request:\nWeekly summary", `"cpu"`, `"max": 95`, `"avg": 20`, `"site": "shop"`, `"container_oom": 1`, `"pending": 3`, "token=***"} {
		if !strings.Contains(sent, want) {
			t.Errorf("facts lack %q in %s", want, sent)
		}
	}
	for _, leak := range []string{"supersecret1", `"spark"`, "deploys", `"swap"`} {
		if strings.Contains(sent, leak) {
			t.Errorf("facts contain %q", leak)
		}
	}
	if !strings.Contains(out.String(), "Week on ingrest") || !strings.Contains(out.String(), "Sent to 1 of 1 channels") {
		t.Fatalf("run output %q", out.String())
	}

	r.model.answer = "nope"
	if err := r.s.Run(ctx, sp, &out); err == nil || !strings.Contains(err.Error(), "not valid JSON") {
		t.Fatalf("bad answer: %v", err)
	}
	select {
	case m := <-r.msgs:
		t.Fatalf("a failed report was sent: %+v", m)
	default:
	}
	if err := r.s.Run(ctx, gone, &out); err == nil {
		t.Fatal("a report to a missing channel succeeded")
	}

	r.model.answer = `{"title":"Partial","text":"ok"}`
	partial := sp
	partial.Channels = []string{r.chID, gone.Channels[0]}
	out.Reset()
	if err := r.s.Run(ctx, partial, &out); err != nil || !strings.Contains(out.String(), "Sent to 1 of 2 channels") {
		t.Fatalf("partial delivery: %v %q", err, out.String())
	}
	r.message("partial report")
}
