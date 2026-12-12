package egress

import (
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
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func TestDNSHistoryNeedsDNSRead(t *testing.T) {
	st := storetest.Open(t)
	s := &Service{d: Deps{Store: st}, now: time.Now}
	var scopes []string
	mux := chi.NewMux()
	mux.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := &auth.Principal{Source: auth.SourceToken, Actor: "t", Scopes: scopes}
			next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
		})
	})
	tapi := humatest.Wrap(t, humachi.New(mux, huma.DefaultConfig("t", "1")))
	Register(api.NewRegistry(tapi, audit.NewRecorder(st)), s)
	rule := map[string]any{"workload": "", "name": "example.test", "action": "block", "enabled": true}
	for _, c := range []struct {
		scopes []string
		code   int
	}{
		{[]string{scopeRead}, http.StatusForbidden},
		{[]string{scopeDNS}, http.StatusOK},
		{[]string{scopeRead, scopeDNS}, http.StatusOK},
	} {
		scopes = c.scopes
		if res := tapi.Post("/outbound/rules/dry-run", rule); res.Code != c.code {
			t.Fatalf("%v: dry run %d, want %d: %s", c.scopes, res.Code, c.code, res.Body)
		}
		if res := tapi.Get("/outbound/names"); res.Code != c.code {
			t.Fatalf("%v: names %d, want %d: %s", c.scopes, res.Code, c.code, res.Body)
		}
	}
}
