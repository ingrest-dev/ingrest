package backups

import (
	"encoding/json"
	"net/http"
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
)

func TestUpdateKeepsOmittedPeriods(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	mux := chi.NewMux()
	mux.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := auth.Principal{Source: auth.SourceUI, Actor: "admin", SessionID: "s1", CSRFToken: "c", SudoUntil: time.Now().Add(time.Hour), Scopes: []string{"*"}}
			next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), &p)))
		})
	})
	h := humatest.Wrap(t, humachi.New(mux, huma.DefaultConfig("t", "1")))
	Register(api.NewRegistry(h, audit.NewRecorder(s.deps.Store)), s, jobs.NewRunner(s.deps.Store, events.NewBroker(), 1), func() string { return "UTC" })

	st, err := s.CreateStorage(ctx, BackupStorageInput{Name: "local", Kind: KindLocal, Path: "/srv/backups"})
	if err != nil {
		t.Fatal(err)
	}
	spec := map[string]any{"sources": []any{map[string]any{"kind": "panel"}}, "storages": []string{st.ID}, "schedule": "0 3 * * *", "check": true, "notify": true, "test_restore": false}
	path := ""
	put := func(keep map[string]any, code int) BackupKeep {
		t.Helper()
		spec["keep"] = keep
		method := http.MethodPut
		if path == "" {
			method, path = http.MethodPost, "/backups/sets"
		}
		resp := h.Do(method, path, "X-CSRF-Token: c", map[string]any{"name": "daily", "spec": spec})
		if resp.Code != code {
			t.Fatalf("%s keep %v: %d %s", method, keep, resp.Code, resp.Body.String())
		}
		var out BackupSet
		if code < 300 {
			if err := json.Unmarshal(resp.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
		}
		if out.ID != "" {
			path = "/backups/sets/" + out.ID
			got, err := s.Set(ctx, out.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Spec.Keep != out.Spec.Keep {
				t.Fatalf("reply %+v, stored %+v", out.Spec.Keep, got.Spec.Keep)
			}
		}
		return out.Spec.Keep
	}
	for _, step := range []struct {
		keep map[string]any
		code int
		want BackupKeep
	}{
		{map[string]any{"daily": 7, "weekly": 4, "monthly": 3}, http.StatusCreated, BackupKeep{Daily: 7, Weekly: 4, Monthly: 3}},
		{map[string]any{"daily": 14}, http.StatusOK, BackupKeep{Daily: 14, Weekly: 4, Monthly: 3}},
		{map[string]any{}, http.StatusOK, BackupKeep{Daily: 14, Weekly: 4, Monthly: 3}},
		{map[string]any{"weekly": 0, "yearly": 2}, http.StatusOK, BackupKeep{Daily: 14, Monthly: 3, Yearly: 2}},
		{map[string]any{"daily": 0, "monthly": 0, "yearly": 0}, http.StatusUnprocessableEntity, BackupKeep{}},
		{map[string]any{"hourly": 24}, http.StatusOK, BackupKeep{Hourly: 24, Daily: 14, Monthly: 3, Yearly: 2}},
	} {
		got := put(step.keep, step.code)
		if step.code < 300 && got != step.want {
			t.Fatalf("keep %v: got %+v, want %+v", step.keep, got, step.want)
		}
	}
}
