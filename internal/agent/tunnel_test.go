package agent

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
	"golang.org/x/time/rate"

	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/httpx"
	"github.com/ingrest-dev/ingrest/internal/httpx/httpxtest"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func echoInner() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := auth.PrincipalFrom(r.Context())
		if p == nil || r.Header.Get(HeaderPrincipal) != "" || r.Header.Get("Cookie") != "" || strings.Contains(r.Header.Get(HeaderCSRF), "secret") {
			http.Error(w, "bad", http.StatusTeapot)
			return
		}
		switch r.URL.Path {
		case "/stream":
			w.WriteHeader(http.StatusOK)
			_ = http.NewResponseController(w).Flush()
			<-r.Context().Done()
			return
		case "/hooks/git/unknown":
			httpx.Deny(w, r)
			return
		case "/hooks/git/app1":
			body, _ := io.ReadAll(r.Body)
			_, _ = io.WriteString(w, p.Actor+" "+r.Header.Get("X-Hub-Signature-256")+" "+r.URL.RawQuery+" "+string(body))
			return
		case "/ws":
			if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
				http.Error(w, "no upgrade", http.StatusBadRequest)
				return
			}
			c, rw, err := http.NewResponseController(w).Hijack()
			if err != nil {
				return
			}
			defer c.Close()
			_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
			_ = rw.Flush()
			line, _ := rw.ReadString('\n')
			_, _ = rw.WriteString("echo " + line)
			_ = rw.Flush()
			_, _ = rw.ReadString('\n')
			return
		}
		w.Header().Set("Set-Cookie", "__Host-ingrest-session=evil; Path=/; Secure")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Location", "https://evil.example/")
		w.Header().Set("X-Total", "1")
		_, _ = io.WriteString(w, p.Actor+" "+r.URL.Path+" "+r.URL.RawQuery)
	})
}

func asAdmin(r *http.Request) *http.Request {
	return r.WithContext(auth.WithPrincipal(r.Context(), &auth.Principal{Source: auth.SourceUI, Actor: "admin", SessionID: "s1"}))
}

func TestTunnelProxiesThroughTheAgent(t *testing.T) {
	p := newPair(t, echoInner())
	ctx := p.ctx
	if st, ok := p.ctl.Status(p.node); !ok || !st.Online || st.Version != "test" {
		t.Fatalf("status %+v", st)
	}
	row, err := p.ctlDB.Q.GetNode(ctx, p.node)
	if err != nil || row.Name != "edge" || row.Address != "127.0.0.1" || row.Fingerprint != p.ag.Fingerprint() {
		t.Fatalf("node row %+v %v", row, err)
	}
	h, _ := p.ctl.Proxy(p.node)
	req := asAdmin(httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/sites?node="+p.node+"&q=x", nil))
	req.Header.Set("Cookie", "s=secret")
	req.Header.Set(HeaderCSRF, "secret")
	req.Header.Set(HeaderNode, p.node)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "admin@main /api/v1/sites q=x" {
		t.Fatalf("proxy %d %q", rec.Code, rec.Body.String())
	}
	if hd := rec.Header(); hd.Get("Set-Cookie") != "" || hd.Get("Access-Control-Allow-Origin") != "" || hd.Get("Location") != "" || hd.Get("X-Total") != "1" {
		t.Fatalf("proxied headers %v", hd)
	}

	hookReq := httptest.NewRequestWithContext(ctx, http.MethodPost, "/hooks/git/app1?token=t1", strings.NewReader(`{"ref":"main"}`))
	hookReq.Header.Set("X-Hub-Signature-256", "sha256=abc")
	hookReq.Header.Set("Authorization", "Bearer igt_x")
	hookReq = hookReq.WithContext(auth.WithPrincipal(hookReq.Context(), &auth.Principal{Source: auth.SourceToken, Actor: "webhook"}))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, hookReq)
	if rec.Code != http.StatusOK || rec.Body.String() != `webhook@main sha256=abc token=t1 {"ref":"main"}` {
		t.Fatalf("hook through the agent %d %q", rec.Code, rec.Body.String())
	}
	unknown := httptest.NewRequestWithContext(auth.WithPrincipal(ctx, &auth.Principal{Source: auth.SourceToken, Actor: "webhook"}), http.MethodPost, "/hooks/git/unknown", strings.NewReader("{}"))
	rec = httptest.NewRecorder()
	if !httpxtest.Aborted(h, rec, unknown) {
		t.Fatalf("an unknown hook on the node answered %d %q", rec.Code, rec.Body.String())
	}
	var pr auth.Principal
	pr.Source, pr.Actor = auth.SourceUI, "admin"
	for range 20 {
		if err := p.ctl.Do(ctx, p.node, &pr, http.MethodGet, "/api/v1/sites", nil, nil, time.Second); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWebSocketThroughTheTunnel(t *testing.T) {
	p := newPair(t, echoInner())
	h, _ := p.ctl.Proxy(p.node)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Sec-WebSocket-Protocol", "ingrest")
		h.ServeHTTP(w, asAdmin(r))
	}))
	defer srv.Close()
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = io.WriteString(conn, "GET /ws HTTP/1.1\r\nHost: x\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
	br := bufio.NewReader(conn)
	res, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusSwitchingProtocols || res.Header.Get("Sec-WebSocket-Protocol") != "ingrest" {
		t.Fatalf("upgrade %d %v", res.StatusCode, res.Header)
	}
	_, _ = io.WriteString(conn, "hello\n")
	line, err := br.ReadString('\n')
	if err != nil || line != "echo hello\n" {
		t.Fatalf("echo %q %v", line, err)
	}
}

