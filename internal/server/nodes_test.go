package server

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/agent"
	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/httpx/httpxtest"

	"github.com/go-chi/chi/v5"
)

func TestNodeLocal(t *testing.T) {
	cases := map[string]bool{
		"/api/v1/nodes":              true,
		"/api/v1/nodes/abc":          true,
		"/api/v1/auth/login":         true,
		"/api/v1/account":            true,
		"/api/v1/tokens/scopes":      true,
		"/api/v1/agent/join-codes":   true,
		"/api/v1/oauth/grants":       true,
		"/api/v1/oauth/requests/x":   true,
		"/api/openapi.json":          true,
		"/mcp":                       true,
		"/assets/app.js":             true,
		"/api/v1/sites":              false,
		"/api/v1/ws":                 false,
		"/api/v1/nodesx":             false,
		"/api/v1/nodes/local":        false,
		"/api/v1/containers/x/stats": false,
	}
	for path, want := range cases {
		if got := NodeLocal(path); got != want {
			t.Errorf("NodeLocal(%q) = %v, want %v", path, got, want)
		}
	}
}

func TestRemoteHandlerControllerOnly(t *testing.T) {
	s := &Server{apiMux: chi.NewRouter(), mounts: map[string]http.Handler{}}
	s.apiMux.HandleFunc("/*", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	h := s.RemoteHandler()
	for path, want := range map[string]int{
		"/api/v1/tokens":                    http.StatusNotFound,
		"/api/v1/agent/join-codes":          http.StatusNotFound,
		"/api/v1/nodes":                     http.StatusNotFound,
		"/api/v1/oauth/requests/r1/approve": http.StatusNotFound,
		"/mcp":                              http.StatusNotFound,
		"/api/v1/sites":                     http.StatusTeapot,
		"/api/v1/nodes/local":               http.StatusTeapot,
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, nil))
		if rec.Code != want {
			t.Errorf("%s: status %d, want %d", path, rec.Code, want)
		}
	}
}

func TestNodeHookForwardsOnlyWebhooks(t *testing.T) {
	s, _ := newGuardServer(t)
	var got []string
	var who *auth.Principal
	s.SetNodeRouter(func(id string) (http.Handler, bool) {
		if id != "n1" {
			return nil, false
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got = append(got, r.Method+" "+r.URL.Path)
			who = auth.PrincipalFrom(r.Context())
			w.WriteHeader(http.StatusAccepted)
		}), true
	})
	h := s.Handler()
	call := func(method, path string) int {
		rec := httptest.NewRecorder()
		if httpxtest.Aborted(h, rec, httptest.NewRequestWithContext(context.Background(), method, path, strings.NewReader("{}"))) {
			return 0
		}
		return rec.Code
	}
	if code := call(http.MethodPost, "/hooks/node/n1/hooks/git/abc"); code != http.StatusAccepted {
		t.Fatalf("delivery: %d", code)
	}
	if len(got) != 1 || got[0] != "POST /hooks/git/abc" {
		t.Fatalf("forwarded %v", got)
	}
	if who == nil || who.Actor == "" || len(who.Scopes) != 0 {
		t.Fatalf("principal %+v", who)
	}
	for _, c := range [][2]string{
		{http.MethodPost, "/hooks/node/n1/api/v1/sites"},
		{http.MethodPost, "/hooks/node/n1/hooks/git/../../api/v1/sites"},
		{http.MethodPost, "/hooks/node/n1/hooks/stack/abc"},
		{http.MethodPost, "/hooks/node/n1/hooks/stacks/abc"},
		{http.MethodPost, "/hooks/node/other/hooks/git/abc"},
		{http.MethodGet, "/hooks/node/n1/hooks/git/abc"},
	} {
		if code := call(c[0], c[1]); code == http.StatusAccepted {
			t.Fatalf("%v went through", c)
		}
	}
	if len(got) != 1 {
		t.Fatalf("forwarded %v", got)
	}
}

