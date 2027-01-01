package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/hashicorp/yamux"
	"golang.org/x/time/rate"

	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/httpx"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/summary"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	healthEvery      = 30 * time.Second
	healthTimeout    = 10 * time.Second
	endpointKey      = "nodes.endpoint"
	DefaultPort      = 42010
	maxHandshakes    = 64
	knownHandshakes  = 16
	reconnectGrace   = 3 * time.Minute
	enrollEvery      = 10 * time.Second
	enrollBurst      = 5
	connectEvery     = time.Second
	connectBurst     = 20
	nodeHost         = "node"
	rejectAuditGap   = time.Minute
	rejectAuditBurst = 10
	maxEnrollHeader  = 8 << 10
	maxNodeInfo      = 64 << 10
	maxVersion       = 64
)

var (
	ErrNodeNotFound = errors.New("node not found")
	ErrLocalNode    = errors.New("the local node cannot be removed")
	ErrEndpointOff  = errors.New("turn on the node endpoint first")
	ErrNoHost       = errors.New("set the address nodes connect to")
	errBadCode      = errors.New("bad join code")
	errNodeLive     = errors.New("node connected")
	errNodeRecent   = errors.New("node seen recently")
	errEndpointOpen = errors.New("endpoint opened recently")
	errNodeMoving   = errors.New("node moving")
	errNodeMoved    = errors.New("node moved recently")
)

type ControllerDeps struct {
	Store       *store.Store
	Dir         string
	Name        func() string
	DefaultHost func(ctx context.Context) string
	OnChange    func(op, target string)
	OnEndpoint  func(ctx context.Context)
	Audit       *audit.Recorder
	Version     string
}

type NodeEndpoint struct {
	Enabled bool   `json:"enabled"`
	Port    int    `json:"port,omitempty" minimum:"0" maximum:"65535" doc:"TCP port nodes connect to; default 42010"`
	Host    string `json:"host,omitempty" maxLength:"253" doc:"Host name or IP nodes connect to; empty uses the main address of this server"`
}

type NodeEndpointStatus struct {
	NodeEndpoint
	Address     string `json:"address,omitempty" doc:"host:port put into join codes"`
	Listening   bool   `json:"listening"`
	Error       string `json:"error,omitempty"`
	Fingerprint string `json:"fingerprint" doc:"SHA-256 of the controller certificate; nodes pin it"`
}

type RemoteStatus struct {
	Online      bool
	Version     string
	APILevel    int
	Error       string
	Checked     time.Time
	ConnectedAt time.Time
	Node        json.RawMessage
	Panel       *PanelPolicy
	Summary     *summary.Part
}

type PanelPolicy struct {
	When    string `json:"when"`
	Pending string `json:"pending,omitempty"`
}

func cleanPanel(raw json.RawMessage) *PanelPolicy {
	var p *PanelPolicy
	if len(raw) == 0 || json.Unmarshal(raw, &p) != nil || p == nil || !slices.Contains([]string{"notify", "window", "now"}, p.When) {
		return nil
	}
	p.Pending = clipTo(p.Pending, maxVersion)
	return p
}

type remote struct {
	row    db.Node
	sess   *yamux.Session
	since  time.Time
	lost   time.Time
	moved  time.Time
	client *http.Client
	timed  *timedTransport
	proxy  *httputil.ReverseProxy
	status RemoteStatus
	ctx    context.Context
	cancel context.CancelFunc
}

func (r *remote) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	stop := context.AfterFunc(r.ctx, cancel)
	defer stop()
	r.proxy.ServeHTTP(&finalOnly{ResponseWriter: w, panel: w.Header().Clone()}, req.WithContext(ctx))
}

type finalOnly struct {
	http.ResponseWriter
	panel   http.Header
	cleared bool
}

func (f *finalOnly) WriteHeader(code int) {
	if code >= 100 && code < 200 && code != http.StatusSwitchingProtocols {
		f.cleared = true
		return
	}
	if f.cleared {
		maps.Copy(f.Header(), f.panel)
	}
	f.ResponseWriter.WriteHeader(code)
}

func (f *finalOnly) Unwrap() http.ResponseWriter { return f.ResponseWriter }

type trailerFilter struct {
	io.ReadCloser
	res *http.Response
}

func (t *trailerFilter) Read(p []byte) (int, error) {
	n, err := t.ReadCloser.Read(p)
	if err != nil {
		dropHeaders(t.res.Trailer)
	}
	return n, err
}

type Controller struct {
	deps ControllerDeps
	id   *Identity

	mu     sync.RWMutex
	nodes  map[string]*remote
	loadMu sync.Mutex
	joinMu sync.Mutex

	recMu     sync.Mutex
	epMu      sync.Mutex
	ctx       context.Context
	ln        net.Listener
	enroll    *http.Server
	epErr     string
	listening NodeEndpoint
	handshake chan struct{}
	reserved  chan struct{}
	peers     map[netip.Prefix]struct{}
	moving    map[string]bool
	opened    time.Time
	enrolls   *gate
	connects  *gate
	pending   inflight
	wide      inflight

	rejectMu   sync.Mutex
	lastReject map[string]time.Time
	rejects    *rate.Limiter
}

