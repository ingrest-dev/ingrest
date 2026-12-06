package sshd

import (
	"encoding/json"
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

func TestOldFamilyNamesOverTheAPI(t *testing.T) {
	s, _, _ := setup(t)
	if _, err := s.AddKey("alice", keyA); err != nil {
		t.Fatal(err)
	}
	mux := chi.NewMux()
	mux.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := &auth.Principal{Source: auth.SourceCLI, Actor: "cli", Scopes: []string{"*", auth.ScopeSudo}}
			next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
		})
	})
	tapi := humatest.Wrap(t, humachi.New(mux, huma.DefaultConfig("t", "1")))
	Register(api.NewRegistry(tapi, audit.NewRecorder(storetest.Open(t))), s)
	put := func(family string) map[string]any {
		return map[string]any{"port": 22, "listen_addresses": []string{}, "address_family": family, "password_auth": true, "permit_root_login": "prohibit-password"}
	}
	for _, step := range []struct {
		name, family string
		code         int
		want         string
	}{
		{"inet", "inet", 200, "ipv4"},
		{"any", "any", 200, "any"},
		{"inet6", "inet6", 200, "ipv6"},
		{"ipv4", "ipv4", 200, "ipv4"},
		{"inet again", "inet", 200, "ipv4"},
		{"both is a panel name only", "both", 422, "ipv4"},
	} {
		if res := tapi.Do(http.MethodPut, "/ssh", put(step.family)); res.Code != step.code {
			t.Fatalf("%s: %d %s", step.name, res.Code, res.Body)
		}
		if st, _ := s.Status(t.Context()); st.Pending != nil {
			if res := tapi.Do(http.MethodPost, "/ssh/confirm"); res.Code != 200 {
				t.Fatalf("%s: confirm %d %s", step.name, res.Code, res.Body)
			}
		}
		var st Status
		if err := json.Unmarshal(tapi.Get("/ssh").Body.Bytes(), &st); err != nil {
			t.Fatal(err)
		}
		if st.Settings.AddressFamily != step.want {
			t.Fatalf("%s: family %q, want %q", step.name, st.Settings.AddressFamily, step.want)
		}
	}
}
