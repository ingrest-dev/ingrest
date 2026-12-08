package procs

import (
	"context"
	"net/http"
	"net/url"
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

func TestLogsCursor(t *testing.T) {
	svc, _ := setup(t)
	p, err := svc.Create(context.Background(), ProcInput{Name: "api", Spec: ProcSpec{Command: "node server.js"}})
	if err != nil {
		t.Fatal(err)
	}
	mux := chi.NewMux()
	mux.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			pr := &auth.Principal{Source: auth.SourceCLI, Actor: "t", Scopes: []string{"*"}}
			next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), pr)))
		})
	})
	tapi := humatest.Wrap(t, humachi.New(mux, huma.DefaultConfig("t", "1")))
	Register(api.NewRegistry(tapi, audit.NewRecorder(storetest.Open(t))), svc)
	for after, want := range map[string]int{
		"": http.StatusOK,
		"s=739ad463348b4ceca5a9e69c95a3c93f;i=4ece8;b=6c7ae4a1bc4c4b6f9a1d7c0f3a2b1c9d;m=ab1f2c;t=5f2a8c9e1d3b4;x=e1a3": http.StatusOK,
		"after":                  http.StatusUnprocessableEntity,
		"http://www.google.com/": http.StatusUnprocessableEntity,
		"s=1;i=2 --since=1":      http.StatusUnprocessableEntity,
		"s=1;;i=2":               http.StatusUnprocessableEntity,
		";":                      http.StatusUnprocessableEntity,
	} {
		res := tapi.Get("/processes/" + p.ID + "/logs?after=" + url.QueryEscape(after))
		if res.Code != want {
			t.Errorf("after %q: %d, want %d: %s", after, res.Code, want, res.Body)
		}
	}
}