func NewController(deps ControllerDeps) (*Controller, error) {
	id, err := LoadIdentity(deps.Dir, "ingrest-controller")
	if err != nil {
		return nil, fmt.Errorf("controller identity: %w", err)
	}
	return &Controller{
		deps: deps, id: id, nodes: map[string]*remote{},
		handshake: make(chan struct{}, maxHandshakes),
		reserved:  make(chan struct{}, knownHandshakes),
		peers:     map[netip.Prefix]struct{}{},
		moving:    map[string]bool{},
		pending:   inflight{max: peerHandshakes},
		wide:      inflight{max: wideHandshakes},
		enrolls:   newGate(enrollEvery, enrollBurst),
		connects:  newGate(connectEvery, connectBurst),
		rejects:   rate.NewLimiter(rate.Every(rejectAuditGap), rejectAuditBurst),
	}, nil
}

func (c *Controller) Fingerprint() string { return c.id.Fingerprint }

func (c *Controller) changed(op, target string) {
	if c.deps.OnChange != nil {
		c.deps.OnChange(op, target)
	}
}

func (c *Controller) transport(r *remote) *http.Transport {
	return &http.Transport{
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			c.mu.RLock()
			s := r.sess
			c.mu.RUnlock()
			if s == nil || s.IsClosed() {
				return nil, errNotConnected
			}
			return s.Open()
		},
		ResponseHeaderTimeout: 60 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConnsPerHost:   8,
	}
}

type proxyTimeoutKey struct{}

func WithProxyTimeout(ctx context.Context, d time.Duration) context.Context {
	return context.WithValue(ctx, proxyTimeoutKey{}, d)
}

func ProxyTimeoutFrom(ctx context.Context) (time.Duration, bool) {
	d, ok := ctx.Value(proxyTimeoutKey{}).(time.Duration)
	return d, ok
}

type timedTransport struct {
	base *http.Transport
	mu   sync.Mutex
	long map[time.Duration]*http.Transport
}

func (t *timedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	d, ok := ProxyTimeoutFrom(req.Context())
	if !ok || d <= 0 {
		return roundTrip(t.base, req)
	}
	return roundTrip(t.timed(d), req)
}

func (t *timedTransport) timed(d time.Duration) *http.Transport {
	t.mu.Lock()
	defer t.mu.Unlock()
	if tr, ok := t.long[d]; ok {
		return tr
	}
	if t.long == nil {
		t.long = map[time.Duration]*http.Transport{}
	}
	tr := t.base.Clone()
	tr.ResponseHeaderTimeout = d
	t.long[d] = tr
	return tr
}

func roundTrip(tr *http.Transport, req *http.Request) (*http.Response, error) {
	attempts := 0
	ctx := httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{GetConn: func(string) {
		if attempts++; attempts > 1 {
			tr.CloseIdleConnections()
		}
	}})
	return tr.RoundTrip(req.WithContext(ctx))
}

func (t *timedTransport) CloseIdleConnections() {
	t.base.CloseIdleConnections()
	t.mu.Lock()
	long := slices.Collect(maps.Values(t.long))
	t.mu.Unlock()
	for _, tr := range long {
		tr.CloseIdleConnections()
	}
}

func (c *Controller) newRemote(row db.Node) *remote {
	r := &remote{row: row}
	tr := c.transport(r)
	r.timed = &timedTransport{base: tr}
	r.client = &http.Client{Transport: tr, Timeout: healthTimeout}
	target := &url.URL{Scheme: "http", Host: nodeHost}
	r.proxy = &httputil.ReverseProxy{
		Transport:     r.timed,
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Host = pr.In.Host
			for _, h := range []string{"Cookie", "Authorization", HeaderNode, HeaderPrincipal, "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "Forwarded"} {
				pr.Out.Header.Del(h)
			}
			q := pr.Out.URL.Query()
			if q.Has("node") {
				q.Del("node")
				pr.Out.URL.RawQuery = q.Encode()
			}
			if p := auth.PrincipalFrom(pr.In.Context()); p != nil {
				pr.Out.Header.Set(HeaderPrincipal, encodePrincipal(p))
				if pr.Out.Header.Get(HeaderCSRF) != "" {
					pr.Out.Header.Set(HeaderCSRF, nodeCSRF)
				}
			}
			setPeerHeaders(pr.Out.Header, c.deps.Version)
		},
		ModifyResponse: func(res *http.Response) error {
			dropHeaders(res.Header)
			dropHeaders(res.Trailer)
			if loc := res.Header.Values("Location"); len(loc) > 0 && (len(loc) > 1 || isRedirect(res.StatusCode) || !localPath(loc[0])) {
				res.Header.Del("Location")
			}
			res.Header.Set("Cache-Control", "no-store")
			if res.StatusCode != http.StatusSwitchingProtocols {
				res.Body = &trailerFilter{ReadCloser: res.Body, res: res}
			}
			if rewrite, frames := rewritesNodeID(res); rewrite {
				rewriteNodeID(res, row.ID, frames)
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, req *http.Request, err error) {
			name := c.name(row)
			level := slog.LevelWarn
			if errors.Is(err, errNotConnected) {
				level = slog.LevelDebug
			}
			slog.Log(req.Context(), level, "node proxy", "node", name, "path", req.URL.Path, "err", err)
			if strings.HasPrefix(req.URL.Path, "/hooks/") {
				httpx.Deny(w, req)
				return
			}
			problem(w, http.StatusBadGateway, "node_unreachable", fmt.Sprintf("node %s is unreachable: %s", name, clip(err.Error())))
		},
	}
	r.ctx, r.cancel = context.WithCancel(context.Background())
	return r
}

