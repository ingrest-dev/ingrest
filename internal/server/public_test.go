package server

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/httpx/httpxtest"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
	"github.com/ingrest-dev/ingrest/internal/tlsutil"
)

func publicRig(t *testing.T) (*Server, string) {
	t.Helper()
	s, a := newGuardServer(t)
	api.Register(s.Registry(), api.Op{ID: "guardRead", Method: http.MethodGet, Path: "/guard-read", Scope: "sites:read"},
		func(context.Context, *struct{}) (*struct{}, error) { return nil, nil })
	s.MountPublic("/hooks/git/*", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusAccepted) }))
	s.MountPublic("/.well-known/oauth-authorization-server/guard-entry", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	raw, _, err := a.CreateToken(t.Context(), auth.TokenSpec{Name: "ci", Scopes: []string{"sites:read"}})
	if err != nil {
		t.Fatal(err)
	}
	return s, raw
}

type call struct {
	method, path  string
	token, cookie string
	entered       bool
	want          int
}

func run(t *testing.T, s *Server, h http.Handler, step string, calls []call) {
	t.Helper()
	for _, c := range calls {
		req := httptest.NewRequestWithContext(t.Context(), c.method, c.path, nil)
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}
		if c.cookie != "" {
			req.AddCookie(&http.Cookie{Name: SessionCookie, Value: c.cookie})
		}
		if c.entered {
			req.AddCookie(&http.Cookie{Name: EntryCookie, Value: s.entryToken()})
		}
		rec := httptest.NewRecorder()
		got := 0
		if !httpxtest.Aborted(h, rec, req) {
			got = rec.Code
		}
		if got != c.want {
			t.Errorf("%s: %s %s token=%v entered=%v: %d, want %d", step, c.method, c.path, c.token != "", c.entered, got, c.want)
		}
	}
}

func TestPublicHandlerServesOnlyExternalClients(t *testing.T) {
	s, token := publicRig(t)
	h := s.PublicHandler()
	run(t, s, h, "port off", []call{
		{method: http.MethodPost, path: "/hooks/git/app1", want: 0},
		{method: http.MethodGet, path: "/api/v1/guard-read", token: token, want: 0},
	})
	s.pub.on.Store(true)
	s.pub.port.Store(41234)
	run(t, s, h, "public", []call{
		{method: http.MethodPost, path: "/hooks/git/app1", want: http.StatusAccepted},
		{method: http.MethodGet, path: "/.well-known/oauth-authorization-server/guard-entry", want: http.StatusOK},
		{method: http.MethodGet, path: "/api/v1/guard-read", token: token, want: http.StatusNoContent},
		{method: http.MethodGet, path: "/guard-entry/mcp", want: http.StatusTeapot},
		{method: http.MethodGet, path: "/api/v1/guard-read", want: 0},
		{method: http.MethodGet, path: "/api/v1/guard-read", token: "igt_bogus", want: http.StatusUnauthorized},
		{method: http.MethodPost, path: "/guard-entry/mcp", token: "igt_bogus", want: http.StatusUnauthorized},
		{method: http.MethodGet, path: "/api/v1/guard-read", cookie: "s1", entered: true, want: 0},
		{method: http.MethodPost, path: "/api/v1/auth/login", token: token, want: 0},
		{method: http.MethodGet, path: "/api/v1/auth/status", token: token, want: 0},
		{method: http.MethodGet, path: "/", want: 0},
		{method: http.MethodGet, path: "/", entered: true, want: 0},
		{method: http.MethodGet, path: "/guard-entry", want: 0},
		{method: http.MethodGet, path: "/api/openapi.json", token: token, want: http.StatusOK},
		{method: http.MethodGet, path: "/api/openapi.json", want: 0},
		{method: http.MethodGet, path: "/guard-raw", entered: true, want: 0},
	})
	old := httptest.NewRequestWithContext(context.WithValue(t.Context(), http.LocalAddrContextKey, &net.TCPAddr{Port: 41233}), http.MethodPost, "/hooks/git/app1", nil)
	if !httpxtest.Aborted(h, httptest.NewRecorder(), old) {
		t.Fatal("a connection to the previous public port is still served")
	}
	cur := httptest.NewRequestWithContext(context.WithValue(t.Context(), http.LocalAddrContextKey, &net.TCPAddr{Port: 41234}), http.MethodPost, "/hooks/git/app1", nil)
	rec := httptest.NewRecorder()
	if httpxtest.Aborted(h, rec, cur) || rec.Code != http.StatusAccepted {
		t.Fatalf("the current public port refused a hook: %d", rec.Code)
	}
}

