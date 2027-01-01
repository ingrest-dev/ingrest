package server

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5/middleware"

	"github.com/ingrest-dev/ingrest/internal/agent"
	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/httpx"
	"github.com/ingrest-dev/ingrest/internal/store"
)

const (
	HeaderNode     = "X-Ingrest-Node"
	NodeHookPrefix = "/hooks/node/"
)

var nodeHookTargets = []string{"hooks/git/"}

var controllerOnly = []string{"/auth", "/account", "/tokens", "/oauth", "/nodes", "/agent", "/mcp", "/replication", "/pair", "/summary"}

func NodeLocal(path string) bool {
	if !strings.HasPrefix(path, api.Prefix+"/") {
		return path == "/api/openapi.json" || path == "/mcp" || strings.HasPrefix(path, "/mcp/") || !strings.HasPrefix(path, "/api/")
	}
	rest := strings.TrimPrefix(path, api.Prefix)
	if rest == "/nodes/"+store.LocalNode {
		return false
	}
	for _, p := range controllerOnly {
		if rest == p || strings.HasPrefix(rest, p+"/") {
			return true
		}
	}
	return false
}

func (s *Server) hookTarget(r *http.Request) http.Handler {
	if r.Method != http.MethodPost || strings.Contains(r.URL.Path, "..") {
		return nil
	}
	for _, p := range nodeHookTargets {
		if strings.HasPrefix(r.URL.Path, "/"+p) {
			return s.public["/"+p+"*"]
		}
	}
	return nil
}

var nodeHookTimeout = 8 * time.Second

func (s *Server) nodeHook(w http.ResponseWriter, r *http.Request) {
	id, rest, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, NodeHookPrefix), "/")
	if !ok || !slices.ContainsFunc(nodeHookTargets, func(p string) bool { return strings.HasPrefix(rest, p) }) || strings.Contains(rest, "..") || s.nodes == nil {
		notFound(w, r)
		return
	}
	h, ok := s.nodes(id)
	if !ok {
		notFound(w, r)
		return
	}
	p := &auth.Principal{Source: auth.SourceToken, Actor: "webhook", IP: httpx.ClientIP(r.Context())}
	ctx, cancel := context.WithTimeout(auth.WithPrincipal(r.Context(), p), nodeHookTimeout)
	defer cancel()
	out := r.Clone(ctx)
	out.URL.Path, out.URL.RawPath = "/"+rest, ""
	h.ServeHTTP(w, out)
}

func (s *Server) nodeProxy(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(HeaderNode)
		if id == "" {
			id = r.URL.Query().Get("node")
		}
		if id == "" || id == store.LocalNode || s.nodes == nil || NodeLocal(r.URL.Path) {
			r, stop := s.watched(r)
			defer stop()
			next.ServeHTTP(w, r)
			return
		}
		p := auth.PrincipalFrom(r.Context())
		if p == nil {
			api.WriteProblem(w, api.Unauthorized())
			return
		}
		if p.IsSession() && p.Source == auth.SourceUI && !api.SafeMethod(r.Method) && !api.CSRFValid(r.Header.Get(api.CSRFHeader), p.CSRFToken) {
			api.WriteProblem(w, api.Forbidden("csrf", "missing or invalid CSRF token"))
			return
		}
		h, ok := s.nodes(id)
		if !ok {
			api.WriteProblem(w, api.NewError(http.StatusNotFound, "node_not_found", "node not found"))
			return
		}
		upgrade := strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
		r, stop := s.watched(r)
		defer stop()
		r = r.WithContext(s.proxyTimeout(r.Context(), r.Method, r.URL.Path))
		if api.SafeMethod(r.Method) && !upgrade {
			h.ServeHTTP(w, r)
			return
		}
		ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
		h.ServeHTTP(ww, r)
		status := ww.Status()
		if upgrade && status == 0 {
			status = http.StatusSwitchingProtocols
		}
		s.recordNode(r.Context(), p, id, r.Method, r.URL.Path, status)
	})
}

func (s *Server) proxyTimeout(ctx context.Context, method, path string) context.Context {
	if d := s.registry.ProxyTimeout(method, path); d > 0 {
		return agent.WithProxyTimeout(ctx, d)
	}
	return ctx
}

func (s *Server) recordNode(ctx context.Context, p *auth.Principal, id, method, path string, status int) {
	if s.rec == nil {
		return
	}
	s.rec.Record(context.WithoutCancel(ctx), audit.Entry{
		Source: string(p.Source), Actor: p.Actor, IP: httpx.ClientIP(ctx).String(), Operation: "nodeRequest", Target: id, Status: status,
		Details: map[string]any{"method": method, "path": path},
	})
}

var (
	recheckEvery     = 30 * time.Second
	grantStreamGrace = 5 * time.Minute
)

func (s *Server) watched(r *http.Request) (*http.Request, context.CancelFunc) {
	p := auth.PrincipalFrom(r.Context())
	if p == nil || p.Remote || !p.IsSession() && p.TokenID == "" {
		return r, func() {}
	}
	ctx, cancel := context.WithCancel(r.Context())
	go s.watchPrincipal(ctx, cancel, p)
	return r.WithContext(ctx), cancel
}

func (s *Server) watchStreams(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r, stop := s.watched(r)
		defer stop()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) watchPrincipal(ctx context.Context, cancel context.CancelFunc, p *auth.Principal) {
	t := time.NewTicker(recheckEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			var active bool
			switch {
			case p.IsSession():
				active = s.auth.SessionActive(ctx, p.SessionID)
			case p.Grant != "":
				active = s.auth.GrantActive(ctx, p.Grant) && (p.TokenEnds.IsZero() || time.Now().Before(p.TokenEnds.Add(grantStreamGrace)))
			default:
				active = s.auth.TokenActive(ctx, p)
			}
			if !active && ctx.Err() == nil {
				cancel()
				return
			}
		}
	}
}
