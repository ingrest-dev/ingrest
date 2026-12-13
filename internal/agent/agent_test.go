package agent

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/httpx"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func openStore(t testing.TB) *store.Store {
	t.Helper()
	st := storetest.Open(t)
	return st
}

func freeAddr(t testing.TB) string {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func TestPrincipalRoundtrip(t *testing.T) {
	sudo := time.Now().Add(5 * time.Minute).Truncate(time.Second)
	p := &auth.Principal{Source: auth.SourceUI, Actor: "admin", SessionID: "s1", Scopes: []string{"*"}, SudoUntil: sudo, IP: netip.MustParseAddr("10.0.0.5")}
	got, err := decodePrincipal(encodePrincipal(p), "ctl", "tok")
	if err != nil {
		t.Fatal(err)
	}
	if got.Actor != "admin@ctl" || got.SessionID != "remote:ctl:s1" || !got.Remote || got.CSRFToken != "tok" || !got.SudoUntil.Equal(sudo) || got.IP != p.IP || got.Source != auth.SourceUI {
		t.Fatalf("unexpected principal %+v", got)
	}
	tok, err := decodePrincipal(encodePrincipal(&auth.Principal{Source: auth.SourceToken, Actor: "ci", TokenID: "t1", Scopes: []string{"sites:read"}}), "ctl", "")
	if err != nil {
		t.Fatal(err)
	}
	if tok.TokenID != "remote:ctl:t1" || tok.SessionID != "" || !tok.SudoUntil.IsZero() || tok.IsSession() {
		t.Fatalf("unexpected token principal %+v", tok)
	}
	if got.TokenID != "" {
		t.Fatalf("a session principal got a token id %q", got.TokenID)
	}
	if _, err := decodePrincipal("", "ctl", ""); err == nil {
		t.Fatal("empty principal accepted")
	}
}

func TestParseJoinCode(t *testing.T) {
	for _, code := range []string{"", "igj_", "igj_!!", "abc", "igj_e30"} {
		if _, _, _, err := ParseJoinCode(code); err == nil {
			t.Fatalf("%q accepted", code)
		}
	}
}

func openStream(t *testing.T, ctx context.Context, ctl *Controller, id string) chan struct{} {
	t.Helper()
	h, ok := ctl.Proxy(id)
	if !ok {
		t.Fatal("no proxy")
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/stream", nil)
	req = req.WithContext(auth.WithPrincipal(req.Context(), &auth.Principal{Source: auth.SourceUI, Actor: "admin", SessionID: "s1"}))
	pr, pw := io.Pipe()
	rec := &streamRecorder{ResponseRecorder: httptest.NewRecorder(), started: pw}
	done := make(chan struct{})
	go func() {
		h.ServeHTTP(rec, req)
		close(done)
	}()
	buf := make([]byte, 1)
	if _, err := pr.Read(buf); err != nil {
		t.Fatal(err)
	}
	return done
}

type streamRecorder struct {
	*httptest.ResponseRecorder
	started *io.PipeWriter
	once    bool
}

func (r *streamRecorder) Flush() {
	r.ResponseRecorder.Flush()
	if !r.once {
		r.once = true
		go func() { _, _ = r.started.Write([]byte{1}) }()
	}
}

func waitClosed(t *testing.T, done chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("stream kept running")
	}
}

func TestLocalPath(t *testing.T) {
	for in, want := range map[string]bool{"/api/v1/files/uploads/x": true, "//evil": false, "https://evil": false, "/\\evil": false, "": false} {
		if localPath(in) != want {
			t.Errorf("localPath(%q) != %v", in, want)
		}
	}
}

func TestCleanName(t *testing.T) {
	for in, want := range map[string]string{"main": "main", " web-1.lan ": "web-1.lan", "admin@evil\n": "admin-evil", "\x00": "controller", "": "controller"} {
		if got := cleanName(in); got != want {
			t.Fatalf("%q: %q", in, got)
		}
	}
}

func TestProxyTimeoutFollowsTheOperation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	tr := &timedTransport{base: &http.Transport{ResponseHeaderTimeout: 50 * time.Millisecond}}
	defer tr.CloseIdleConnections()
	req := func(ctx context.Context) error {
		r, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := tr.RoundTrip(r)
		if err != nil {
			return err
		}
		return res.Body.Close()
	}
	if err := req(t.Context()); err == nil {
		t.Fatal("the short timeout must stay for ordinary calls")
	}
	if err := req(WithProxyTimeout(t.Context(), 5*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := req(WithProxyTimeout(t.Context(), 100*time.Millisecond)); err == nil {
		t.Fatal("the long timeout must still end")
	}
	for _, d := range []time.Duration{0, -time.Second} {
		if err := req(WithProxyTimeout(t.Context(), d)); err == nil {
			t.Fatalf("timeout %v must keep the short limit", d)
		}
	}
	if tr.base.ResponseHeaderTimeout != 50*time.Millisecond {
		t.Fatal("the shared transport changed")
	}
}

func TestTimedTransportReusesConnections(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	var conns atomic.Int32
	srv.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			conns.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()
	tr := &timedTransport{base: &http.Transport{}}
	defer tr.CloseIdleConnections()
	req := func(d time.Duration) error {
		ctx := t.Context()
		if d > 0 {
			ctx = WithProxyTimeout(ctx, d)
		}
		r, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
		if err != nil {
			return err
		}
		res, err := tr.RoundTrip(r)
		if err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, res.Body)
		return res.Body.Close()
	}
	steps := []struct {
		d     time.Duration
		conns int32
	}{
		{0, 1}, {0, 1}, {5 * time.Second, 2}, {5 * time.Second, 2}, {time.Second, 3}, {5 * time.Second, 3}, {0, 3}, {time.Second, 3},
	}
	for i, s := range steps {
		if err := req(s.d); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		if got := conns.Load(); got != s.conns {
			t.Fatalf("step %d (%v): %d connections, want %d", i, s.d, got, s.conns)
		}
	}
	tr.CloseIdleConnections()
	for i, d := range []time.Duration{0, 5 * time.Second, time.Second} {
		if err := req(d); err != nil {
			t.Fatal(err)
		}
		if got := conns.Load(); got != int32(4+i) {
			t.Fatalf("after close, %v: %d connections, want %d", d, got, 4+i)
		}
	}
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Go(func() {
			if err := req(time.Duration(1+i%3) * time.Second); err != nil {
				t.Error(err)
			}
		})
		if i%10 == 0 {
			wg.Go(tr.CloseIdleConnections)
		}
	}
	wg.Wait()
}