func (r *remote) close() {
	r.cancel()
	if r.sess != nil {
		_ = r.sess.Close()
	}
	r.timed.CloseIdleConnections()
}

func dropHeaders(h http.Header) {
	for k := range h {
		if dropResponseHeader(k) {
			delete(h, k)
		}
	}
}

func dropResponseHeader(h string) bool {
	h = http.CanonicalHeaderKey(h)
	switch h {
	case "Set-Cookie", "Set-Cookie2", "Clear-Site-Data", "Refresh", "Strict-Transport-Security", "Alt-Svc", "Link", "Service-Worker-Allowed",
		"Content-Security-Policy", "Content-Security-Policy-Report-Only", "X-Frame-Options", "X-Content-Type-Options", "Referrer-Policy", "Permissions-Policy",
		"Nel", "Report-To", "Reporting-Endpoints", "Expect-Ct", "Public-Key-Pins", "Accept-Ch", "Critical-Ch", "Document-Policy", "Integrity-Policy", "Sourcemap", "X-Sourcemap":
		return true
	}
	return strings.HasSuffix(h, "-Report-Only") || strings.HasPrefix(h, "Attribution-Reporting-") || strings.HasPrefix(h, "Access-Control-") || strings.HasPrefix(h, "Cross-Origin-")
}

func clip(s string) string { return clipTo(s, 300) }

func clipTo(s string, limit int) string {
	s = textx.Printable(s)
	if len(s) <= limit {
		return s
	}
	return textx.Cut(s, limit) + "…"
}

func cleanInfo(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || len(raw) > maxNodeInfo {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return nil
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if enc.Encode(cleanValue(v)) != nil || out.Len() > maxNodeInfo {
		return nil
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n"))
}

func cleanValue(v any) any {
	switch v := v.(type) {
	case string:
		return clip(v)
	case []any:
		for i := range v {
			v[i] = cleanValue(v[i])
		}
	case map[string]any:
		out := make(map[string]any, len(v))
		for _, k := range slices.Sorted(maps.Keys(v)) {
			ck := clip(k)
			if _, dup := out[ck]; !dup || ck == k {
				out[ck] = cleanValue(v[k])
			}
		}
		return out
	}
	return v
}

func isRedirect(status int) bool { return status >= 300 && status < 400 }

func localPath(s string) bool {
	return strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "//") && !strings.ContainsAny(s, "\\\r\n\t")
}

func (c *Controller) load(ctx context.Context) error {
	c.loadMu.Lock()
	defer c.loadMu.Unlock()
	rows, err := c.deps.Store.Q.ListNodes(ctx)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	seen := map[string]bool{}
	for _, row := range rows {
		if row.ID == store.LocalNode || row.Fingerprint == "" {
			continue
		}
		seen[row.ID] = true
		if old, ok := c.nodes[row.ID]; ok && old.row.Fingerprint == row.Fingerprint {
			if old.sess != nil {
				row.Address = old.row.Address
			}
			old.row = row
			continue
		} else if ok {
			old.close()
			r := c.newRemote(row)
			r.moved = time.Now()
			c.nodes[row.ID] = r
			continue
		}
		c.nodes[row.ID] = c.newRemote(row)
	}
	for id, r := range c.nodes {
		if !seen[id] {
			r.close()
			delete(c.nodes, id)
		}
	}
	c.indexPeers()
	return nil
}

func (c *Controller) indexPeers() {
	peers := make(map[netip.Prefix]struct{}, len(c.nodes))
	for _, r := range c.nodes {
		if a, err := netip.ParseAddr(r.row.Address); err == nil {
			peers[peerKey(a.Unmap())] = struct{}{}
		}
	}
	c.peers = peers
}

func (c *Controller) Reload(ctx context.Context) error { return c.load(ctx) }

func (c *Controller) name(row db.Node) string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if r, ok := c.nodes[row.ID]; ok {
		return r.row.Name
	}
	return row.Name
}

func (c *Controller) Run(ctx context.Context) {
	c.epMu.Lock()
	c.ctx = ctx
	c.epMu.Unlock()
	if err := c.load(ctx); err != nil {
		slog.Warn("load nodes", "err", err)
	}
	c.reconcile(ctx)
	t := time.NewTicker(healthEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			c.epMu.Lock()
			c.stopListener()
			c.epMu.Unlock()
			c.mu.Lock()
			for _, r := range c.nodes {
				r.close()
			}
			c.mu.Unlock()
			return
		case <-t.C:
			c.reconcile(ctx)
			c.checkAll(ctx)
		}
	}
}

func (c *Controller) checkAll(ctx context.Context) {
	c.mu.RLock()
	list := make([]*remote, 0, len(c.nodes))
	for _, r := range c.nodes {
		list = append(list, r)
	}
	c.mu.RUnlock()
	var wg sync.WaitGroup
	for _, r := range list {
		wg.Go(func() { c.check(ctx, r) })
	}
	wg.Wait()
}