func TestPublicLimitAnswersOnlyServedRoutes(t *testing.T) {
	s, token := publicRig(t)
	s.pub.on.Store(true)
	s.pub.port.Store(41234)
	s.pub.limiter = newIPLimiter(0.0001, 1)
	h := s.PublicHandler()
	silent := []call{
		{method: http.MethodGet, path: "/", want: 0},
		{method: http.MethodGet, path: "/", entered: true, want: 0},
		{method: http.MethodGet, path: "/guard-entry", want: 0},
		{method: http.MethodGet, path: "/api/v1/guard-read", want: 0},
		{method: http.MethodGet, path: "/api/v1/auth/status", token: token, want: 0},
		{method: http.MethodPost, path: "/api/v1/auth/login", token: token, want: 0},
		{method: http.MethodGet, path: "/assets/app.js", want: 0},
		{method: http.MethodPut, path: "/whatever", want: 0},
	}
	run(t, s, h, "under the limit", append(slices.Clone(silent), call{method: http.MethodGet, path: "/api/v1/guard-read", token: token, want: http.StatusNoContent}))
	for _, c := range []call{
		{method: http.MethodPost, path: "/hooks/git/app1", want: http.StatusTooManyRequests},
		{method: http.MethodGet, path: "/.well-known/oauth-authorization-server/guard-entry", want: http.StatusTooManyRequests},
		{method: http.MethodGet, path: "/api/v1/guard-read", token: token, want: http.StatusTooManyRequests},
		{method: http.MethodPost, path: "/guard-entry/mcp", token: token, want: http.StatusTooManyRequests},
		{method: http.MethodPost, path: "/hooks/node/n1/hooks/git/x", want: http.StatusTooManyRequests},
	} {
		run(t, s, h, "over the limit", append(slices.Clone(silent), c))
	}
}

func TestMainHandlerFollowsThePublicPort(t *testing.T) {
	s, token := publicRig(t)
	main := s.Handler()
	both := []call{
		{method: http.MethodGet, path: "/", entered: true, want: http.StatusOK},
		{method: http.MethodGet, path: "/guard-entry", want: http.StatusFound},
	}
	steps := []struct {
		name string
		addr string
		more []call
	}{
		{"off", "", []call{
			{method: http.MethodGet, path: "/whatever", want: 0},
			{method: http.MethodPost, path: "/api/v1/guard-read", want: 0},
			{method: http.MethodPost, path: "/hooks/git/app1", want: http.StatusAccepted},
			{method: http.MethodGet, path: "/api/v1/guard-read", token: token, want: http.StatusNoContent},
			{method: http.MethodGet, path: "/guard-entry/mcp", want: http.StatusTeapot},
		}},
		{"on", ":1", []call{
			{method: http.MethodPost, path: "/hooks/git/app1", want: 0},
			{method: http.MethodPost, path: "/hooks/node/n1/hooks/git/x", want: 0},
			{method: http.MethodGet, path: "/api/v1/guard-read", token: token, want: 0},
			{method: http.MethodGet, path: "/api/v1/guard-read", token: token, entered: true, want: 0},
			{method: http.MethodGet, path: "/guard-entry/mcp", want: 0},
			{method: http.MethodGet, path: "/.well-known/oauth-authorization-server/guard-entry", want: 0},
		}},
		{"off again", "", []call{
			{method: http.MethodPost, path: "/hooks/git/app1", want: http.StatusAccepted},
			{method: http.MethodGet, path: "/api/v1/guard-read", token: token, want: http.StatusNoContent},
		}},
	}
	for _, st := range steps {
		if err := s.SetPublic(st.addr, nil, false); err != nil {
			t.Fatal(err)
		}
		if s.PublicOn() != (st.addr != "") {
			t.Fatalf("%s: on=%v", st.name, s.PublicOn())
		}
		run(t, s, main, st.name, append(append([]call{}, both...), st.more...))
	}
}

