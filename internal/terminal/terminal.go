package terminal

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/httpx"
	"github.com/ingrest-dev/ingrest/internal/realtime"
)

const (
	Path = api.Prefix + "/terminal/ws"

	ticketTTL    = 30 * time.Second
	maxLive      = 4
	maxFrame     = 64 << 10
	chunk        = 32 << 10
	writeTimeout = 10 * time.Second
	IdleTimeout  = 30 * time.Minute
	recheck      = 30 * time.Second

	StatusUnauthorized websocket.StatusCode = 4401
	StatusIdle         websocket.StatusCode = 4408
	StatusFailed       websocket.StatusCode = 4500
)

type Process interface {
	io.ReadWriter
	Resize(cols, rows uint16) error
	Wait(ctx context.Context) (int, error)
	Close() error
}

type Opener func(ctx context.Context, cols, rows uint16) (Process, error)

type Spec struct {
	Kind   string
	Target string
	Shell  string
	User   string
	Open   Opener
}

type SessionCheck func(ctx context.Context, sessionID string) bool

type ticket struct {
	spec    Spec
	session string
	expires time.Time
}

type Manager struct {
	dir    string
	rec    *audit.Recorder
	active SessionCheck
	now    func() time.Time
	broker *events.Broker

	mu      sync.Mutex
	tickets map[string]ticket
	live    map[string]int
	procs   map[Process]struct{}
	closed  bool
	runDir  string
}

func NewManager(dir string, rec *audit.Recorder, active SessionCheck) *Manager {
	return &Manager{dir: dir, rec: rec, active: active, now: time.Now, tickets: map[string]ticket{}, live: map[string]int{}, procs: map[Process]struct{}{}}
}

func (m *Manager) Watch(b *events.Broker) { m.broker = b }

func (m *Manager) track(p Process) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return false
	}
	m.procs[p] = struct{}{}
	return true
}

func (m *Manager) untrack(p Process) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.procs, p)
}

func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	list := make([]Process, 0, len(m.procs))
	for p := range m.procs {
		list = append(list, p)
	}
	m.mu.Unlock()
	var wg sync.WaitGroup
	for _, p := range list {
		wg.Go(func() { _ = p.Close() })
	}
	wg.Wait()
}

func (m *Manager) Issue(p *auth.Principal, spec Spec) (string, time.Time) {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	id := base64.RawURLEncoding.EncodeToString(b)
	now := m.now()
	exp := now.Add(ticketTTL)
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, t := range m.tickets {
		if now.After(t.expires) {
			delete(m.tickets, k)
		}
	}
	m.tickets[id] = ticket{spec: spec, session: p.SessionID, expires: exp}
	return id, exp
}

func (m *Manager) take(id, session string) (Spec, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tickets[id]
	if !ok {
		return Spec{}, false
	}
	delete(m.tickets, id)
	if t.session != session || m.now().After(t.expires) {
		return Spec{}, false
	}
	return t.spec, true
}

func (m *Manager) acquire(session string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.live[session] >= maxLive {
		return false
	}
	m.live[session]++
	return true
}

func (m *Manager) release(session string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.live[session]--; m.live[session] <= 0 {
		delete(m.live, session)
	}
}

func writeProblem(w http.ResponseWriter, err error) {
	var e *api.Error
	if !errors.As(err, &e) {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(e.GetStatus())
	_ = json.NewEncoder(w).Encode(e)
}

type control struct {
	Type      string `json:"type"`
	Cols      uint16 `json:"cols,omitempty"`
	Rows      uint16 `json:"rows,omitempty"`
	Code      *int   `json:"code,omitempty"`
	Message   string `json:"message,omitempty"`
	Recording string `json:"recording,omitempty"`
}

func size(r *http.Request) (uint16, uint16) {
	q := r.URL.Query()
	return dim(q.Get("cols"), 80), dim(q.Get("rows"), 24)
}

func dim(v string, def uint16) uint16 {
	n, err := strconv.ParseUint(v, 10, 16)
	if err != nil {
		return def
	}
	return clamp(uint16(n), def)
}

func clamp(v, def uint16) uint16 {
	if v == 0 {
		return def
	}
	return min(max(v, 10), 500)
}

func (m *Manager) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := auth.PrincipalFrom(r.Context())
	if p == nil || !p.IsSession() || p.Source != auth.SourceUI {
		writeProblem(w, api.Unauthorized())
		return
	}
	spec, ok := m.take(r.URL.Query().Get("ticket"), p.SessionID)
	if !ok {
		writeProblem(w, api.Forbidden("ticket", "terminal ticket is missing, expired or already used"))
		return
	}
	if !p.InSudo(m.now()) {
		writeProblem(w, api.Forbidden("sudo_required", "confirm with a second factor to continue"))
		return
	}
	if !m.acquire(p.SessionID) {
		writeProblem(w, api.NewError(http.StatusTooManyRequests, "too_many_terminals", "too many open terminals for this session"))
		return
	}
	defer m.release(p.SessionID)
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	c.SetReadLimit(maxFrame)
	cols, rows := size(r)
	s := &session{m: m, c: c, p: p, spec: spec, ip: httpx.ClientIP(r.Context()).String(), started: m.now()}
	status, reason := s.run(context.WithoutCancel(r.Context()), cols, rows)
	_ = c.Close(status, reason)
}

type session struct {
	m       *Manager
	c       *websocket.Conn
	p       *auth.Principal
	spec    Spec
	ip      string
	started time.Time
	cast    *cast
	code    *int
	bytes   int64
}

