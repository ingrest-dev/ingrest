package agent

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/hashicorp/yamux"
	"golang.org/x/sys/unix"

	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/httpx"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/summary"

	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	codePrefix   = "igj_"
	codeTTL      = time.Hour
	enrollPath   = "/agent/enroll"
	healthPath   = "/agent/health"
	leavePath    = "/agent/leave"
	maxBodySize  = 4 << 10
	dialTimeout  = 10 * time.Second
	linkTimeout  = 15 * time.Second
	retryMin     = time.Second
	retryMax     = time.Minute
	refusedRetry = time.Hour
	refreshGap   = 30 * time.Second
)

var (
	ErrBadCode = errors.New("the join code is invalid")
	ErrSelf    = errors.New("this join code belongs to this server")
)

type AgentDeps struct {
	Store    *store.Store
	Dir      string
	Inner    http.Handler
	Info     func(ctx context.Context) (any, error)
	Panel    func(ctx context.Context) (PanelPolicy, error)
	Summary  func(ctx context.Context) summary.Part
	Version  string
	Name     func() string
	Self     func() string
	OnChange func(op, target string)
	Audit    *audit.Recorder
}

type link struct {
	ctl    db.AgentController
	cancel context.CancelFunc
	done   chan struct{}
	state  linkState
}

type linkState struct {
	Connected bool
	Since     time.Time
	Error     string
}

type Agent struct {
	deps AgentDeps
	id   *Identity

	joinMu sync.Mutex
	mu     sync.Mutex
	ctx    context.Context
	links  map[string]*link

	peersMu sync.Mutex
	peers   map[string]peer
}

type ControllerItem struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Fingerprint string     `json:"fingerprint"`
	Address     string     `json:"address" doc:"host:port of the controller endpoint this server connects to"`
	CreatedAt   time.Time  `json:"created_at"`
	LastSeen    *time.Time `json:"last_seen,omitempty"`
	Connected   bool       `json:"connected"`
	Since       *time.Time `json:"since,omitempty" doc:"When the connection came up or went down"`
	Error       string     `json:"error,omitempty" doc:"Why the last connection attempt failed"`
	Version     string     `json:"version,omitempty" doc:"Ingrest version of the controller, from its last request"`
	APILevel    *int       `json:"api_level,omitempty" doc:"API level of the controller, from its last request; 0 for releases before levels"`
	Outdated    bool       `json:"outdated" doc:"The controller is older than this server: changes it forwards are refused until it is updated"`
}

type AgentStatus struct {
	Fingerprint string           `json:"fingerprint" doc:"SHA-256 of the agent certificate"`
	Controllers []ControllerItem `json:"controllers"`
}

func NewAgent(deps AgentDeps) (*Agent, error) {
	id, err := LoadIdentity(deps.Dir, "ingrest-agent")
	if err != nil {
		return nil, fmt.Errorf("agent identity: %w", err)
	}
	return &Agent{deps: deps, id: id, links: map[string]*link{}}, nil
}

func (a *Agent) Fingerprint() string { return a.id.Fingerprint }

func (a *Agent) record(ctx context.Context, op string, ctl db.AgentController, status int) {
	if a.deps.Audit == nil {
		return
	}
	a.deps.Audit.Record(ctx, audit.Entry{
		Source: "controller", Actor: ctl.Name, IP: ctl.Address, Operation: op, Target: ctl.ID, Status: status,
		Details: map[string]any{"fingerprint": ctl.Fingerprint},
	})
}

func (a *Agent) changed(op, target string) {
	if a.deps.OnChange != nil {
		a.deps.OnChange(op, target)
	}
}

func (a *Agent) Run(ctx context.Context) {
	a.mu.Lock()
	a.ctx = ctx
	a.mu.Unlock()
	a.Refresh(ctx)
	t := time.NewTicker(refreshGap)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			a.mu.Lock()
			links := a.links
			a.links = map[string]*link{}
			a.mu.Unlock()
			for _, l := range links {
				l.cancel()
			}
			for _, l := range links {
				<-l.done
			}
			return
		case <-t.C:
			a.Refresh(ctx)
		}
	}
}

