package backups

import (
	"context"
	"net/http"
	"slices"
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
)

func TestPanelRestoreAPIGuards(t *testing.T) {
	s := newTestService(t)
	var who *auth.Principal
	mux := chi.NewMux()
	mux.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := *who
			next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), &p)))
		})
	})
	h := humatest.Wrap(t, humachi.New(mux, huma.DefaultConfig("t", "1")))
	registerPanelRestore(api.NewRegistry(h, audit.NewRecorder(s.deps.Store)), s, jobs.NewRunner(s.deps.Store, events.NewBroker(), 1), "Backups")

	session := auth.Principal{Source: auth.SourceUI, Actor: "admin", SessionID: "s1", CSRFToken: "c", SudoUntil: time.Now().Add(time.Hour), Scopes: []string{"*"}}
	noSudo := session
	noSudo.SudoUntil = time.Time{}
	remote := session
	remote.Remote = true
	token := auth.Principal{Source: auth.SourceToken, Actor: "token:t", TokenID: "t", Scopes: []string{"*", auth.ScopeSudo}}

	calls := []struct{ method, path string }{
		{http.MethodPost, "/backups/panel-restore/inspect"},
		{http.MethodPost, "/backups/panel-restore/stage"},
		{http.MethodGet, "/backups/panel-restore"},
		{http.MethodDelete, "/backups/panel-restore"},
		{http.MethodPost, "/backups/panel-restore/apply"},
		{http.MethodPost, "/backups/sets/0190a6d4-0000-7000-8000-000000000000/panel-restore"},
	}
	bodies := map[string]any{
		"/backups/sets/0190a6d4-0000-7000-8000-000000000000/panel-restore": map[string]any{"storage": "s", "snapshot": "abcd1234"},
		"/backups/panel-restore/inspect":                                   map[string]any{"keys": "nothing"},
		"/backups/panel-restore/stage":                                     map[string]any{"keys": "nothing", "source": "0011223344556677", "snapshot": "abcd1234"},
		"/backups/panel-restore/apply":                                     map[string]any{"stage": "s"},
	}
	for _, c := range []struct {
		name string
		p    auth.Principal
		want int
		code string
	}{
		{"token", token, http.StatusForbidden, "session_required"},
		{"no sudo", noSudo, http.StatusForbidden, "sudo"},
		{"forwarded", remote, http.StatusConflict, "local_only"},
	} {
		who = &c.p
		for _, call := range calls {
			var args []any
			if call.method != http.MethodGet {
				args = append(args, "X-CSRF-Token: c")
			}
			if b, ok := bodies[call.path]; ok {
				args = append(args, b)
			}
			resp := h.Do(call.method, call.path, args...)
			if resp.Code != c.want || !strings.Contains(resp.Body.String(), c.code) {
				t.Fatalf("%s: %s %s answered %d %s", c.name, call.method, call.path, resp.Code, resp.Body.String())
			}
		}
	}
	who = &session
	if resp := h.Do(http.MethodGet, "/backups/panel-restore"); resp.Code != http.StatusNotFound || !strings.Contains(resp.Body.String(), "no_stage") {
		t.Fatalf("report without a stage: %d %s", resp.Code, resp.Body.String())
	}
	if resp := h.Do(http.MethodPost, "/backups/panel-restore/inspect", "X-CSRF-Token: c", map[string]any{"keys": "nothing"}); resp.Code != http.StatusUnprocessableEntity || !strings.Contains(resp.Body.String(), "body.keys") {
		t.Fatalf("inspect bad keys: %d %s", resp.Code, resp.Body.String())
	}
	if resp := h.Do(http.MethodPost, "/backups/sets/0190a6d4-0000-7000-8000-000000000000/panel-restore", "X-CSRF-Token: c", map[string]any{"storage": "s", "snapshot": "abcd1234"}); resp.Code != http.StatusNotFound {
		t.Fatalf("own stage of an unknown set: %d %s", resp.Code, resp.Body.String())
	}
	if resp := h.Do(http.MethodPost, "/backups/panel-restore/apply", "X-CSRF-Token: c", map[string]any{"stage": "s"}); resp.Code != http.StatusNotFound {
		t.Fatalf("apply without a stage: %d %s", resp.Code, resp.Body.String())
	}
}

func TestPanelRestoreApplyKeepAddress(t *testing.T) {
	_, api := humatest.New(t, huma.DefaultConfig("t", "1"))
	var got []bool
	huma.Post(api, "/apply", func(_ context.Context, in *panelRestoreApplyIn) (*struct{}, error) {
		got = append(got, keepAddress(in.Body.KeepAddress))
		return nil, nil
	})
	for _, body := range []map[string]any{
		{"stage": "s", "keep_address": false},
		{"stage": "s", "keep_address": true},
		{"stage": "s"},
		{"stage": "s", "keep_address": false, "confirm_lockouts": true},
	} {
		if resp := api.Post("/apply", body); resp.Code >= 300 {
			t.Fatalf("%v: %d %s", body, resp.Code, resp.Body.String())
		}
	}
	if want := []bool{false, true, true, false}; !slices.Equal(got, want) {
		t.Fatalf("keep_address read as %v, want %v", got, want)
	}
}
