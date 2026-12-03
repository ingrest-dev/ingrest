package node

import (
	"context"
	"encoding/json"
	"net/http"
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
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func renameAPI(t *testing.T) (humatest.TestAPI, *store.Store, *Service) {
	t.Helper()
	st := storetest.Open(t)
	if err := st.Q.InsertNode(t.Context(), db.InsertNodeParams{ID: "01a1d000-0000-7000-8000-000000000001", Name: "edge-2", Address: "100.64.0.2", Fingerprint: "fp-edge-2", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	mux := chi.NewMux()
	mux.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := &auth.Principal{Source: auth.SourceCLI, Actor: "t", Scopes: []string{"*"}}
			next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
		})
	})
	tapi := humatest.Wrap(t, humachi.New(mux, huma.DefaultConfig("t", "1")))
	svc := NewService(st)
	Register(api.NewRegistry(tapi, audit.NewRecorder(st)), svc)
	return tapi, st, svc
}

func TestRenameNodeSequence(t *testing.T) {
	tapi, st, svc := renameAPI(t)
	remote := "01a1d000-0000-7000-8000-000000000001"
	reloads := 0
	svc.OnRename(func(context.Context) { reloads++ })
	names := func() map[string]string {
		rows, err := st.Q.ListNodes(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, r := range rows {
			out[r.ID] = r.Name
		}
		return out
	}
	steps := []struct {
		id, name string
		code     int
		want     map[string]string
		reloads  int
	}{
		{LocalID, "  Prod panel  ", http.StatusOK, map[string]string{LocalID: "Prod panel", remote: "edge-2"}, 0},
		{remote, "edge-west", http.StatusOK, map[string]string{LocalID: "Prod panel", remote: "edge-west"}, 1},
		{remote, "Prod panel", http.StatusConflict, map[string]string{LocalID: "Prod panel", remote: "edge-west"}, 1},
		{remote, " ", http.StatusBadRequest, map[string]string{LocalID: "Prod panel", remote: "edge-west"}, 1},
		{remote, strings.Repeat("я", 40), http.StatusOK, map[string]string{LocalID: "Prod panel", remote: strings.Repeat("я", 40)}, 2},
		{remote, "edge-west", http.StatusOK, map[string]string{LocalID: "Prod panel", remote: "edge-west"}, 3},
		{remote, strings.Repeat("n", 65), http.StatusUnprocessableEntity, map[string]string{LocalID: "Prod panel", remote: "edge-west"}, 3},
		{LocalID, "", http.StatusOK, map[string]string{LocalID: LocalID, remote: "edge-west"}, 3},
		{LocalID, "Prod panel", http.StatusOK, map[string]string{LocalID: "Prod panel", remote: "edge-west"}, 3},
		{remote, LocalID, http.StatusBadRequest, map[string]string{LocalID: "Prod panel", remote: "edge-west"}, 3},
		{LocalID, "", http.StatusOK, map[string]string{LocalID: LocalID, remote: "edge-west"}, 3},
		{remote, "Prod panel", http.StatusOK, map[string]string{LocalID: LocalID, remote: "Prod panel"}, 4},
		{"01a1d000-0000-7000-8000-00000000dead", "x", http.StatusNotFound, map[string]string{LocalID: LocalID, remote: "Prod panel"}, 4},
		{remote, "edge\x1b[31m", http.StatusBadRequest, map[string]string{LocalID: LocalID, remote: "Prod panel"}, 4},
		{remote, "edge\u202ewest", http.StatusBadRequest, map[string]string{LocalID: LocalID, remote: "Prod panel"}, 4},
		{LocalID, "panel\nline", http.StatusBadRequest, map[string]string{LocalID: LocalID, remote: "Prod panel"}, 4},
		{remote, "edge west", http.StatusOK, map[string]string{LocalID: LocalID, remote: "edge west"}, 5},
	}
	for i, s := range steps {
		res := tapi.Patch("/nodes/"+s.id, map[string]any{"name": s.name})
		if res.Code != s.code {
			t.Fatalf("step %d: status %d, want %d: %s", i, res.Code, s.code, res.Body)
		}
		if s.code == http.StatusOK {
			var it struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			}
			if err := json.Unmarshal(res.Body.Bytes(), &it); err != nil {
				t.Fatal(err)
			}
			if it.ID != s.id || it.Name != s.want[s.id] {
				t.Fatalf("step %d: answered %s/%q, want %q", i, it.ID, it.Name, s.want[s.id])
			}
		}
		if reloads != s.reloads {
			t.Fatalf("step %d: controller reloaded %d times, want %d", i, reloads, s.reloads)
		}
		got := names()
		for id, want := range s.want {
			if got[id] != want {
				t.Fatalf("step %d: node %s is %q, want %q", i, id, got[id], want)
			}
		}
	}
}
