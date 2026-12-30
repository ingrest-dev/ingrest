package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/httpx"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/version"
)

const (
	SessionCookie = "__Host-ingrest"
	EntryCookie   = "__Host-ingrest_entry"
	EntryNext     = "__Host-ingrest_entry_next"
	entryMaxAge   = 30 * 24 * time.Hour
)

type Server struct {
	cfg          *config.Config
	auth         *auth.Service
	registry     *api.Registry
	apiMux       chi.Router
	apiMW        func(http.Handler) http.Handler
	open         map[string]bool
	entryMAC     []byte
	allow        atomic.Pointer[httpx.PrefixSet]
	edge         string
	pubEdge      string
	edgeGID      int
	trusted      []netip.Prefix
	limiter      *ipLimiter
	uploads      *ipLimiter
	ui           fs.FS
	mounts       map[string]http.Handler
	public       map[string]http.Handler
	mainPrefixed map[string]http.Handler
	pubPrefixed  map[string]http.Handler
	ls           listenSet
	pub          publicListener
	panel        atomic.Pointer[domainCert]
	nodes        func(id string) (http.Handler, bool)
	tokenSeen    func(TokenUse)
	pairing      func(code string) bool
	rec          *audit.Recorder
}

type TokenUse struct {
	TokenID string
	Name    string
	Grant   string
	IP      netip.Addr
	MCP     bool
	Refused bool
}

func New(cfg *config.Config, authSvc *auth.Service, box *secrets.Box, rec *audit.Recorder, ui fs.FS) (*Server, error) {
	trusted, err := config.ParsePrefixes(cfg.TrustedProxies)
	if err != nil {
		return nil, err
	}
	s := &Server{
		cfg:          cfg,
		auth:         authSvc,
		rec:          rec,
		entryMAC:     box.Derive("entry-cookie", 32),
		trusted:      trusted,
		limiter:      newIPLimiter(30, 120),
		uploads:      newIPLimiter(100, 400),
		ui:           ui,
		mounts:       map[string]http.Handler{},
		public:       map[string]http.Handler{},
		mainPrefixed: map[string]http.Handler{},
		pubPrefixed:  map[string]http.Handler{},
		open:         map[string]bool{},
		ls:           listenSet{name: "panel", want: cfg.Binds(), open: map[string]net.Listener{}, index: map[string]int{}, errc: make(chan error, 1)},
	}
	s.ls.proxy = s.manyClients
	s.pub.limiter = newIPLimiter(30, 120)
	s.pub.ls = listenSet{name: "public port", open: map[string]net.Listener{}, index: map[string]int{}, proxy: s.manyClients}
	_ = s.pub.bind(cfg.PublicListen, cfg.PublicInterfaces, cfg.PublicEdgeOnly && cfg.PublicListen != "")
	s.apiMux = chi.NewRouter()
	hc := huma.DefaultConfig("Ingrest API", version.Version)
	hc.OpenAPIPath = ""
	hc.DocsPath = ""
	hc.SchemasPath = ""
	hc.CreateHooks = nil
	hc.Servers = []*huma.Server{{URL: api.Prefix}}
	hc.Info.Description = apiDescription
	hc.Components.SecuritySchemes = map[string]*huma.SecurityScheme{
		"bearer":  {Type: "http", Scheme: "bearer", Description: "API token (igt_...)"},
		"session": {Type: "apiKey", In: "cookie", Name: SessionCookie},
	}
	s.registry = api.NewRegistry(humachi.New(s.apiMux, hc), rec)
	return s, nil
}

func (s *Server) manyClients(ip netip.Addr) bool {
	return s.cfg.Dev.RateExempt(ip) || slices.ContainsFunc(s.trusted, func(p netip.Prefix) bool { return p.Contains(ip) })
}

func (s *Server) Registry() *api.Registry { return s.registry }

func (s *Server) Mount(pattern string, h http.Handler) { s.mounts[pattern] = h }

func (s *Server) MountPublic(pattern string, h http.Handler) { s.public[pattern] = h }