func (c *Controller) check(ctx context.Context, r *remote) {
	st := RemoteStatus{Checked: time.Now().UTC()}
	var res struct {
		Version     string          `json:"version"`
		APILevel    int             `json:"api_level"`
		Node        json.RawMessage `json:"node"`
		PanelUpdate json.RawMessage `json:"panel_update"`
		Summary     json.RawMessage `json:"summary"`
	}
	c.mu.RLock()
	id, sess := r.row.ID, r.sess
	c.mu.RUnlock()
	var err error
	if sess == nil || sess.IsClosed() {
		err = errNotConnected
	} else {
		err = c.do(ctx, r.client, http.MethodGet, healthPath, nil, &res, nil, healthTimeout)
	}
	if err != nil {
		st.Error = err.Error()
	} else {
		st.Online, st.Version, st.APILevel, st.Node = true, clipTo(res.Version, maxVersion), min(max(res.APILevel, 0), maxAPILevel), cleanInfo(res.Node)
		st.Panel, st.Summary = cleanPanel(res.PanelUpdate), summary.Parse(res.Summary)
	}
	c.mu.Lock()
	if r.sess != sess {
		c.mu.Unlock()
		return
	}
	was := r.status.Online
	if !st.Online {
		st.Summary = r.status.Summary
	}
	r.status = st
	name := r.row.Name
	c.mu.Unlock()
	if st.Online {
		_ = c.deps.Store.Q.TouchNode(ctx, db.TouchNodeParams{LastSeen: sql.NullTime{Time: store.Now(), Valid: true}, ID: id})
	}
	if was != st.Online {
		c.changed("nodeHealth", name)
	}
}

func (c *Controller) do(ctx context.Context, client *http.Client, method, path string, body, out any, hdr http.Header, timeout time.Duration) error {
	var rd io.Reader = http.NoBody
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "http://"+nodeHost+path, rd)
	if err != nil {
		return err
	}
	for k, v := range hdr {
		req.Header[k] = v
	}
	setPeerHeaders(req.Header, c.deps.Version)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) && errors.Is(ue.Err, errNotConnected) {
			return errNotConnected
		}
		return err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode >= 300 {
		var p struct {
			Detail string `json:"detail"`
		}
		if json.Unmarshal(raw, &p) == nil && p.Detail != "" {
			return errors.New(clip(p.Detail))
		}
		return fmt.Errorf("agent answered %s", res.Status)
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func (c *Controller) Remove(ctx context.Context, id string) (name string, left bool, err error) {
	if id == store.LocalNode {
		return "", false, ErrLocalNode
	}
	row, err := c.deps.Store.Q.GetNode(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, ErrNodeNotFound
	}
	if err != nil {
		return "", false, err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*healthTimeout)
	defer cancel()
	c.mu.RLock()
	r := c.nodes[id]
	c.mu.RUnlock()
	if r != nil {
		if err := c.do(ctx, r.client, http.MethodPost, leavePath, nil, nil, nil, healthTimeout); err != nil {
			slog.Warn("node leave", "node", row.Name, "err", err)
		} else {
			left = true
		}
	}
	if err := c.deps.Store.Q.DeleteNode(ctx, id); err != nil {
		return "", false, err
	}
	if err := c.load(ctx); err != nil {
		return "", false, err
	}
	c.changed("removeNode", row.Name)
	return row.Name, left, nil
}

func (c *Controller) Status(id string) (RemoteStatus, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	r, ok := c.nodes[id]
	if !ok {
		return RemoteStatus{}, false
	}
	st := r.status
	st.ConnectedAt = r.since
	return st, true
}

func (c *Controller) Statuses() []RemoteStatus {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]RemoteStatus, 0, len(c.nodes))
	for _, r := range c.nodes {
		out = append(out, r.status)
	}
	return out
}

func (c *Controller) Remotes(context.Context) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.nodes) > 0
}

func (c *Controller) Node(id string) (db.Node, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	r, ok := c.nodes[id]
	if !ok {
		return db.Node{}, false
	}
	return r.row, true
}

func (c *Controller) Do(ctx context.Context, id string, p *auth.Principal, method, path string, body, out any, timeout time.Duration) error {
	c.mu.RLock()
	r, ok := c.nodes[id]
	c.mu.RUnlock()
	if !ok {
		return ErrNodeNotFound
	}
	hdr := http.Header{}
	hdr.Set(HeaderPrincipal, encodePrincipal(p))
	return c.do(ctx, &http.Client{Transport: r.client.Transport}, method, path, body, out, hdr, timeout)
}

func (c *Controller) Proxy(id string) (http.Handler, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	r, ok := c.nodes[id]
	if !ok {
		return nil, false
	}
	return r, true
}

func (c *Controller) Endpoint(ctx context.Context) NodeEndpoint {
	ep, _ := c.endpoint(ctx)
	return ep
}

func (c *Controller) endpoint(ctx context.Context) (NodeEndpoint, error) {
	var ep NodeEndpoint
	if _, err := store.LoadJSON(ctx, c.deps.Store.Q, endpointKey, &ep); err != nil && !errors.Is(err, store.ErrDamaged) {
		ep.Port = DefaultPort
		return ep, err
	}
	if ep.Port == 0 {
		ep.Port = DefaultPort
	}
	return ep, nil
}