func TestJoinRevokeRejoinRemoveSequence(t *testing.T) {
	ctlDB, agentDB := openStore(t), openStore(t)
	ctl, _ := startController(t, ctlDB)
	ag := startAgent(t, agentDB, t.TempDir(), echoInner())
	ctx := t.Context()
	check := func(step string, nodes, controllers int, up bool) {
		t.Helper()
		rows, _ := ctlDB.Q.ListNodes(ctx)
		if len(rows)-1 != nodes {
			t.Fatalf("%s: %d remote nodes, want %d", step, len(rows)-1, nodes)
		}
		st, err := ag.Status(ctx)
		if err != nil || len(st.Controllers) != controllers {
			t.Fatalf("%s: agent controllers %+v %v", step, st, err)
		}
		if controllers > 0 {
			waitFor(t, step+" link", func() bool {
				st, _ := ag.Status(ctx)
				return st.Controllers[0].Connected == up
			})
		}
	}

	id := join(t, ag, ctl, "edge", "")
	check("join", 1, 1, true)
	stream := openStream(t, ctx, ctl, id)

	st, _ := ag.Status(ctx)
	if _, err := ag.Revoke(ctx, st.Controllers[0].ID); err != nil {
		t.Fatal(err)
	}
	waitClosed(t, stream)
	check("revoke", 1, 0, false)
	waitFor(t, "offline after revoke", func() bool { return !online(ctl, id)() })
	if rec := (&pair{ctx: ctx, ctl: ctl, node: id}).do(t, http.MethodGet, "/x"); rec.Code != http.StatusBadGateway {
		t.Fatalf("proxy after revoke %d", rec.Code)
	}

	again := join(t, ag, ctl, "", id)
	if again != id {
		t.Fatalf("reconnect made a new node %s", again)
	}
	check("rejoin", 1, 1, true)
	stream = openStream(t, ctx, ctl, id)

	if _, left, err := ctl.Remove(ctx, id); err != nil || !left {
		t.Fatalf("remove %v %v", left, err)
	}
	waitClosed(t, stream)
	check("remove", 0, 0, false)
	if _, ok := ctl.Proxy(id); ok {
		t.Fatal("proxy after remove")
	}
	if _, _, err := ctl.Remove(ctx, store.LocalNode); err == nil {
		t.Fatal("removed the local node")
	}

	id = join(t, ag, ctl, "edge", "")
	check("join again", 1, 1, true)
}

