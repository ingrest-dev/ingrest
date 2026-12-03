package server

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/httpx"
	"github.com/ingrest-dev/ingrest/internal/tlsutil"
)

type publicListener struct {
	mu      sync.Mutex
	ctx     context.Context
	srv     *http.Server
	addr    string
	closed  bool
	ln      net.Listener
	own     atomic.Pointer[tlsutil.Reloader]
	domain  atomic.Pointer[tlsutil.Reloader]
	on      atomic.Bool
	port    atomic.Int64
	limiter *ipLimiter
}

func (s *Server) PublicOn() bool { return s.pub.on.Load() }

func (s *Server) PublicAddr() string {
	s.pub.mu.Lock()
	defer s.pub.mu.Unlock()
	return s.pub.addr
}

func (s *Server) PublicClosed() bool {
	s.pub.mu.Lock()
	defer s.pub.mu.Unlock()
	return s.pub.closed
}

func (s *Server) SetPublic(addr string, closed bool) error {
	p := &s.pub
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.bind(addr, closed)
}

func serving(addr string, closed bool, ln net.Listener) bool {
	return addr != "" && (ln != nil || closed)
}

func (p *publicListener) bind(addr string, closed bool) error {
	target := addr
	if closed {
		target = ""
	}
	bound := ""
	if p.ln != nil {
		bound = p.addr
	}
	if p.srv == nil || target == bound {
		p.addr, p.closed = addr, closed
		p.on.Store(addr != "" && (p.srv == nil || serving(addr, closed, p.ln)))
		return nil
	}
	samePort := target != "" && p.ln != nil && portOf(target) == portOf(p.ln.Addr().String())
	if samePort {
		drop(p.ln, nil)
		p.ln = nil
	}
	var ln net.Listener
	if target != "" {
		var lc net.ListenConfig
		l, err := lc.Listen(p.ctx, parseBind(target).network, target)
		if err != nil {
			if samePort {
				if back, berr := lc.Listen(p.ctx, parseBind(p.addr).network, p.addr); berr == nil {
					p.ln = track(back, bind{})
					go p.serve(p.srv, p.ln)
				} else {
					p.on.Store(false)
				}
			}
			return err
		}
		ln = track(l, bind{})
	}
	if p.ln != nil {
		drop(p.ln, nil)
		slog.Info("public port stopped listening", "addr", p.addr)
	}
	p.addr, p.closed, p.ln = addr, closed, ln
	p.on.Store(serving(addr, closed, ln))
	p.port.Store(0)
	if ln != nil {
		if a, ok := ln.Addr().(*net.TCPAddr); ok {
			p.port.Store(int64(a.Port))
		}
		slog.Info("public port listening", "addr", target)
		go p.serve(p.srv, ln)
	}
	return nil
}

func (s *Server) SetPublicOwn(cert, key string) error {
	r, err := tlsutil.NewReloader(cert, key)
	if err != nil {
		return err
	}
	s.pub.own.Store(r)
	return nil
}

func (s *Server) PublicDomainCert() bool { return s.pub.domain.Load() != nil }

func (s *Server) SetPublicCert(cert, key string) error {
	if cert == "" {
		s.pub.domain.Store(nil)
		return nil
	}
	r, err := tlsutil.NewReloader(cert, key)
	if err != nil {
		return err
	}
	s.pub.domain.Store(r)
	return nil
}

func (p *publicListener) getCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	if r := p.domain.Load(); r != nil {
		if c, err := r.GetCertificate(hello); err == nil && names(c, hello.ServerName) {
			return c, nil
		}
	}
	own := p.own.Load()
	if own == nil {
		return nil, errors.New("no certificate for the public port")
	}
	return own.GetCertificate(hello)
}

func names(c *tls.Certificate, sni string) bool {
	sni = strings.TrimSuffix(sni, ".")
	if sni == "" || len(c.Certificate) == 0 {
		return false
	}
	leaf := c.Leaf
	if leaf == nil {
		var err error
		if leaf, err = x509.ParseCertificate(c.Certificate[0]); err != nil {
			return false
		}
	}
	return leaf.VerifyHostname(sni) == nil
}

