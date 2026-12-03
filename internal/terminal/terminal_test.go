package terminal

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/realtime"
)

type echoProc struct {
	r      *io.PipeReader
	w      *io.PipeWriter
	mu     sync.Mutex
	sizes  []string
	closed bool
}

func newEcho() *echoProc {
	r, w := io.Pipe()
	return &echoProc{r: r, w: w}
}

func (p *echoProc) Read(b []byte) (int, error) { return p.r.Read(b) }

func (p *echoProc) Write(b []byte) (int, error) {
	if string(b) == "exit" {
		_ = p.w.Close()
		return len(b), nil
	}
	go func() { _, _ = p.w.Write(bytes.ToUpper(b)) }()
	return len(b), nil
}

func (p *echoProc) Resize(cols, rows uint16) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sizes = append(p.sizes, strings.Join([]string{itoa(cols), itoa(rows)}, "x"))
	return nil
}

func itoa(v uint16) string { b, _ := json.Marshal(v); return string(b) }

func (p *echoProc) Wait(context.Context) (int, error) { return 3, nil }

func (p *echoProc) Close() error {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	return p.w.Close()
}

type env struct {
	m    *Manager
	srv  *httptest.Server
	dir  string
	proc *echoProc
	p    *auth.Principal
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{dir: t.TempDir(), proc: newEcho(), p: &auth.Principal{Source: auth.SourceUI, SessionID: "s1", SudoUntil: time.Now().Add(time.Hour)}}
	e.m = NewManager(e.dir, nil, func(context.Context, string) bool { return true })
	e.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.m.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), e.p)))
	}))
	t.Cleanup(e.srv.Close)
	return e
}

func (e *env) spec() Spec {
	return Spec{Kind: "container", Target: "web", Shell: "/bin/sh", Open: func(context.Context, uint16, uint16) (Process, error) { return e.proc, nil }}
}

func (e *env) dial(t *testing.T, ticket string) (*websocket.Conn, int) {
	t.Helper()
	c, resp, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(e.srv.URL, "http")+"?ticket="+ticket+"&cols=100&rows=30", nil)
	status := 0
	if resp != nil {
		status = resp.StatusCode
		if resp.Body != nil {
			_ = resp.Body.Close()
		}
	}
	if err != nil {
		return nil, status
	}
	return c, status
}

func readControl(t *testing.T, c *websocket.Conn) control {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	for {
		typ, b, err := c.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if typ == websocket.MessageText {
			var m control
			if err := json.Unmarshal(b, &m); err != nil {
				t.Fatal(err)
			}
			return m
		}
	}
}

func TestSession(t *testing.T) {
	e := newEnv(t)
	ticket, _ := e.m.Issue(e.p, e.spec())
	c, status := e.dial(t, ticket)
	if c == nil {
		t.Fatalf("dial failed: %d", status)
	}
	defer func() { _ = c.CloseNow() }()
	ready := readControl(t, c)
	if ready.Type != "ready" || ready.Recording == "" {
		t.Fatalf("ready = %+v", ready)
	}
	if err := c.Write(t.Context(), websocket.MessageBinary, []byte("héllo")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	typ, b, err := c.Read(ctx)
	if err != nil || typ != websocket.MessageBinary || string(b) != "HÉLLO" {
		t.Fatalf("echo = %v %q %v", typ, b, err)
	}
	if err := c.Write(t.Context(), websocket.MessageText, []byte(`{"type":"resize","cols":120,"rows":40}`)); err != nil {
		t.Fatal(err)
	}
	if err := c.Write(t.Context(), websocket.MessageBinary, []byte("exit")); err != nil {
		t.Fatal(err)
	}
	exit := readControl(t, c)
	if exit.Type != "exit" || exit.Code == nil || *exit.Code != 3 {
		t.Fatalf("exit = %+v", exit)
	}
	if _, _, err := c.Read(ctx); websocket.CloseStatus(err) != websocket.StatusNormalClosure {
		t.Fatalf("close = %v", err)
	}

	again, status := e.dial(t, ticket)
	if again != nil || status != http.StatusForbidden {
		t.Fatalf("ticket reuse: %d", status)
	}

	time.Sleep(50 * time.Millisecond)
	f, err := os.Open(CastPath(e.dir, ready.Recording))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	var lines []string
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	if len(lines) < 3 || !strings.Contains(lines[0], `"width":100`) || !strings.Contains(lines[0], `"height":30`) {
		t.Fatalf("cast = %q", lines)
	}
	joined := strings.Join(lines[1:], "\n")
	if !strings.Contains(joined, `"o","HÉLLO"`) || !strings.Contains(joined, `"r","120x40"`) {
		t.Fatalf("cast events = %q", joined)
	}
}

func TestRejects(t *testing.T) {
	e := newEnv(t)
	if c, status := e.dial(t, "nope"); c != nil || status != http.StatusForbidden {
		t.Fatalf("bad ticket: %d", status)
	}
	other := &auth.Principal{Source: auth.SourceUI, SessionID: "s2"}
	ticket, _ := e.m.Issue(other, e.spec())
	if c, status := e.dial(t, ticket); c != nil || status != http.StatusForbidden {
		t.Fatalf("foreign ticket: %d", status)
	}
	e.p.SudoUntil = time.Time{}
	ticket, _ = e.m.Issue(e.p, e.spec())
	if c, status := e.dial(t, ticket); c != nil || status != http.StatusForbidden {
		t.Fatalf("no sudo: %d", status)
	}
	e.p.SudoUntil = time.Now().Add(time.Hour)
	e.m.now = func() time.Time { return time.Now().Add(-time.Minute) }
	ticket, _ = e.m.Issue(e.p, e.spec())
	e.m.now = time.Now
	if c, status := e.dial(t, ticket); c != nil || status != http.StatusForbidden {
		t.Fatalf("expired ticket: %d", status)
	}
}

func TestSplitUTF8(t *testing.T) {
	b := []byte("aé")
	out, rest := splitUTF8(b[:2])
	if string(out) != "a" || len(rest) != 1 {
		t.Fatalf("split = %q %q", out, rest)
	}
	out, rest = splitUTF8(append(rest, b[2]))
	if string(out) != "é" || rest != nil {
		t.Fatalf("join = %q %q", out, rest)
	}
	if out, rest := splitUTF8([]byte{0xff}); len(out) != 1 || rest != nil {
		t.Fatalf("invalid = %q %q", out, rest)
	}
}

func TestLogoutClosesSession(t *testing.T) {
	e := newEnv(t)
	var mu sync.Mutex
	active := true
	e.m.active = func(context.Context, string) bool { mu.Lock(); defer mu.Unlock(); return active }
	b := events.NewBroker()
	e.m.Watch(b)
	ticket, _ := e.m.Issue(e.p, e.spec())
	c, status := e.dial(t, ticket)
	if c == nil {
		t.Fatalf("dial failed: %d", status)
	}
	defer func() { _ = c.CloseNow() }()
	if ready := readControl(t, c); ready.Type != "ready" {
		t.Fatalf("ready = %+v", ready)
	}
	mu.Lock()
	active = false
	mu.Unlock()
	b.Publish(realtime.TopicChanges, "change", api.Change{Op: "logout", Tag: "Auth"})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if _, _, err := c.Read(ctx); websocket.CloseStatus(err) != StatusUnauthorized {
		t.Fatalf("close = %v", err)
	}
}