type cutConn struct {
	net.Conn
	cut    *atomic.Bool
	writes *atomic.Int32
}

func (c cutConn) Write(b []byte) (int, error) {
	if c.cut.Load() {
		c.writes.Add(1)
		return 0, errors.New("link cut")
	}
	return c.Conn.Write(b)
}

func TestRetryDoesNotWalkDeadConnections(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hold" {
			<-release
		}
	}))
	defer srv.Close()
	var cut atomic.Bool
	var writes, dials atomic.Int32
	tr := &http.Transport{MaxIdleConnsPerHost: 8, DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		if cut.Load() {
			dials.Add(1)
			return nil, errors.New("no route to host")
		}
		c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return cutConn{c, &cut, &writes}, nil
	}}
	defer tr.CloseIdleConnections()
	timed := &timedTransport{base: tr}
	get := func(path string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+path, nil)
		if err != nil {
			return nil, err
		}
		return timed.RoundTrip(req)
	}

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			res, err := get("/hold")
			if err != nil {
				t.Error(err)
				return
			}
			_, _ = io.Copy(io.Discard, res.Body)
			_ = res.Body.Close()
		})
	}
	time.Sleep(200 * time.Millisecond)
	close(release)
	wg.Wait()

	cut.Store(true)
	res, err := get("/after")
	if err == nil {
		_ = res.Body.Close()
		t.Fatal("request over a cut link succeeded")
	}
	if writes.Load() != 1 || dials.Load() != 1 {
		t.Fatalf("writes on dead connections %d, dials %d", writes.Load(), dials.Load())
	}
}

type pair struct {
	ctx     context.Context
	ag      *Agent
	ctl     *Controller
	node    string
	agentDB *store.Store
	ctlDB   *store.Store
	port    int
}

func startController(t testing.TB, st *store.Store) (*Controller, int) {
	t.Helper()
	return startControllerWith(t, st, nil)
}