func portOf(addr string) string {
	_, port, _ := net.SplitHostPort(addr)
	return port
}

func (p *publicListener) serve(srv *http.Server, ln net.Listener) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: p.getCertificate, NextProtos: []string{"h2", "http/1.1"}}
	err := srv.Serve(newTLSListener(ln, cfg))
	if err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
		slog.Warn("public port", "err", err)
	}
}

func (s *Server) runPublic(ctx context.Context) func() {
	p := &s.pub
	if s.cfg.PublicTLS.Cert != "" {
		if err := s.SetPublicOwn(s.cfg.PublicTLS.Cert, s.cfg.PublicTLS.Key); err != nil {
			slog.Error("public port certificate", "err", err)
		}
	}
	srv := httpServer(ctx, s.PublicHandler())
	srv.ErrorLog = slog.NewLogLogger(slog.Default().Handler(), slog.LevelDebug)
	p.mu.Lock()
	p.ctx, p.srv = ctx, srv
	if err := p.bind(p.addr, p.closed); err != nil {
		slog.Error("public port listen: hooks, OAuth and tokens stay on the main port", "addr", p.addr, "err", err)
		p.on.Store(false)
	}
	p.mu.Unlock()
	return func() {
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}
}

func (p *publicListener) current(r *http.Request) bool {
	if !p.on.Load() {
		return false
	}
	a, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	return !ok || int64(a.Port) == p.port.Load()
}

func publicEntered(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), enteredKey{}, true)))
	})
}

type publicKey struct{}

func MarkPublic(ctx context.Context) context.Context {
	return context.WithValue(ctx, publicKey{}, true)
}

func OnPublic(ctx context.Context) bool {
	on, _ := ctx.Value(publicKey{}).(bool)
	return on
}

func (s *Server) PublicHandler() http.Handler {
	r := chi.NewRouter()
	r.Use(recoverer)
	r.Use(readDeadline)
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !s.pub.current(r) {
				notFound(w, r)
				return
			}
			r.Header.Del("Cookie")
			ip := httpx.ResolveClientIP(r, s.trusted)
			ctx := httpx.WithUserAgent(httpx.WithClientIP(r.Context(), ip), r.UserAgent())
			next.ServeHTTP(w, r.WithContext(MarkPublic(ctx)))
		})
	})
	r.Use(securityHeaders)
	limit := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !s.pub.limiter.Allow(httpx.LimitAddr(httpx.ClientIP(r.Context()))) {
				tooMany(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	r.NotFound(notFound)
	r.MethodNotAllowed(notFound)
	for pattern, h := range s.public {
		r.With(limit).Handle(pattern, noStore(h))
	}
	for pattern, h := range s.pubPrefixed {
		r.With(limit).Handle(pattern, noStore(h))
	}
	r.With(limit).Post(NodeHookPrefix+"*", s.nodeHook)
	r.Group(func(r chi.Router) {
		r.Use(limit)
		r.Use(publicEntered)
		r.Use(s.authenticate)
		r.Use(s.watchStreams)
		if h, ok := s.mounts[s.cfg.EntryPath+"/mcp"]; ok && s.open[s.cfg.EntryPath+"/mcp"] {
			r.Handle(s.PublicPrefix()+"/mcp", noStore(h))
		}
	})
	r.Group(func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if bearer(r) == "" || strings.HasPrefix(r.URL.Path, api.Prefix+"/auth/") {
					notFound(w, r)
					return
				}
				next.ServeHTTP(w, r)
			})
		})
		r.Use(limit)
		r.Use(publicEntered)
		r.Use(s.authenticate)
		r.Use(s.nodeProxy)
		s.mountAPI(r)
		for pattern, h := range s.mounts {
			if pattern == "/mcp" || strings.HasPrefix(pattern, api.Prefix+"/") {
				r.Handle(pattern, noStore(h))
			}
		}
	})
	return r
}

func (s *Server) mainOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.pub.on.Load() || limited(r) {
			notFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}
