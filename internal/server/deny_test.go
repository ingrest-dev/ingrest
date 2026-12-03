package server

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/httpx"
	"github.com/ingrest-dev/ingrest/internal/httpx/httpxtest"
)

func TestUngatedRequestsGetNoAnswer(t *testing.T) {
	s, _ := newGuardServer(t)
	s.MountPublic("/hooks/git/*", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { httpx.Deny(w, r) }))
	for _, h2 := range []bool{false, true} {
		srv := httptest.NewUnstartedServer(s.Handler())
		srv.EnableHTTP2 = h2
		srv.StartTLS()
		hc := srv.Client()
		if h2 {
			hc.Transport.(*http.Transport).ForceAttemptHTTP2 = true
		}
		hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		call := func(method, path string, cookie bool) (int, string, error) {
			req, _ := http.NewRequestWithContext(t.Context(), method, srv.URL+path, nil)
			if cookie {
				req.AddCookie(&http.Cookie{Name: EntryCookie, Value: s.entryToken()})
			}
			resp, err := hc.Do(req)
			if err != nil {
				return 0, "", err
			}
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			if h2 && resp.ProtoMajor != 2 {
				t.Fatalf("h2 was not negotiated: %s", resp.Proto)
			}
			return resp.StatusCode, resp.Header.Get("Strict-Transport-Security") + string(b), nil
		}
		for _, c := range []struct{ method, path string }{
			{http.MethodGet, "/"},
			{http.MethodGet, "/api/v1/auth/status"},
			{http.MethodGet, "/assets/app.js"},
			{http.MethodPost, "/hooks/git/unknown"},
			{http.MethodPost, "/hooks/node/n1/hooks/git/x"},
			{http.MethodPut, "/whatever"},
		} {
			if code, got, err := call(c.method, c.path, false); err == nil {
				t.Errorf("h2=%v %s %s answered %d %q", h2, c.method, c.path, code, got)
			}
		}
		if code, _, err := call(http.MethodGet, "/guard-entry", false); err != nil || code != http.StatusFound {
			t.Errorf("h2=%v entry: %d %v", h2, code, err)
		}
		if code, _, err := call(http.MethodPost, "/api/v1/guard", true); err != nil || code == 0 {
			t.Errorf("h2=%v entered request: %d %v", h2, code, err)
		}
		srv.Close()
	}
}

func TestEdgeGetsAnEmptyNotFound(t *testing.T) {
	s, _ := newGuardServer(t)
	h := edgeClient(s.Handler())
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	req.Header.Set("X-Real-IP", "203.0.113.7")
	rec := httptest.NewRecorder()
	if httpxtest.Aborted(h, rec, req) {
		t.Fatal("the edge would answer 502 on an aborted request")
	}
	if rec.Code != http.StatusNotFound || rec.Body.Len() != 0 {
		t.Fatalf("edge: %d %q", rec.Code, rec.Body.String())
	}
}

func TestEdgeDenialsLookAlike(t *testing.T) {
	s, _ := newGuardServer(t)
	s.MountPublic("/hooks/git/*", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { httpx.Deny(w, r) }))
	h := edgeClient(viaEdge(s.Handler()))
	answer := func(ip, method, path string) string {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), method, path, nil)
		req.Header.Set("X-Real-IP", ip)
		rec := httptest.NewRecorder()
		if httpxtest.Aborted(h, rec, req) {
			t.Fatalf("%s %s aborted behind the edge", method, path)
		}
		return fmt.Sprintf("%d %v %q", rec.Code, rec.Header(), rec.Body.String())
	}
	want := fmt.Sprintf("%d %v %q", http.StatusNotFound, http.Header{"Content-Length": {"0"}}, "")
	for _, step := range []struct {
		allow []string
		ip    string
	}{
		{nil, "203.0.113.7"},
		{[]string{"198.51.100.0/24"}, "203.0.113.7"},
		{[]string{"198.51.100.0/24"}, "198.51.100.9"},
		{[]string{"2001:db8::/32"}, "2001:db8::5"},
		{nil, "2001:db8::5"},
	} {
		var set *httpx.PrefixSet
		if step.allow != nil {
			set = httpx.NewPrefixSet(prefixes(t, step.allow...))
		}
		s.SetAllow(set)
		for _, c := range []struct{ method, path string }{
			{http.MethodGet, "/"},
			{http.MethodGet, "/api/v1/auth/status"},
			{http.MethodPost, "/hooks/git/unknown"},
			{http.MethodGet, "/assets/app.js"},
		} {
			if got := answer(step.ip, c.method, c.path); got != want {
				t.Errorf("allow %v from %s, %s %s: %s, want %s", step.allow, step.ip, c.method, c.path, got, want)
			}
		}
	}
}

func prefixes(t *testing.T, cidrs ...string) []netip.Prefix {
	t.Helper()
	out := make([]netip.Prefix, 0, len(cidrs))
	for _, c := range cidrs {
		out = append(out, netip.MustParsePrefix(c))
	}
	return out
}