func TestPublicPortRebindsAndSwapsCertificates(t *testing.T) {
	s, _ := publicRig(t)
	dir := t.TempDir()
	s.cfg.PublicTLS.Cert, s.cfg.PublicTLS.Key = filepath.Join(dir, "own.pem"), filepath.Join(dir, "own.key")
	if err := tlsutil.GenerateNeutral(s.cfg.PublicTLS.Cert, s.cfg.PublicTLS.Key); err != nil {
		t.Fatal(err)
	}
	defer s.runPublic(t.Context())()
	servedTo := func(name string) []byte {
		t.Helper()
		d := tls.Dialer{Config: &tls.Config{InsecureSkipVerify: true, ServerName: name}} //nolint:gosec
		c, err := d.DialContext(t.Context(), "tcp", pubAddr(t, s))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		return c.(*tls.Conn).ConnectionState().PeerCertificates[0].Raw
	}
	served := func() []byte { return servedTo("hooks.example.com") }
	if err := s.SetPublic("127.0.0.1:0", nil, false); err != nil {
		t.Fatal(err)
	}
	first := pubAddr(t, s)
	own := served()
	kept, err := dial(t, first)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = kept.Close() }()
	if err := s.SetPublic("localhost:0", nil, false); err != nil {
		t.Fatal(err)
	}
	_ = kept.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := kept.Read(make([]byte, 1)); errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal("a connection to the old public address stays open after a rebind")
	}
	if conn, err := dial(t, first); err == nil {
		_ = conn.Close()
		t.Fatal("the old address still answers after a rebind")
	}
	domainCert, domainKey := filepath.Join(dir, "d.pem"), filepath.Join(dir, "d.key")
	if err := tlsutil.GenerateSelfSigned(domainCert, domainKey, []string{"hooks.example.com"}, 3600e9); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPublicCert(domainCert, domainKey); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(served(), own) || bytes.Equal(servedTo("HOOKS.example.com."), own) {
		t.Fatal("the domain certificate is not served")
	}
	for _, name := range []string{"", "127.0.0.1", "other.example.com", "example.com", "hooks.example.com.evil"} {
		if !bytes.Equal(servedTo(name), own) {
			t.Fatalf("SNI %q got the domain certificate", name)
		}
	}
	if err := s.SetPublicCert("", ""); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(served(), own) {
		t.Fatal("the own certificate is not back")
	}
	if err := s.SetPublic("", nil, false); err != nil {
		t.Fatal(err)
	}
	if s.PublicOn() || len(s.pub.ls.open) > 0 {
		t.Fatal("the public port is still on")
	}
}

func dial(t *testing.T, addr string) (*tls.Conn, error) {
	d := tls.Dialer{Config: &tls.Config{InsecureSkipVerify: true}} //nolint:gosec
	c, err := d.DialContext(t.Context(), "tcp", addr)
	if err != nil {
		return nil, err
	}
	return c.(*tls.Conn), nil
}

