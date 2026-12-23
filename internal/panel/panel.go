package panel

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/doctor"
	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/hostname"
	"github.com/ingrest-dev/ingrest/internal/hostres"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/netifs"
	"github.com/ingrest-dev/ingrest/internal/sites"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/updlog"
	"github.com/ingrest-dev/ingrest/internal/version"
)

const (
	accessKey   = "panel.access"
	publicKey   = "panel.public"
	ServiceName = "ingrest.service"
)

var (
	ErrInvalid   = errors.New("invalid panel access")
	ErrPortInUse = errors.New("the port is in use")
)

func invalid(field, format string, args ...any) error {
	return fielderr.New(ErrInvalid, field, format, args...)
}

type domainSetting struct {
	Domain      string `json:"domain,omitempty"`
	Certificate string `json:"certificate,omitempty"`
	WebServer   bool   `json:"web_server,omitempty"`
}

func (ds domainSetting) viaEdge() bool {
	return ds.Domain != "" && ds.WebServer
}

func (ds domainSetting) same(o domainSetting) bool {
	return ds.Domain == o.Domain && ds.Certificate == o.Certificate && ds.viaEdge() == o.viaEdge()
}

func (ds domainSetting) sameEdge(o domainSetting) bool {
	return ds.viaEdge() == o.viaEdge() && (!ds.viaEdge() || ds.Domain == o.Domain && ds.Certificate == o.Certificate)
}

type PanelPublic struct {
	Enabled     bool     `json:"enabled" doc:"Serve webhooks, MCP OAuth and API tokens on a separate port; the panel port then serves only the web UI"`
	Port        int      `json:"port,omitempty" minimum:"0" maximum:"65535" doc:"Public port; 0 picks a free random port"`
	Domain      string   `json:"domain,omitempty" maxLength:"253" doc:"Domain for the public address; it is served on the public port with its certificate"`
	Certificate string   `json:"certificate,omitempty" doc:"Certificate id covering the domain; without it the port uses its own self-signed certificate"`
	WebServer   *bool    `json:"web_server,omitempty" doc:"Also serve the domain through the web server on ports 80 and 443, proxied over a local socket; public_url then has no port. Omitted keeps the current choice; a new domain starts without it"`
	Family      string   `json:"family,omitempty" enum:"any,ipv4,ipv6,both" doc:"IP versions of the public port; omitted keeps them. both is the old name of any"`
	EdgeOnly    *bool    `json:"edge_only,omitempty" doc:"Close the public port: webhooks, MCP and API tokens arrive only through the web server at the domain. Needs web_server and an issued certificate; the port number is kept. Omitted keeps it"`
	Interfaces  []string `json:"interfaces,omitempty" maxItems:"32" doc:"Interfaces the public port listens on, one socket each; an interface that is not up yet is opened once it appears. Not with web_server: the web server serves the domain on every interface. Omitted keeps them, an empty list listens on every interface"`
	Path        string   `json:"path,omitempty" maxLength:"65" doc:"Secret path of MCP and OAuth on the public address, / followed by 8-64 letters, digits, - or _; omitted keeps it. A change restarts the panel, and MCP clients connected over OAuth must connect again. Webhooks and API tokens stay at the root"`
}

type PanelAccess struct {
	Domain      string       `json:"domain,omitempty" maxLength:"253" doc:"Panel domain; the panel port shows its certificate to clients that ask for this name. Empty turns it off"`
	Certificate string       `json:"certificate,omitempty" doc:"Certificate id for the domain; until it is issued the panel port keeps its own certificate and the web server serves the domain on plain HTTP"`
	WebServer   *bool        `json:"web_server,omitempty" doc:"Also serve the domain through the web server on ports 80 and 443, proxied to the panel over a local socket; that address then depends on the web server. Omitted keeps the current choice; a new domain starts without it"`
	Port        int          `json:"port" minimum:"1" maximum:"65535" doc:"Panel port; a change restarts the panel"`
	EntryPath   string       `json:"entry_path,omitempty" maxLength:"65" doc:"Secret entry path, / followed by 8-64 letters, digits, - or _; omitted keeps it. A change restarts the panel: the old path stops working, and MCP clients connected over OAuth must connect again"`
	Public      *PanelPublic `json:"public,omitempty" doc:"Public address for external clients; omitted keeps it as is"`
	Listen      *PanelListen `json:"listen,omitempty" doc:"Interfaces and IP versions of the panel port, applied at once; it must keep the interface and IP version of the current connection. Omitted keeps it as is"`
	EdgeOnly    *bool        `json:"edge_only,omitempty" doc:"Close the panel port: the panel answers only through the web server at its domain. Needs web_server, an issued certificate and a running web server. Closing from elsewhere than the domain waits for confirmation on it, like listen; the local socket keeps working. Omitted keeps it"`
}