func (a *Agent) Refresh(ctx context.Context) {
	rows, err := a.deps.Store.Q.ListAgentControllers(ctx)
	if err != nil {
		slog.Warn("list controllers", "err", err)
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ctx == nil || a.ctx.Err() != nil {
		return
	}
	want := map[string]db.AgentController{}
	for _, r := range rows {
		if r.Address != "" {
			want[r.ID] = r
		}
	}
	for id, l := range a.links {
		if r, ok := want[id]; !ok || r.Address != l.ctl.Address || r.Fingerprint != l.ctl.Fingerprint {
			l.cancel()
			delete(a.links, id)
		}
	}
	for id, r := range want {
		if _, ok := a.links[id]; ok {
			continue
		}
		lctx, cancel := context.WithCancel(a.ctx)
		l := &link{ctl: r, cancel: cancel, done: make(chan struct{})}
		a.links[id] = l
		go func() {
			defer close(l.done)
			a.keep(lctx, l)
		}()
	}
}

func (a *Agent) setState(l *link, connected bool, err error) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	msg := ""
	if err != nil {
		msg = clip(err.Error())
	}
	changed := l.state.Connected != connected || l.state.Since.IsZero() || l.state.Error != msg
	if l.state.Connected != connected || l.state.Since.IsZero() {
		l.state.Since = time.Now().UTC()
	}
	l.state.Connected, l.state.Error = connected, msg
	return changed
}

func (a *Agent) keep(ctx context.Context, l *link) {
	wait := retryMin
	for ctx.Err() == nil {
		started := time.Now()
		err := a.connect(ctx, l)
		if ctx.Err() != nil {
			return
		}
		if a.setState(l, false, err) {
			a.changed("agentLink", l.ctl.Name)
		}
		if time.Since(started) > retryMax {
			wait = retryMin
		}
		pause := wait
		if errors.Is(err, errRefused) {
			pause = refusedRetry
		}
		jitter := time.Duration(rand.Int64N(int64(pause/2) + 1)) //nolint:gosec
		select {
		case <-time.After(pause + jitter):
		case <-ctx.Done():
			return
		}
		wait = min(wait*2, retryMax)
	}
}

func userTimeout(_, _ string, c syscall.RawConn) error {
	var serr error
	err := c.Control(func(fd uintptr) {
		serr = unix.SetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_USER_TIMEOUT, int(linkTimeout.Milliseconds()))
	})
	return cmp.Or(err, serr)
}

func (a *Agent) dialer(fp, proto string) *tls.Dialer {
	return &tls.Dialer{
		NetDialer: &net.Dialer{Timeout: dialTimeout, KeepAlive: 15 * time.Second, Control: userTimeout},
		Config:    tunnelTLS(a.id, fp, proto),
	}
}

func (a *Agent) connect(ctx context.Context, l *link) error {
	conn, err := a.dialer(l.ctl.Fingerprint, tunnelALPN).DialContext(ctx, "tcp", l.ctl.Address)
	if err != nil {
		return err
	}
	tc, ok := conn.(*tls.Conn)
	if !ok || tc.ConnectionState().NegotiatedProtocol != tunnelALPN {
		_ = conn.Close()
		return errors.New("the controller does not accept the tunnel; update the panel there")
	}
	rc := &readErr{Conn: conn}
	sess, err := yamux.Server(rc, tunnelConfig())
	if err != nil {
		_ = conn.Close()
		return err
	}
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	context.AfterFunc(sctx, func() { _ = sess.Close() })
	accepted := &firstAccept{Listener: sess, fn: func() {
		a.setState(l, true, nil)
		a.touch(ctx, l.ctl.ID)
		a.changed("agentLink", l.ctl.Name)
		slog.Info("connected to controller", "controller", l.ctl.Name, "address", l.ctl.Address)
	}}
	srv := &http.Server{
		Handler:           a.handler(l.ctl, peerAddr(conn)),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(slog.Default().Handler(), slog.LevelDebug),
		BaseContext:       func(net.Listener) context.Context { return sctx },
	}
	err = srv.Serve(accepted)
	_ = srv.Close()
	if !accepted.fired() && rc.refused() {
		return errRefused
	}
	if errors.Is(err, yamux.ErrSessionShutdown) || errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
		err = errors.New("the connection to the controller closed")
	}
	return err
}

func (a *Agent) touch(ctx context.Context, id string) {
	_ = a.deps.Store.Q.TouchAgentController(ctx, db.TouchAgentControllerParams{LastSeen: sql.NullTime{Time: store.Now(), Valid: true}, ID: id})
}

