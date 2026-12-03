package terminal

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
)

func TestTokenCallersNeverGetAPrivateKey(t *testing.T) {
	h := newHarness(t)
	var caller *auth.Principal
	token := &auth.Principal{Source: auth.SourceToken, Actor: "token:agent", TokenID: "t1", Scopes: []string{"*", "sudo"}}
	session := &auth.Principal{Source: auth.SourceUI, Actor: "admin", SessionID: "s1", CSRFToken: "c1", SudoUntil: time.Now().Add(time.Hour), Scopes: []string{"*"}}
	mux := chi.NewMux()
	mux.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), caller)))
		})
	})
	tapi := humatest.Wrap(t, humachi.New(mux, huma.DefaultConfig("t", "1")))
	Register(api.NewRegistry(tapi, audit.NewRecorder(h.u.st)), nil, h.u, func() string { return "host" })

	steps := []struct {
		name    string
		caller  *auth.Principal
		body    map[string]any
		status  int
		code    string
		private bool
	}{
		{"token key login without a key", token, map[string]any{"sudo": false, "name": "kim", "login": "key", "home": h.home("kim")}, http.StatusUnprocessableEntity, "key_required", false},
		{"token key login with a key", token, map[string]any{"sudo": false, "name": "kim", "login": "key", "key": pubKey(t), "home": h.home("kim")}, http.StatusCreated, "", false},
		{"token password login", token, map[string]any{"sudo": false, "name": "pam", "login": "password", "password": "Correct-Horse-9", "home": h.home("pam")}, http.StatusCreated, "", false},
		{"session key login without a key", session, map[string]any{"sudo": false, "name": "sid", "login": "key", "home": h.home("sid")}, http.StatusCreated, "", true},
		{"token key login with a blank key", token, map[string]any{"sudo": false, "name": "ben", "login": "key", "key": " \t ", "home": h.home("ben")}, http.StatusUnprocessableEntity, "key_required", false},
		{"session key login with a blank key", session, map[string]any{"sudo": false, "name": "sam", "login": "key", "key": " \t ", "home": h.home("sam")}, http.StatusCreated, "", true},
		{"token again without a key", token, map[string]any{"sudo": false, "name": "tom", "login": "key", "home": h.home("tom")}, http.StatusUnprocessableEntity, "key_required", false},
	}
	created := 0
	for _, s := range steps {
		caller = s.caller
		res := tapi.Post("/terminal/users", api.CSRFHeader+": c1", s.body)
		var out struct {
			Code       string `json:"code"`
			PrivateKey string `json:"private_key"`
		}
		_ = json.Unmarshal(res.Body.Bytes(), &out)
		if res.Code != s.status || out.Code != s.code || (out.PrivateKey != "") != s.private {
			t.Fatalf("%s: %d %s", s.name, res.Code, res.Body.String())
		}
		if res.Code == http.StatusCreated {
			created++
		}
		if list := h.check(s.name); len(list) != created {
			t.Fatalf("%s: %d users, want %d", s.name, len(list), created)
		}
	}
}