func TestNodeHookReachesTheNodeHooks(t *testing.T) {
	ctl, _ := newGuardServer(t)
	node, _ := newGuardServer(t)
	var got []string
	hook := func(kind string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			got = append(got, kind+" "+r.URL.Path+" "+r.Header.Get("X-Hub-Signature-256")+" "+string(body))
			w.WriteHeader(http.StatusAccepted)
		})
	}
	node.MountPublic("/hooks/git/*", hook("git"))
	node.MountPublic("/.well-known/oauth-authorization-server/x", hook("oauth"))
	node.apiMux.HandleFunc("/*", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	remote := node.RemoteHandler()
	ctl.SetNodeRouter(func(id string) (http.Handler, bool) { return remote, id == "n1" })
	h := ctl.Handler()
	call := func(method, path string) int {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(`{"ref":"refs/heads/main"}`))
		req.Header.Set("X-Hub-Signature-256", "sha256=abc")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := call(http.MethodPost, "/hooks/node/n1/hooks/git/app1"); code != http.StatusAccepted {
		t.Fatalf("git hook through the node: %d", code)
	}
	want := []string{
		`git /hooks/git/app1 sha256=abc {"ref":"refs/heads/main"}`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("node got %q", got)
	}
	direct := func(method, path string) int {
		rec := httptest.NewRecorder()
		remote.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), method, path, nil))
		return rec.Code
	}
	for path, code := range map[string]int{
		"/.well-known/oauth-authorization-server/x": http.StatusNotFound,
		"/hooks/git/../api/v1/sites":                http.StatusNotFound,
		"/hooks/gitx/a":                             http.StatusNotFound,
		"/api/v1/sites":                             http.StatusTeapot,
		"/api/v1/tokens":                            http.StatusNotFound,
	} {
		if got := direct(http.MethodPost, path); got != code {
			t.Errorf("remote %s: %d, want %d", path, got, code)
		}
	}
	if got := direct(http.MethodGet, "/hooks/git/app1"); got == http.StatusAccepted {
		t.Fatal("a GET reached the hook")
	}
	if len(got) != 1 {
		t.Fatalf("extra deliveries %q", got)
	}
}

func TestNodeHookGivesUpBeforeTheProvider(t *testing.T) {
	s, _ := newGuardServer(t)
	defer func(d time.Duration) { nodeHookTimeout = d }(nodeHookTimeout)
	nodeHookTimeout = 100 * time.Millisecond
	s.SetNodeRouter(func(string) (http.Handler, bool) {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
			w.WriteHeader(http.StatusBadGateway)
		}), true
	})
	start := time.Now()
	rec := httptest.NewRecorder()
	httpxtest.Aborted(s.Handler(), rec, httptest.NewRequestWithContext(context.Background(), http.MethodPost, NodeHookPrefix+"n1/hooks/git/x", strings.NewReader("{}")))
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("an unreachable node held the webhook for %s", took)
	}
}

func TestRemoteHandlerServesWildcardMounts(t *testing.T) {
	s := &Server{apiMux: chi.NewRouter(), mounts: map[string]http.Handler{}}
	s.apiMux.HandleFunc("/*", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	mount := func(code int) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) })
	}
	s.Mount("/api/v1/files/uploads", mount(http.StatusCreated))
	s.Mount("/api/v1/files/uploads/*", mount(http.StatusNoContent))
	h := s.RemoteHandler()
	for _, c := range []struct {
		method, path string
		want         int
	}{
		{http.MethodPost, "/api/v1/files/uploads", http.StatusCreated},
		{http.MethodHead, "/api/v1/files/uploads/u1", http.StatusNoContent},
		{http.MethodPatch, "/api/v1/files/uploads/u1", http.StatusNoContent},
		{http.MethodDelete, "/api/v1/files/uploads/u1", http.StatusNoContent},
		{http.MethodGet, "/api/v1/sites", http.StatusTeapot},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), c.method, c.path, nil))
		if rec.Code != c.want {
			t.Errorf("%s %s: %d, want %d", c.method, c.path, rec.Code, c.want)
		}
	}
}

