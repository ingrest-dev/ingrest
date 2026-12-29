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

type guessIn struct {
	Body struct {
		Status int `json:"status"`
	}
}

func TestAnonymousRefusalsSkipAudit(t *testing.T) {
	st := storetest.Open(t)
	mux := chi.NewMux()
	mux.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Test-Signed-In") != "" {
				p := &auth.Principal{Source: auth.SourceCLI, Actor: "t", Scopes: []string{"*"}}
				r = r.WithContext(auth.WithPrincipal(r.Context(), p))
			}
			next.ServeHTTP(w, r)
		})
	})
	tapi := humatest.Wrap(t, humachi.New(mux, huma.DefaultConfig("t", "1")))
	reg := api.NewRegistry(tapi, audit.NewRecorder(st))
	api.Register(reg, api.Op{ID: "guess", Method: http.MethodPost, Path: "/guess", Tag: "Auth", Public: true, Summary: "guess"},
		func(_ context.Context, in *guessIn) (*struct{}, error) {
			if in.Body.Status != http.StatusOK {
				return nil, api.NewError(in.Body.Status, "x", "refused")
			}
			return &struct{}{}, nil
		})
	rows := 0
	step := func(name string, status int, signedIn bool, logged bool) {
		t.Helper()
		var args []any
		if signedIn {
			args = append(args, "X-Test-Signed-In: 1")
		}
		args = append(args, map[string]any{"status": status})
		want := status
		if status == http.StatusOK {
			want = http.StatusNoContent
		}
		if w := tapi.Post("/guess", args...); w.Code != want {
			t.Fatalf("%s: status %d, want %d", name, w.Code, want)
		}
		if logged {
			rows++
		}
		var n int
		if err := st.DB.QueryRow("SELECT count(*) FROM audit_log").Scan(&n); err != nil || n != rows {
			t.Fatalf("%s: %d audit rows, want %d (%v)", name, n, rows, err)
		}
	}
	step("anonymous failure", http.StatusUnauthorized, false, true)
	step("anonymous lockout", http.StatusTooManyRequests, false, false)
	step("anonymous lockout again", http.StatusTooManyRequests, false, false)
	step("signed-in lockout", http.StatusTooManyRequests, true, true)
	step("anonymous success", http.StatusOK, false, true)
	step("anonymous bad request", http.StatusUnprocessableEntity, false, true)
	for range 8 {
		step("anonymous failure up to the limit", http.StatusUnauthorized, false, true)
	}
	step("anonymous failure over the limit", http.StatusUnauthorized, false, false)
	step("anonymous bad request over the limit", http.StatusUnprocessableEntity, false, false)
	step("signed-in failure", http.StatusUnauthorized, true, true)
	step("anonymous success after refusals", http.StatusOK, false, true)
	if v, err := audit.Verify(t.Context(), st); err != nil || !v.OK || v.Checked != rows {
		t.Fatalf("chain after skipped rows: %+v %v", v, err)
	}
}