func (s *Server) MountPrefixed(routes func(prefix string) map[string]http.Handler) {
	maps.Copy(s.mainPrefixed, routes(s.cfg.EntryPath))
	maps.Copy(s.pubPrefixed, routes(s.PublicPrefix()))
}

func (s *Server) PublicPrefix() string {
	if s.cfg.PublicPath != "" {
		return s.cfg.PublicPath
	}
	return s.cfg.EntryPath
}

func (s *Server) MountOpen(pattern string, h http.Handler) {
	s.mounts[pattern] = h
	s.open[pattern] = true
}

func (s *Server) EnterCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     EntryCookie,
		Value:    s.entryToken(),
		Path:     "/",
		MaxAge:   int(entryMaxAge.Seconds()),
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) SetNodeRouter(f func(id string) (http.Handler, bool)) { s.nodes = f }

func (s *Server) SetTokenSeen(f func(TokenUse)) { s.tokenSeen = f }

func (s *Server) seen(u TokenUse) {
	if s.tokenSeen != nil {
		s.tokenSeen(u)
	}
}

func (s *Server) mcpPath(path string) bool {
	return path == "/mcp" || path == s.cfg.EntryPath+"/mcp" || path == s.PublicPrefix()+"/mcp"
}

func (s *Server) SetAPIMiddleware(mw func(http.Handler) http.Handler) { s.apiMW = mw }

func (s *Server) Handler() http.Handler {
	r := chi.NewRouter()
	r.Use(recoverer)
	r.Use(readDeadline)
	r.Use(s.clientIP)
	r.Use(securityHeaders)
	r.Use(s.rateLimit)
	r.NotFound(notFound)
	r.MethodNotAllowed(notFound)
	r.Get(s.cfg.EntryPath, func(w http.ResponseWriter, r *http.Request) {
		if limited(r) {
			notFound(w, r)
			return
		}
		s.enter(w, r)
	})
	for pattern, h := range s.public {
		r.Handle(pattern, s.mainOnly(noStore(h)))
	}
	for pattern, h := range s.mainPrefixed {
		r.Handle(pattern, s.mainOnly(noStore(h)))
	}
	r.Post(NodeHookPrefix+"*", s.mainOnly(http.HandlerFunc(s.nodeHook)).ServeHTTP)
	r.Group(func(r chi.Router) {
		r.Use(s.gate)
		r.Use(s.authenticate)
		r.Use(crossOrigin)
		r.Use(staleTab)
		r.Use(s.nodeProxy)
		s.mountAPI(r)
		for pattern, h := range s.mounts {
			r.Handle(pattern, noStore(h))
		}
		r.Get("/*", s.spa)
	})
	return r
}

func (s *Server) Run(ctx context.Context) error {
	tlsCfg, err := tlsConfig(s.cfg.TLS.Cert, s.cfg.TLS.Key)
	if err != nil {
		return err
	}
	tlsCfg.GetCertificate = s.panelCertificate(tlsCfg.GetCertificate)
	srv := httpServer(ctx, s.Handler())
	srv.ErrorLog = slog.NewLogLogger(slog.Default().Handler(), slog.LevelDebug)
	srv.ConnContext = deviceContext
	stopLocal, err := s.ServeLocal(ctx)
	if err != nil {
		return err
	}
	defer stopLocal()
	defer s.runPublic(ctx)()
	if s.edge != "" {
		stopEdge, err := s.serveEdge(ctx, s.edge, viaEdge(s.Handler()))
		if err != nil {
			return err
		}
		defer stopEdge()
	}
	if s.pubEdge != "" {
		stopPub, err := s.serveEdge(ctx, s.pubEdge, s.PublicHandler())
		if err != nil {
			return err
		}
		defer stopPub()
	}
	s.ls.mu.Lock()
	s.ls.ctx, s.ls.srv, s.ls.tls = ctx, srv, tlsCfg
	errs := s.ls.reconcile()
	failed := s.ls.startFailed(s.cfg.Binds())
	s.ls.mu.Unlock()
	if failed && len(errs) > 0 {
		return errs[0]
	}
	errc := s.ls.errc
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	s.ls.mu.Lock()
	s.ls.srv = nil
	s.ls.mu.Unlock()
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return err
	}
	return nil
}