type PanelAccessView struct {
	PanelAccess
	ClientIP        string                 `json:"client_ip" doc:"Address of the current request as the panel sees it"`
	ClientASN       uint32                 `json:"client_asn,omitempty" doc:"Autonomous system of client_ip from the GeoIP ASN database; empty without it or for private addresses"`
	ClientASNOrg    string                 `json:"client_asn_org,omitempty" doc:"Network owner of client_asn"`
	URLs            []string               `json:"urls" doc:"Panel URLs, entry path included"`
	Restart         bool                   `json:"restart" doc:"The panel restarts to apply the new port"`
	Pending         *PanelPending          `json:"pending,omitempty" doc:"A change that would cut off the caller, waiting for confirmation from one of its URLs"`
	PublicURL       string                 `json:"public_url,omitempty" doc:"Base URL of the public address for webhooks, MCP and API tokens; empty while it is off or has no address to name"`
	PublicListening bool                   `json:"public_listening,omitempty" doc:"The public port listens, so webhooks, MCP and API tokens answer only there; false while it is off or none of its interfaces is on the host, and they stay on the panel port"`
	HostInterfaces  []netifs.HostInterface `json:"host_interfaces" doc:"Network interfaces of the server to choose from; a chosen interface that is gone is missing here"`
	Restricted      bool                   `json:"restricted" doc:"The firewall access of the panel lets only some sources in"`
	Warnings        []string               `json:"warnings,omitempty" doc:"public_off: the panel is limited to some sources or interfaces while the public address is off, so webhooks, MCP OAuth and API tokens from elsewhere do not reach it"`
}

type PanelSystem struct {
	Version   string    `json:"version"`
	Go        string    `json:"go"`
	StartedAt time.Time `json:"started_at"`
	Binary    string    `json:"binary"`
	Config    string    `json:"config"`
	DataDir   string    `json:"data_dir"`
	DataBytes int64     `json:"data_bytes"`
	DBBytes   int64     `json:"db_bytes"`
	Systemd   bool      `json:"systemd" doc:"Runs as the systemd unit, so restarts and updates are automatic"`
}

type Sites interface {
	ApplyPanel(ctx context.Context, opts sites.Options, panel []sites.Site, commit edge.Commit) (*sites.Result, error)
}

type Server interface {
	Restricted() bool
	SetPublic(addr string, ifaces []string, closed bool) error
	SetPublicCert(cert, key string) error
	SetPublicOwn(cert, key string) error
	SetPanelCert(domain, cert, key string) error
	PublicAddr() string
	PublicOn() bool
}

type Deps struct {
	Store          *store.Store
	Config         *config.Config
	Sites          Sites
	Server         Server
	CertOK         func(ctx context.Context, id string) (bool, error)
	CertFor        func(ctx context.Context, id, domain string) (chain, key string, err error)
	OnAccess       func(ctx context.Context)
	Jobs           *jobs.Runner
	Binary         string
	Sockets        string
	HostIP         func() string
	Outward        func(hosts []string) []string
	ControllerHold func(ctx context.Context, candidate string) (*PanelUpdateHold, error)
	Restart        func() error
	CanRestart     func() error
	History        updlog.Recorder
	Stop           func() error
	SetBinds       func(binds []string)
	Listening      func() []string
	Interfaces     netifs.Source
	EdgeUp         func(ctx context.Context) error
	Network        func(ip netip.Addr) (asn uint32, org string)

	ConfirmWindow time.Duration
}

const (
	doctorKeep  = 30 * time.Second
	doctorLimit = 20 * time.Second
)

type Service struct {
	d       Deps
	mu      sync.Mutex
	started time.Time

	pending *pendingAccess
	snap    atomic.Pointer[pendingAccess]
	seq     int
	closed  atomic.Bool

	installed atomic.Pointer[string]
	stateMu   sync.Mutex

	doctorMu    sync.Mutex
	doctorAt    time.Time
	doctorItems []doctor.Check
	runDoctor   func(context.Context) []doctor.Check
}