func startControllerWith(t testing.TB, st *store.Store, onChange func(op, target string)) (*Controller, int) {
	t.Helper()
	ctl, err := NewController(ControllerDeps{Store: st, Dir: t.TempDir(), Name: func() string { return "main" }, Version: "ctl", Audit: audit.NewRecorder(st), OnChange: onChange})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ctl.Run(ctx)
	}()
	t.Cleanup(func() {
		stop()
		<-done
	})
	for range 5 {
		port := int(netip.MustParseAddrPort(freeAddr(t)).Port())
		if _, err := ctl.SetEndpoint(t.Context(), NodeEndpoint{Enabled: true, Port: port, Host: "127.0.0.1"}); err != nil {
			t.Fatal(err)
		}
		for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			if ctl.EndpointStatus(t.Context()).Listening {
				return ctl, port
			}
		}
	}
	t.Fatal("the endpoint never listened: every free port was taken before it bound")
	return nil, 0
}

func startAgent(t *testing.T, st *store.Store, dir string, inner http.Handler) *Agent {
	t.Helper()
	ag, err := NewAgent(AgentDeps{Store: st, Dir: dir, Inner: inner, Version: "test", Name: func() string { return "edge-host" }, Audit: audit.NewRecorder(st)})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ag.Run(ctx)
	}()
	t.Cleanup(func() {
		stop()
		<-done
	})
	waitFor(t, "agent", func() bool {
		ag.mu.Lock()
		defer ag.mu.Unlock()
		return ag.ctx != nil
	})
	return ag
}