func httpServer(ctx context.Context, h http.Handler) *http.Server {
	return &http.Server{
		Handler:                      h,
		ReadHeaderTimeout:            10 * time.Second,
		IdleTimeout:                  120 * time.Second,
		MaxHeaderBytes:               64 << 10,
		WriteTimeout:                 writeTimeout,
		DisableGeneralOptionsHandler: true,
		BaseContext:                  func(net.Listener) context.Context { return ctx },
	}
}

func (s *Server) clientIP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip := httpx.ResolveClientIP(r, s.trusted)
		if !s.allow.Load().Contains(ip) {
			httpx.Deny(w, r)
			return
		}
		ctx := httpx.WithUserAgent(httpx.WithClientIP(r.Context(), ip), r.UserAgent())
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

const uploadsPrefix = api.Prefix + "/files/uploads"

func (s *Server) rateLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/assets/") && acceptsGzip(r) {
			next.ServeHTTP(w, r)
			return
		}
		lim := s.limiter
		if strings.HasPrefix(r.URL.Path, uploadsPrefix) {
			lim = s.uploads
		}
		if !s.limitOK(lim, httpx.ClientIP(r.Context())) {
			switch {
			case s.mayAnswer(r):
				tooMany(w, r)
			case bearer(r) != "" && !s.pub.on.Load():
				next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), limitedKey{}, true)))
			default:
				notFound(w, r)
			}
			return
		}
		next.ServeHTTP(w, r)
	})
}

type limitedKey struct{}

func limited(r *http.Request) bool {
	on, _ := r.Context().Value(limitedKey{}).(bool)
	return on
}

func tooMany(w http.ResponseWriter, r *http.Request) {
	if r.Body != nil && r.Body != http.NoBody {
		_ = http.NewResponseController(w).SetReadDeadline(time.Now())
	}
	w.Header().Set("Retry-After", "1")
	w.WriteHeader(http.StatusTooManyRequests)
}

var (
	bodyTimeout   = time.Minute
	uploadTimeout = 15 * time.Minute
	writeTimeout  = 2 * time.Minute
)

func readDeadline(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		limitBody(w, r, bodyTimeout)
		next.ServeHTTP(w, r)
	})
}

func forwardedDeadline(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d := bodyTimeout
		if strings.HasPrefix(r.URL.Path, uploadsPrefix) {
			d = uploadTimeout
		}
		limitBody(w, r, d)
		next.ServeHTTP(w, r)
	})
}

func limitBody(w http.ResponseWriter, r *http.Request, d time.Duration) {
	if r.Body == nil || r.Body == http.NoBody {
		return
	}
	rc := http.NewResponseController(w)
	if rc.SetReadDeadline(time.Now().Add(d)) == nil {
		r.Body = &deadlineBody{ReadCloser: r.Body, rc: rc}
	}
}

func authenticated(w http.ResponseWriter, r *http.Request) {
	keepConn(r.Context())
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	if b, ok := r.Body.(*deadlineBody); ok && !b.cleared && strings.HasPrefix(r.URL.Path, uploadsPrefix) {
		_ = b.rc.SetReadDeadline(time.Now().Add(uploadTimeout))
	}
}

type deadlineBody struct {
	io.ReadCloser
	rc      *http.ResponseController
	cleared bool
}

func (b *deadlineBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if errors.Is(err, io.EOF) && !b.cleared {
		b.cleared = true
		_ = b.rc.SetReadDeadline(time.Time{})
	}
	return n, err
}

func (s *Server) entryToken() string { return entryToken(s.entryMAC, s.cfg.EntryPath) }

func entryToken(mac []byte, entryPath string) string {
	m := hmac.New(sha256.New, mac)
	m.Write([]byte(entryPath))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func NextEntryCookie(box *secrets.Box, entryPath string) http.Cookie {
	return http.Cookie{
		Name:     EntryNext,
		Value:    entryToken(box.Derive("entry-cookie", 32), entryPath),
		Path:     "/",
		MaxAge:   int(entryMaxAge.Seconds()),
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	}
}

func (s *Server) enter(w http.ResponseWriter, r *http.Request) {
	s.EnterCookie(w)
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, localTarget(r.URL.Query().Get("to")), http.StatusFound)
}