func TestLocalStreamsEndWithTheirToken(t *testing.T) {
	defer func(d time.Duration) { recheckEvery = d }(recheckEvery)
	recheckEvery = 20 * time.Millisecond
	s, a := newGuardServer(t)
	ended := make(chan string, 4)
	s.Mount("/guard-stream", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			ended <- r.Header.Get("X-Name") + " ended"
		case <-time.After(time.Second):
			ended <- r.Header.Get("X-Name") + " kept"
		}
	}))
	h := s.Handler()
	open := func(name string) string {
		raw, tok, err := a.CreateToken(t.Context(), auth.TokenSpec{Name: name, Scopes: []string{"events:read"}})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/guard-stream", nil)
		req.Header.Set("Authorization", "Bearer "+raw)
		req.Header.Set("X-Name", name)
		go h.ServeHTTP(httptest.NewRecorder(), req)
		return tok.ID
	}
	gone := open("gone")
	open("kept")
	time.Sleep(10 * recheckEvery)
	select {
	case got := <-ended:
		t.Fatalf("%s before any revocation", got)
	default:
	}
	if err := a.DeleteToken(t.Context(), gone); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"gone ended", "kept kept"} {
		if got := <-ended; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
}

func TestExecuteOnNodeRoutesArgsLikeLocal(t *testing.T) {
	routes := func(s *Server, got *[]string) {
		s.apiMux.Put("/things/{id}", func(w http.ResponseWriter, r *http.Request) {
			*got = append(*got, "update "+chi.URLParam(r, "id"))
		})
		s.apiMux.Put("/things/{id}/hba", func(w http.ResponseWriter, r *http.Request) {
			*got = append(*got, "hba "+chi.URLParam(r, "id"))
		})
	}
	ctl, _ := newGuardServer(t)
	node, _ := newGuardServer(t)
	var local, remote []string
	routes(ctl, &local)
	routes(node, &remote)
	rh := node.RemoteHandler()
	ctl.SetNodeRouter(func(id string) (http.Handler, bool) { return rh, id == "n1" })
	p := &auth.Principal{Source: auth.SourceMCP, Actor: "mcp", Scopes: []string{"*"}}
	for i, arg := range []string{"pg1", "pg1/hba", "pg1%2Fhba", "a b", "ü/hba", "pg1/hba/x", "x?y#z"} {
		target := "/things/" + url.PathEscape(arg)
		for _, n := range []string{"", "n1"} {
			if _, _, err := ctl.Execute(t.Context(), p, api.Call{Method: http.MethodPut, Target: target, Node: n}); err != nil {
				t.Fatal(err)
			}
		}
		if len(local) != i+1 || len(remote) != i+1 || remote[i] != local[i] || !strings.HasPrefix(remote[i], "update ") {
			t.Fatalf("%q: local %q, node %q", arg, local, remote)
		}
	}
}

func TestExecuteOnNodeKeepsTheProxyTimeout(t *testing.T) {
	s, _ := newGuardServer(t)
	type in struct {
		ID string `path:"id"`
	}
	api.Register(s.Registry(), api.Op{ID: "slowThing", Method: http.MethodPost, Path: "/slow/{id}", Tag: "Test", Scope: "test:write", ProxyTimeout: 5 * time.Minute},
		func(context.Context, *in) (*struct{}, error) { return nil, nil })
	var got []time.Duration
	s.SetNodeRouter(func(id string) (http.Handler, bool) {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			d, _ := agent.ProxyTimeoutFrom(r.Context())
			got = append(got, d)
			w.WriteHeader(http.StatusOK)
		}), id == "n1"
	})
	p := &auth.Principal{Source: auth.SourceMCP, Actor: "mcp", Scopes: []string{"*"}}
	for _, target := range []string{"/slow/a", "/sites"} {
		if _, _, err := s.Execute(t.Context(), p, api.Call{Method: http.MethodPost, Target: target, Node: "n1"}); err != nil {
			t.Fatal(err)
		}
	}
	if len(got) != 2 || got[0] != 5*time.Minute || got[1] != 0 {
		t.Fatalf("proxy timeouts %v", got)
	}
}