func NewService(d Deps) *Service {
	if d.Restart == nil {
		d.Restart = func() error { return unitAction("restart") }
	}
	if d.Stop == nil {
		d.Stop = func() error { return unitAction("stop") }
	}
	if d.CanRestart == nil {
		d.CanRestart = func() error {
			if !underSystemd() {
				return ErrNoSystemd
			}
			return nil
		}
	}
	s := &Service{d: d, started: time.Now()}
	if d.Config != nil {
		s.closed.Store(d.Config.ListenEdgeOnly)
	}
	s.runDoctor = func(ctx context.Context) []doctor.Check { return doctor.Run(ctx, d.Config) }
	return s
}

func underSystemd() bool { return os.Getenv("INVOCATION_ID") != "" }

const restartDelay = 2 * time.Second

var ErrNoSystemd = errors.New("the panel does not run under systemd; do this by hand")

func unitAction(action string) error {
	if !underSystemd() {
		return ErrNoSystemd
	}
	go func() {
		time.Sleep(restartDelay)
		if out, err := exec.CommandContext(context.Background(), "systemctl", "--no-block", action, ServiceName).CombinedOutput(); err != nil && !stoppedWithUnit(err) {
			slog.Error(action+" panel", "err", err, "output", string(out))
		}
	}()
	return nil
}

func stoppedWithUnit(err error) bool {
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		return false
	}
	ws, ok := ee.Sys().(syscall.WaitStatus)
	return ok && ws.Signaled() && ws.Signal() == syscall.SIGTERM
}

func (s *Service) load(ctx context.Context) (domainSetting, error) {
	var ds domainSetting
	_, err := store.LoadJSON(ctx, s.d.Store.Q, accessKey, &ds)
	return ds, err
}

func EdgeDomain(ctx context.Context, st *store.Store) string {
	s := &Service{d: Deps{Store: st}}
	ds, err := s.load(ctx)
	if err != nil || !ds.viaEdge() {
		return ""
	}
	return ds.Domain
}