func localTarget(to string) string {
	if !strings.HasPrefix(to, "/") || strings.HasPrefix(to, "//") || strings.ContainsAny(to, "\\\r\n\t") {
		return "/"
	}
	u, err := url.Parse(to)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil {
		return "/"
	}
	return to
}

func (s *Server) hasEntry(r *http.Request) bool {
	return s.entryIn(r, EntryCookie) || s.entryIn(r, EntryNext)
}

func (s *Server) entryIn(r *http.Request, name string) bool {
	c, err := r.Cookie(name)
	return err == nil && hmac.Equal([]byte(c.Value), []byte(s.entryToken()))
}

func (s *Server) mayAnswer(r *http.Request) bool {
	if s.hasEntry(r) {
		return true
	}
	return !s.pub.on.Load() && (s.open[r.URL.Path] || s.mainPrefixed[r.URL.Path] != nil)
}

func (s *Server) gate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		public := s.pub.on.Load()
		if public && bearer(r) != "" {
			notFound(w, r)
			return
		}
		entered := s.open[r.URL.Path] && !public
		if !entered {
			entered = s.hasEntry(r)
		}
		if !s.entryIn(r, EntryCookie) && s.entryIn(r, EntryNext) {
			s.EnterCookie(w)
		}
		if !entered && bearer(r) == "" {
			notFound(w, r)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), enteredKey{}, entered)))
	})
}

type enteredKey struct{}