func TestRateLimitIsSilentBeforeTheGate(t *testing.T) {
	s, token := publicRig(t)
	s.limiter = newIPLimiter(0.0001, 1)
	main := s.Handler()
	for _, step := range []struct {
		name   string
		public string
		calls  []call
	}{
		{"off", "", []call{
			{method: http.MethodGet, path: "/", want: 0},
			{method: http.MethodGet, path: "/whatever", want: 0},
			{method: http.MethodGet, path: "/", entered: true, want: http.StatusTooManyRequests},
			{method: http.MethodGet, path: "/api/v1/guard-read", token: token, want: http.StatusTooManyRequests},
			{method: http.MethodGet, path: "/api/v1/guard-read", token: "igt_bogus", want: 0},
			{method: http.MethodGet, path: "/whatever", token: "x", want: 0},
			{method: http.MethodPost, path: "/hooks/git/app1", want: 0},
			{method: http.MethodPost, path: "/hooks/git/unknown", want: 0},
			{method: http.MethodPost, path: "/hooks/node/n1/hooks/git/x", want: 0},
			{method: http.MethodPost, path: "/hooks/git/app1", token: "x", want: 0},
			{method: http.MethodPost, path: "/hooks/node/n1/hooks/git/x", token: "x", want: 0},
			{method: http.MethodGet, path: "/guard-entry", token: "x", want: 0},
			{method: http.MethodGet, path: "/guard-entry/mcp", want: http.StatusTooManyRequests},
			{method: http.MethodGet, path: "/api/v1/guard-read", token: token, want: http.StatusTooManyRequests},
		}},
		{"on", ":1", []call{
			{method: http.MethodGet, path: "/", want: 0},
			{method: http.MethodGet, path: "/", entered: true, want: http.StatusTooManyRequests},
			{method: http.MethodGet, path: "/api/v1/guard-read", token: token, want: 0},
			{method: http.MethodGet, path: "/api/v1/guard-read", token: "igt_bogus", want: 0},
			{method: http.MethodPost, path: "/hooks/git/app1", want: 0},
			{method: http.MethodGet, path: "/guard-entry/mcp", want: 0},
		}},
		{"off again", "", []call{
			{method: http.MethodGet, path: "/api/v1/guard-read", token: "igt_bogus", want: 0},
			{method: http.MethodGet, path: "/api/v1/guard-read", token: token, want: http.StatusTooManyRequests},
			{method: http.MethodPost, path: "/hooks/git/app1", want: 0},
		}},
	} {
		if err := s.SetPublic(step.public, nil, false); err != nil {
			t.Fatal(err)
		}
		run(t, s, main, step.name, step.calls)
	}
}

func TestPublicPortThatCannotBindLeavesRoutesOnTheMainPort(t *testing.T) {
	s, token := publicRig(t)
	taken, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	if err := s.SetPublic(taken.Addr().String(), nil, false); err != nil {
		t.Fatal(err)
	}
	defer s.runPublic(t.Context())()
	if s.PublicOn() || s.PublicAddr() != taken.Addr().String() {
		t.Fatalf("on=%v addr=%q", s.PublicOn(), s.PublicAddr())
	}
	run(t, s, s.Handler(), "fallback", []call{
		{method: http.MethodPost, path: "/hooks/git/app1", want: http.StatusAccepted},
		{method: http.MethodGet, path: "/api/v1/guard-read", token: token, want: http.StatusNoContent},
	})
}

func TestPublicPortFamilyOnTheSamePort(t *testing.T) {
	s, _ := publicRig(t)
	dir := t.TempDir()
	s.cfg.PublicTLS.Cert, s.cfg.PublicTLS.Key = filepath.Join(dir, "own.pem"), filepath.Join(dir, "own.key")
	if err := tlsutil.GenerateNeutral(s.cfg.PublicTLS.Cert, s.cfg.PublicTLS.Key); err != nil {
		t.Fatal(err)
	}
	defer s.runPublic(t.Context())()
	if err := s.SetPublic(":0", nil, false); err != nil {
		t.Fatal(err)
	}
	port := portOf(pubAddr(t, s))
	reach := func(host string) bool {
		conn, err := dial(t, net.JoinHostPort(host, port))
		if err == nil {
			_ = conn.Close()
		}
		return err == nil
	}
	v6 := reach("::1")
	for _, step := range []struct {
		addr     string
		v4, v6ok bool
	}{
		{"0.0.0.0:" + port, true, false},
		{"[::]:" + port, false, v6},
		{":" + port, true, v6},
	} {
		if err := s.SetPublic(step.addr, nil, false); err != nil {
			t.Fatalf("%s: %v", step.addr, err)
		}
		if !s.PublicOn() || portOf(pubAddr(t, s)) != port {
			t.Fatalf("%s: listening on %v", step.addr, pubAddr(t, s))
		}
		if got := reach("127.0.0.1"); got != step.v4 {
			t.Fatalf("%s: IPv4 reachable %v", step.addr, got)
		}
		if v6 {
			if got := reach("::1"); got != step.v6ok {
				t.Fatalf("%s: IPv6 reachable %v", step.addr, got)
			}
		}
	}
}

