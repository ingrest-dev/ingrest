package panel

import (
	"encoding/json"
	"net/http"
	"net/netip"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/danielgtaylor/huma/v2/humatest"
	"github.com/go-chi/chi/v5"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/httpx"
)

func TestOldFamilyNameOverTheAPI(t *testing.T) {
	svc, _, _, cfg := newTest(t)
	cfg.Listen = ":24817"
	mux := chi.NewMux()
	mux.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := &auth.Principal{Source: auth.SourceCLI, Actor: "cli", Scopes: []string{"*", auth.ScopeSudo}}
			next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(httpx.WithClientIP(r.Context(), netip.MustParseAddr("203.0.113.7")), p)))
		})
	})
	tapi := humatest.Wrap(t, humachi.New(mux, huma.DefaultConfig("t", "1")))
	Register(api.NewRegistry(tapi, audit.NewRecorder(svc.d.Store)), svc)
	for _, step := range []struct {
		name           string
		body           map[string]any
		code           int
		listen, public string
	}{
		{"listen both", map[string]any{"port": 24817, "listen": map[string]any{"family": "both", "interfaces": []string{}}}, 200, "any", ""},
		{"listen ipv4", map[string]any{"port": 24817, "listen": map[string]any{"family": "ipv4", "interfaces": []string{}}}, 200, "ipv4", ""},
		{"listen both again", map[string]any{"port": 24817, "listen": map[string]any{"family": "both", "interfaces": []string{}}}, 200, "any", ""},
		{"public both", map[string]any{"port": 24817, "public": map[string]any{"enabled": true, "family": "both"}}, 200, "any", "any"},
		{"public ipv6", map[string]any{"port": 24817, "public": map[string]any{"enabled": true, "family": "ipv6"}}, 200, "any", "ipv6"},
		{"public both again", map[string]any{"port": 24817, "public": map[string]any{"enabled": true, "family": "both"}}, 200, "any", "any"},
		{"inet is an SSH name only", map[string]any{"port": 24817, "listen": map[string]any{"family": "inet", "interfaces": []string{}}}, 422, "any", "any"},
	} {
		res := tapi.Do(http.MethodPut, "/panel/access", step.body)
		if res.Code != step.code {
			t.Fatalf("%s: %d %s", step.name, res.Code, res.Body)
		}
		var v PanelAccessView
		if err := json.Unmarshal(tapi.Get("/panel/access").Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		pub := ""
		if v.Public != nil && v.Public.Enabled {
			pub = v.Public.Family
		}
		if v.Listen == nil || v.Listen.Family != step.listen || pub != step.public {
			t.Fatalf("%s: listen %+v public %q, want %s and %q", step.name, v.Listen, pub, step.listen, step.public)
		}
	}
}
