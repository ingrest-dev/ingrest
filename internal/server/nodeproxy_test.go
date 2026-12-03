package server

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
)

func TestNodeProxyRoutesAndAudits(t *testing.T) {
	s, _, st := guardStore(t)
	var where []string
	s.SetNodeRouter(func(id string) (http.Handler, bool) {
		if id != "n1" {
			return nil, false
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			where = append(where, "n1 "+r.Method+" "+r.URL.Path)
			if r.Header.Get("Upgrade") != "" {
				return
			}
			w.WriteHeader(http.StatusAccepted)
		}), true
	})
	h := s.nodeProxy(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		where = append(where, "local "+r.Method+" "+r.URL.Path)
		w.WriteHeader(http.StatusOK)
	}))
	ui := &auth.Principal{Source: auth.SourceUI, Actor: "admin", SessionID: "s1", CSRFToken: "csrf-1"}
	cli := &auth.Principal{Source: auth.SourceCLI, Actor: "root"}
	audited := func() string {
		t.Helper()
		rows, err := st.DB.QueryContext(t.Context(), "SELECT target, status, details FROM audit_log WHERE operation = 'nodeRequest' ORDER BY id")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		var out []string
		for rows.Next() {
			var target, details string
			var status int
			if err := rows.Scan(&target, &status, &details); err != nil {
				t.Fatal(err)
			}
			out = append(out, target+" "+strconv.Itoa(status)+" "+details)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return strings.Join(out, "|")
	}
	cases := []struct {
		name      string
		p         *auth.Principal
		method    string
		target    string
		header    map[string]string
		status    int
		code      string
		where     string
		auditTail string
	}{
		{"no node", ui, "GET", "/api/v1/sites", nil, 200, "", "local GET /api/v1/sites", ""},
		{"local node", ui, "POST", "/api/v1/sites", map[string]string{HeaderNode: "local"}, 200, "", "local POST /api/v1/sites", ""},
		{"controller only", ui, "POST", "/api/v1/tokens", map[string]string{HeaderNode: "n1"}, 200, "", "local POST /api/v1/tokens", ""},
		{"account stays home", ui, "GET", "/api/v1/account/sessions?node=n1", nil, 200, "", "local GET /api/v1/account/sessions", ""},
		{"no principal", nil, "GET", "/api/v1/sites", map[string]string{HeaderNode: "n1"}, 401, "unauthorized", "", ""},
		{"session without csrf", ui, "POST", "/api/v1/sites", map[string]string{HeaderNode: "n1"}, 403, "csrf", "", ""},
		{"session with a wrong csrf", ui, "DELETE", "/api/v1/sites/x", map[string]string{HeaderNode: "n1", api.CSRFHeader: "csrf-2"}, 403, "csrf", "", ""},
		{"unknown node", ui, "GET", "/api/v1/sites", map[string]string{HeaderNode: "n2"}, 404, "node_not_found", "", ""},
		{"read", ui, "GET", "/api/v1/sites", map[string]string{HeaderNode: "n1"}, 202, "", "n1 GET /api/v1/sites", ""},
		{"read by query", ui, "GET", "/api/v1/sites?node=n1", nil, 202, "", "n1 GET /api/v1/sites", ""},
		{"write", ui, "POST", "/api/v1/sites", map[string]string{HeaderNode: "n1", api.CSRFHeader: "csrf-1"}, 202, "", "n1 POST /api/v1/sites", `n1 202 {"method":"POST","path":"/api/v1/sites"}`},
		{"cli write needs no csrf", cli, "DELETE", "/api/v1/sites/x", map[string]string{HeaderNode: "n1"}, 202, "", "n1 DELETE /api/v1/sites/x", `n1 202 {"method":"DELETE","path":"/api/v1/sites/x"}`},
		{"upgrade", ui, "GET", "/api/v1/terminal", map[string]string{HeaderNode: "n1", "Upgrade": "websocket"}, 200, "", "n1 GET /api/v1/terminal", `n1 101 {"method":"GET","path":"/api/v1/terminal"}`},
		{"nodes list of n1", ui, "GET", "/api/v1/nodes/local", map[string]string{HeaderNode: "n1"}, 202, "", "n1 GET /api/v1/nodes/local", ""},
	}
	var trail []string
	for _, c := range cases {
		where = nil
		req := httptest.NewRequestWithContext(t.Context(), c.method, c.target, nil)
		for k, v := range c.header {
			req.Header.Set(k, v)
		}
		if c.p != nil {
			req = req.WithContext(auth.WithPrincipal(req.Context(), c.p))
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != c.status || c.code != "" && !strings.Contains(rec.Body.String(), `"code":"`+c.code+`"`) {
			t.Errorf("%s: %d %s, want %d %q", c.name, rec.Code, rec.Body.String(), c.status, c.code)
		}
		if got := strings.Join(where, ","); got != c.where {
			t.Errorf("%s: served by %q, want %q", c.name, got, c.where)
		}
		if c.auditTail != "" {
			trail = append(trail, c.auditTail)
		}
		if got := audited(); got != strings.Join(trail, "|") {
			t.Errorf("%s: node audit %q, want %q", c.name, got, strings.Join(trail, "|"))
		}
	}
}