func TestPublicEdgeSocketServesThePublicRoutes(t *testing.T) {
	s, token := publicRig(t)
	h := edgeClient(s.PublicHandler())
	s.pub.on.Store(true)
	s.pub.port.Store(41234)
	send := func(method, path, bearer string, entered bool) (int, int) {
		t.Helper()
		ctx := context.WithValue(t.Context(), http.LocalAddrContextKey, &net.UnixAddr{Name: "/run/ingrest/upstreams/ingrest-panel-public.sock", Net: "unix"})
		req := httptest.NewRequestWithContext(ctx, method, path, nil)
		req.Header.Set("X-Real-IP", "203.0.113.7")
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		if entered {
			req.AddCookie(&http.Cookie{Name: EntryCookie, Value: s.entryToken()})
		}
		rec := httptest.NewRecorder()
		if httpxtest.Aborted(h, rec, req) {
			t.Fatalf("%s %s: aborted behind the edge, nginx would answer 502", method, path)
		}
		return rec.Code, rec.Body.Len()
	}
	for _, c := range []struct {
		method, path, token string
		entered             bool
		want                int
	}{
		{http.MethodPost, "/hooks/git/app1", "", false, http.StatusAccepted},
		{http.MethodGet, "/api/v1/guard-read", token, false, http.StatusNoContent},
		{http.MethodGet, "/.well-known/oauth-authorization-server/guard-entry", "", false, http.StatusOK},
		{http.MethodGet, "/", "", true, http.StatusNotFound},
		{http.MethodGet, "/guard-entry", "", false, http.StatusNotFound},
		{http.MethodGet, "/api/v1/guard-read", "", false, http.StatusNotFound},
	} {
		code, size := send(c.method, c.path, c.token, c.entered)
		if code != c.want || code == http.StatusNotFound && size != 0 {
			t.Errorf("%s %s: %d (%d bytes), want %d", c.method, c.path, code, size, c.want)
		}
	}
	s.pub.on.Store(false)
	if code, _ := send(http.MethodPost, "/hooks/git/app1", "", false); code != http.StatusNotFound {
		t.Fatalf("public address off: the edge socket still serves a hook: %d", code)
	}
}

func TestPublicEdgeOnlySequence(t *testing.T) {
	s, token := publicRig(t)
	dir := t.TempDir()
	s.cfg.PublicTLS.Cert, s.cfg.PublicTLS.Key = filepath.Join(dir, "own.pem"), filepath.Join(dir, "own.key")
	if err := tlsutil.GenerateNeutral(s.cfg.PublicTLS.Cert, s.cfg.PublicTLS.Key); err != nil {
		t.Fatal(err)
	}
	defer s.runPublic(t.Context())()
	pub, main := s.PublicHandler(), s.Handler()
	viaSocket := func(step string, want int) {
		t.Helper()
		ctx := context.WithValue(t.Context(), http.LocalAddrContextKey, &net.UnixAddr{Name: "pub.sock", Net: "unix"})
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/hooks/git/app1", nil)
		req.Header.Set("X-Real-IP", "203.0.113.7")
		rec := httptest.NewRecorder()
		if httpxtest.Aborted(edgeClient(pub), rec, req) || rec.Code != want {
			t.Fatalf("%s: edge socket hook %d, want %d", step, rec.Code, want)
		}
	}
	viaPort := func(step, port string) bool {
		t.Helper()
		n, _ := strconv.Atoi(port)
		ctx := context.WithValue(t.Context(), http.LocalAddrContextKey, &net.TCPAddr{Port: n})
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/hooks/git/app1", nil)
		return !httpxtest.Aborted(pub, httptest.NewRecorder(), req)
	}
	if err := s.SetPublic("127.0.0.1:0", nil, false); err != nil {
		t.Fatal(err)
	}
	addr := pubAddr(t, s)
	port := portOf(addr)
	if err := s.SetPublic(addr, nil, false); err != nil {
		t.Fatal(err)
	}
	steps := []struct {
		name        string
		addr        string
		closed      bool
		on, listens bool
		edge        int
		mainHook    int
		mainBearer  int
	}{
		{"open", addr, false, true, true, http.StatusAccepted, 0, 0},
		{"closed", addr, true, true, false, http.StatusAccepted, 0, 0},
		{"closed again", addr, true, true, false, http.StatusAccepted, 0, 0},
		{"reopened", addr, false, true, true, http.StatusAccepted, 0, 0},
		{"closed before off", addr, true, true, false, http.StatusAccepted, 0, 0},
		{"off", "", false, false, false, http.StatusNotFound, http.StatusAccepted, http.StatusNoContent},
	}
	for _, st := range steps {
		if err := s.SetPublic(st.addr, nil, st.closed); err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
		if s.PublicOn() != st.on || s.PublicClosed() != st.closed || s.PublicAddr() != st.addr {
			t.Fatalf("%s: on=%v closed=%v addr=%q", st.name, s.PublicOn(), s.PublicClosed(), s.PublicAddr())
		}
		conn, err := dial(t, addr)
		if err == nil {
			_ = conn.Close()
		}
		if (err == nil) != st.listens {
			t.Fatalf("%s: port listens %v", st.name, err == nil)
		}
		if got := viaPort(st.name, port); got != st.listens {
			t.Fatalf("%s: a request on the port served %v", st.name, got)
		}
		viaSocket(st.name, st.edge)
		run(t, s, main, st.name, []call{
			{method: http.MethodPost, path: "/hooks/git/app1", want: st.mainHook},
			{method: http.MethodGet, path: "/api/v1/guard-read", token: token, want: st.mainBearer},
		})
	}
}

