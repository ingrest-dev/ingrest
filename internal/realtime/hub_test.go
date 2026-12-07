package realtime

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/events"
)

type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "pipe" }

type pipeListener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *pipeListener) Addr() net.Addr { return pipeAddr{} }

func (l *pipeListener) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case l.conns <- server:
		return client, nil
	case <-l.done:
	case <-ctx.Done():
	}
	_ = client.Close()
	_ = server.Close()
	return nil, net.ErrClosed
}

type testEnv struct {
	hub    *Hub
	broker *events.Broker
	client *http.Client
	active atomic.Bool
}

func newEnv(t *testing.T, p *auth.Principal) *testEnv {
	t.Helper()
	env := &testEnv{broker: events.NewBroker()}
	env.active.Store(true)
	env.hub = NewHub(env.broker, func(context.Context, string) bool { return env.active.Load() })
	l := &pipeListener{conns: make(chan net.Conn), done: make(chan struct{})}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p != nil {
			r = r.WithContext(auth.WithPrincipal(r.Context(), p))
		}
		env.hub.ServeHTTP(w, r)
	})}
	go func() { _ = srv.Serve(l) }()
	tr := &http.Transport{DialContext: l.dial}
	env.client = &http.Client{Transport: tr}
	t.Cleanup(func() {
		tr.CloseIdleConnections()
		_ = srv.Close()
	})
	return env
}

func session() *auth.Principal {
	return &auth.Principal{Source: auth.SourceUI, SessionID: "s1"}
}

func (e *testEnv) dial(t *testing.T, origin string) (*websocket.Conn, int, error) {
	t.Helper()
	h := http.Header{}
	if origin != "" {
		h.Set("Origin", origin)
	}
	c, resp, err := websocket.Dial(t.Context(), "ws://pipe/", &websocket.DialOptions{HTTPClient: e.client, HTTPHeader: h})
	status := 0
	if resp != nil {
		status = resp.StatusCode
		if resp.Body != nil {
			_ = resp.Body.Close()
		}
	}
	return c, status, err
}

func send(t *testing.T, c *websocket.Conn, m any) {
	t.Helper()
	b, _ := json.Marshal(m)
	if err := c.Write(t.Context(), websocket.MessageText, b); err != nil {
		t.Fatal(err)
	}
}

type msg struct {
	ID   string          `json:"id"`
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
	Code string          `json:"code"`
}

func recv(t *testing.T, c *websocket.Conn) msg {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_, b, err := c.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var m msg
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestRejects(t *testing.T) {
	env := newEnv(t, nil)
	if _, status, err := env.dial(t, ""); err == nil || status != http.StatusUnauthorized {
		t.Fatalf("anonymous: %v", err)
	}
	token := newEnv(t, &auth.Principal{Source: auth.SourceToken, TokenID: "t"})
	if _, status, err := token.dial(t, ""); err == nil || status != http.StatusUnauthorized {
		t.Fatalf("token: %v", err)
	}
	ui := newEnv(t, session())
	if _, status, err := ui.dial(t, "https://evil.example"); err == nil || status != http.StatusForbidden {
		t.Fatalf("origin: %v", err)
	}
}

func TestSubscriptions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		env := newEnv(t, session())
		env.hub.Handle("item:", "items:read", func(ctx context.Context, _ *auth.Principal, arg string, from int64, emit Emit) error {
			if arg == "missing" {
				return ErrNotFound
			}
			for i := from; i < 3; i++ {
				if err := emit("n", i); err != nil {
					return err
				}
			}
			return nil
		})
		c, _, err := env.dial(t, "")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.CloseNow() }()

		send(t, c, map[string]any{"op": "ping"})
		if m := recv(t, c); m.Type != "pong" {
			t.Fatalf("%+v", m)
		}
		send(t, c, map[string]any{"op": "sub", "id": "a", "topic": "item:x", "from": 1})
		for _, want := range []string{"1", "2"} {
			if m := recv(t, c); m.ID != "a" || m.Type != "n" || string(m.Data) != want {
				t.Fatalf("%+v", m)
			}
		}
		if m := recv(t, c); m.Type != "end" {
			t.Fatalf("%+v", m)
		}
		send(t, c, map[string]any{"op": "sub", "id": "b", "topic": "item:missing"})
		if m := recv(t, c); m.Type != "error" || m.Code != "not_found" {
			t.Fatalf("%+v", m)
		}
		send(t, c, map[string]any{"op": "sub", "id": "c", "topic": "nope"})
		if m := recv(t, c); m.Type != "error" || m.Code != "not_found" {
			t.Fatalf("%+v", m)
		}

		send(t, c, map[string]any{"op": "sub", "id": "ch", "topic": TopicChanges})
		synctest.Wait()
		env.hub.Publish(api.Change{Op: "updateSite", Tag: "Sites", Target: "x", Scope: "sites:write"})
		if m := recv(t, c); m.ID != "ch" || m.Type != "change" || !strings.Contains(string(m.Data), `"op":"updateSite"`) {
			t.Fatalf("%+v", m)
		}
		send(t, c, map[string]any{"op": "unsub", "id": "ch"})
		send(t, c, map[string]any{"op": "ping"})
		if m := recv(t, c); m.Type != "pong" {
			t.Fatalf("%+v", m)
		}
		env.hub.Publish(api.Change{Op: "other", Tag: "Sites"})
		send(t, c, map[string]any{"op": "ping"})
		if m := recv(t, c); m.Type != "pong" {
			t.Fatalf("%+v", m)
		}
	})
}