func (c *Controller) EndpointPort() int {
	c.epMu.Lock()
	defer c.epMu.Unlock()
	if c.ln == nil {
		return 0
	}
	return c.listening.Port
}

func (c *Controller) address(ctx context.Context, ep NodeEndpoint) string {
	host := ep.Host
	if host == "" && c.deps.DefaultHost != nil {
		host = c.deps.DefaultHost(ctx)
	}
	if host == "" {
		return ""
	}
	return net.JoinHostPort(host, strconv.Itoa(ep.Port))
}

func (c *Controller) EndpointStatus(ctx context.Context) NodeEndpointStatus {
	ep := c.Endpoint(ctx)
	st := NodeEndpointStatus{NodeEndpoint: ep, Address: c.address(ctx, ep), Fingerprint: c.id.Fingerprint}
	c.epMu.Lock()
	st.Listening, st.Error = c.ln != nil, c.epErr
	c.epMu.Unlock()
	return st
}

func validHost(h string) bool {
	if h == "" {
		return true
	}
	if _, err := netip.ParseAddr(h); err == nil {
		return true
	}
	if len(h) > 253 {
		return false
	}
	for label := range strings.SplitSeq(h, ".") {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
		for _, r := range label {
			if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' {
				return false
			}
		}
	}
	return true
}

func (c *Controller) SetEndpoint(ctx context.Context, ep NodeEndpoint) (NodeEndpointStatus, error) {
	if ep.Port == 0 {
		ep.Port = DefaultPort
	}
	ep.Host = strings.TrimSpace(ep.Host)
	if ep.Port < 1024 || ep.Port > 65535 {
		return NodeEndpointStatus{}, &fielderr.Error{Field: "port", Msg: "use 1024 to 65535"}
	}
	if !validHost(ep.Host) {
		return NodeEndpointStatus{}, &fielderr.Error{Field: "host", Msg: "use a host name or an IP address without a port"}
	}
	if err := store.SaveJSON(ctx, c.deps.Store.Q, endpointKey, ep); err != nil {
		return NodeEndpointStatus{}, err
	}
	if !ep.Enabled {
		c.joinMu.Lock()
		err := c.deps.Store.Q.DeleteAgentJoinCodes(ctx)
		c.joinMu.Unlock()
		if err != nil {
			return NodeEndpointStatus{}, err
		}
	}
	c.epMu.Lock()
	run := c.ctx
	c.epMu.Unlock()
	if run != nil {
		c.reconcile(run)
	}
	c.changed("updateNodeEndpoint", "")
	return c.EndpointStatus(ctx), nil
}

func (c *Controller) reconcile(ctx context.Context) {
	c.recMu.Lock()
	ep, err := c.endpoint(ctx)
	if err != nil {
		c.recMu.Unlock()
		if ctx.Err() == nil {
			slog.Warn("node endpoint setting", "err", err)
		}
		return
	}
	c.epMu.Lock()
	moved := c.ln != nil && (!ep.Enabled || ep.Port != c.listening.Port)
	if moved {
		c.stopListener()
	}
	started := false
	if ep.Enabled && c.ln == nil && ctx.Err() == nil {
		c.startListener(ctx, ep)
		started = c.ln != nil
	}
	c.epMu.Unlock()
	c.recMu.Unlock()
	if moved && !ep.Enabled {
		c.dropSessions()
	}
	if (moved || started) && c.deps.OnEndpoint != nil {
		c.deps.OnEndpoint(context.WithoutCancel(ctx))
	}
}

func (c *Controller) dropSessions() {
	c.mu.RLock()
	var list []*yamux.Session
	for _, r := range c.nodes {
		if r.sess != nil {
			list = append(list, r.sess)
		}
	}
	c.mu.RUnlock()
	for _, s := range list {
		_ = s.Close()
	}
}

func (c *Controller) stopListener() {
	if c.ln != nil {
		_ = c.ln.Close()
		c.ln = nil
	}
	if c.enroll != nil {
		_ = c.enroll.Close()
		c.enroll = nil
	}
	c.epErr = ""
}

func (c *Controller) startListener(ctx context.Context, ep NodeEndpoint) {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", ":"+strconv.Itoa(ep.Port))
	if err != nil {
		c.epErr = err.Error()
		slog.Warn("node endpoint", "port", ep.Port, "err", err)
		return
	}
	c.ln, c.listening, c.epErr, c.opened = ln, ep, "", time.Now()
	queue := newConnQueue(ln.Addr())
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+enrollPath, c.serveEnroll)
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		MaxHeaderBytes:    maxEnrollHeader,
		ErrorLog:          slog.NewLogLogger(slog.Default().Handler(), slog.LevelDebug),
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	srv.SetKeepAlivesEnabled(false)
	c.enroll = srv
	go func() { _ = srv.Serve(queue) }()
	go c.accept(ctx, ln, queue)
	slog.Info("node endpoint listening", "port", ep.Port, "fingerprint", c.id.Fingerprint[:16])
}