func TestMainEdgeSocketMarksRequests(t *testing.T) {
	var seen []bool
	mark := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { seen = append(seen, ViaEdge(r.Context())) })
	for _, h := range []http.Handler{edgeClient(viaEdge(mark)), edgeClient(mark), mark} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/panel/access/confirm", nil)
		req.Header.Set("X-Real-IP", "203.0.113.7")
		h.ServeHTTP(httptest.NewRecorder(), req)
	}
	if !slices.Equal(seen, []bool{true, false, false}) {
		t.Fatalf("edge marks %v: only the panel edge socket proves the domain", seen)
	}
}

func TestPrefixedRoutesFollowTheAddress(t *testing.T) {
	s, token := publicRig(t)
	const pub = "/PublicPath12345"
	s.cfg.PublicPath = pub
	s.MountPrefixed(func(p string) map[string]http.Handler {
		ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
		return map[string]http.Handler{"/.well-known/as" + p: ok, p + "/oauth/token": ok}
	})
	main, public := s.Handler(), s.PublicHandler()
	if err := s.SetPublic(":1", nil, false); err != nil {
		t.Fatal(err)
	}
	s.pub.port.Store(0)
	run(t, s, public, "public on, public port", []call{
		{method: http.MethodGet, path: "/.well-known/as" + pub, want: http.StatusOK},
		{method: http.MethodPost, path: pub + "/oauth/token", want: http.StatusOK},
		{method: http.MethodPost, path: pub + "/mcp", want: http.StatusTeapot},
		{method: http.MethodGet, path: "/.well-known/as/guard-entry", want: 0},
		{method: http.MethodPost, path: "/guard-entry/oauth/token", want: 0},
		{method: http.MethodPost, path: "/guard-entry/mcp", want: 0},
		{method: http.MethodPost, path: "/hooks/git/app1", want: http.StatusAccepted},
		{method: http.MethodGet, path: "/api/v1/guard-read", token: token, want: http.StatusNoContent},
	})
	run(t, s, main, "public on, main port", []call{
		{method: http.MethodGet, path: "/.well-known/as/guard-entry", want: 0},
		{method: http.MethodGet, path: "/.well-known/as" + pub, want: 0},
		{method: http.MethodPost, path: pub + "/mcp", want: 0},
	})
	if err := s.SetPublic("", nil, false); err != nil {
		t.Fatal(err)
	}
	run(t, s, main, "public off, main port", []call{
		{method: http.MethodGet, path: "/.well-known/as/guard-entry", want: http.StatusOK},
		{method: http.MethodPost, path: "/guard-entry/oauth/token", want: http.StatusOK},
		{method: http.MethodPost, path: "/guard-entry/mcp", want: http.StatusTeapot},
		{method: http.MethodGet, path: "/.well-known/as" + pub, want: 0},
		{method: http.MethodPost, path: pub + "/oauth/token", want: 0},
		{method: http.MethodPost, path: pub + "/mcp", want: 0},
	})
	run(t, s, public, "public off, public port", []call{
		{method: http.MethodGet, path: "/.well-known/as" + pub, want: 0},
	})
}

