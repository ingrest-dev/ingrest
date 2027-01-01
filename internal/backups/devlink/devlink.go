package devlink

import (
	"context"
	"errors"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
)

const (
	Protocol     = "ingrest-backup.v1"
	streamWindow = 1 << 20
	maxStreams   = 8
	host         = "device"
	maxSocket    = 107
)

var (
	ErrProtocol = errors.New("the app does not speak " + Protocol)
	ErrOffline  = errors.New("the computer is not connected")
)

var object = regexp.MustCompile(`^(config|(keys|locks|snapshots|index|data)/([0-9a-f]{64})?)?$`)

func Config() *yamux.Config {
	c := yamux.DefaultConfig()
	c.EnableKeepAlive = true
	c.KeepAliveInterval = 20 * time.Second
	c.ConnectionWriteTimeout = time.Minute
	c.MaxStreamWindowSize = streamWindow
	c.LogOutput = nil
	c.Logger = debugLog()
	return c
}

func Accept(ctx context.Context, w http.ResponseWriter, r *http.Request) (*yamux.Session, error) {
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{Protocol}})
	if err != nil {
		return nil, err
	}
	if c.Subprotocol() != Protocol {
		_ = c.Close(websocket.StatusPolicyViolation, "use the "+Protocol+" subprotocol")
		return nil, ErrProtocol
	}
	sess, err := yamux.Client(websocket.NetConn(ctx, c, websocket.MessageBinary), Config())
	if err != nil {
		_ = c.CloseNow()
		return nil, err
	}
	return sess, nil
}

type Port struct {
	socket string
	repo   string
	reads  bool
	srv    *http.Server
	ln     net.Listener
	tr     *http.Transport

	mu     sync.Mutex
	sess   *yamux.Session
	lost   time.Time
	closed bool
}

func Open(ctx context.Context, socket, repo string) (*Port, error) {
	return open(ctx, socket, repo, false)
}

func OpenReadOnly(ctx context.Context, socket, repo string) (*Port, error) {
	return open(ctx, socket, repo, true)
}

func open(ctx context.Context, socket, repo string, reads bool) (*Port, error) {
	if len(socket) > maxSocket {
		return nil, errors.New("the socket path is too long: " + socket)
	}
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		return nil, err
	}
	if err := os.Remove(socket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "unix", socket)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(socket, 0o600); err != nil {
		_ = ln.Close()
		return nil, err
	}
	p := &Port{socket: socket, repo: repo, reads: reads, ln: ln, lost: time.Now()}
	p.tr = &http.Transport{
		DialContext:        func(context.Context, string, string) (net.Conn, error) { return p.dial() },
		MaxConnsPerHost:    maxStreams,
		MaxIdleConns:       maxStreams,
		IdleConnTimeout:    time.Minute,
		DisableCompression: true,
	}
	p.srv = &http.Server{
		Handler:           p.handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ErrorLog:          debugLog(),
	}
	go func() {
		if err := p.srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			slog.Error("backup device socket", "socket", socket, "err", err)
		}
	}()
	return p, nil
}

func debugLog() *log.Logger {
	return slog.NewLogLogger(slog.Default().Handler(), slog.LevelDebug)
}

func (p *Port) URL() string { return "rest:http+unix://" + p.socket + ":/" + p.repo + "/" }

func (p *Port) dial() (net.Conn, error) {
	p.mu.Lock()
	sess := p.sess
	p.mu.Unlock()
	if sess == nil {
		return nil, ErrOffline
	}
	return sess.Open()
}

func (p *Port) Online() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sess != nil && !p.sess.IsClosed()
}

func (p *Port) Attach(ctx context.Context, sess *yamux.Session, up func()) error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		_ = sess.Close()
		return ErrOffline
	}
	old := p.sess
	p.sess = sess
	p.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
	p.tr.CloseIdleConnections()
	if up != nil {
		up()
	}
	select {
	case <-sess.CloseChan():
	case <-ctx.Done():
		_ = sess.Close()
	}
	p.mu.Lock()
	if p.sess == sess {
		p.sess, p.lost = nil, time.Now()
	}
	p.mu.Unlock()
	return ctx.Err()
}

func (p *Port) away(now time.Time) time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sess != nil {
		return 0
	}
	return now.Sub(p.lost)
}

func (p *Port) Watch(ctx context.Context, grace time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(ctx)
	go func() {
		t := time.NewTicker(min(grace/4+1, 5*time.Second))
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-t.C:
				if p.away(now) >= grace {
					cancel(ErrOffline)
					return
				}
			}
		}
	}()
	return ctx, func() { cancel(nil) }
}

func (p *Port) Close() error {
	p.mu.Lock()
	sess := p.sess
	p.closed = true
	p.mu.Unlock()
	if sess != nil {
		_ = sess.Close()
	}
	err := p.srv.Close()
	if lerr := p.ln.Close(); lerr != nil && !errors.Is(lerr, net.ErrClosed) {
		err = errors.Join(err, lerr)
	}
	return err
}

func allowed(method, name string) bool {
	if !object.MatchString(name) {
		return false
	}
	switch method {
	case http.MethodGet, http.MethodHead:
		return name != ""
	case http.MethodPost:
		return !strings.HasSuffix(name, "/")
	case http.MethodDelete:
		return strings.HasPrefix(name, "locks/") && name != "locks/"
	}
	return false
}

func (p *Port) handler() http.Handler {
	target := &url.URL{Scheme: "http", Host: host}
	proxy := &httputil.ReverseProxy{
		Transport: p.tr,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Host = host
		},
		ErrorLog: debugLog(),
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			slog.Debug("backup device", "err", err)
			if r.Method == http.MethodDelete && !p.Online() {
				return
			}
			w.WriteHeader(http.StatusBadGateway)
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, ok := strings.CutPrefix(r.URL.Path, "/"+p.repo+"/")
		if !ok || !allowed(r.Method, name) || p.reads && r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.NotFound(w, r)
			return
		}
		proxy.ServeHTTP(w, r)
	})
}
