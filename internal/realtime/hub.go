package realtime

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/crash"
	"github.com/ingrest-dev/ingrest/internal/events"
)

const (
	Path = api.Prefix + "/ws"

	maxMessage     = 4 << 10
	maxSubs        = 64
	maxConns       = 8
	outBuffer      = 512
	writeTimeout   = 10 * time.Second
	DefaultRecheck = 30 * time.Second

	StatusUnauthorized websocket.StatusCode = 4401
	StatusSlowClient   websocket.StatusCode = 4408
)

var (
	ErrNotFound  = errors.New("not_found")
	ErrForbidden = errors.New("forbidden")
)

type Emit func(typ string, data any) error

type Handler func(ctx context.Context, p *auth.Principal, arg string, from int64, emit Emit) error

type route struct {
	scope string
	fn    Handler
}

type SessionCheck func(ctx context.Context, sessionID string) bool

type Hub struct {
	broker  *events.Broker
	active  SessionCheck
	recheck time.Duration
	routes  map[string]route
	mu      sync.Mutex
	conns   map[string]int
}

func NewHub(broker *events.Broker, active SessionCheck) *Hub {
	h := &Hub{broker: broker, active: active, recheck: DefaultRecheck, routes: map[string]route{}, conns: map[string]int{}}
	h.Handle(TopicChanges, "", h.changes)
	return h
}

func (h *Hub) Topics() []string { return slices.Sorted(maps.Keys(h.routes)) }

func (h *Hub) Handle(topic, scope string, fn Handler) { h.routes[topic] = route{scope: scope, fn: fn} }

func (h *Hub) Forward(topic, scope string, b *events.Broker) {
	h.Handle(topic, scope, func(ctx context.Context, _ *auth.Principal, _ string, _ int64, emit Emit) error {
		for e := range b.Subscribe(ctx, topic) {
			if err := emit("event", e.Data); err != nil {
				return err
			}
		}
		return nil
	})
}

func (h *Hub) lookup(topic string) (route, string, bool) {
	if r, ok := h.routes[topic]; ok {
		return r, "", true
	}
	if name, arg, ok := strings.Cut(topic, ":"); ok && arg != "" {
		if r, ok := h.routes[name+":"]; ok {
			return r, arg, true
		}
	}
	return route{}, "", false
}

func (h *Hub) acquire(session string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.conns[session] >= maxConns {
		return false
	}
	h.conns[session]++
	return true
}

func (h *Hub) release(session string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.conns[session]--; h.conns[session] <= 0 {
		delete(h.conns, session)
	}
}

type inMsg struct {
	Op    string `json:"op"`
	ID    string `json:"id"`
	Topic string `json:"topic"`
	From  int64  `json:"from"`
}

type outMsg struct {
	ID   string `json:"id,omitempty"`
	Type string `json:"type"`
	Data any    `json:"data,omitempty"`
	Code string `json:"code,omitempty"`
}

func writeProblem(w http.ResponseWriter, err error) {
	var se *api.Error
	if !errors.As(err, &se) {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(se.GetStatus())
	_ = json.NewEncoder(w).Encode(se)
}

func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := auth.PrincipalFrom(r.Context())
	if p == nil || !p.IsSession() || p.Source != auth.SourceUI {
		writeProblem(w, api.Unauthorized())
		return
	}
	if !h.acquire(p.SessionID) {
		writeProblem(w, api.NewError(http.StatusTooManyRequests, "too_many_connections", "too many realtime connections for this session"))
		return
	}
	defer h.release(p.SessionID)
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	c.SetReadLimit(maxMessage)
	readCtx, stopRead := context.WithCancel(context.WithoutCancel(r.Context()))
	defer stopRead()
	cn := &conn{hub: h, c: c, p: p, out: make(chan outMsg, outBuffer), subs: map[string]context.CancelFunc{}}
	status, reason := cn.run(readCtx)
	_ = c.Close(status, reason)
}

type conn struct {
	hub  *Hub
	c    *websocket.Conn
	p    *auth.Principal
	out  chan outMsg
	mu   sync.Mutex
	subs map[string]context.CancelFunc
	wg   sync.WaitGroup
}

func (cn *conn) send(m outMsg) bool {
	select {
	case cn.out <- m:
		return true
	default:
		return false
	}
}