func TestPublicEdgeOnlyStartsClosed(t *testing.T) {
	st := storetest.Open(t)
	box, err := secrets.New(make([]byte, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		listen   string
		edgeOnly bool
		closed   bool
	}{
		{":8443", true, true},
		{":8443", false, false},
		{"", true, false},
	} {
		cfg := config.Default()
		cfg.EntryPath = "/guard-entry"
		cfg.PublicListen, cfg.PublicEdgeOnly = c.listen, c.edgeOnly
		a, err := auth.NewService(cfg, st, box)
		if err != nil {
			t.Fatal(err)
		}
		s, err := New(cfg, a, box, audit.NewRecorder(st), fstest.MapFS{"index.html": {Data: []byte("<head>ui")}})
		if err != nil {
			t.Fatal(err)
		}
		if s.PublicClosed() != c.closed {
			t.Errorf("listen %q edge only %v: closed %v", c.listen, c.edgeOnly, s.PublicClosed())
		}
	}
}

func pubAddr(t *testing.T, s *Server) string {
	t.Helper()
	s.pub.mu.Lock()
	defer s.pub.mu.Unlock()
	for _, ln := range s.pub.ls.open {
		return ln.Addr().String()
	}
	t.Fatal("the public port listens nowhere")
	return ""
}

func TestPublicPortListensOnInterfaces(t *testing.T) {
	s, _ := publicRig(t)
	dir := t.TempDir()
	s.cfg.PublicTLS.Cert, s.cfg.PublicTLS.Key = filepath.Join(dir, "own.pem"), filepath.Join(dir, "own.key")
	if err := tlsutil.GenerateNeutral(s.cfg.PublicTLS.Cert, s.cfg.PublicTLS.Key); err != nil {
		t.Fatal(err)
	}
	taken, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	free, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(free.Addr().(*net.TCPAddr).Port)
	_ = free.Close()
	defer s.runPublic(t.Context())()
	addr := "0.0.0.0:" + port
	steps := []struct {
		name      string
		addr      string
		ifaces    []string
		closed    bool
		listening []string
		on, fails bool
	}{
		{name: "every interface", addr: addr, listening: []string{addr}, on: true},
		{name: "interface not up yet", addr: addr, ifaces: []string{"nope0"}, listening: []string{}},
		{name: "loopback only", addr: addr, ifaces: []string{"lo"}, listening: []string{addr + "@lo"}, on: true},
		{name: "loopback and a missing one", addr: addr, ifaces: []string{"lo", "nope0"}, listening: []string{addr + "@lo"}, on: true},
		{name: "taken port keeps the old binds", addr: taken.Addr().String(), listening: []string{addr + "@lo"}, on: true, fails: true},
		{name: "closed to the web server", addr: addr, ifaces: []string{"lo"}, closed: true, listening: []string{}, on: true},
		{name: "every interface again", addr: addr, listening: []string{addr}, on: true},
		{name: "off", listening: []string{}},
	}
	var bound []string
	var live *tls.Conn
	for _, step := range steps {
		if step.fails {
			c, derr := dial(t, "127.0.0.1:"+port)
			if derr != nil {
				t.Fatalf("%s: %v", step.name, derr)
			}
			defer func() { _ = c.Close() }()
			live = c
		}
		err := s.SetPublic(step.addr, step.ifaces, step.closed)
		if errors.Is(err, syscall.EPERM) {
			t.Skip("SO_BINDTODEVICE needs CAP_NET_RAW here")
		}
		if (err != nil) != step.fails {
			t.Fatalf("%s: %v", step.name, err)
		}
		if got := s.PublicListening(); !slices.Equal(got, step.listening) {
			t.Fatalf("%s: listening %v, want %v", step.name, got, step.listening)
		}
		if s.PublicOn() != step.on {
			t.Fatalf("%s: on %v", step.name, s.PublicOn())
		}
		switch {
		case step.fails:
		case step.closed || step.addr == "":
			bound = nil
		default:
			bound = step.ifaces
		}
		if got := s.PublicInterfaces(); !slices.Equal(got, bound) {
			t.Fatalf("%s: interfaces %v, want %v", step.name, got, bound)
		}
		if live != nil {
			_ = live.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
			var ne net.Error
			if _, rerr := live.Read(make([]byte, 1)); !errors.As(rerr, &ne) || !ne.Timeout() {
				t.Fatalf("%s: a connection on the old port was closed: %v", step.name, rerr)
			}
			_ = live.Close()
			live = nil
		}
	}
}

func TestPublicBindErrorsBesideOpenOnes(t *testing.T) {
	inUse := &net.OpError{Op: "listen", Err: syscall.EADDRINUSE}
	for _, c := range []struct {
		errs []error
		bad  bool
	}{
		{nil, false},
		{[]error{ifaceMissing("wg0")}, false},
		{[]error{ifaceMissing("wg0"), inUse}, true},
		{[]error{inUse}, true},
	} {
		if err := failed(c.errs); (err != nil) != c.bad {
			t.Fatalf("%v: %v", c.errs, err)
		}
	}
}

func TestPublicPortMovesAwayFromABindThatNeverOpened(t *testing.T) {
	s, _ := publicRig(t)
	dir := t.TempDir()
	s.cfg.PublicTLS.Cert, s.cfg.PublicTLS.Key = filepath.Join(dir, "own.pem"), filepath.Join(dir, "own.key")
	if err := tlsutil.GenerateNeutral(s.cfg.PublicTLS.Cert, s.cfg.PublicTLS.Key); err != nil {
		t.Fatal(err)
	}
	listen := func() net.Listener {
		ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		return ln
	}
	taken := listen()
	defer taken.Close()
	free, next := listen(), listen()
	freeAddr, nextAddr := free.Addr().String(), next.Addr().String()
	_ = free.Close()
	_ = next.Close()
	defer s.runPublic(t.Context())()
	s.pub.mu.Lock()
	s.pub.addr = freeAddr
	s.pub.ls.want = []string{taken.Addr().String(), freeAddr}
	s.pub.ls.reconcile()
	s.pub.settle()
	s.pub.mu.Unlock()
	if got := s.PublicListening(); !slices.Equal(got, []string{freeAddr}) {
		t.Fatalf("start: listening %v", got)
	}
	steps := []struct {
		name      string
		addr      string
		ifaces    []string
		fails     bool
		listening []string
	}{
		{name: "away from the dead bind", addr: nextAddr, listening: []string{nextAddr}},
		{name: "onto the taken port", addr: taken.Addr().String(), fails: true, listening: []string{nextAddr}},
		{name: "back to the freed port", addr: freeAddr, listening: []string{freeAddr}},
		{name: "loopback interface on the same port", addr: "0.0.0.0:" + portOf(freeAddr), ifaces: []string{"lo"}, listening: []string{"0.0.0.0:" + portOf(freeAddr) + "@lo"}},
		{name: "away again", addr: nextAddr, listening: []string{nextAddr}},
	}
	for _, step := range steps {
		err := s.SetPublic(step.addr, step.ifaces, false)
		if errors.Is(err, syscall.EPERM) {
			t.Skip("SO_BINDTODEVICE needs CAP_NET_RAW here")
		}
		if (err != nil) != step.fails {
			t.Fatalf("%s: %v", step.name, err)
		}
		s.pub.mu.Lock()
		want := slices.Clone(s.pub.ls.want)
		s.pub.mu.Unlock()
		if got := s.PublicListening(); !slices.Equal(got, step.listening) || !slices.Equal(want, step.listening) || !s.PublicOn() {
			t.Fatalf("%s: listening %v, want set %v, on %v", step.name, got, want, s.PublicOn())
		}
	}
}