func (a *Agent) Status(ctx context.Context) (*AgentStatus, error) {
	rows, err := a.deps.Store.Q.ListAgentControllers(ctx)
	if err != nil {
		return nil, err
	}
	st := &AgentStatus{Fingerprint: a.id.Fingerprint, Controllers: []ControllerItem{}}
	peers := a.peerSnapshot(ctx)
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, r := range rows {
		it := ControllerItem{ID: r.ID, Name: r.Name, Fingerprint: r.Fingerprint, Address: r.Address, CreatedAt: r.CreatedAt}
		if r.LastSeen.Valid {
			t := r.LastSeen.Time
			it.LastSeen = &t
		}
		if p, ok := peers[r.ID]; ok {
			it.Version, it.APILevel, it.Outdated = p.Version, &p.Level, p.outdated()
		}
		if l, ok := a.links[r.ID]; ok {
			it.Connected, it.Error = l.state.Connected, l.state.Error
			if !l.state.Since.IsZero() {
				t := l.state.Since
				it.Since = &t
			}
		}
		st.Controllers = append(st.Controllers, it)
	}
	return st, nil
}

func hashSecret(s string) string { return textx.SHA256Hex([]byte(s)) }

func (a *Agent) Join(ctx context.Context, code string) (ControllerItem, error) {
	addr, fp, secret, err := ParseJoinCode(code)
	if err != nil {
		return ControllerItem{}, err
	}
	if a.deps.Self != nil && fp == a.deps.Self() {
		return ControllerItem{}, ErrSelf
	}
	a.joinMu.Lock()
	defer a.joinMu.Unlock()
	name := "node"
	if a.deps.Name != nil {
		name = a.deps.Name()
	}
	body, _ := json.Marshal(enrollRequest{Secret: secret, Name: name, Version: a.deps.Version})
	d := a.dialer(fp, enrollALPN)
	client := &http.Client{Timeout: 2 * dialTimeout, Transport: &http.Transport{
		DialTLSContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			return d.DialContext(ctx, network, address)
		},
		DisableKeepAlives: true,
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+addr+enrollPath, bytes.NewReader(body))
	if err != nil {
		return ControllerItem{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return ControllerItem{}, fmt.Errorf("connect to the controller at %s: %w", addr, unwrapURL(err))
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if res.StatusCode != http.StatusOK {
		var p struct {
			Detail string `json:"detail"`
		}
		if json.Unmarshal(raw, &p) == nil && p.Detail != "" {
			return ControllerItem{}, errors.New(clip(p.Detail))
		}
		return ControllerItem{}, fmt.Errorf("the controller answered %s", res.Status)
	}
	var out enrollResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return ControllerItem{}, fmt.Errorf("the controller answered: %w", err)
	}
	row := db.InsertAgentControllerParams{ID: uuid.Must(uuid.NewV7()).String(), Name: cleanName(out.Controller), Fingerprint: fp, Address: addr, CreatedAt: store.Now()}
	if old, err := a.deps.Store.Q.GetAgentControllerByFingerprint(ctx, fp); err == nil {
		a.forget(ctx, old.ID)
	}
	err = a.deps.Store.Tx(ctx, func(q *db.Queries) error {
		if err := q.DeleteAgentControllerByFingerprint(ctx, fp); err != nil {
			return err
		}
		return q.InsertAgentController(ctx, row)
	})
	if err != nil {
		return ControllerItem{}, err
	}
	a.see(ctx, row.ID, peer{Level: min(max(out.APILevel, 0), maxAPILevel), Version: clipTo(out.Version, maxVersion)})
	a.record(ctx, "agentJoin", db.AgentController{ID: row.ID, Name: row.Name, Fingerprint: fp, Address: addr}, http.StatusOK)
	a.mu.Lock()
	run := a.ctx
	a.mu.Unlock()
	if run != nil {
		a.Refresh(run)
	}
	a.changed("agentJoin", row.Name)
	return ControllerItem{ID: row.ID, Name: row.Name, Fingerprint: fp, Address: addr, CreatedAt: row.CreatedAt}, nil
}

func unwrapURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

func (a *Agent) Revoke(ctx context.Context, id string) (string, error) {
	rows, err := a.deps.Store.Q.ListAgentControllers(ctx)
	if err != nil {
		return "", err
	}
	for _, r := range rows {
		if r.ID == id {
			if err := a.deps.Store.Q.DeleteAgentController(ctx, id); err != nil {
				return "", err
			}
			a.drop(id)
			a.forget(ctx, id)
			a.changed("agentRevoke", r.Name)
			return r.Name, nil
		}
	}
	return "", sql.ErrNoRows
}

func (a *Agent) drop(id string) {
	a.mu.Lock()
	l, ok := a.links[id]
	delete(a.links, id)
	a.mu.Unlock()
	if ok {
		l.cancel()
	}
}

type healthResponse struct {
	Version     string        `json:"version"`
	APILevel    int           `json:"api_level"`
	Node        any           `json:"node"`
	PanelUpdate *PanelPolicy  `json:"panel_update,omitempty"`
	Summary     *summary.Part `json:"summary,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func problem(w http.ResponseWriter, status int, code, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"status": status, "title": http.StatusText(status), "code": code, "detail": detail})
}

type hijackCloser struct {
	http.ResponseWriter
	ctx context.Context
}

func (h hijackCloser) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	c, rw, err := http.NewResponseController(h.ResponseWriter).Hijack()
	if err == nil {
		context.AfterFunc(h.ctx, func() { _ = c.Close() })
	}
	return c, rw, err
}

func (h hijackCloser) Unwrap() http.ResponseWriter { return h.ResponseWriter }

func (a *Agent) handler(ctl db.AgentController, peer netip.Addr) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if _, err := a.deps.Store.Q.GetAgentControllerByFingerprint(ctx, ctl.Fingerprint); err != nil {
			problem(w, http.StatusForbidden, "untrusted", "this controller is not enrolled")
			return
		}
		from := peerFrom(r.Header)
		a.see(ctx, ctl.ID, from)
		switch r.URL.Path {
		case healthPath:
			a.touch(ctx, ctl.ID)
			res := healthResponse{Version: a.deps.Version, APILevel: APILevel}
			if a.deps.Info != nil {
				res.Node, _ = a.deps.Info(ctx)
			}
			if a.deps.Panel != nil {
				if p, err := a.deps.Panel(ctx); err != nil {
					slog.Warn("read the panel update policy", "err", err)
				} else {
					res.PanelUpdate = &p
				}
			}
			if a.deps.Summary != nil {
				part := a.deps.Summary(ctx)
				res.Summary = &part
			}
			writeJSON(w, http.StatusOK, res)
			return
		case leavePath:
			if err := a.deps.Store.Q.DeleteAgentControllerByFingerprint(ctx, ctl.Fingerprint); err != nil {
				problem(w, http.StatusInternalServerError, "internal", err.Error())
				return
			}
			left := ctl
			left.Address = peer.String()
			a.forget(ctx, ctl.ID)
			a.record(ctx, "agentLeave", left, http.StatusNoContent)
			a.changed("agentLeave", ctl.Name)
			w.WriteHeader(http.StatusNoContent)
			_ = http.NewResponseController(w).Flush()
			go func() {
				time.Sleep(200 * time.Millisecond)
				a.drop(ctl.ID)
			}()
			return
		}
		p, err := decodePrincipal(r.Header.Get(HeaderPrincipal), ctl.Name, r.Header.Get(HeaderCSRF))
		if err != nil {
			problem(w, http.StatusUnauthorized, "unauthorized", "missing forwarded principal")
			return
		}
		r.Header.Del(HeaderPrincipal)
		if from.outdated() && refusable(r) {
			problem(w, http.StatusConflict, "controller_outdated", a.outdatedRefusal(ctl.Name, from))
			return
		}
		ctx = httpx.WithAgentPeer(ctx, peer)
		ctx = auth.WithPrincipal(httpx.WithUserAgent(httpx.WithClientIP(ctx, p.IP), r.UserAgent()), p)
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			w = hijackCloser{ResponseWriter: w, ctx: ctx}
		}
		a.deps.Inner.ServeHTTP(w, r.WithContext(ctx))
	})
}

func cleanName(s string) string {
	s = strings.Trim(strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-' {
			return r
		}
		return '-'
	}, strings.TrimSpace(s)), "-.")
	if s == "" || len(s) > 64 {
		return "controller"
	}
	return s
}

func validAddr(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || !validHost(host) || host == "" {
		return errors.New("bad address")
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return errors.New("bad port")
	}
	return nil
}

func ParseJoinCode(code string) (address, fingerprint, secret string, err error) {
	raw, ok := strings.CutPrefix(strings.TrimSpace(code), codePrefix)
	if !ok {
		return "", "", "", ErrBadCode
	}
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return "", "", "", ErrBadCode
	}
	var p joinPayload
	if err := json.Unmarshal(b, &p); err != nil || validAddr(p.Address) != nil || len(p.Fingerprint) != 64 || p.Secret == "" {
		return "", "", "", ErrBadCode
	}
	return p.Address, p.Fingerprint, p.Secret, nil
}