func (c *Controller) accept(ctx context.Context, ln net.Listener, queue *connQueue) {
	defer func() { _ = queue.Close() }()
	cfg := serverTLS(c.id)
	cfg.VerifyConnection = func(cs tls.ConnectionState) error {
		if cs.NegotiatedProtocol != tunnelALPN {
			return nil
		}
		fp := peerFingerprint(&cs)
		if _, err := c.deps.Store.Q.GetNodeByFingerprint(ctx, fp); errors.Is(err, sql.ErrNoRows) {
			return &unknownNode{fp: fp}
		}
		return nil
	}
	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
				return
			}
			slog.Warn("node endpoint accept", "err", err)
			select {
			case <-time.After(100 * time.Millisecond):
			case <-ctx.Done():
				return
			}
			continue
		}
		if !c.connects.Allow(peerAddr(conn)) {
			_ = conn.Close()
			continue
		}
		release, ok := c.takeSlot(peerAddr(conn))
		if !ok {
			_ = conn.Close()
			continue
		}
		go c.serveConn(ctx, ln, tls.Server(conn, cfg), queue, release)
	}
}

type unknownNode struct{ fp string }

func (*unknownNode) Error() string { return "unknown node" }

func (c *Controller) current(ln net.Listener) bool {
	c.epMu.Lock()
	defer c.epMu.Unlock()
	return c.ln == ln
}

func (c *Controller) takeSlot(addr netip.Addr) (func(), bool) {
	peer, wide := peerKey(addr), wideKey(addr)
	if !c.pending.take(peer) {
		return nil, false
	}
	known := c.knownPeer(peer)
	if !known && !c.wide.take(wide) {
		c.pending.give(peer)
		return nil, false
	}
	slots, taken := c.handshake, false
	select {
	case slots <- struct{}{}:
		taken = true
	default:
	}
	if !taken && known {
		slots = c.reserved
		select {
		case slots <- struct{}{}:
			taken = true
		default:
		}
	}
	if !taken {
		c.pending.give(peer)
		if !known {
			c.wide.give(wide)
		}
		return nil, false
	}
	return func() {
		<-slots
		c.pending.give(peer)
		if !known {
			c.wide.give(wide)
		}
	}, true
}

func (c *Controller) knownPeer(peer netip.Prefix) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	_, ok := c.peers[peer]
	return ok
}

func (c *Controller) claim(id string) (bool, error) {
	c.epMu.Lock()
	opened := c.opened
	c.epMu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.nodes[id]
	switch {
	case c.moving[id]:
		return false, errNodeMoving
	case r != nil && time.Since(r.moved) < reconnectGrace:
		return false, errNodeMoved
	case r != nil && r.sess != nil && !r.sess.IsClosed():
		return false, errNodeLive
	case r != nil && r.sess != nil, r != nil && time.Since(r.lost) < reconnectGrace:
		return false, errNodeRecent
	case time.Since(opened) < reconnectGrace:
		return false, errEndpointOpen
	}
	c.moving[id] = true
	return true, nil
}

func (c *Controller) unclaim(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.moving, id)
}

func (c *Controller) serveConn(ctx context.Context, ln net.Listener, conn *tls.Conn, queue *connQueue, release func()) {
	hctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	err := conn.HandshakeContext(hctx)
	cancel()
	release()
	peer := peerAddr(conn)
	if u, ok := errors.AsType[*unknownNode](err); ok && c.auditReject("tunnel", peer) {
		c.record(ctx, "nodeConnect", peer, "", "", u.fp, http.StatusForbidden)
	}
	if err != nil {
		_ = conn.Close()
		return
	}
	cs := conn.ConnectionState()
	if cs.NegotiatedProtocol != tunnelALPN {
		if !c.enrolls.Allow(peer) {
			_ = conn.Close()
			return
		}
		queue.push(ctx, conn)
		return
	}
	row, err := c.deps.Store.Q.GetNodeByFingerprint(ctx, peerFingerprint(&cs))
	if err != nil {
		_ = conn.Close()
		return
	}
	sess, err := yamux.Client(limitPings(conn), tunnelConfig())
	if err != nil {
		_ = conn.Close()
		return
	}
	c.attach(ctx, ln, row, sess, peer)
}

func (c *Controller) attach(ctx context.Context, ln net.Listener, row db.Node, sess *yamux.Session, peer netip.Addr) {
	c.mu.RLock()
	r, ok := c.nodes[row.ID]
	known := ok && r.row.Fingerprint == row.Fingerprint
	c.mu.RUnlock()
	if !known {
		if err := c.load(ctx); err != nil {
			slog.Warn("load nodes", "err", err)
		}
	}
	c.mu.Lock()
	r, ok = c.nodes[row.ID]
	if !ok || r.row.Fingerprint != row.Fingerprint || c.moving[row.ID] || !c.current(ln) {
		c.mu.Unlock()
		_ = sess.Close()
		return
	}
	old := r.sess
	r.sess, r.since = sess, time.Now()
	r.row.Address = peer.String()
	c.indexPeers()
	c.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
	r.timed.CloseIdleConnections()
	_ = c.deps.Store.Q.SeeNode(ctx, db.SeeNodeParams{LastSeen: sql.NullTime{Time: store.Now(), Valid: true}, Address: peer.String(), ID: row.ID})
	slog.Info("node connected", "node", row.Name, "peer", peer)
	c.check(ctx, r)
	go func() {
		select {
		case <-sess.CloseChan():
		case <-ctx.Done():
			_ = sess.Close()
		}
		c.mu.Lock()
		current := r.sess == sess
		if current {
			r.sess, r.since, r.lost = nil, time.Time{}, time.Now()
		}
		c.mu.Unlock()
		if current {
			slog.Info("node disconnected", "node", row.Name)
			c.check(context.WithoutCancel(ctx), r)
		}
	}()
}

