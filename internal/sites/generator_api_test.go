package sites

import (
	"net/http"
	"net/netip"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/danielgtaylor/huma/v2/humatest"
	"github.com/go-chi/chi/v5"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
)

func TestGeneratorUpdateChecksBase(t *testing.T) {
	c := newScene(t)
	id := c.create(proxySite("app", "example.com"))
	mux := chi.NewMux()
	mux.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := &auth.Principal{Source: auth.SourceToken, Actor: "token:t", TokenID: "t", Scopes: []string{"*"}, IP: netip.MustParseAddr("198.51.100.20")}
			next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
		})
	})
	tapi := humatest.Wrap(t, humachi.New(mux, huma.DefaultConfig("t", "1")))
	Register(api.NewRegistry(tapi, audit.NewRecorder(c.svc.st)), c.svc)

	stamp := func() time.Time {
		t.Helper()
		site, err := c.svc.Get(c.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return site.UpdatedAt
	}
	post := func(step, query string, want int, body ...any) {
		t.Helper()
		before, file := stamp(), c.file(id).Conf
		resp := tapi.Do(http.MethodPost, "/sites/"+id+"/generator-update"+query, body...)
		if resp.Code != want {
			t.Fatalf("%s: answered %d %s, want %d", step, resp.Code, resp.Body.String(), want)
		}
		if want != http.StatusOK || query != "" {
			if !stamp().Equal(before) || c.file(id).Conf != file {
				t.Fatalf("%s: a refused or dry call changed the site", step)
			}
		} else if !stamp().After(before) {
			t.Fatalf("%s: an applied update kept updated_at", step)
		}
	}
	base := func(at time.Time) map[string]any {
		return map[string]any{"base_updated_at": at.Format(time.RFC3339Nano)}
	}

	a := stamp()
	post("dry run with the current stamp", "?dry_run=true", http.StatusOK, base(a))
	c.mustUpdate(id, func(s *Site) { s.Spec.Compression = true })
	post("apply with the reviewed stamp after another edit", "", http.StatusConflict, base(a))
	post("dry run with the reviewed stamp after another edit", "?dry_run=true", http.StatusConflict, base(a))
	b := stamp()
	post("dry run with the new stamp", "?dry_run=true", http.StatusOK, base(b))
	post("apply with the new stamp", "", http.StatusOK, base(b))
	post("apply again with the spent stamp", "", http.StatusConflict, base(b))
	post("apply without a body", "", http.StatusOK)
	post("apply with an empty body", "", http.StatusOK, map[string]any{})
}