func (s *Service) Domains(ctx context.Context) ([]string, error) {
	ds, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	pub, err := s.publicSetting(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, d := range []string{ds.Domain, pub.Domain} {
		if d != "" {
			out = append(out, d)
		}
	}
	return out, nil
}

func (s *Service) Sites(ctx context.Context) ([]sites.Site, error) {
	ds, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	pub, err := s.publicSetting(ctx)
	if err != nil {
		return nil, err
	}
	return s.sitesFor(ds, pub), nil
}

func (s *Service) publicSetting(ctx context.Context) (domainSetting, error) {
	if s.d.Server == nil || s.d.Server.PublicAddr() == "" {
		return domainSetting{}, nil
	}
	return s.loadPublic(ctx)
}

func (s *Service) sitesFor(main, pub domainSetting) []sites.Site {
	var out []sites.Site
	if main.viaEdge() {
		out = append(out, s.site("panel", sites.PanelSite, sites.PanelSocket, main))
	}
	if pub.viaEdge() {
		out = append(out, s.site("panel-public", sites.PublicSite, sites.PublicSocket, pub))
	}
	return out
}

func (s *Service) site(id, name, socket string, ds domainSetting) sites.Site {
	site := sites.Site{
		ID: id, Name: name, Type: sites.TypeProxy, Enabled: true,
		Spec: sites.Spec{
			Domains:     []string{ds.Domain},
			Upstreams:   []sites.Upstream{{Name: "panel", Servers: []sites.Server{{Address: "unix:" + filepath.Join(s.d.Sockets, socket)}}}},
			Proxy:       &sites.Proxy{Upstream: "panel", ProxyTuning: sites.ProxyTuning{NoBuffering: true, NoReqBuffering: true, ReadTimeout: 3600}},
			MaxBodySize: "1g",
			Logs:        &sites.SiteLogs{Off: true},
			OwnErrors:   true,
		},
	}
	if ds.Certificate != "" {
		site.Spec.TLS = &sites.TLS{Certificate: ds.Certificate}
	}
	return site
}

func (s *Service) port() int {
	_, p, _ := net.SplitHostPort(s.d.Config.Listen)
	n, _ := strconv.Atoi(p)
	return n
}

func (s *Service) PasskeyOrigins(ctx context.Context) []string {
	ds, err := s.load(ctx)
	if err != nil || ds.Domain == "" {
		return nil
	}
	if ready, _ := s.certReady(ctx, ds.Certificate); !ready {
		return nil
	}
	bare := "https://" + ds.Domain
	if s.port() == 443 || s.d.Config.ListenEdgeOnly && ds.viaEdge() {
		return []string{bare}
	}
	out := []string{"https://" + net.JoinHostPort(ds.Domain, strconv.Itoa(s.port()))}
	if ds.viaEdge() {
		out = append(out, bare)
	}
	return out
}

func (s *Service) Access(ctx context.Context, client netip.Addr) (*PanelAccessView, error) {
	ds, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	v := &PanelAccessView{
		PanelAccess:    PanelAccess{Domain: ds.Domain, Certificate: ds.Certificate, WebServer: new(ds.viaEdge()), Port: s.port(), EntryPath: s.d.Config.EntryPath, Listen: new(s.listenView()), EdgeOnly: new(s.d.Config.ListenEdgeOnly)},
		URLs:           []string{},
		HostInterfaces: s.interfacesWith(slices.Concat(s.d.Config.ListenInterfaces, s.d.Config.PublicInterfaces)),
	}
	if client.IsValid() {
		v.ClientIP = client.String()
		if s.d.Network != nil {
			v.ClientASN, v.ClientASNOrg = s.d.Network(client)
		}
	}
	entry := s.d.Config.EntryPath
	closed := s.d.Config.ListenEdgeOnly
	if ds.Domain != "" {
		ready, _ := s.certReady(ctx, ds.Certificate)
		if ds.viaEdge() {
			v.URLs = append(v.URLs, s.edgeURL(ds, ready)+entry)
		}
		if ready && !closed {
			v.URLs = append(v.URLs, "https://"+net.JoinHostPort(ds.Domain, strconv.Itoa(v.Port))+entry)
		}
	}
	v.Public, v.PublicURL = s.publicView(ctx)
	v.PublicListening = s.d.Server.PublicOn()
	v.Pending = s.pendingView()
	v.Restricted = s.d.Server.Restricted()
	if v.Restricted || s.narrowed() {
		v.Warnings = s.PublicOff()
	}
	if !closed {
		for _, host := range s.urlHosts() {
			v.URLs = append(v.URLs, "https://"+net.JoinHostPort(host, strconv.Itoa(v.Port))+entry)
		}
	}
	return v, nil
}

func (s *Service) edgeURL(ds domainSetting, ready bool) string {
	if ready {
		return "https://" + ds.Domain
	}
	return "http://" + ds.Domain
}

func (s *Service) PortClosed() bool { return s.closed.Load() }

func (s *Service) checkEdgeOnly(ctx context.Context, field string, ds domainSetting) error {
	if !ds.viaEdge() {
		return invalid(field, "needs the web server for the domain: turn it on first")
	}
	if ready, err := s.certReady(ctx, ds.Certificate); err != nil || !ready {
		return invalid(field, "the certificate for %s is not issued yet; the port can close once the web server serves HTTPS", ds.Domain)
	}
	if s.d.EdgeUp != nil {
		if err := s.d.EdgeUp(ctx); err != nil {
			return invalid(field, "the web server is not running: %s", err.Error())
		}
	}
	return nil
}

func (s *Service) certReady(ctx context.Context, id string) (bool, error) {
	if id == "" || s.d.CertOK == nil {
		return false, nil
	}
	return s.d.CertOK(ctx, id)
}

func portFree(ctx context.Context, host string, port int) error {
	if !hostres.PortFree(ctx, host, port) {
		return ErrPortInUse
	}
	return nil
}

type accessChange struct {
	in           PanelAccess
	ds, prev     domainSetting
	pub          *publicPlan
	lp           listenPlan
	host         string
	newEntry     bool
	newPub       bool
	restart      bool
	pendingStays bool
}

func (s *Service) Update(ctx context.Context, in PanelAccess, client netip.Addr, local bool, actor string) (*PanelAccessView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ch, err := s.planAccess(ctx, in, local)
	if err != nil {
		return nil, err
	}
	return s.applyAccess(ctx, ch, client, actor)
}

func parseDomain(field, raw string) (string, error) {
	d := hostname.Normalize(raw)
	if d != "" && (!hostname.Valid(d) || hostname.Wildcard(d)) {
		return "", invalid(field, "must be a domain name without wildcards")
	}
	return d, nil
}

func inheritWebServer(domain string, ws *bool, prev domainSetting) bool {
	switch {
	case domain == "":
		return false
	case ws != nil:
		return *ws
	}
	return prev.Domain != "" && prev.viaEdge()
}

func (s *Service) panelDomain(ctx context.Context, in PanelAccess) (domainSetting, error) {
	d, err := parseDomain("domain", in.Domain)
	if err != nil || d == "" {
		return domainSetting{}, err
	}
	ds := domainSetting{Domain: d, Certificate: in.Certificate}
	if ds.Certificate != "" {
		ok, err := s.d.CertOK(ctx, ds.Certificate)
		if err != nil {
			return ds, err
		}
		if !ok {
			return ds, invalid("certificate", "unknown certificate")
		}
	}
	return ds, nil
}

func (s *Service) planAccess(ctx context.Context, in PanelAccess, local bool) (*accessChange, error) {
	if in.Listen != nil {
		l := *in.Listen
		l.Family = config.NormFamily(l.Family)
		in.Listen = &l
	}
	if in.Public != nil {
		p := *in.Public
		p.Family = config.NormFamily(p.Family)
		in.Public = &p
	}
	ds, err := s.panelDomain(ctx, in)
	if err != nil {
		return nil, err
	}
	pub, err := s.planPublic(ctx, in.Public, in.Port)
	if err != nil {
		return nil, err
	}
	ch := &accessChange{in: in, ds: ds, pub: pub}
	ch.host, _, _ = net.SplitHostPort(s.d.Config.Listen)
	if err := s.checkPaths(ch); err != nil {
		return nil, err
	}
	newPort := in.Port != s.port()
	ch.restart = newPort || ch.newEntry || ch.newPub
	if newPort {
		if in.Port == 80 || in.Port == 443 {
			return nil, invalid("port", "80 and 443 belong to the web server")
		}
		if err := portFree(ctx, ch.host, in.Port); err != nil {
			return nil, &fielderr.Error{Field: "port", Msg: err.Error(), Err: ErrInvalid}
		}
	}
	edgeOnly := s.d.Config.ListenEdgeOnly
	if in.EdgeOnly != nil {
		edgeOnly = *in.EdgeOnly
	}
	if ch.lp, err = s.planListen(ctx, in.Listen, edgeOnly, local); err != nil {
		return nil, err
	}
	if ch.prev, err = s.load(ctx); err != nil {
		return nil, err
	}
	ch.ds.WebServer = inheritWebServer(ch.ds.Domain, in.WebServer, ch.prev)
	if err := s.edgeClash(ctx, ch.ds, pub); err != nil {
		return nil, err
	}
	if err := s.checkClosing(ctx, ch); err != nil {
		return nil, err
	}
	if ch.restart && ch.lp.confirm {
		if ch.lp.edgeOnly {
			return nil, invalid("edge_only", "change the port and close it in separate steps")
		}
		return nil, &fielderr.Error{Field: "listen", Msg: ErrPendingPort.Error(), Err: ErrPendingPort}
	}
	if ch.restart {
		if err := s.d.CanRestart(); err != nil {
			return nil, err
		}
	}
	return ch, nil
}

func (s *Service) checkPaths(ch *accessChange) error {
	in, cfg := ch.in, s.d.Config
	ch.newEntry = in.EntryPath != "" && in.EntryPath != cfg.EntryPath
	if ch.newEntry && !config.ValidEntryPath(in.EntryPath) {
		return invalid("entry_path", "must be / followed by 8-64 letters, digits, - or _")
	}
	if ch.newEntry && pageLike(in.EntryPath) {
		return invalid("entry_path", "needs a capital letter, a digit or _, so it cannot match a panel page like /firewall")
	}
	ch.newPub = in.Public != nil && in.Public.Enabled && in.Public.Path != "" && in.Public.Path != cfg.PublicPath
	if ch.newPub {
		entry := cfg.EntryPath
		if ch.newEntry {
			entry = in.EntryPath
		}
		switch {
		case !config.ValidEntryPath(in.Public.Path):
			return invalid("public.path", "must be / followed by 8-64 letters, digits, - or _")
		case pageLike(in.Public.Path):
			return invalid("public.path", "needs a capital letter, a digit or _, so it cannot match a panel page like /firewall")
		case in.Public.Path == entry:
			return invalid("public.path", "must differ from the secret entry path")
		}
	}
	if ch.newEntry && !ch.newPub && in.EntryPath == cfg.PublicPath {
		return invalid("entry_path", "must differ from the public path")
	}
	return nil
}

func (s *Service) checkClosing(ctx context.Context, ch *accessChange) error {
	in, lp, ds, prev := ch.in, &ch.lp, ch.ds, ch.prev
	wasClosed := s.d.Config.ListenEdgeOnly
	ch.pendingStays = s.pending != nil && in.Listen == nil && !lp.changed && (in.EdgeOnly == nil || *in.EdgeOnly == s.pending.plan.edgeOnly)
	closing := s.pending != nil && s.pending.plan.edgeOnly && (ch.pendingStays || lp.edgeOnly && !wasClosed)
	staysClosed := wasClosed && lp.edgeOnly || closing
	if staysClosed && (!ds.viaEdge() || ds.Domain != prev.Domain) {
		return ErrEdgeOnly
	}
	if staysClosed && ds.Certificate != prev.Certificate {
		if err := s.checkEdgeOnly(ctx, "certificate", ds); err != nil {
			return err
		}
	}
	if lp.edgeOnly && !wasClosed {
		if !prev.same(ds) {
			return invalid("edge_only", "change the panel domain and close the port in separate steps: the port closes only after the domain proved it works")
		}
		if err := s.checkEdgeOnly(ctx, "edge_only", ds); err != nil {
			return err
		}
		ready, _ := s.certReady(ctx, ds.Certificate)
		lp.edgeURL = s.edgeURL(ds, ready) + s.d.Config.EntryPath
	}
	ifaces := len(lp.interfaces) > 0 || ch.pendingStays && len(s.pending.plan.interfaces) > 0
	edgeOn := ds.viaEdge() && (!prev.viaEdge() || ds.Domain != prev.Domain)
	if ds.viaEdge() && ifaces && (edgeOn || lp.changed) {
		return ErrPanelDomain
	}
	return nil
}

func (s *Service) applyAccess(ctx context.Context, ch *accessChange, client netip.Addr, actor string) (_ *PanelAccessView, err error) {
	notify := false
	defer func() {
		if notify && !ch.restart {
			s.notifyAccess(context.WithoutCancel(ctx))
		}
	}()
	staged, undoPending, err := s.stagePending(ctx, ch)
	defer func() { undoPending(err) }()
	notify = staged
	if err != nil {
		return nil, err
	}
	if ch.lp.changed && !ch.lp.confirm && !ch.restart {
		undo, lerr := s.switchListen(ch.lp)
		if lerr != nil {
			return nil, lerr
		}
		defer func() {
			if err != nil {
				err = errors.Join(err, undo())
			}
		}()
		notify = true
	}
	if !ch.prev.same(ch.ds) {
		if err = s.commitDomain(ctx, ch.prev, ch.ds, actor); err != nil {
			return nil, err
		}
	}
	changed, err := s.applyPublic(ctx, ch.pub, actor)
	notify = notify || changed
	if err != nil {
		return nil, err
	}
	if ch.restart {
		if err = s.commitRestart(ch); err != nil {
			return nil, err
		}
		notify = true
	}
	v, err := s.Access(ctx, client)
	if err != nil {
		return nil, err
	}
	v.Restart = ch.restart
	return v, nil
}

func (s *Service) stagePending(ctx context.Context, ch *accessChange) (notify bool, undo func(error), err error) {
	undo = func(error) {}
	switch {
	case ch.restart:
		if prevBinds := s.d.Config.Binds(); s.dropPending() {
			undo = func(err error) {
				if err == nil {
					return
				}
				if s.d.SetBinds != nil {
					s.d.SetBinds(prevBinds)
				}
				s.notifyAccess(context.WithoutCancel(ctx))
			}
		}
	case ch.lp.confirm:
		var before []string
		if s.d.Listening != nil {
			before = s.d.Listening()
		}
		s.startPending(ch.lp)
		undo = func(err error) {
			if err != nil && s.dropPending() {
				s.applyBinds()
			}
		}
		if s.d.Listening != nil && lostCurrent(s.d.Config.Binds(), before, s.d.Listening()) {
			return true, undo, invalid("listen", "the panel could not keep its current sockets open next to %s", strings.Join(s.wantBinds(), ", "))
		}
		return true, undo, nil
	case !ch.pendingStays && s.dropPending():
		s.applyBinds()
		return true, undo, nil
	}
	return false, undo, nil
}

func (s *Service) commitSetting(ctx context.Context, actor string, prev, next domainSetting, save edge.Commit, list func() ([]sites.Site, error)) error {
	if prev.sameEdge(next) {
		return save(ctx, s.d.Store.Q)
	}
	l, err := list()
	if err != nil {
		return err
	}
	_, err = s.d.Sites.ApplyPanel(ctx, sites.Options{Actor: actor}, l, save)
	return err
}

func (s *Service) commitDomain(ctx context.Context, prev, ds domainSetting, actor string) error {
	save := func(ctx context.Context, q *db.Queries) error {
		if ds.Domain == "" {
			return q.DeleteSetting(ctx, accessKey)
		}
		return store.SaveJSON(ctx, q, accessKey, ds)
	}
	err := s.commitSetting(ctx, actor, prev, ds, save, func() ([]sites.Site, error) {
		pub, err := s.publicSetting(ctx)
		return s.sitesFor(ds, pub), err
	})
	if err != nil {
		return err
	}
	if err := s.ApplyPanelCert(ctx); err != nil {
		slog.Warn("panel domain certificate", "err", err)
	}
	return nil
}

func (s *Service) commitRestart(ch *accessChange) error {
	cfg, lp := s.d.Config, ch.lp
	next := *cfg
	next.ListenFamily, next.ListenInterfaces, next.ListenEdgeOnly = lp.family, lp.interfaces, lp.edgeOnly
	next.Listen = net.JoinHostPort(ch.host, strconv.Itoa(ch.in.Port))
	if ch.newEntry {
		next.EntryPath = ch.in.EntryPath
	}
	if ch.newPub {
		next.PublicPath = ch.in.Public.Path
	}
	if err := next.Save(cfg.Path()); err != nil {
		return err
	}
	if err := s.d.Restart(); err != nil {
		return errors.Join(err, cfg.Save(cfg.Path()))
	}
	cfg.Listen = next.Listen
	cfg.ListenFamily, cfg.ListenInterfaces, cfg.ListenEdgeOnly = lp.family, lp.interfaces, lp.edgeOnly
	s.closed.Store(lp.edgeOnly)
	cfg.EntryPath, cfg.PublicPath = next.EntryPath, next.PublicPath
	return nil
}

func (s *Service) switchListen(lp listenPlan) (func() error, error) {
	cfg := s.d.Config
	prevFamily, prevIfaces, prevClosed, prevBinds := cfg.ListenFamily, cfg.ListenInterfaces, cfg.ListenEdgeOnly, cfg.Binds()
	set := func(family string, ifaces []string, closed bool) {
		cfg.ListenFamily, cfg.ListenInterfaces, cfg.ListenEdgeOnly = family, ifaces, closed
		s.closed.Store(closed)
	}
	revert := func() {
		set(prevFamily, prevIfaces, prevClosed)
		if s.d.SetBinds != nil {
			s.d.SetBinds(prevBinds)
		}
	}
	set(lp.family, lp.interfaces, lp.edgeOnly)
	if err := s.applyListen(prevBinds); err != nil {
		set(prevFamily, prevIfaces, prevClosed)
		return nil, err
	}
	if err := cfg.Save(cfg.Path()); err != nil {
		revert()
		return nil, err
	}
	return func() error {
		revert()
		return cfg.Save(cfg.Path())
	}, nil
}

func pageLike(entry string) bool { return config.PageLike(entry) }

func (s *Service) System() PanelSystem {
	bin, _ := os.Executable()
	cfg := s.d.Config
	out := PanelSystem{
		Version: version.Version, Go: runtime.Version(), StartedAt: s.started, Binary: bin, Config: cfg.Path(),
		DataDir: cfg.Paths.Data, DataBytes: fsutil.DirSize(cfg.Paths.Data), Systemd: underSystemd(),
	}
	if info, err := os.Stat(cfg.DatabasePath()); err == nil {
		out.DBBytes = info.Size()
	}
	return out
}
