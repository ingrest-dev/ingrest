package files

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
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
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func TestPanelDataReadersOverTheAPI(t *testing.T) {
	s, base := newTestService(t)
	st := storetest.Open(t)
	cfg := filepath.Join(base, "etc", "config.yaml")
	var caller *auth.Principal
	mux := chi.NewMux()
	mux.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), caller)))
		})
	})
	tapi := humatest.Wrap(t, humachi.New(mux, huma.DefaultConfig("t", "1")))
	Register(api.NewRegistry(tapi, audit.NewRecorder(st)), s, jobs.NewRunner(st, events.NewBroker(), 1))

	later := time.Now().Add(time.Hour)
	token := &auth.Principal{Source: auth.SourceToken, Actor: "token:ci", TokenID: "t1", Scopes: []string{"*", auth.ScopeSudo}}
	mcp := &auth.Principal{Source: auth.SourceMCP, Actor: "local", Scopes: []string{"*", auth.ScopeSudo}}
	session := &auth.Principal{Source: auth.SourceUI, Actor: "admin", SessionID: "s1", CSRFToken: "c1"}
	sudo := &auth.Principal{Source: auth.SourceUI, Actor: "admin", SessionID: "s1", CSRFToken: "c1", SudoUntil: later}
	remote := &auth.Principal{Source: auth.SourceUI, Actor: "admin@ctl", SessionID: "remote:ctl:s1", CSRFToken: "c1", SudoUntil: later, Remote: true}
	local := &auth.Principal{Source: auth.SourceCLI, Actor: "local", Scopes: []string{"*", auth.ScopeSudo}}
	forwardedCLI := &auth.Principal{Source: auth.SourceCLI, Actor: "local@ctl", Scopes: []string{"*", auth.ScopeSudo}, Remote: true}

	q := "?path=" + url.QueryEscape(cfg)
	dir := "?path=" + url.QueryEscape(filepath.Join(base, "data"))
	steps := []struct {
		name   string
		caller *auth.Principal
		method string
		path   string
		status int
		code   string
	}{
		{"token with sudo reads", token, http.MethodGet, "/files/content" + q, http.StatusForbidden, "protected"},
		{"token with sudo downloads", token, http.MethodGet, "/files/download" + q, http.StatusForbidden, "protected"},
		{"mcp on the socket reads", mcp, http.MethodGet, "/files/content" + q, http.StatusForbidden, "protected"},
		{"session without sudo reads", session, http.MethodGet, "/files/content" + q, http.StatusForbidden, "sudo_required"},
		{"session in sudo reads", sudo, http.MethodGet, "/files/content" + q, http.StatusOK, ""},
		{"session in sudo downloads", sudo, http.MethodGet, "/files/download" + q, http.StatusOK, ""},
		{"session in sudo downloads the directory", sudo, http.MethodGet, "/files/download" + dir, http.StatusForbidden, "protected"},
		{"controller session in sudo reads", remote, http.MethodGet, "/files/content" + q, http.StatusOK, ""},
		{"local socket reads", local, http.MethodGet, "/files/content" + q, http.StatusOK, ""},
		{"forwarded cli reads", forwardedCLI, http.MethodGet, "/files/content" + q, http.StatusForbidden, "protected"},
		{"session in sudo writes", sudo, http.MethodPut, "/files/content", http.StatusForbidden, "protected"},
	}
	audited := 0
	for _, step := range steps {
		caller = step.caller
		args := []any{api.CSRFHeader + ": c1"}
		if step.method == http.MethodPut {
			args = append(args, map[string]any{"path": cfg, "content": "x"})
		}
		res := tapi.Do(step.method, step.path, args...)
		if res.Code != step.status || (step.code != "" && !strings.Contains(res.Body.String(), `"code":"`+step.code+`"`)) {
			t.Fatalf("%s: %d %s", step.name, res.Code, res.Body.String())
		}
		if res.Code == http.StatusOK {
			audited++
		}
		var n int
		if err := st.DB.QueryRow("SELECT count(*) FROM audit_log WHERE target = ?", cfg).Scan(&n); err != nil || n != audited {
			t.Fatalf("%s: %d audited reads, want %d (%v)", step.name, n, audited, err)
		}
		if b, err := os.ReadFile(cfg); err != nil || string(b) != "secret: 1\n" {
			t.Fatalf("%s: config changed: %q %v", step.name, b, err)
		}
	}
}
