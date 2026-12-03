package coreapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/danielgtaylor/huma/v2/humatest"
	"github.com/go-chi/chi/v5"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

type waited struct {
	Job struct {
		Status string          `json:"status"`
		Result json.RawMessage `json:"result"`
	} `json:"job"`
	Done      bool `json:"done"`
	ResultCut bool `json:"result_cut"`
	Lines     []struct {
		Seq  int64  `json:"seq"`
		Line string `json:"line"`
	} `json:"lines"`
	NextAfter int64 `json:"next_after"`
}

func waitAPI(t *testing.T, kind jobs.Kind) (humatest.TestAPI, *jobs.Runner) {
	t.Helper()
	st := storetest.Open(t)
	broker := events.NewBroker()
	runner := jobs.NewRunner(st, broker, 1)
	runner.Register(kind)
	if err := runner.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	mux := chi.NewMux()
	mux.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := &auth.Principal{Source: auth.SourceCLI, Actor: "t", Scopes: []string{"*"}}
			next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
		})
	})
	tapi := humatest.Wrap(t, humachi.New(mux, huma.DefaultConfig("t", "1")))
	registerJobs(api.NewRegistry(tapi, audit.NewRecorder(st)), Deps{Jobs: runner, Broker: broker})
	return tapi, runner
}

func replay(t *testing.T, tapi humatest.TestAPI, id string, limit int) (seen []string, last waited, calls int) {
	t.Helper()
	after := int64(0)
	for {
		calls++
		if calls > 400 {
			t.Fatal("job wait never finished")
		}
		res := tapi.Get(fmt.Sprintf("/jobs/%s/wait?timeout_s=5&after=%d&limit=%d", id, after, limit))
		if res.Code != http.StatusOK {
			t.Fatalf("status %d: %s", res.Code, res.Body)
		}
		var w waited
		if err := json.Unmarshal(res.Body.Bytes(), &w); err != nil {
			t.Fatal(err)
		}
		if len(w.Lines) > 0 && w.Lines[0].Seq != after+1 {
			t.Fatalf("gap: after %d, first %d", after, w.Lines[0].Seq)
		}
		for _, l := range w.Lines {
			seen = append(seen, l.Line)
		}
		after = w.NextAfter
		if w.Done {
			return seen, w, calls
		}
	}
}

func TestJobWaitDeliversEveryLine(t *testing.T) {
	tapi, runner := waitAPI(t, jobs.Kind{Name: "many", Handler: func(_ context.Context, run *jobs.Run) (any, error) {
		for i := range 900 {
			run.Logf("line %d", i)
		}
		run.Log("the final error")
		return map[string]int{"ok": 1}, nil
	}})
	j, err := runner.Submit(t.Context(), jobs.Spec{Kind: "many"})
	if err != nil {
		t.Fatal(err)
	}
	for _, limit := range []int{200, 7, 1000} {
		seen, last, _ := replay(t, tapi, j.ID, limit)
		if len(seen) != 901 || seen[900] != "the final error" {
			t.Fatalf("limit %d: %d lines", limit, len(seen))
		}
		if !strings.Contains(last.Job.Status, "succeeded") {
			t.Fatalf("status %s", last.Job.Status)
		}
	}
}

func TestJobWaitStaysUnderOutputCap(t *testing.T) {
	long := strings.Repeat("x", 8000)
	huge := strings.Repeat("y", 64<<10)
	tapi, runner := waitAPI(t, jobs.Kind{Name: "wide", Handler: func(_ context.Context, run *jobs.Run) (any, error) {
		for range 40 {
			run.Log(long)
		}
		return map[string]string{"data": huge}, nil
	}})
	j, err := runner.Submit(t.Context(), jobs.Spec{Kind: "wide"})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	seen, last, calls := replay(t, tapi, j.ID, 1000)
	if len(seen) != 40 || calls < 5 {
		t.Fatalf("%d lines in %d calls", len(seen), calls)
	}
	if !last.ResultCut || len(last.Job.Result) != 0 {
		t.Fatal("a large result must be left to getJob")
	}
	res := tapi.Get(fmt.Sprintf("/jobs/%s/wait?timeout_s=1&after=0&limit=1000", j.ID))
	if res.Body.Len() > 48<<10 {
		t.Fatalf("%d bytes do not fit the MCP cap", res.Body.Len())
	}
}

func TestJobWaitUnknown(t *testing.T) {
	tapi, _ := waitAPI(t, jobs.Kind{Name: "x", Handler: func(context.Context, *jobs.Run) (any, error) { return nil, nil }})
	res := tapi.Get("/jobs/01a17a5f-90ee-7346-a724-2bd96668312b/wait?timeout_s=1")
	if res.Code != http.StatusNotFound {
		t.Fatalf("status %d", res.Code)
	}
}
