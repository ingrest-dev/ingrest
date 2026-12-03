package api_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/danielgtaylor/huma/v2/humatest"
	"github.com/go-chi/chi/v5"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

type dryIn struct {
	DryRun bool `query:"dry_run"`
}

type plainIn struct{}

func TestRemoteUndeclaredQueryRefused(t *testing.T) {
	st := storetest.Open(t)
	mux := chi.NewMux()
	mux.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := &auth.Principal{Source: auth.SourceMCP, Actor: "a", Scopes: []string{"*", auth.ScopeSudo}, Remote: r.Header.Get("X-Test-Remote") != ""}
			next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
		})
	})
	tapi := humatest.Wrap(t, humachi.New(mux, huma.DefaultConfig("t", "1")))
	reg := api.NewRegistry(tapi, audit.NewRecorder(st))
	applied := map[string]int{}
	api.Register(reg, api.Op{ID: "withDry", Method: http.MethodPost, Path: "/with", Tag: "T", Scope: "t:write", Destructive: true, Summary: "w"},
		func(_ context.Context, in *dryIn) (*struct{}, error) {
			if !in.DryRun {
				applied["withDry"]++
			}
			return &struct{}{}, nil
		})
	api.Register(reg, api.Op{ID: "oldNoDry", Method: http.MethodPost, Path: "/old", Tag: "T", Scope: "t:write", Destructive: true, Summary: "o"},
		func(_ context.Context, _ *plainIn) (*struct{}, error) {
			applied["oldNoDry"]++
			return &struct{}{}, nil
		})
	api.Register(reg, api.Op{ID: "oldList", Method: http.MethodGet, Path: "/list", Tag: "T", Scope: "t:read", Summary: "l"},
		func(_ context.Context, _ *plainIn) (*struct{}, error) {
			applied["oldList"]++
			return &struct{}{}, nil
		})
	steps := []struct {
		method string
		name   string
		path   string
		remote bool
		want   int
		apply  map[string]int
	}{
		{http.MethodPost, "remote preview on an op that knows dry_run", "/with?dry_run=true", true, http.StatusNoContent, map[string]int{}},
		{http.MethodPost, "remote preview on an op without dry_run is refused, not applied", "/old?dry_run=true", true, http.StatusBadRequest, map[string]int{}},
		{http.MethodPost, "remote node selector is not a parameter", "/old?node=n1", true, http.StatusNoContent, map[string]int{"oldNoDry": 1}},
		{http.MethodPost, "remote unknown flag next to a known one", "/with?dry_run=true&force=1", true, http.StatusBadRequest, map[string]int{"oldNoDry": 1}},
		{http.MethodPost, "remote real apply", "/with", true, http.StatusNoContent, map[string]int{"oldNoDry": 1, "withDry": 1}},
		{http.MethodPost, "local callers keep lenient query parsing", "/old?extra=1", false, http.StatusNoContent, map[string]int{"oldNoDry": 2, "withDry": 1}},
		{http.MethodPost, "remote preview refused again after other calls", "/old?dry_run=1", true, http.StatusBadRequest, map[string]int{"oldNoDry": 2, "withDry": 1}},
		{http.MethodGet, "remote read with a newer filter is served unfiltered", "/list?status=a", true, http.StatusNoContent, map[string]int{"oldNoDry": 2, "withDry": 1, "oldList": 1}},
		{http.MethodPost, "remote write still refused after a lenient read", "/old?dry_run=1", true, http.StatusBadRequest, map[string]int{"oldNoDry": 2, "withDry": 1, "oldList": 1}},
	}
	for _, s := range steps {
		args := []any{}
		if s.remote {
			args = append(args, "X-Test-Remote: 1")
		}
		if w := tapi.Do(s.method, s.path, args...); w.Code != s.want {
			t.Fatalf("%s: status %d, want %d: %s", s.name, w.Code, s.want, w.Body.String())
		}
		if len(applied) != len(s.apply) {
			t.Fatalf("%s: applied %v, want %v", s.name, applied, s.apply)
		}
		for k, v := range s.apply {
			if applied[k] != v {
				t.Fatalf("%s: applied %v, want %v", s.name, applied, s.apply)
			}
		}
	}
}