func (cn *conn) run(readCtx context.Context) (websocket.StatusCode, string) {
	ctx, cancel := context.WithCancelCause(readCtx)
	defer func() {
		cancel(nil)
		cn.wg.Wait()
	}()
	in := make(chan inMsg)
	go cn.read(readCtx, ctx, cancel, in)
	changes := cn.hub.broker.Subscribe(ctx, TopicChanges)
	tick := time.NewTicker(cn.hub.recheck)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			var ce closeErr
			if errors.As(context.Cause(ctx), &ce) {
				return ce.status, ce.reason
			}
			return websocket.StatusNormalClosure, ""
		case m := <-cn.out:
			wctx, wcancel := context.WithTimeout(ctx, writeTimeout)
			err := writeJSON(wctx, cn.c, m)
			wcancel()
			if err != nil {
				return websocket.StatusGoingAway, ""
			}
		case m := <-in:
			cn.handle(ctx, cancel, m)
		case e, ok := <-changes:
			if ok {
				if ch, isChange := e.Data.(api.Change); isChange && (ch.Tag == "Auth" || ch.Tag == "Account") && !cn.p.Remote && !cn.hub.active(ctx, cn.p.SessionID) {
					return StatusUnauthorized, "session ended"
				}
			}
		case <-tick.C:
			if !cn.p.Remote && !cn.hub.active(ctx, cn.p.SessionID) {
				return StatusUnauthorized, "session ended"
			}
		}
	}
}

type closeErr struct {
	status websocket.StatusCode
	reason string
}

func (e closeErr) Error() string { return e.reason }

func writeJSON(ctx context.Context, c *websocket.Conn, m outMsg) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return c.Write(ctx, websocket.MessageText, b)
}

func (cn *conn) read(readCtx, ctx context.Context, cancel context.CancelCauseFunc, in chan<- inMsg) {
	defer crash.Recover("realtime", func(any) { cancel(nil) })
	for {
		typ, b, err := cn.c.Read(readCtx)
		if err != nil {
			cancel(nil)
			return
		}
		var m inMsg
		if typ != websocket.MessageText || json.Unmarshal(b, &m) != nil {
			cancel(closeErr{websocket.StatusUnsupportedData, "invalid message"})
			return
		}
		select {
		case in <- m:
		case <-ctx.Done():
			return
		}
	}
}

func (cn *conn) fail(cancel context.CancelCauseFunc, m outMsg) {
	if !cn.send(m) {
		cancel(closeErr{StatusSlowClient, "client too slow"})
	}
}

func (cn *conn) handle(ctx context.Context, cancel context.CancelCauseFunc, m inMsg) {
	switch m.Op {
	case "ping":
		cn.fail(cancel, outMsg{Type: "pong"})
	case "unsub":
		cn.mu.Lock()
		if stop, ok := cn.subs[m.ID]; ok {
			stop()
			delete(cn.subs, m.ID)
		}
		cn.mu.Unlock()
	case "sub":
		cn.subscribe(ctx, cancel, m)
	default:
		cn.fail(cancel, outMsg{ID: m.ID, Type: "error", Code: "bad_request"})
	}
}

func (cn *conn) subscribe(ctx context.Context, cancel context.CancelCauseFunc, m inMsg) {
	if m.ID == "" || len(m.ID) > 32 {
		cn.fail(cancel, outMsg{ID: m.ID, Type: "error", Code: "bad_request"})
		return
	}
	r, arg, ok := cn.hub.lookup(m.Topic)
	if !ok {
		cn.fail(cancel, outMsg{ID: m.ID, Type: "error", Code: ErrNotFound.Error()})
		return
	}
	if r.scope != "" && !cn.p.Allows(r.scope) {
		cn.fail(cancel, outMsg{ID: m.ID, Type: "error", Code: ErrForbidden.Error()})
		return
	}
	cn.mu.Lock()
	_, dup := cn.subs[m.ID]
	if dup || len(cn.subs) >= maxSubs {
		cn.mu.Unlock()
		cn.fail(cancel, outMsg{ID: m.ID, Type: "error", Code: "too_many_subscriptions"})
		return
	}
	sctx, stop := context.WithCancel(ctx)
	cn.subs[m.ID] = stop
	cn.mu.Unlock()
	cn.wg.Go(func() {
		defer stop()
		emit := func(typ string, data any) error {
			if sctx.Err() != nil {
				return sctx.Err()
			}
			if !cn.send(outMsg{ID: m.ID, Type: typ, Data: data}) {
				cancel(closeErr{StatusSlowClient, "client too slow"})
				return errors.New("client too slow")
			}
			return nil
		}
		err := r.fn(sctx, cn.p, arg, m.From, emit)
		if sctx.Err() != nil {
			return
		}
		cn.mu.Lock()
		delete(cn.subs, m.ID)
		cn.mu.Unlock()
		switch {
		case err == nil:
			cn.send(outMsg{ID: m.ID, Type: "end"})
		case errors.Is(err, ErrNotFound), errors.Is(err, ErrForbidden):
			cn.send(outMsg{ID: m.ID, Type: "error", Code: err.Error()})
		default:
			slog.Warn("realtime subscription failed", "topic", m.Topic, "err", err)
			cn.send(outMsg{ID: m.ID, Type: "error", Code: "internal"})
		}
	})
}