func (s *session) send(ctx context.Context, typ websocket.MessageType, b []byte) error {
	wctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	return s.c.Write(wctx, typ, b)
}

func (s *session) control(ctx context.Context, m control) error {
	b, _ := json.Marshal(m)
	return s.send(ctx, websocket.MessageText, b)
}

func (s *session) run(parent context.Context, cols, rows uint16) (websocket.StatusCode, string) {
	defer s.audit()
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	var changes <-chan events.Event
	if s.m.broker != nil {
		changes = s.m.broker.Subscribe(ctx, realtime.TopicChanges)
	}
	proc, err := s.spec.Open(ctx, cols, rows)
	if err != nil {
		_ = s.control(ctx, control{Type: "error", Message: err.Error()})
		return StatusFailed, "open failed"
	}
	if !s.m.track(proc) {
		_ = proc.Close()
		return websocket.StatusGoingAway, "panel stopping"
	}
	defer s.m.untrack(proc)
	if l, ok := proc.(interface{ Leader() int }); ok && l.Leader() > 0 {
		pid := l.Leader()
		s.m.record(pid)
		defer s.m.forget(pid)
	}
	if s.m.dir != "" {
		id := uuid.Must(uuid.NewV7()).String()
		if cs, err := newCast(s.m.dir, id, cols, rows, s.started, s.spec, s.p.Actor); err != nil {
			slog.Warn("terminal recording disabled", "err", err)
		} else {
			s.cast = cs
			defer cs.close()
		}
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	defer func() { _ = proc.Close() }()
	defer cancel(nil)
	rec := ""
	if s.cast != nil {
		rec = s.cast.id
	}
	if err := s.control(ctx, control{Type: "ready", Recording: rec}); err != nil {
		return websocket.StatusGoingAway, ""
	}
	done := make(chan struct{})
	wg.Go(func() {
		defer close(done)
		s.pump(ctx, proc)
	})
	input := make(chan struct{}, 1)
	readErr := make(chan error, 1)
	go func() { readErr <- s.read(parent, proc, input) }()

	idle := time.NewTimer(IdleTimeout)
	defer idle.Stop()
	tick := time.NewTicker(recheck)
	defer tick.Stop()
	for {
		select {
		case <-done:
			code, err := proc.Wait(ctx)
			if err == nil {
				s.code = &code
				_ = s.control(ctx, control{Type: "exit", Code: &code})
			}
			return websocket.StatusNormalClosure, "exited"
		case err := <-readErr:
			if websocket.CloseStatus(err) == -1 && !errors.Is(err, context.Canceled) {
				slog.Debug("terminal read", "err", err)
			}
			return websocket.StatusNormalClosure, ""
		case <-input:
			idle.Reset(IdleTimeout)
		case <-idle.C:
			_ = s.control(ctx, control{Type: "error", Message: "idle timeout"})
			return StatusIdle, "idle timeout"
		case e, ok := <-changes:
			if !ok {
				changes = nil
				continue
			}
			if ch, isChange := e.Data.(api.Change); isChange && (ch.Tag == "Auth" || ch.Tag == "Account") && s.ended(ctx) {
				return StatusUnauthorized, "session ended"
			}
		case <-tick.C:
			if s.ended(ctx) {
				return StatusUnauthorized, "session expired"
			}
		}
	}
}

func (s *session) ended(ctx context.Context) bool {
	return s.m.active != nil && !s.p.Remote && !s.m.active(ctx, s.p.SessionID)
}

func (s *session) pump(ctx context.Context, proc Process) {
	buf := make([]byte, chunk)
	var carry []byte
	for {
		n, err := proc.Read(buf)
		if n > 0 {
			s.bytes += int64(n)
			if s.cast != nil {
				var out []byte
				out, carry = splitUTF8(append(carry, buf[:n]...))
				s.cast.event(s.m.now(), "o", string(out))
			}
			if werr := s.send(ctx, websocket.MessageBinary, buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (s *session) read(ctx context.Context, proc Process, input chan<- struct{}) error {
	for {
		typ, b, err := s.c.Read(ctx)
		if err != nil {
			return err
		}
		select {
		case input <- struct{}{}:
		default:
		}
		if typ == websocket.MessageBinary {
			if _, err := proc.Write(b); err != nil {
				return err
			}
			continue
		}
		var m control
		if json.Unmarshal(b, &m) != nil || m.Type != "resize" {
			continue
		}
		cols, rows := clamp(m.Cols, 80), clamp(m.Rows, 24)
		if err := proc.Resize(cols, rows); err != nil {
			slog.Debug("terminal resize", "err", err)
		}
		if s.cast != nil {
			s.cast.resize(s.m.now(), cols, rows)
		}
	}
}

func (s *session) audit() {
	if s.m.rec == nil {
		return
	}
	details := map[string]any{"kind": s.spec.Kind, "shell": s.spec.Shell, "duration_ms": s.m.now().Sub(s.started).Milliseconds(), "bytes": s.bytes}
	if s.spec.User != "" {
		details["user"] = s.spec.User
	}
	if s.cast != nil {
		details["recording"] = s.cast.id
	}
	if s.code != nil {
		details["exit_code"] = *s.code
	}
	s.m.rec.Record(context.Background(), audit.Entry{
		Source: string(s.p.Source), Actor: s.p.Actor, IP: s.ip, Operation: "terminalSession", Target: s.spec.Target, Status: http.StatusOK, Details: details,
	})
}