func TestJoinCodes(t *testing.T) {
	ctlDB, agentDB := openStore(t), openStore(t)
	ctl, port := startController(t, ctlDB)
	ag := startAgent(t, agentDB, t.TempDir(), echoInner())
	ctx := t.Context()
	if _, err := ctl.NewJoinCode(ctx, store.LocalNode, ""); err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Fatalf("reserved name: %v", err)
	}
	jc, err := ctl.NewJoinCode(ctx, "edge", "")
	if err != nil {
		t.Fatal(err)
	}
	addr, fp, _, err := ParseJoinCode(jc.Code)
	if err != nil || addr != netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(port)).String() || fp != ctl.Fingerprint() {
		t.Fatalf("code %s %s %v", addr, fp, err)
	}
	if _, err := ag.Join(ctx, joinCodeFor(t, addr, fp, "wrong")); err == nil || !strings.Contains(err.Error(), "invalid") {
		t.Fatalf("wrong secret: %v", err)
	}
	if _, err := ag.Join(ctx, joinCodeFor(t, addr, strings.Repeat("a", 64), "x")); err == nil {
		t.Fatal("joined a controller with another fingerprint")
	}
	if _, err := ag.Join(ctx, jc.Code); err != nil {
		t.Fatal(err)
	}
	if _, err := ag.Join(ctx, jc.Code); err == nil {
		t.Fatal("join code reused")
	}
	if _, err := ctl.NewJoinCode(ctx, "edge", ""); err == nil {
		t.Fatal("a second node with the same name")
	}
	other := startAgent(t, openStore(t), t.TempDir(), echoInner())
	jc2, err := ctl.NewJoinCode(ctx, "edge2", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ctl.SetEndpoint(ctx, NodeEndpoint{Enabled: false, Port: port, Host: "127.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := other.Join(ctx, jc2.Code); err == nil {
		t.Fatal("joined while the endpoint is off")
	}
	if _, err := ctl.NewJoinCode(ctx, "edge3", ""); !errors.Is(err, ErrEndpointOff) {
		t.Fatalf("code with the endpoint off: %v", err)
	}
	if _, err := ctl.SetEndpoint(ctx, NodeEndpoint{Enabled: true, Port: port, Host: "127.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "endpoint back", func() bool { return ctl.EndpointStatus(ctx).Listening })
	if _, err := other.Join(ctx, jc2.Code); err == nil {
		t.Fatal("a code survived turning the endpoint off")
	}
	row, err := ctlDB.Q.GetNodeByFingerprint(ctx, ag.Fingerprint())
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "agent reconnects after the endpoint comes back", online(ctl, row.ID))
	self := startAgent(t, openStore(t), t.TempDir(), echoInner())
	self.deps.Self = ctl.Fingerprint
	jc3, _ := ctl.NewJoinCode(ctx, "self", "")
	if _, err := self.Join(ctx, jc3.Code); !errors.Is(err, ErrSelf) {
		t.Fatalf("self join: %v", err)
	}
}

func TestUnknownAgentGetsNoTunnel(t *testing.T) {
	p := newPair(t, echoInner())
	stranger, err := LoadIdentity(t.TempDir(), "ingrest-agent")
	if err != nil {
		t.Fatal(err)
	}
	addr := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(p.port)).String()
	for range 3 {
		conn, err := (&tls.Dialer{Config: tunnelTLS(stranger, p.ctl.Fingerprint(), tunnelALPN)}).DialContext(p.ctx, "tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		if _, err := conn.Read(make([]byte, 1)); err == nil {
			t.Fatal("the controller kept a tunnel from an unknown agent")
		}
		_ = conn.Close()
	}
	var n int
	if err := p.ctlDB.DB.QueryRowContext(p.ctx, `SELECT count(*) FROM audit_log WHERE operation = 'nodeConnect' AND status = 403`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("rejected tunnels audited %d times %v, want once a minute", n, err)
	}
	if _, err := (&tls.Dialer{Config: tunnelTLS(stranger, strings.Repeat("b", 64), tunnelALPN)}).DialContext(p.ctx, "tcp", addr); err == nil {
		t.Fatal("the agent accepted a controller with another fingerprint")
	}
}

func TestNewSessionWins(t *testing.T) {
	p := newPair(t, echoInner())
	first, _ := p.ctl.Status(p.node)
	if first.ConnectedAt.IsZero() {
		t.Fatal("no connection time for a connected node")
	}
	stream := openStream(t, p.ctx, p.ctl, p.node)
	twin := startAgent(t, openStore(t), p.ag.deps.Dir, echoInner())
	if twin.Fingerprint() != p.ag.Fingerprint() {
		t.Fatal("twin has another identity")
	}
	ctlRow, _ := p.agentDB.Q.ListAgentControllers(p.ctx)
	if err := twin.deps.Store.Q.InsertAgentController(p.ctx, dbController(ctlRow[0])); err != nil {
		t.Fatal(err)
	}
	twin.Refresh(p.ctx)
	waitClosed(t, stream)
	waitFor(t, "twin serves", func() bool { return p.do(t, http.MethodGet, "/x").Code == http.StatusOK })
	if st, _ := p.ctl.Status(p.node); !st.ConnectedAt.After(first.ConnectedAt) {
		t.Fatalf("connection time %v did not move past %v for the new session", st.ConnectedAt, first.ConnectedAt)
	}
}

func TestEnrollIsRateLimited(t *testing.T) {
	g := newGate(time.Hour, enrollBurst)
	ip := netip.MustParseAddr("192.0.2.1")
	for i := range enrollBurst {
		if !g.Allow(ip) {
			t.Fatalf("attempt %d refused", i)
		}
	}
	if g.Allow(ip) {
		t.Fatal("no limit after the burst")
	}
	if !g.Allow(netip.MustParseAddr("192.0.2.2")) {
		t.Fatal("another address shares the limit")
	}
	for i := range enrollBurst {
		if !g.Allow(netip.MustParseAddr("2001:db8::" + strconv.FormatInt(int64(i+1), 16))) {
			t.Fatalf("v6 attempt %d refused", i)
		}
	}
	if g.Allow(netip.MustParseAddr("2001:db8::ffff")) {
		t.Fatal("a new address in the same /64 escapes the limit")
	}
	if !g.Allow(netip.MustParseAddr("2001:db8:0:1::1")) {
		t.Fatal("another /64 shares the limit")
	}
}

func TestEnrollAndLeaveAreAudited(t *testing.T) {
	p := newPair(t, http.NotFoundHandler())
	if _, left, err := p.ctl.Remove(p.ctx, p.node); err != nil || !left {
		t.Fatalf("remove %v %v", left, err)
	}
	got := auditOps(t, p.agentDB)
	if want := "agentJoin controller main,agentLeave controller main"; got != want {
		t.Fatalf("agent audit %q, want %q", got, want)
	}
	if got := auditOps(t, p.ctlDB); got != "nodeEnroll agent edge-host" {
		t.Fatalf("controller audit %q", got)
	}
}

func auditOps(t *testing.T, st *store.Store) string {
	t.Helper()
	rows, err := st.DB.QueryContext(context.Background(), "SELECT operation, source, actor FROM audit_log ORDER BY created_at, id")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got []string
	for rows.Next() {
		var op, source, actor string
		if err := rows.Scan(&op, &source, &actor); err != nil {
			t.Fatal(err)
		}
		got = append(got, op+" "+source+" "+actor)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(got, ",")
}

func dbController(r db.AgentController) db.InsertAgentControllerParams {
	return db.InsertAgentControllerParams{ID: r.ID, Name: r.Name, Fingerprint: r.Fingerprint, Address: r.Address, CreatedAt: r.CreatedAt}
}

func TestEndpointOffDropsTunnelsAndRejectedAgentStaysDown(t *testing.T) {
	p := newPair(t, echoInner())
	ctx := p.ctx
	linked := func() bool {
		st, err := p.ag.Status(ctx)
		return err == nil && len(st.Controllers) == 1 && st.Controllers[0].Connected
	}
	check := func(step string, up bool) {
		t.Helper()
		waitFor(t, step+" controller", func() bool { return online(p.ctl, p.node)() == up })
		waitFor(t, step+" agent", func() bool { return linked() == up })
	}
	check("joined", true)
	stream := openStream(t, ctx, p.ctl, p.node)

	if _, err := p.ctl.SetEndpoint(ctx, NodeEndpoint{Enabled: false, Port: p.port, Host: "127.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	waitClosed(t, stream)
	check("endpoint off", false)

	if _, err := p.ctl.SetEndpoint(ctx, NodeEndpoint{Enabled: true, Port: p.port, Host: "127.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	check("endpoint on", true)

	if err := p.ctlDB.Q.DeleteNode(ctx, p.node); err != nil {
		t.Fatal(err)
	}
	if err := p.ctl.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	check("removed without leave", false)
	for range 3 {
		before, _ := p.agentDB.Q.ListAgentControllers(ctx)
		time.Sleep(1500 * time.Millisecond)
		if linked() {
			t.Fatal("the agent reports a link the controller refused")
		}
		after, _ := p.agentDB.Q.ListAgentControllers(ctx)
		if before[0].LastSeen != after[0].LastSeen {
			t.Fatal("a refused link touched the controller")
		}
	}
	waitFor(t, "agent sees the refusal", func() bool {
		st, err := p.ag.Status(ctx)
		return err == nil && len(st.Controllers) == 1 && st.Controllers[0].Error == errRefused.Error()
	})
	time.Sleep(3 * time.Second)
	if n := strings.Count(auditOps(t, p.ctlDB), "nodeConnect"); n != 1 {
		t.Fatalf("%d refused tunnels audited, want 1: the agent kept dialing", n)
	}

	id := join(t, p.ag, p.ctl, "edge-again", "")
	waitFor(t, "joined again agent", linked)
	if id == p.node {
		t.Fatal("a removed node came back with its old id")
	}
	if st, _ := p.ag.Status(ctx); len(st.Controllers) != 1 || st.Controllers[0].Error != "" {
		t.Fatalf("agent after the new join: %+v", st.Controllers)
	}
}

func TestTunnelFromAClosedListenerIsDropped(t *testing.T) {
	p := newPair(t, echoInner())
	stream := openStream(t, p.ctx, p.ctl, p.node)
	row, err := p.ctlDB.Q.GetNode(p.ctx, p.node)
	if err != nil {
		t.Fatal(err)
	}
	a, b := net.Pipe()
	t.Cleanup(func() { _ = b.Close() })
	sess, err := yamux.Client(a, tunnelConfig())
	if err != nil {
		t.Fatal(err)
	}
	stale := newConnQueue(nil)
	p.ctl.attach(p.ctx, stale, row, sess, netip.MustParseAddr("127.0.0.1"))
	if !sess.IsClosed() {
		t.Fatal("a session from a closed listener was attached")
	}
	select {
	case <-stream:
		t.Fatal("the live tunnel was replaced")
	case <-time.After(300 * time.Millisecond):
	}
	if st, ok := p.ctl.Status(p.node); !ok || !st.Online {
		t.Fatalf("node went offline: %+v", st)
	}
}

func TestIdleHandshakesFromOnePeerLeaveRoomForNodes(t *testing.T) {
	p := newPair(t, echoInner())
	ctx := p.ctx
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(p.port))
	d := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP("127.0.0.2")}}
	var idle []net.Conn
	t.Cleanup(func() {
		for _, c := range idle {
			_ = c.Close()
		}
	})
	for range peerHandshakes {
		c, err := d.DialContext(ctx, "tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		idle = append(idle, c)
	}
	waitFor(t, "idle handshakes counted", func() bool {
		p.ctl.pending.mu.Lock()
		defer p.ctl.pending.mu.Unlock()
		return p.ctl.pending.n[netip.MustParsePrefix("127.0.0.2/32")] == peerHandshakes
	})
	extra, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	_ = extra.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := extra.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("a fifth idle handshake from one peer was kept: %v", err)
	}
	_ = extra.Close()

	p.ctl.dropSessions()
	waitFor(t, "node back while the peer holds its slots", online(p.ctl, p.node))

	for _, c := range idle {
		_ = c.Close()
	}
	idle = nil
	waitFor(t, "slots released", func() bool {
		p.ctl.pending.mu.Lock()
		defer p.ctl.pending.mu.Unlock()
		return len(p.ctl.pending.n) == 0
	})
}

func TestEndpointReadErrorKeepsTheListenerAndTunnels(t *testing.T) {
	p := newPair(t, echoInner())
	stream := openStream(t, p.ctx, p.ctl, p.node)
	gone, cancel := context.WithCancel(p.ctx)
	cancel()
	for range 3 {
		p.ctl.reconcile(gone)
		if !p.ctl.EndpointStatus(p.ctx).Listening {
			t.Fatal("a failed setting read stopped the endpoint")
		}
	}
	select {
	case <-stream:
		t.Fatal("a failed setting read dropped the tunnel")
	case <-time.After(300 * time.Millisecond):
	}
	if st, ok := p.ctl.Status(p.node); !ok || !st.Online {
		t.Fatalf("node went offline: %+v", st)
	}
}

func TestChangedFingerprintDropsTheOldTunnel(t *testing.T) {
	ctlDB, agentDB := openStore(t), openStore(t)
	ctl, _ := startController(t, ctlDB)
	ag := startAgent(t, agentDB, t.TempDir(), echoInner())
	ctx := t.Context()
	id := join(t, ag, ctl, "edge", "")
	waitFor(t, "online", online(ctl, id))
	stream := openStream(t, ctx, ctl, id)
	if err := ctl.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if !online(ctl, id)() {
		t.Fatal("a reload with the same key dropped the tunnel")
	}
	if n, err := ctlDB.Q.SetNodeFingerprint(ctx, db.SetNodeFingerprintParams{ID: id, Fingerprint: strings.Repeat("ab", 32)}); err != nil || n != 1 {
		t.Fatalf("set fingerprint %d %v", n, err)
	}
	if err := ctl.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	waitClosed(t, stream)
	if online(ctl, id)() {
		t.Fatal("the tunnel of the old key stays online")
	}
}

func TestRejectAuditBoundedPerPrefixAndOverall(t *testing.T) {
	c := &Controller{rejects: rate.NewLimiter(rate.Every(rejectAuditGap), rejectAuditBurst)}
	steps := []struct {
		name string
		kind string
		peer string
		want bool
	}{
		{"first reject of a /64 is audited", "tunnel", "2001:db8:1:1::1", true},
		{"another address in the same /64 is not", "tunnel", "2001:db8:1:1::ffff", false},
		{"the same /64 on enroll is its own key", "enroll", "2001:db8:1:1::2", true},
		{"a new IPv4 peer is audited", "tunnel", "198.51.100.7", true},
		{"the same IPv4 peer is not", "tunnel", "198.51.100.7", false},
	}
	for _, s := range steps {
		if got := c.auditReject(s.kind, netip.MustParseAddr(s.peer)); got != s.want {
			t.Fatalf("%s: audited %v, want %v", s.name, got, s.want)
		}
	}
	audited := 3
	for i := range 200 {
		if c.auditReject("tunnel", netip.AddrFrom16([16]byte{0x20, 0x01, 0x0d, 0xb8, 0x2, byte(i >> 8), byte(i), 0, 0, 0, 0, 0, 0, 0, 0, 1})) {
			audited++
		}
	}
	if audited != rejectAuditBurst {
		t.Fatalf("200 distinct /64s wrote %d reject rows in a burst, want the overall cap %d", audited, rejectAuditBurst)
	}
}

func TestEndpointFollowsTheLastSettingWhileTheLoopReconciles(t *testing.T) {
	ctl, port := startController(t, openStore(t))
	ctx := t.Context()
	for i := range 40 {
		on := i%2 == 1
		stop := make(chan struct{})
		var loops sync.WaitGroup
		for range 4 {
			loops.Go(func() {
				for {
					select {
					case <-stop:
						return
					default:
						ctl.reconcile(ctx)
					}
				}
			})
		}
		if _, err := ctl.SetEndpoint(ctx, NodeEndpoint{Enabled: on, Port: port, Host: "127.0.0.1"}); err != nil {
			t.Fatal(err)
		}
		close(stop)
		loops.Wait()
		if got := ctl.EndpointStatus(ctx).Listening; got != on {
			t.Fatalf("step %d: endpoint set to %v, listening %v", i, on, got)
		}
	}
}