func TestScopeFilter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &auth.Principal{Source: auth.SourceUI, SessionID: "s1"}
		h := NewHub(events.NewBroker(), nil)
		got := make(chan api.Change, 4)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		tok := &auth.Principal{Source: auth.SourceToken, TokenID: "t", Scopes: []string{"sites:read"}}
		go func() {
			_ = h.changes(ctx, tok, "", 0, func(_ string, d any) error { got <- d.(api.Change); return nil })
		}()
		synctest.Wait()
		h.Publish(api.Change{Op: "updateFirewall", Scope: "firewall:write"})
		h.Publish(api.Change{Op: "updateSite", Scope: "sites:write"})
		synctest.Wait()
		if len(got) != 1 {
			t.Fatalf("%d changes passed the scope filter, want 1", len(got))
		}
		if c := <-got; c.Op != "updateSite" {
			t.Fatalf("%+v", c)
		}
		if !p.Allows("firewall:read") || ReadScope("x:write") != "x:read" || ReadScope("x:read") != "x:read" {
			t.Fatal("scope helpers")
		}
	})
}

func TestSessionEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		env := newEnv(t, session())
		c, _, err := env.dial(t, "")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.CloseNow() }()
		start := time.Now()
		env.active.Store(false)
		ctx, cancel := context.WithTimeout(t.Context(), 2*DefaultRecheck)
		defer cancel()
		_, _, err = c.Read(ctx)
		if websocket.CloseStatus(err) != StatusUnauthorized {
			t.Fatalf("%v", err)
		}
		if took := time.Since(start); took != DefaultRecheck {
			t.Fatalf("session end noticed after %v, want %v", took, DefaultRecheck)
		}
	})
}

func TestConnLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		env := newEnv(t, session())
		var conns []*websocket.Conn
		for range maxConns {
			c, _, err := env.dial(t, "")
			if err != nil {
				t.Fatal(err)
			}
			conns = append(conns, c)
		}
		if _, status, err := env.dial(t, ""); err == nil || status != http.StatusTooManyRequests {
			t.Fatalf("limit: %v", err)
		}
		for _, c := range conns {
			_ = c.Close(websocket.StatusNormalClosure, "")
		}
		synctest.Wait()
		c, _, err := env.dial(t, "")
		if err != nil {
			t.Fatalf("connections were not released: %v", err)
		}
		_ = c.CloseNow()
	})
}

func TestCoalescedSendsOneChangeForABurst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const every = 50 * time.Millisecond
		var calls atomic.Int32
		c := NewCoalesced(every, func() { calls.Add(1) })
		expect := func(step string, want int32) {
			t.Helper()
			synctest.Wait()
			if n := calls.Load(); n != want {
				t.Fatalf("%s: %d changes, want %d", step, n, want)
			}
		}
		for range 100 {
			c.Publish()
		}
		time.Sleep(every - time.Nanosecond)
		expect("before the delay", 0)
		time.Sleep(time.Nanosecond)
		expect("a burst", 1)
		c.Publish()
		time.Sleep(every / 2)
		c.Publish()
		time.Sleep(every/2 - time.Nanosecond)
		expect("a later change before its delay", 1)
		time.Sleep(time.Nanosecond)
		expect("a later change was lost", 2)
		time.Sleep(10 * every)
		expect("an idle coalescer", 2)
	})
}

func TestForwardRelaysBrokerEvents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		env := newEnv(t, session())
		b := events.NewBroker()
		env.hub.Forward("things", "items:read", b)
		c, _, err := env.dial(t, "")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.CloseNow() }()
		send(t, c, map[string]any{"op": "sub", "id": "f", "topic": "things"})
		synctest.Wait()
		for n := range 5 {
			b.Publish("other", "thing", map[string]int{"n": -1})
			b.Publish("things", "thing", map[string]int{"n": n})
		}
		for n := range 5 {
			m := recv(t, c)
			if want := `{"n":` + strconv.Itoa(n) + `}`; m.ID != "f" || m.Type != "event" || string(m.Data) != want {
				t.Fatalf("%+v, want %s", m, want)
			}
		}
	})
}
