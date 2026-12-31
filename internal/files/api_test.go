package files

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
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

func TestRealPathOverTheAPI(t *testing.T) {
	s, base := newTestService(t)
	st := storetest.Open(t)
	sudo := &auth.Principal{Source: auth.SourceCLI, Actor: "local", Scopes: []string{"*", auth.ScopeSudo}}
	mux := chi.NewMux()
	mux.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), sudo)))
		})
	})
	tapi := humatest.Wrap(t, humachi.New(mux, huma.DefaultConfig("t", "1")))
	Register(api.NewRegistry(tapi, audit.NewRecorder(st)), s, jobs.NewRunner(st, events.NewBroker(), 1))

	site, link := filepath.Join(base, "sites", "a"), filepath.Join(base, "sites", "a", "out")
	arc, src, gone := filepath.Join(site, "p.tar"), filepath.Join(site, "s.txt"), filepath.Join(site, "gone", "g.txt")
	if err := os.MkdirAll(filepath.Dir(gone), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{src, gone, filepath.Join(base, "other", "o1"), filepath.Join(base, "other", "o2")} {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	packEntries(t, arc, []linkEntry{{name: "x", body: "x"}})
	ids, err := s.Delete([]string{gone}, false, true, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Dir(gone)); err != nil {
		t.Fatal(err)
	}
	for _, l := range []string{link, filepath.Dir(gone)} {
		if err := os.Symlink(filepath.Join(base, "other"), l); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		method, path string
		body         map[string]any
	}{
		{http.MethodPut, "/files/content", map[string]any{"path": filepath.Join(link, "w"), "content": "x", "create": true}},
		{http.MethodPost, "/files/mkdir", map[string]any{"path": filepath.Join(link, "d")}},
		{http.MethodPost, "/files/mkdir", map[string]any{"path": filepath.Join(link, "e", "f"), "parents": true}},
		{http.MethodPost, "/files/copy", map[string]any{"from": src, "to": filepath.Join(link, "c")}},
		{http.MethodPost, "/files/move", map[string]any{"from": src, "to": filepath.Join(link, "m")}},
		{http.MethodPost, "/files/fetch", map[string]any{"url": "https://example.com/f", "path": filepath.Join(link, "f")}},
		{http.MethodPost, "/files/archive", map[string]any{"paths": []string{arc}, "dest": filepath.Join(link, "a.zip"), "format": "zip"}},
		{http.MethodPost, "/files/extract", map[string]any{"path": arc, "dest": link}},
		{http.MethodPost, "/files/trash/" + ids[0] + "/restore", nil},
		{http.MethodPost, "/files/chmod", map[string]any{"paths": []string{filepath.Join(link, "o1"), filepath.Join(link, "o2")}, "mode": "0600"}},
		{http.MethodPost, "/files/chown", map[string]any{"paths": []string{filepath.Join(link, "o1")}, "group": strconv.Itoa(os.Getgid())}},
		{http.MethodPost, "/files/move", map[string]any{"from": filepath.Join(link, "o1"), "to": filepath.Join(site, "o1")}},
		{http.MethodPost, "/files/move", map[string]any{"from": filepath.Join(link, "o2"), "to": filepath.Join(link, "o3")}},
		{http.MethodPost, "/files/delete", map[string]any{"paths": []string{filepath.Join(link, "o3")}}},
	} {
		do := func(path string) (int, url.Values, string) {
			var args []any
			if c.body != nil {
				args = append(args, c.body)
			}
			res := tapi.Do(c.method, path, args...)
			var p struct {
				Code   string
				Errors []struct{ Value string }
			}
			_ = json.Unmarshal(res.Body.Bytes(), &p)
			reals := url.Values{}
			for _, e := range p.Errors {
				if p.Code == "linked_path" {
					reals.Add("real_path", e.Value)
				}
			}
			return res.Code, reals, res.Body.String()
		}
		code, reals, out := do(c.path)
		if code != http.StatusConflict || len(reals) == 0 {
			t.Fatalf("%s: %d %s", c.path, code, out)
		}
		if code, _, out := do(c.path + "?" + reals.Encode()); code >= 300 {
			t.Fatalf("%s confirmed: %d %s", c.path, code, out)
		}
	}
}

func TestPurgingSecretsOverTheAPI(t *testing.T) {
	s, base := newTestService(t)
	st := storetest.Open(t)
	var caller *auth.Principal
	mux := chi.NewMux()
	mux.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), caller)))
		})
	})
	tapi := humatest.Wrap(t, humachi.New(mux, huma.DefaultConfig("t", "1")))
	Register(api.NewRegistry(tapi, audit.NewRecorder(st)), s, jobs.NewRunner(st, events.NewBroker(), 1))
	env := filepath.Join(base, "sites", ".env")
	if err := os.WriteFile(env, []byte("k=v"), 0o600); err != nil {
		t.Fatal(err)
	}
	ids, err := s.Delete([]string{env}, false, true, "admin")
	if err != nil {
		t.Fatal(err)
	}
	session := &auth.Principal{Source: auth.SourceUI, Actor: "admin", SessionID: "s1", CSRFToken: "c1"}
	sudo := &auth.Principal{Source: auth.SourceUI, Actor: "admin", SessionID: "s1", CSRFToken: "c1", SudoUntil: time.Now().Add(time.Hour)}
	for i, step := range []struct {
		caller *auth.Principal
		path   string
		status int
		left   int
	}{
		{session, "/files/trash/" + ids[0], http.StatusForbidden, 1},
		{session, "/files/trash", http.StatusForbidden, 1},
		{sudo, "/files/trash/" + ids[0], http.StatusNoContent, 0},
		{session, "/files/trash", http.StatusOK, 0},
	} {
		caller = step.caller
		res := tapi.Do(http.MethodDelete, step.path, api.CSRFHeader+": c1")
		if res.Code != step.status || step.status == http.StatusForbidden && !strings.Contains(res.Body.String(), `"code":"sudo_required"`) {
			t.Fatalf("step %d: %d %s", i, res.Code, res.Body.String())
		}
		if items, err := s.Trash(); err != nil || len(items) != step.left {
			t.Fatalf("step %d: %d items left (%v)", i, len(items), err)
		}
	}
}