func (s *Server) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		ip := httpx.ClientIP(ctx)
		if raw := bearer(r); raw != "" {
			entered := ctxEntered(ctx)
			if s.auth.Limiter().Blocked("token|"+ip.String()) > 0 {
				if !entered {
					notFound(w, r)
					return
				}
				writeProblem(w, api.NewError(http.StatusTooManyRequests, "locked", "too many failed attempts"))
				return
			}
			if s.pairs(r, raw) {
				if limited(r) {
					tooMany(w, r)
					return
				}
				next.ServeHTTP(w, r)
				return
			}
			p, err := s.auth.TokenPrincipal(ctx, raw, ip)
			if err != nil {
				if !errors.Is(err, auth.ErrTokenInvalid) {
					authUnavailable(w, r, entered, err)
					return
				}
				if re, ok := errors.AsType[*auth.RefusedError](err); ok {
					s.seen(TokenUse{TokenID: re.TokenID, Name: re.Name, Grant: re.Grant, IP: ip, MCP: s.mcpPath(r.URL.Path), Refused: true})
				}
				s.auth.Limiter().Fail("token|" + ip.String())
				if !entered {
					notFound(w, r)
					return
				}
				writeProblem(w, api.Unauthorized())
				return
			}
			mcp := s.mcpPath(r.URL.Path)
			if p.NewAddr {
				s.seen(TokenUse{TokenID: p.TokenID, Name: p.TokenName, Grant: p.Grant, IP: ip, MCP: mcp})
			}
			if p.Grant != "" && !mcp {
				writeProblem(w, api.NewError(http.StatusForbidden, "mcp_only", "this token was issued for MCP and works only there"))
				return
			}
			if limited(r) {
				tooMany(w, r)
				return
			}
			authenticated(w, r)
			next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(ctx, p)))
			return
		}
		bound, req := sessionBinding(r)
		if c, err := r.Cookie(SessionCookie); err == nil && bound != nil {
			p, err := s.auth.SessionPrincipal(ctx, c.Value, bound, ip.String())
			if err == nil {
				p.IP = ip
				if p.Touched && s.entryIn(r, EntryCookie) {
					s.EnterCookie(w)
				}
				ctx, r = auth.WithPrincipal(ctx, p), req
				if isWebSocket(r) {
					w.Header().Set(wsProtocolHeader, wsProtocol)
				}
				authenticated(w, r)
			} else if !errors.Is(err, auth.ErrSessionInvalid) {
				authUnavailable(w, r, ctxEntered(ctx), err)
				return
			}
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func ctxEntered(ctx context.Context) bool {
	entered, _ := ctx.Value(enteredKey{}).(bool)
	return entered
}

func authUnavailable(w http.ResponseWriter, r *http.Request, entered bool, err error) {
	slog.Error("auth store", "err", err)
	if !entered {
		notFound(w, r)
		return
	}
	writeProblem(w, api.NewError(http.StatusServiceUnavailable, "store_unavailable", "the panel cannot read its database, try again"))
}

func (s *Server) openAPI(w http.ResponseWriter, r *http.Request) {
	if auth.PrincipalFrom(r.Context()) == nil {
		writeProblem(w, api.Unauthorized())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(s.registry.API.OpenAPI())
}

const apiDescription = `Every action of the panel is an operation of this API; the web UI and the MCP server use the same operations, permissions and audit log.

**Authentication.** Send an API token as ` + "`Authorization: Bearer igt_…`" + `. Tokens are created on the API & MCP page and carry per-area scopes (` + "`<area>:read`, `<area>:write`" + `); the scope an operation needs is listed in ` + "`x-ingrest-scope`" + `. Signed-in browsers use the session cookie and must send ` + "`X-CSRF-Token`" + ` (the ` + "`csrf_token`" + ` of the sign-in reply) with every request: the cookie alone is refused.

**Extensions.** ` + "`x-ingrest-sudo`" + ` operations ask a signed-in user for a recent second factor and need the ` + "`sudo`" + ` scope on a token; ` + "`x-ingrest-session`" + ` operations are available only to signed-in users; ` + "`x-ingrest-destructive`" + ` marks operations that can lose data, stop services, weaken protection or run code. A token calling them over REST needs the ` + "`sudo`" + ` scope: REST calls are not covered by the plan approval of MCP. Tokens issued through OAuth work only on the MCP endpoint.

**Retries.** Send ` + "`Idempotency-Key: <unique string>`" + ` with POST, PUT, PATCH or DELETE to make a retry safe: for 24 hours the same key and request return the stored response with ` + "`Idempotent-Replayed: true`" + `, a different request with the same key gets 422, and a retry while the first call still runs gets 409. Server errors (5xx) are not stored.

**Jobs.** Long-running operations return a job. Follow it with ` + "`GET /jobs/{id}/wait`" + ` or ` + "`GET /jobs/{id}`" + `, its log with ` + "`GET /jobs/{id}/logs`" + ` or the server-sent events at ` + "`GET /jobs/{id}/events`" + `.

**Errors** are RFC 9457 problem details (` + "`application/problem+json`" + `); validation errors point at the field in ` + "`errors[].location`" + `.`

func bearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

func crossOrigin(next http.Handler) http.Handler {
	cop := http.NewCrossOriginProtection()
	protected := cop.Handler(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if bearer(r) != "" {
			next.ServeHTTP(w, r)
			return
		}
		protected.ServeHTTP(w, r)
	})
}

const uiHeader = "X-Ingrest-UI"

var signInPaths = []string{"/api/v1/auth/login", "/api/v1/auth/passkey/begin"}

func staleTab(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.Header.Get("Sec-Fetch-Site") == "same-origin" && r.Header.Get(uiHeader) == "" && slices.Contains(signInPaths, r.URL.Path) {
			writeProblem(w, api.Conflict("panel_updated", "the panel was updated: reload this page, then sign in"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func noStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Strict-Transport-Security", "max-age=31536000")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=(), clipboard-read=()")
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		next.ServeHTTP(w, r)
	})
}

func notFound(w http.ResponseWriter, r *http.Request) { httpx.Deny(w, r) }

func writeProblem(w http.ResponseWriter, err error) {
	var se huma.StatusError
	if !errors.As(err, &se) {
		se = api.NewError(http.StatusInternalServerError, "internal", "internal error")
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(se.GetStatus())
	_ = json.NewEncoder(w).Encode(se)
}

func (s *Server) mountAPI(r chi.Router) {
	h := noStore(s.apiMux)
	if s.apiMW != nil {
		h = s.apiMW(h)
	}
	r.Mount(api.Prefix, http.StripPrefix(api.Prefix, h))
	r.Get("/api/openapi.json", s.openAPI)
}