type joinPayload struct {
	Address     string `json:"a"`
	Fingerprint string `json:"f"`
	Secret      string `json:"s"`
}

type NodeJoinCode struct {
	Code      string    `json:"code"`
	Address   string    `json:"address"`
	Name      string    `json:"name"`
	ExpiresAt time.Time `json:"expires_at"`
}

func checkNodeName(name string) error {
	if name == "" || utf8.RuneCountInString(name) > 64 {
		return &fielderr.Error{Field: "name", Msg: "use 1 to 64 characters"}
	}
	if strings.IndexFunc(name, func(r rune) bool { return !unicode.IsGraphic(r) }) >= 0 {
		return &fielderr.Error{Field: "name", Msg: "use printable characters only"}
	}
	if name == store.LocalNode {
		return &fielderr.Error{Field: "name", Msg: "this name is reserved for the panel itself"}
	}
	return nil
}

func (c *Controller) NewJoinCode(ctx context.Context, name, nodeID string) (*NodeJoinCode, error) {
	c.joinMu.Lock()
	defer c.joinMu.Unlock()
	st := c.EndpointStatus(ctx)
	if !st.Enabled || !st.Listening {
		return nil, ErrEndpointOff
	}
	if st.Address == "" {
		return nil, ErrNoHost
	}
	if nodeID != "" {
		row, err := c.deps.Store.Q.GetNode(ctx, nodeID)
		if errors.Is(err, sql.ErrNoRows) || err == nil && row.ID == store.LocalNode {
			return nil, ErrNodeNotFound
		}
		if err != nil {
			return nil, err
		}
		name = row.Name
	} else {
		name = strings.TrimSpace(name)
		if err := checkNodeName(name); err != nil {
			return nil, err
		}
		rows, err := c.deps.Store.Q.ListNodes(ctx)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			if r.Name == name {
				return nil, &fielderr.Error{Field: "name", Msg: "a node with this name exists"}
			}
		}
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return nil, err
	}
	secret := base64.RawURLEncoding.EncodeToString(buf)
	now := store.Now()
	_ = c.deps.Store.Q.PruneAgentJoinCodes(ctx, now)
	exp := now.Add(codeTTL)
	if err := c.deps.Store.Q.InsertAgentJoinCode(ctx, db.InsertAgentJoinCodeParams{SecretHash: hashSecret(secret), ExpiresAt: exp, NodeName: name, NodeID: nodeID}); err != nil {
		return nil, err
	}
	b, _ := json.Marshal(joinPayload{Address: st.Address, Fingerprint: c.id.Fingerprint, Secret: secret}) //nolint:gosec
	return &NodeJoinCode{Code: codePrefix + base64.RawURLEncoding.EncodeToString(b), Address: st.Address, Name: name, ExpiresAt: exp}, nil
}

type enrollRequest struct {
	Secret  string `json:"secret"`
	Name    string `json:"name"`
	Version string `json:"version"`
}

type enrollResponse struct {
	Controller string `json:"controller"`
	Node       string `json:"node"`
	Version    string `json:"version"`
	APILevel   int    `json:"api_level"`
}

