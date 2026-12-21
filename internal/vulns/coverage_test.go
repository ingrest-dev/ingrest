package vulns

import (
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
)

func TestCoverageSaysWhatWasScanned(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	mux := chi.NewMux()
	mux.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := auth.Principal{Source: auth.SourceToken, Actor: "token:t", TokenID: "t", Scopes: []string{"*", auth.ScopeSudo}}
			next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), &p)))
		})
	})
	h := humatest.Wrap(t, humachi.New(mux, huma.DefaultConfig("t", "1")))
	Register(api.NewRegistry(h, audit.NewRecorder(s.d.Store)), s)

	read := func(path string) (state, note string) {
		t.Helper()
		resp := h.Get(path)
		var out struct{ State, Note string }
		if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &out) != nil {
			t.Fatalf("%s: %d %s", path, resp.Code, resp.Body.String())
		}
		return out.State, out.Note
	}
	check := func(step, state, note string, scan int, code string) {
		t.Helper()
		for _, path := range []string{"/vulns", "/vulns/summary"} {
			if st, n := read(path); st != state || n != note {
				t.Fatalf("%s %s: state %q note %q, want %q %q", step, path, st, n, state, note)
			}
		}
		if scan == 0 {
			return
		}
		resp := h.Post("/vulns/scan", map[string]any{})
		body := resp.Body.String()
		if resp.Code != scan || !strings.Contains(body, `"code":"`+code+`"`) || strings.Contains(body, "body.") {
			t.Fatalf("%s scan: %d %s", step, resp.Code, body)
		}
	}
	setSources := func(edit func(*VulnSources)) {
		t.Helper()
		src, err := s.Sources(ctx)
		if err != nil {
			t.Fatal(err)
		}
		edit(&src)
		if _, err := s.SaveSources(ctx, src); err != nil {
			t.Fatal(err)
		}
	}

	edit := func(f func(*scanState)) {
		t.Helper()
		if err := s.editState(ctx, f); err != nil {
			t.Fatal(err)
		}
	}

	check("fresh", "unset", noEngineNote, http.StatusConflict, "no_engine")
	setSources(func(v *VulnSources) { v.Engine = EngineOSV })
	check("engine chosen", "ready", noScanNote, 0, "")
	edit(func(st *scanState) { st.LastError = "osv timed out" })
	check("first scan failed", "ready", noScanNote+"; "+failedNote+"osv timed out", 0, "")
	edit(func(st *scanState) { st.LastError = "" })
	edit(func(st *scanState) { at := time.Now().UTC(); st.LastScan, st.StaleSince = &at, nil })
	check("scanned", "ready", "", 0, "")
	setSources(func(v *VulnSources) { v.Engine = EngineTrivy })
	check("engine switched", "ready", staleNote, 0, "")
	edit(func(st *scanState) { st.LastError = "database download failed" })
	check("failed while stale", "ready", staleNote+"; "+failedNote+"database download failed", 0, "")
	edit(func(st *scanState) { at := time.Now().UTC(); st.LastScan, st.LastError, st.StaleSince = &at, "", nil })
	check("full scan after the switch", "ready", "", 0, "")
	edit(func(st *scanState) { st.LastError = "trivy exited 1" })
	check("failed scan", "ready", failedNote+"trivy exited 1", 0, "")
	edit(func(st *scanState) { st.LastError = "context canceled" })
	check("cancelled scan", "ready", failedNote+"context canceled", 0, "")
	edit(func(st *scanState) { st.LastError = "" })
	setSources(func(v *VulnSources) { v.Disabled = true })
	check("turned off", "disabled", disabledNote, http.StatusConflict, "disabled")
	setSources(func(v *VulnSources) { v.Disabled = false })
	check("turned on", "ready", "", 0, "")
}
