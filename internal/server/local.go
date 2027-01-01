package server

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/httpx"
	"github.com/ingrest-dev/ingrest/internal/store"
)

const (
	SocketName        = "ingrest.sock"
	HeaderDestructive = "X-Ingrest-Destructive"
	idempotencyHeader = "Idempotency-Key"
	maxExecuteBody    = 32 << 20
)

type peerKey struct{}

func (s *Server) Execute(ctx context.Context, p *auth.Principal, c api.Call) (int, []byte, error) {
	var rd io.Reader = http.NoBody
	if c.Body != nil {
		rd = bytes.NewReader(c.Body)
	}
	ctx = context.WithValue(ctx, chi.RouteCtxKey, nil)
	req, err := http.NewRequestWithContext(ctx, c.Method, c.Target, rd)
	if err != nil {
		return 0, nil, err
	}
	if c.Body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	ip := p.IP
	if !ip.IsValid() {
		ip = netip.IPv6Loopback()
	}
	rctx := auth.WithPrincipal(httpx.WithClientIP(req.Context(), ip), p)
	rec := &recorder{header: http.Header{}, status: http.StatusOK}
	if c.Key != "" {
		req.Header.Set(idempotencyHeader, c.Key)
	}
	if c.Node != "" && c.Node != store.LocalNode {
		return s.executeRemote(rctx, req, p, c.Node, rec)
	}
	var h http.Handler = s.apiMux
	if c.Key != "" && s.apiMW != nil {
		h = s.apiMW(h)
	}
	h.ServeHTTP(rec, req.WithContext(rctx))
	return rec.status, rec.body.Bytes(), nil
}

func (s *Server) executeRemote(ctx context.Context, req *http.Request, p *auth.Principal, id string, rec *recorder) (int, []byte, error) {
	path := api.Prefix + req.URL.Path
	if s.nodes == nil || NodeLocal(path) {
		return 0, nil, &api.NotRunError{Reason: "this operation runs only on the controller"}
	}
	h, ok := s.nodes(id)
	if !ok {
		return 0, nil, &api.NotRunError{Reason: "no node with id " + id + "; take the id from nodes_list"}
	}
	if req.URL.RawPath != "" {
		req.URL.RawPath = api.Prefix + req.URL.RawPath
	}
	req.URL.Path = path
	h.ServeHTTP(rec, req.WithContext(s.proxyTimeout(ctx, req.Method, path)))
	if !api.SafeMethod(req.Method) {
		s.recordNode(ctx, p, id, req.Method, path, rec.status)
	}
	return rec.status, rec.body.Bytes(), nil
}

type recorder struct {
	header http.Header
	status int
	wrote  bool
	body   bytes.Buffer
}

func (r *recorder) Header() http.Header { return r.header }

func (r *recorder) WriteHeader(code int) {
	if !r.wrote {
		r.status, r.wrote = code, true
	}
}

func (r *recorder) Write(b []byte) (int, error) {
	r.wrote = true
	if left := maxExecuteBody - r.body.Len(); left < len(b) {
		r.body.Write(b[:max(left, 0)])
		return len(b), nil
	}
	return r.body.Write(b)
}

func (s *Server) Inner() http.Handler {
	mux := http.NewServeMux()
	apiH := http.Handler(s.apiMux)
	if s.apiMW != nil {
		apiH = s.apiMW(apiH)
	}
	mux.Handle(api.Prefix+"/", http.StripPrefix(api.Prefix, apiH))
	for pattern, h := range s.mounts {
		mux.Handle(strings.TrimSuffix(pattern, "*"), h)
	}
	return recoverer(mux)
}

func (s *Server) RemoteHandler() http.Handler {
	inner := forwardedDeadline(s.Inner())
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h := s.hookTarget(r); h != nil {
			readDeadline(noStore(h)).ServeHTTP(w, r)
			return
		}
		if NodeLocal(r.URL.Path) {
			api.WriteProblem(w, api.NotFound())
			return
		}
		inner.ServeHTTP(w, r)
	})
}

func (s *Server) localHandler() http.Handler {
	mux := s.Inner()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uid, ok := r.Context().Value(peerKey{}).(uint32)
		if !ok || (uid != 0 && int(uid) != os.Getuid()) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		p := &auth.Principal{Source: auth.SourceCLI, Actor: "local", Scopes: []string{"*", auth.ScopeSudo}, IP: netip.IPv6Loopback()}
		if r.Header.Get(HeaderDestructive) == "1" {
			p.Scopes = append(p.Scopes, auth.ScopeMCPDestructive)
		}
		ctx := auth.WithPrincipal(httpx.WithClientIP(r.Context(), p.IP), p)
		mux.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Server) ServeLocal(ctx context.Context) (func(), error) {
	path := s.SocketPath()
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	srv := &http.Server{
		Handler:           s.localHandler(),
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ConnContext: func(c context.Context, conn net.Conn) context.Context {
			if uc, ok := conn.(*net.UnixConn); ok {
				if uid, err := peerUID(uc); err == nil {
					return context.WithValue(c, peerKey{}, uid)
				}
			}
			return c
		},
	}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("local socket", "err", err)
		}
	}()
	return func() {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}, nil
}

func (s *Server) SocketPath() string { return SocketPath(s.cfg.Paths.Run) }

func SocketPath(runDir string) string { return runDir + "/" + SocketName }

func peerUID(c *net.UnixConn) (uint32, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, err
	}
	var cred *syscall.Ucred
	var serr error
	if err := raw.Control(func(fd uintptr) {
		cred, serr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return 0, err
	}
	if serr != nil {
		return 0, serr
	}
	return cred.Uid, nil
}