func (c *Controller) serveEnroll(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	fp := peerFingerprint(r.TLS)
	peer := netip.Addr{}
	if ap, err := netip.ParseAddrPort(r.RemoteAddr); err == nil {
		peer = ap.Addr().Unmap()
	}
	var req enrollRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBodySize)).Decode(&req); err != nil || req.Secret == "" || fp == "" {
		problem(w, http.StatusBadRequest, "invalid", "secret and client certificate are required")
		return
	}
	if fp == c.id.Fingerprint {
		problem(w, http.StatusBadRequest, "self", "this join code belongs to this server")
		return
	}
	var node db.Node
	var taken db.TakeAgentJoinCodeRow
	var previous string
	var refused error
	claimed := false
	c.joinMu.Lock()
	err := c.deps.Store.Tx(ctx, func(q *db.Queries) error {
		var err error
		taken, err = q.TakeAgentJoinCode(ctx, db.TakeAgentJoinCodeParams{SecretHash: hashSecret(req.Secret), ExpiresAt: store.Now()})
		if errors.Is(err, sql.ErrNoRows) {
			return errBadCode
		}
		if err != nil {
			return err
		}
		if other, err := q.GetNodeByFingerprint(ctx, fp); err == nil && other.ID != taken.NodeID {
			return fmt.Errorf("%w: this agent is already added as %s", errDuplicate, other.Name)
		}
		if taken.NodeID != "" {
			old, err := q.GetNode(ctx, taken.NodeID)
			if errors.Is(err, sql.ErrNoRows) {
				return errBadCode
			}
			if err != nil {
				return err
			}
			previous = old.Fingerprint
			if previous != fp {
				if claimed, refused = c.claim(taken.NodeID); !claimed {
					if errors.Is(refused, errEndpointOpen) {
						return refused
					}
					return nil
				}
			}
			n, err := q.SetNodeFingerprint(ctx, db.SetNodeFingerprintParams{Fingerprint: fp, ID: taken.NodeID})
			if err != nil {
				return err
			}
			if n == 0 {
				return errBadCode
			}
			node, err = q.GetNode(ctx, taken.NodeID)
			return err
		}
		node = db.Node{ID: uuid.Must(uuid.NewV7()).String(), Name: taken.NodeName, Address: peer.String(), Fingerprint: fp, CreatedAt: store.Now()}
		err = q.InsertNode(ctx, db.InsertNodeParams{ID: node.ID, Name: node.Name, Address: node.Address, Fingerprint: node.Fingerprint, CreatedAt: node.CreatedAt})
		if store.IsUniqueViolation(err) {
			return fmt.Errorf("%w: a node named %s exists", errDuplicate, node.Name)
		}
		return err
	})
	c.joinMu.Unlock()
	if claimed {
		defer c.unclaim(taken.NodeID)
	}
	if err == nil && refused != nil {
		err = refused
	}
	switch {
	case errors.Is(err, errEndpointOpen):
		if c.auditReject("enroll", peer) {
			c.record(ctx, "nodeEnroll", peer, req.Name, taken.NodeID, fp, http.StatusConflict, map[string]any{"previous_fingerprint": previous})
		}
		problem(w, http.StatusConflict, "endpoint_opening", "the node endpoint opened less than 3 minutes ago and nodes may still be reconnecting: run the same code again in 3 minutes")
		return
	case errors.Is(err, errNodeLive), errors.Is(err, errNodeRecent), errors.Is(err, errNodeMoving), errors.Is(err, errNodeMoved):
		c.record(ctx, "nodeEnroll", peer, req.Name, taken.NodeID, fp, http.StatusConflict, map[string]any{"previous_fingerprint": previous})
		msg := "the node is connected with another agent and this code is now used up: stop that agent, wait 3 minutes after the node shows offline and create a new reconnect code"
		switch {
		case errors.Is(err, errNodeRecent):
			msg = "the node was connected less than 3 minutes ago and this code is now used up: make sure its old agent is stopped, wait 3 minutes and create a new reconnect code"
		case errors.Is(err, errNodeMoving):
			msg = "the node is moving to an agent with another reconnect code right now and this code is now used up: if the node does not come online, create a new reconnect code"
		case errors.Is(err, errNodeMoved):
			msg = "the node moved to another agent with a reconnect code less than 3 minutes ago and this code is now used up: if it has to move again, create a new code in 3 minutes"
		}
		problem(w, http.StatusConflict, "node_connected", msg)
		return
	case errors.Is(err, errBadCode):
		if c.auditReject("enroll", peer) {
			c.record(ctx, "nodeEnroll", peer, req.Name, "", fp, http.StatusForbidden)
		}
		problem(w, http.StatusForbidden, "bad_code", "the join code is invalid, expired or already used")
		return
	case errors.Is(err, errDuplicate):
		problem(w, http.StatusConflict, "exists", strings.TrimPrefix(err.Error(), errDuplicate.Error()+": "))
		return
	case err != nil:
		slog.Error("node enroll", "err", err)
		problem(w, http.StatusInternalServerError, "internal", "cannot store the node")
		return
	}
	if previous != "" && previous != fp {
		c.record(ctx, "nodeEnroll", peer, req.Name, node.ID, fp, http.StatusOK, map[string]any{"previous_fingerprint": previous})
	} else {
		c.record(ctx, "nodeEnroll", peer, req.Name, node.ID, fp, http.StatusOK)
	}
	slog.Info("node enrolled", "node", node.Name, "peer", peer, "fingerprint", fp[:16])
	if err := c.load(context.WithoutCancel(ctx)); err != nil {
		slog.Warn("load nodes", "err", err)
	}
	c.changed("nodeEnroll", node.Name)
	ctlName := "controller"
	if c.deps.Name != nil {
		ctlName = cleanName(c.deps.Name())
	}
	writeJSON(w, http.StatusOK, enrollResponse{Controller: ctlName, Node: node.Name, Version: c.deps.Version, APILevel: APILevel})
}

var errDuplicate = errors.New("duplicate")

func (c *Controller) record(ctx context.Context, op string, peer netip.Addr, actor, target, fp string, status int, extra ...map[string]any) {
	if c.deps.Audit == nil {
		return
	}
	ip := ""
	if peer.IsValid() {
		ip = peer.String()
	}
	details := map[string]any{"fingerprint": fp}
	for _, m := range extra {
		maps.Copy(details, m)
	}
	c.deps.Audit.Record(ctx, audit.Entry{
		Source: "agent", Actor: cleanName(actor), IP: ip, Operation: op, Target: target, Status: status,
		Details: details,
	})
}

func (c *Controller) auditReject(kind string, peer netip.Addr) bool {
	key := kind + ":" + peerKey(peer).String()
	c.rejectMu.Lock()
	defer c.rejectMu.Unlock()
	now := time.Now()
	if c.lastReject == nil {
		c.lastReject = map[string]time.Time{}
	}
	if len(c.lastReject) > 1024 {
		for p, at := range c.lastReject {
			if now.Sub(at) >= rejectAuditGap {
				delete(c.lastReject, p)
			}
		}
	}
	if now.Sub(c.lastReject[key]) < rejectAuditGap {
		return false
	}
	c.lastReject[key] = now
	return c.rejects.AllowN(now, 1)
}
