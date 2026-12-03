package realtime

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/events"
)

type testEnv struct {
	hub    *Hub
	broker *events.Broker
	srv    *httptest.Server
	active atomic.Bool
}

func newEnv(t *testing.T, p *auth.Principal) *testEnv {
	t.Helper()
	env := &testEnv{broker: events.NewBroker()}
	env.active.Store(true)
	env.hub = NewHub(env.broker, func(context.Context, string) bool { return env.active.Load() })
	env.hub.recheck = 50 * time.Millisecond
	env.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p != nil {
			r = r.WithContext(auth.WithPrincipal(r.Context(), p))
		}
		env.hub.ServeHTTP(w, r)
	}))
	t.Cleanup(env.srv.Close)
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
	c, resp, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(e.srv.URL, "http"), &websocket.DialOptions{HTTPHeader: h})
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
	time.Sleep(50 * time.Millisecond)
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
}

func TestScopeFilter(t *testing.T) {
	p := &auth.Principal{Source: auth.SourceUI, SessionID: "s1"}
	h := NewHub(events.NewBroker(), nil)
	got := make(chan api.Change, 4)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tok := &auth.Principal{Source: auth.SourceToken, TokenID: "t", Scopes: []string{"sites:read"}}
	go func() {
		_ = h.changes(ctx, tok, "", 0, func(_ string, d any) error { got <- d.(api.Change); return nil })
	}()
	time.Sleep(20 * time.Millisecond)
	h.Publish(api.Change{Op: "updateFirewall", Scope: "firewall:write"})
	h.Publish(api.Change{Op: "updateSite", Scope: "sites:write"})
	select {
	case c := <-got:
		if c.Op != "updateSite" {
			t.Fatalf("%+v", c)
		}
	case <-time.After(time.Second):
		t.Fatal("no change")
	}
	if !p.Allows("firewall:read") || ReadScope("x:write") != "x:read" || ReadScope("x:read") != "x:read" {
		t.Fatal("scope helpers")
	}
}

func TestSessionEnd(t *testing.T) {
	env := newEnv(t, session())
	c, _, err := env.dial(t, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.CloseNow() }()
	env.active.Store(false)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_, _, err = c.Read(ctx)
	if websocket.CloseStatus(err) != StatusUnauthorized {
		t.Fatalf("%v", err)
	}
}

func TestConnLimit(t *testing.T) {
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
	deadline := time.Now().Add(2 * time.Second)
	for {
		c, _, err := env.dial(t, "")
		if err == nil {
			_ = c.CloseNow()
			return
		}
		if time.Now().After(deadline) {
			t.Fatal(errors.New("connections were not released"))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestCoalescedSendsOneChangeForABurst(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	c := NewCoalesced(50*time.Millisecond, func() {
		mu.Lock()
		calls++
		mu.Unlock()
	})
	count := func() int {
		mu.Lock()
		defer mu.Unlock()
		return calls
	}
	for range 100 {
		c.Publish()
	}
	time.Sleep(120 * time.Millisecond)
	if n := count(); n != 1 {
		t.Fatalf("burst gave %d changes, want 1", n)
	}
	c.Publish()
	time.Sleep(120 * time.Millisecond)
	if n := count(); n != 2 {
		t.Fatalf("a later ban was lost: %d changes", n)
	}
}

func TestForwardRelaysBrokerEvents(t *testing.T) {
	env := newEnv(t, session())
	b := events.NewBroker()
	env.hub.Forward("things", "items:read", b)
	c, _, err := env.dial(t, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.CloseNow() }()
	send(t, c, map[string]any{"op": "sub", "id": "f", "topic": "things"})
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
				b.Publish("things", "thing", map[string]int{"n": 7})
				b.Publish("other", "thing", map[string]int{"n": 8})
			}
		}
	}()
	for range 5 {
		m := recv(t, c)
		if m.ID != "f" || m.Type != "event" || string(m.Data) != `{"n":7}` {
			t.Fatalf("%+v", m)
		}
	}
}