func waitFor(t testing.TB, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func online(ctl *Controller, id string) func() bool {
	return func() bool {
		st, ok := ctl.Status(id)
		return ok && st.Online
	}
}

func join(t *testing.T, ag *Agent, ctl *Controller, name, nodeID string) string {
	t.Helper()
	jc, err := ctl.NewJoinCode(t.Context(), name, nodeID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ag.Join(t.Context(), jc.Code); err != nil {
		t.Fatal(err)
	}
	row, err := ctl.deps.Store.Q.GetNodeByFingerprint(t.Context(), ag.Fingerprint())
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "node online", online(ctl, row.ID))
	return row.ID
}

func newPair(t *testing.T, inner http.Handler) *pair {
	t.Helper()
	ctlDB, agentDB := openStore(t), openStore(t)
	ctl, port := startController(t, ctlDB)
	ag := startAgent(t, agentDB, t.TempDir(), inner)
	id := join(t, ag, ctl, "edge", "")
	return &pair{ctx: t.Context(), ag: ag, ctl: ctl, node: id, agentDB: agentDB, ctlDB: ctlDB, port: port}
}

func (p *pair) do(t *testing.T, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	h, ok := p.ctl.Proxy(p.node)
	if !ok {
		t.Fatal("no proxy")
	}
	req := httptest.NewRequestWithContext(p.ctx, method, path, nil)
	req = req.WithContext(auth.WithPrincipal(req.Context(), &auth.Principal{Source: auth.SourceUI, Actor: "admin", SessionID: "s1"}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestProxyKeepsTheBrowserOnTheNode(t *testing.T) {
	p := newPair(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=86400")
		switch r.URL.Path {
		case "/api/v1/files/uploads":
			w.Header().Set("Location", "/api/v1/files/uploads/u1")
			w.WriteHeader(http.StatusCreated)
		case "/api/v1/sites/x":
			w.Header().Set("Location", "/api/v1/tokens")
			w.WriteHeader(http.StatusTemporaryRedirect)
		case "/api/v1/sites/y":
			w.Header().Set("Location", "/api/v1/nodes/other")
			w.WriteHeader(http.StatusPermanentRedirect)
		case "/api/v1/sites/z":
			w.Header().Set("Location", "/api/v1/auth/logout")
			w.WriteHeader(http.StatusSeeOther)
		default:
			_, _ = io.WriteString(w, "secret")
		}
	}))
	for _, c := range []struct {
		method, path, location string
		status                 int
	}{
		{http.MethodPost, "/api/v1/files/uploads", "/api/v1/files/uploads/u1", http.StatusCreated},
		{http.MethodDelete, "/api/v1/sites/x", "", http.StatusTemporaryRedirect},
		{http.MethodPost, "/api/v1/sites/y", "", http.StatusPermanentRedirect},
		{http.MethodPost, "/api/v1/sites/z", "", http.StatusSeeOther},
		{http.MethodGet, "/api/v1/postgres/main/password", "", http.StatusOK},
	} {
		rec := p.do(t, c.method, c.path)
		if rec.Code != c.status || rec.Header().Get("Location") != c.location {
			t.Errorf("%s %s: %d Location %q, want %d %q", c.method, c.path, rec.Code, rec.Header().Get("Location"), c.status, c.location)
		}
		if got := rec.Header().Values("Cache-Control"); len(got) != 1 || got[0] != "no-store" {
			t.Errorf("%s %s: Cache-Control %q", c.method, c.path, got)
		}
	}
}

func TestUnreachableNodeHookDeniesOnce(t *testing.T) {
	st := openStore(t)
	ctl, err := NewController(ControllerDeps{Store: st, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Q.InsertNode(t.Context(), db.InsertNodeParams{ID: "n1", Name: "edge", Address: freeAddr(t), Fingerprint: strings.Repeat("0", 64), CreatedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := ctl.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	h, ok := ctl.Proxy("n1")
	if !ok {
		t.Fatal("no proxy")
	}
	ctx := auth.WithPrincipal(httpx.WithSoftDeny(t.Context()), &auth.Principal{Source: auth.SourceToken, Actor: "webhook"})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodPost, "/hooks/git/app1", strings.NewReader("{}")))
	if rec.Code != http.StatusNotFound || rec.Body.Len() != 0 {
		t.Fatalf("unreachable node hook: %d %q", rec.Code, rec.Body.String())
	}
}

type levelCounter struct {
	mu    sync.Mutex
	warns []string
}

func (h *levelCounter) Enabled(context.Context, slog.Level) bool { return true }
func (h *levelCounter) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *levelCounter) WithGroup(string) slog.Handler            { return h }
func (h *levelCounter) Handle(_ context.Context, r slog.Record) error {
	if r.Level >= slog.LevelWarn {
		h.mu.Lock()
		h.warns = append(h.warns, r.Message)
		h.mu.Unlock()
	}
	return nil
}

func TestOfflineNodeProxyAnswersWithoutWarnings(t *testing.T) {
	st := openStore(t)
	ctl, err := NewController(ControllerDeps{Store: st, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Q.InsertNode(t.Context(), db.InsertNodeParams{ID: "n1", Name: "edge", Address: freeAddr(t), Fingerprint: strings.Repeat("0", 64), CreatedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := ctl.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	h, ok := ctl.Proxy("n1")
	if !ok {
		t.Fatal("no proxy")
	}
	logs := &levelCounter{}
	prev := slog.Default()
	slog.SetDefault(slog.New(logs))
	defer slog.SetDefault(prev)
	ctx := auth.WithPrincipal(t.Context(), &auth.Principal{Source: auth.SourceCLI, Actor: "system", Scopes: []string{"postgres:read"}})
	for range 3 {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/postgres", nil))
		if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "node_unreachable") {
			t.Fatalf("offline node: %d %q", rec.Code, rec.Body.String())
		}
	}
	if len(logs.warns) != 0 {
		t.Fatalf("an offline node logged warnings: %v", logs.warns)
	}
}

func TestNameAndAddressEdges(t *testing.T) {
	long := strings.Repeat("a", 64)
	for in, want := range map[string]string{"azAZ09._-x": "azAZ09._-x", "a`{z@Z[0/9:": "a--z-Z-0-9", long: long, long + "b": "controller"} {
		if got := cleanName(in); got != want {
			t.Errorf("cleanName(%q) = %q, want %q", in, got, want)
		}
	}
	label := strings.Repeat("a", 63)
	host := strings.Join([]string{label, label, label, strings.Repeat("b", 61)}, ".")
	for in, want := range map[string]bool{
		"azAZ09.example": true, "a`z.example": false, "a{z.example": false, "a@z.example": false, "a[z.example": false,
		"a/z.example": false, "a:z.example": false, label + ".example": true, label + "a.example": false,
		host: true, host + "c": false, "-a.example": false, "a-.example": false, "a..example": false,
	} {
		if got := validHost(in); got != want {
			t.Errorf("validHost(%q) = %v, want %v", in, got, want)
		}
	}
	for in, want := range map[string]bool{"node.example:1": true, "node.example:65535": true, "node.example:0": false, "node.example:65536": false, ":443": false} {
		if got := validAddr(in) == nil; got != want {
			t.Errorf("validAddr(%q) ok = %v, want %v", in, got, want)
		}
	}
}
