package sites

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/nginxconf"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"

	"github.com/ingrest-dev/ingrest/internal/textx"
)

var ErrVersionNotFound = errors.New("configuration version not found")

type ConfigError struct {
	Site   string
	File   string
	Line   int
	Field  string
	Output string
}

func (e *ConfigError) Error() string { return e.Output }

type Options struct {
	Actor  string
	DryRun bool
	Sudo   bool
	Base   time.Time
	Force  bool
	edits  map[string]string
	update string
	files  map[string]SiteFile
	conf   string
	held   string
}

var ErrSudoRequired = errors.New("raw and custom directives, new or retargeted stream routes, listen addresses, new exceptions from the hidden files list and sites on the panel domain need sudo")

func covers(domain, name string) bool {
	if rest, ok := strings.CutPrefix(domain, "*"); ok {
		return strings.HasSuffix(name, rest)
	}
	return domain == name
}

const (
	hiddenOff   = "hidden off"
	hiddenAllow = "hidden allow"
)

func privileged(list []Site, reserved []string) map[string]bool {
	out := map[string]bool{}
	add := func(site, field, text string) {
		if text != "" {
			out[site+"\x00"+field+"\x00"+text] = true
		}
	}
	for _, s := range list {
		add(s.Name, "raw", s.Spec.Raw)
		add(s.Name, "custom", s.Spec.Custom)
		if h := s.Spec.Hidden; h != nil && h.Off {
			add(s.Name, hiddenOff, "files")
			if s.Type == TypeStatic {
				add(s.Name, "hidden root", cmp.Or(s.Spec.Root, "public"))
			}
		} else if h != nil {
			for _, p := range h.Allow {
				add(s.Name, hiddenAllow, strings.ToLower(p))
			}
		}
		if s.Enabled {
			add(s.Name, "listen", strings.Join(s.Spec.Listen, ","))
		}
		if s.Enabled && slices.ContainsFunc(s.Spec.Domains, func(d string) bool {
			return slices.ContainsFunc(reserved, func(r string) bool { return covers(d, r) })
		}) {
			spec, _ := json.Marshal(s.Spec)
			add(s.Name, "panel domain", string(s.Type)+"\x00"+string(spec))
		}
	}
	for _, s := range list {
		st := s.Spec.Stream
		if !s.Enabled || s.Type != TypeStream || st == nil {
			continue
		}
		target := streamTarget(s)
		if st.Passthrough {
			for _, d := range s.Spec.Domains {
				out["\x00sni\x00"+d+"\x00"+target] = true
			}
			continue
		}
		out["\x00port\x00"+cmp.Or(st.Protocol, "tcp")+"/"+strconv.Itoa(st.Port)+"\x00"+target] = true
	}
	return out
}

func streamTarget(s Site) string {
	i := slices.IndexFunc(s.Spec.Upstreams, func(u Upstream) bool { return u.Name == s.Spec.Stream.Upstream })
	if i < 0 {
		return ""
	}
	u := s.Spec.Upstreams[i]
	addrs := []string{s.Name + "/" + u.Name}
	if u.Discovery {
		addrs = append(addrs, "discovery")
	}
	for _, srv := range u.Servers {
		addrs = append(addrs, srv.Address)
	}
	slices.Sort(addrs[1:])
	return strings.Join(addrs, ",")
}

func addsPrivileged(old map[string]bool, next []Site, reserved []string) bool {
	for k := range privileged(next, reserved) {
		if site, rest, _ := strings.Cut(k, "\x00"); strings.HasPrefix(rest, hiddenAllow+"\x00") && old[site+"\x00"+hiddenOff+"\x00files"] {
			continue
		}
		if !old[k] {
			return true
		}
	}
	return false
}

type Result struct {
	Site    *Site
	Version string
	Changed bool
	Diff    string
	Notes   []string
	Files   []FileConflict
	idle    string
}

type Certs interface {
	Files(id string) (chain, key string, ok bool)
	Exists(ctx context.Context, id string) (bool, error)
}

type Service struct {
	afterRollback func(context.Context) error
	restoreConf   func(ctx context.Context, version string, meta edge.Meta, dryRun bool) (edge.Restored, error)
	inbound       func(context.Context) string
	st            *store.Store
	edge          *edge.Manager
	certs         Certs
	mu            sync.Mutex
	holds         []*siteHold
	onChange      func(ctx context.Context) error
	proxySync     func(ctx context.Context, need bool) error
	containers    Containers
	guard         func(ctx context.Context) (Guard, error)
	geo           func(ctx context.Context) (country, asn string)
	mesh          func(name string) []netip.Addr
	external      func() string
	panel         func(ctx context.Context) ([]Site, error)
	panelDomains  func(ctx context.Context) ([]string, error)
	panelPorts    func() []int
}

type ListenPort struct {
	Site     string
	Protocol string
	Port     int
}

func (s *Service) OnChange(fn func(ctx context.Context) error) { s.onChange = fn }

func (s *Service) OnProxyNeed(fn func(ctx context.Context, need bool) error) { s.proxySync = fn }

func (s *Service) EdgeProxyNeeded(ctx context.Context) (bool, error) {
	list, err := s.List(ctx)
	if err != nil {
		return true, err
	}
	return NeedsEdgeProxy(list), nil
}

func (s *Service) SetGuard(fn func(ctx context.Context) (Guard, error)) { s.guard = fn }

func (s *Service) SetMesh(fn func(name string) []netip.Addr) { s.mesh = fn }

func (s *Service) SetExternal(fn func() string) { s.external = fn }

func (s *Service) SetPanel(fn func(ctx context.Context) ([]Site, error)) { s.panel = fn }

func (s *Service) SetPanelPorts(fn func() []int) { s.panelPorts = fn }

func localAddr(a netip.Addr) bool {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, x := range addrs {
		if n, ok := x.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(n.IP); ok && ip.Unmap() == a {
				return true
			}
		}
	}
	return false
}

func lookup(ctx context.Context, servers []string, host string) ([]netip.Addr, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	found := make([][]netip.Addr, len(servers)+1)
	errs := make([]error, len(servers)+1)
	var wg sync.WaitGroup
	wg.Go(func() { found[0], errs[0] = net.DefaultResolver.LookupNetIP(ctx, "ip", host) })
	for i, srv := range servers {
		wg.Go(func() { found[i+1], errs[i+1] = lookupVia(ctx, srv, host) })
	}
	wg.Wait()
	addrs := slices.Concat(found...)
	if len(addrs) == 0 {
		return nil, errors.Join(errs...)
	}
	return addrs, nil
}

func (s *Service) SetPanelDomains(fn func(ctx context.Context) ([]string, error)) {
	s.panelDomains = fn
}

func (s *Service) reservedDomains(ctx context.Context) ([]string, error) {
	if s.panelDomains == nil {
		return nil, nil
	}
	return s.panelDomains(ctx)
}

func (s *Service) withPanel(ctx context.Context, list []Site) ([]Site, error) {
	if s.panel == nil {
		return list, nil
	}
	p, err := s.panel(ctx)
	if err != nil || len(p) == 0 {
		return list, err
	}
	return slices.Concat(list, p), nil
}

func (s *Service) UsesInterfaces(ctx context.Context, names []string) (bool, error) {
	list, err := s.List(ctx)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(list, func(site Site) bool { return site.Enabled && slices.Contains(names, site.Spec.Private) }), nil
}

func (s *Service) StreamPorts(ctx context.Context) ([]ListenPort, error) {
	list, err := s.List(ctx)
	if err != nil {
		return nil, err
	}
	return streamPorts(list), nil
}

func streamPorts(list []Site) []ListenPort {
	var out []ListenPort
	for _, site := range list {
		st := site.Spec.Stream
		if !site.Enabled || site.Type != TypeStream || st == nil || st.Passthrough || st.Port == 0 {
			continue
		}
		proto := st.Protocol
		if proto == "" {
			proto = "tcp"
		}
		out = append(out, ListenPort{Site: site.Name, Protocol: proto, Port: st.Port})
	}
	return out
}

func NewService(st *store.Store, m *edge.Manager, certs Certs) *Service {
	s := &Service{st: st, edge: m, certs: certs, restoreConf: m.RestoreConf}
	m.SetSource(s.Source)
	return s
}

func fromRow(row db.Site) (Site, error) {
	s := Site{ID: row.ID, NodeID: row.NodeID, Name: row.Name, Type: Type(row.Type), Enabled: row.Enabled != 0, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt}
	return s, json.Unmarshal([]byte(row.Spec), &s.Spec)
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func (s *Service) List(ctx context.Context) ([]Site, error) {
	rows, err := s.st.Q.ListSites(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	out := make([]Site, 0, len(rows))
	for _, row := range rows {
		site, err := fromRow(row)
		if err != nil {
			return nil, err
		}
		out = append(out, site)
	}
	return out, nil
}

func (s *Service) Get(ctx context.Context, id string) (*Site, error) {
	row, err := s.st.Q.GetSite(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	site, err := fromRow(row)
	return &site, err
}

func (s *Service) renderer(ctx context.Context) (Renderer, error) {
	settings, err := s.edge.Settings(ctx)
	if err != nil {
		return Renderer{}, err
	}
	r := Renderer{Paths: s.edge.Paths(), IPv6: s.edge.IPv6(settings), Modules: settings.Modules, Mesh: s.mesh, Zones: map[string]edge.EdgeCacheZone{}, Compress: settings.Compression(), QUIC: settings.QUIC(), LogBuf: settings.LogBufferArgs(), Hidden: settings.Hidden, Symlinks: settings.Symlinks}
	for _, z := range settings.CacheZones {
		r.Zones[z.Name] = z
	}
	if s.certs != nil {
		r.Certs = s.certs.Files
	}
	if s.geo != nil {
		r.Geo.Country, r.Geo.ASN = s.geo(ctx)
	}
	if s.guard != nil {
		if r.Guard, err = s.guard(ctx); err != nil {
			return r, err
		}
	}
	files, err := s.loadFiles(ctx)
	if err != nil {
		return r, err
	}
	r.Sync = newFileSync(files)
	return r, nil
}

type SiteConfig struct {
	Path            string           `json:"path" doc:"File inside the web server configuration directory"`
	Content         string           `json:"content"`
	Applied         bool             `json:"applied" doc:"False when the site is disabled and the file is not part of the active configuration"`
	Drift           []string         `json:"drift" doc:"Settings whose directives were changed or removed by hand in the file; the editor pages no longer describe them exactly"`
	GeneratorUpdate bool             `json:"generator_update" doc:"A newer panel renders this site differently; the change is not applied until requested"`
	Extra           []nginxconf.Item `json:"extra" doc:"Directives added by hand that no editor page describes"`
	FrontBlocked    *SiteFrontBlock  `json:"front_blocked,omitempty" doc:"The PHP front controller is on, but /index.php does not reach PHP-FPM: unknown paths get this block's answer instead of index.php"`
	KeepConn        []SiteKeepConn   `json:"keep_conn,omitempty" doc:"fastcgi_keep_conn on lines whose FastCGI backend has no keepalive set: idle connections of one nginx worker hold every PHP-FPM child, so requests stall under load. Remove the line or set keepalive on the backend"`
	Routes          []SiteRouteText  `json:"routes" doc:"Text of each spec.locations block as the file has it, in spec order, with @version@ for the configuration version directory; empty when the file has no such block"`
	Hash            string           `json:"hash" doc:"Hash of the file as shown in content; send it back as base_hash to refuse saving over a newer file"`
	Root            string           `json:"root" doc:"Text of the generated location / as the file has it, with @version@ for the configuration version directory; empty when own directives replace it, the site is in maintenance or has no such block"`
}

type SiteFrontBlock struct {
	Location string `json:"location,omitempty" doc:"Arguments of the location block nginx picks for /index.php; empty when none matches and nginx sends index.php as a plain file"`
	Line     int    `json:"line,omitempty"`
}

type SiteKeepConn struct {
	Line     int    `json:"line"`
	Upstream string `json:"upstream" doc:"Backend name in spec.upstreams"`
}

type SiteRouteText struct {
	Match string `json:"match"`
	Path  string `json:"path"`
	Text  string `json:"text"`
}

func rootText(site Site, conf string) string {
	if site.Type == TypeStream || site.Spec.Maintenance || hasRootLocation(&site) {
		return ""
	}
	f, err := nginxconf.ParseString(conf)
	if err != nil {
		return ""
	}
	if n := locationNode(f, Location{Path: "/"}); n != nil {
		return f.NodeText(n)
	}
	return ""
}

func routeTexts(site Site, conf string) []SiteRouteText {
	out := make([]SiteRouteText, 0, len(site.Spec.Locations))
	f, err := nginxconf.ParseString(conf)
	for _, l := range site.Spec.Locations {
		rt := SiteRouteText{Match: cmp.Or(l.Match, "prefix"), Path: l.Path}
		if err == nil {
			if n := locationNode(f, l); n != nil {
				rt.Text = f.NodeText(n)
			}
		}
		out = append(out, rt)
	}
	return out
}

func (s *Service) Config(ctx context.Context, id string) (*SiteConfig, error) {
	site, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	list, err := s.List(ctx)
	if err != nil {
		return nil, err
	}
	r, err := s.renderer(ctx)
	if err != nil {
		return nil, err
	}
	all, err := s.withPanel(ctx, list)
	if err != nil {
		return nil, err
	}
	shown := *site
	shown.Enabled = true
	for i := range all {
		if all[i].ID == id {
			all[i] = shown
		}
	}
	r.Bundle(all)
	if err := r.Sync.failed(id); err != nil {
		return nil, err
	}
	f := r.Sync.out[id].SiteFile
	content := s.edge.Materialized(f.Conf)
	out := &SiteConfig{Applied: site.Enabled, Content: content, Drift: drift(f), GeneratorUpdate: f.GenFrom != "", Extra: extra(f), FrontBlocked: frontBlocked(*site, f.Conf), KeepConn: stalledKeepConn(*site, f.Conf), Routes: routeTexts(*site, f.Conf), Root: rootText(*site, f.Conf), Hash: confHash(f.Conf)}
	out.Path = "http.d/" + site.Name + ".conf"
	if site.Type == TypeStream {
		out.Path = "stream.d/" + site.Name + ".conf"
	}
	if out.Drift == nil {
		out.Drift = []string{}
	}
	return out, nil
}

func (s *Service) Source(ctx context.Context) (edge.Bundle, []byte, error) {
	list, err := s.List(ctx)
	if err != nil {
		return edge.Bundle{}, nil, err
	}
	return s.sourceOf(ctx, list, nil)
}

func (s *Service) sourceOf(ctx context.Context, list []Site, files map[string]SiteFile) (edge.Bundle, []byte, error) {
	r, err := s.renderer(ctx)
	if err != nil {
		return edge.Bundle{}, nil, err
	}
	if files != nil {
		r.Sync.files = files
	}
	for _, site := range list {
		for _, z := range sharedZones(site) {
			if _, ok := r.Zones[z]; !ok {
				return edge.Bundle{}, nil, fmt.Errorf("%w: cache zone %s is used by site %s", edge.ErrInvalid, z, site.Name)
			}
		}
	}
	all, err := s.withPanel(ctx, list)
	if err != nil {
		return edge.Bundle{}, nil, err
	}
	b := r.Bundle(all)
	if files == nil {
		r.Sync.logErrors("")
	}
	b.Commit = func(ctx context.Context, q *db.Queries) error { return r.Sync.save(ctx, q, false) }
	snapshot, err := json.Marshal(snapshotOf(list, r.Sync))
	return b, snapshot, err
}

func (s *Service) Rebase(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.upgradeFiles(ctx); err != nil {
		return err
	}
	if err := s.migrateRoutes(ctx); err != nil {
		return err
	}
	list, err := s.List(ctx)
	if err != nil {
		return err
	}
	if err := s.wrapShells(ctx, list); err != nil {
		return err
	}
	if slices.ContainsFunc(list, usesHTTP3) {
		if err := s.edge.AllowQUIC(ctx); err != nil {
			return err
		}
	}
	r, err := s.renderer(ctx)
	if err != nil {
		return err
	}
	var adopted []Site
	for i, site := range list {
		f, ok := r.Sync.files[site.ID]
		if !ok || f.Conf == nginxconf.StripMarkers(f.Base) {
			continue
		}
		next := s.adoptSite(ctx, r, list, site, f.Conf)
		if !reflect.DeepEqual(next.Spec, site.Spec) {
			list[i] = next
			adopted = append(adopted, next)
		}
	}
	all, err := s.withPanel(ctx, list)
	if err != nil {
		return err
	}
	for i := range all {
		all[i].Enabled = true
	}
	r.Bundle(all)
	r.Sync.logErrors("")
	return s.st.Tx(ctx, func(q *db.Queries) error {
		for _, site := range adopted {
			spec, err := json.Marshal(site.Spec)
			if err != nil {
				return err
			}
			if _, err := q.UpdateSite(ctx, db.UpdateSiteParams{Type: string(site.Type), Enabled: boolInt(site.Enabled), Spec: string(spec), UpdatedAt: site.UpdatedAt, ID: site.ID}); err != nil {
				return err
			}
		}
		return r.Sync.save(ctx, q, false)
	})
}

func (s *Service) validator(ctx context.Context) validator {
	v := validator{upstreamsDir: s.edge.Paths().Upstreams, containers: containerNames(s.containerList(ctx))}
	settings, serr := s.edge.Settings(ctx)
	if s.panelPorts != nil {
		var servers []string
		if serr == nil {
			servers = s.edge.Resolvers(settings).Servers
		}
		ext, _ := netip.ParseAddr(s.externalAddr())
		v.panelPorts, v.local, v.external = s.panelPorts(), localAddr, ext.Unmap()
		v.resolve = func(host string) ([]netip.Addr, error) {
			if serr != nil {
				return nil, fmt.Errorf("web server resolvers cannot be read: %w", serr)
			}
			return lookup(ctx, servers, host)
		}
	}
	if s.certs != nil {
		v.certExists = func(id string) (bool, error) { return s.certs.Exists(ctx, id) }
	}
	if serr == nil {
		v.modules = append([]string{}, settings.Modules...)
		v.quic = new(settings.QUIC())
		v.zones = []string{}
		for _, z := range settings.CacheZones {
			v.zones = append(v.zones, z.Name)
		}
	}
	return v
}

func (s *Service) UsingCertificate(ctx context.Context, id string) ([]string, error) {
	list, err := s.List(ctx)
	if err != nil {
		return nil, err
	}
	if list, err = s.withPanel(ctx, list); err != nil {
		return nil, err
	}
	var names []string
	for _, site := range list {
		if site.Spec.TLS != nil && site.Spec.TLS.Certificate == id {
			names = append(names, site.Name)
		}
	}
	return names, nil
}

func (s *Service) CertificateChanged(ctx context.Context, id string) error {
	names, err := s.UsingCertificate(ctx, id)
	if err != nil || len(names) == 0 {
		return err
	}
	pems := map[string]edge.CertPEM{}
	if chain, key, ok := s.certs.Files(id); ok {
		c, errC := os.ReadFile(chain)
		k, errK := os.ReadFile(key)
		if errC == nil && errK == nil {
			pems[id] = edge.CertPEM{Chain: string(c), Key: string(k)}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	err = s.edge.RefreshCerts(ctx, edge.Meta{Actor: "system", Message: "certificate updated for " + strings.Join(names, ", ")}, pems)
	if errors.Is(err, edge.ErrNotDeployed) {
		return nil
	}
	return s.configErr(err, nil, nil)
}

func nextStamp(prev time.Time) time.Time {
	if now := store.Now(); now.After(prev) {
		return now
	}
	return prev.Add(time.Second)
}

func conflicts(list []Site) error {
	httpDomains, sniDomains, ports, names := map[string]string{}, map[string]string{}, map[string]string{}, map[string]bool{}
	for _, site := range list {
		if names[site.Name] {
			return fmt.Errorf("%w: %s", ErrNameTaken, site.Name)
		}
		names[site.Name] = true
		owner := httpDomains
		if site.Type == TypeStream {
			owner = sniDomains
			if st := site.Spec.Stream; st != nil && !st.Passthrough {
				key := fmt.Sprintf("%s/%d", st.Protocol, st.Port)
				if other, ok := ports[key]; ok {
					return invalid("spec.stream.port", "port %s is used by site %s", key, other)
				}
				ports[key] = site.Name
			}
		}
		for i, d := range site.Spec.Domains {
			if other, ok := owner[d]; ok {
				return invalid(fmt.Sprintf("spec.domains[%d]", i), "%s is used by site %s", d, other)
			}
			owner[d] = site.Name
		}
	}
	for _, site := range list {
		if site.Type != TypeStream {
			continue
		}
		for i, d := range site.Spec.Domains {
			if other, ok := httpDomains[d]; ok {
				return invalid(fmt.Sprintf("spec.domains[%d]", i), "%s is served over HTTPS by site %s; passthrough would take its TLS connections", d, other)
			}
		}
	}
	if i := slices.IndexFunc(list, passthrough); i >= 0 {
		for _, site := range list {
			if site.Enabled && site.Type != TypeStream && site.Spec.RealIP != nil && site.Spec.TLS != nil && site.Spec.TLS.Certificate != "" {
				return invalid("spec.real_ip", "site %s routes TLS by SNI, so HTTPS client addresses come from the PROXY protocol; real IP from headers cannot be combined with it (site %s)", list[i].Name, site.Name)
			}
		}
	}
	if owner, ok := ports["udp/443"]; ok {
		for _, site := range list {
			if site.Type != TypeStream && site.Spec.TLS != nil && site.Spec.TLS.HTTP3 {
				return invalid("spec.stream.port", "udp/443 of site %s is used by HTTP/3 of site %s", owner, site.Name)
			}
		}
	}
	return nil
}

func probeHosts(site *Site) []string {
	if site == nil || !site.Enabled || site.Type == TypeStream || site.Spec.Private != "" {
		return nil
	}
	var hosts []string
	for _, d := range site.Spec.Domains {
		if !strings.HasPrefix(d, "*.") {
			hosts = append(hosts, d)
		}
	}
	return hosts[:min(len(hosts), 3)]
}

func (s *Service) change(ctx context.Context, opts Options, message string, mutate func([]Site) ([]Site, *Site, error), commit func(*db.Queries) error) (*Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changeLocked(ctx, opts, message, mutate, commit)
}

func (s *Service) changeLocked(ctx context.Context, opts Options, message string, mutate func([]Site) ([]Site, *Site, error), commit func(*db.Queries) error) (*Result, error) {
	next, all, target, err := s.nextSites(ctx, opts, mutate)
	if err != nil {
		return nil, err
	}
	r, b, err := s.renderChange(ctx, opts, all, target)
	if err != nil {
		return nil, err
	}
	live := target != nil && slices.ContainsFunc(next, func(x Site) bool { return x.ID == target.ID })
	if live {
		b.Hosts = probeHosts(target)
	}
	res := &Result{Site: target}
	idle := r.Sync.idleDiff(target)
	if opts.DryRun {
		res.Diff, err = s.edge.DryRun(ctx, b)
		res.idle = idle
		res.Diff += idle
		res.Changed = res.Diff != ""
		return res, s.configErr(err, next, r.Sync)
	}
	snapshot, err := json.Marshal(snapshotOf(next, r.Sync))
	if err != nil {
		return nil, err
	}
	applied, err := s.edge.Apply(ctx, b, edge.Meta{Actor: opts.Actor, Message: message, Snapshot: snapshot}, siteCommit(r, target, live, opts, commit))
	if err != nil {
		return nil, s.configErr(err, next, r.Sync)
	}
	res.Version, res.Changed, res.Diff = applied.ID, applied.Changed || idle != "", applied.Diff+idle
	s.afterChange(ctx, next)
	return res, nil
}

func (s *Service) nextSites(ctx context.Context, opts Options, mutate func([]Site) ([]Site, *Site, error)) (next, all []Site, target *Site, err error) {
	list, err := s.List(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	reserved, err := s.reservedDomains(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	old := privileged(list, reserved)
	stamps := map[string]time.Time{}
	for _, x := range list {
		stamps[x.ID] = x.UpdatedAt
	}
	before := s.heldBefore(list)
	if next, target, err = mutate(list); err != nil {
		return nil, nil, nil, err
	}
	if opts.DryRun && target != nil {
		if at, ok := stamps[target.ID]; ok {
			kept := *target
			kept.UpdatedAt = at
			target = &kept
		}
	}
	slices.SortStableFunc(next, func(a, b Site) int { return strings.Compare(a.Name, b.Name) })
	if err := s.checkHolds(before, next, opts.held); err != nil {
		return nil, nil, nil, err
	}
	if !opts.Sudo && addsPrivileged(old, next, reserved) {
		return nil, nil, nil, ErrSudoRequired
	}
	if all, err = s.withPanel(ctx, next); err != nil {
		return nil, nil, nil, err
	}
	if err := conflicts(all); err != nil {
		return nil, nil, nil, err
	}
	return next, all, target, nil
}

func (s *Service) renderChange(ctx context.Context, opts Options, all []Site, target *Site) (Renderer, edge.Bundle, error) {
	r, err := s.renderer(ctx)
	if err != nil {
		return r, edge.Bundle{}, err
	}
	if opts.files != nil {
		r.Sync.files = opts.files
	}
	maps.Copy(r.Sync.edits, opts.edits)
	if target == nil {
		b := r.Bundle(all)
		r.Sync.logErrors("")
		return r, b, nil
	}
	r.Sync.force[target.ID] = opts.Force
	r.Sync.update[target.ID] = opts.update == target.ID
	b := r.Bundle(all)
	if err := r.Sync.failed(target.ID); err != nil {
		return r, b, err
	}
	r.Sync.logErrors(target.ID)
	if len(r.Sync.conflicts[target.ID]) > 0 && !opts.Force {
		return r, b, &ConflictError{Site: target.Name, Fields: r.Sync.conflicts[target.ID]}
	}
	return r, b, nil
}

func siteCommit(r Renderer, target *Site, live bool, opts Options, commit func(*db.Queries) error) edge.Commit {
	return func(ctx context.Context, q *db.Queries) error {
		if live && target.Type != TypeStream {
			if err := siteDirs(r, *target); err != nil {
				return invalid("spec.root", "cannot create the site folders: %v", err)
			}
		}
		if err := commit(q); err != nil {
			return err
		}
		return r.Sync.save(ctx, q, opts.files != nil)
	}
}

func (s *Service) afterChange(ctx context.Context, next []Site) {
	if s.onChange != nil {
		if err := s.onChange(ctx); err != nil {
			slog.Error("refresh firewall after site change", "err", err)
		}
	}
	if s.proxySync != nil {
		if err := s.proxySync(ctx, NeedsEdgeProxy(next)); err != nil {
			slog.Error("edge proxy after site change", "err", err)
		}
	}
}

func (s *Service) ApplyGuard(ctx context.Context, opts Options, message string, build func(context.Context) (Guard, error), commit edge.Commit) (*Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var g Guard
	if build != nil {
		var err error
		if g, err = build(ctx); err != nil {
			return nil, err
		}
	}
	list, r, b, err := s.guardBundle(ctx, g)
	if err != nil {
		return nil, err
	}
	r.Sync.logErrors("")
	if ce := danglingGuard(b); ce != nil {
		return nil, ce
	}
	res := &Result{Files: r.Sync.unsynced(list)}
	if opts.DryRun {
		res.Diff, err = s.edge.DryRun(ctx, b)
		res.Changed = res.Diff != ""
		return res, s.configErr(err, list, r.Sync)
	}
	snapshot, err := json.Marshal(snapshotOf(list, r.Sync))
	if err != nil {
		return nil, err
	}
	applied, err := s.edge.Apply(ctx, b, edge.Meta{Actor: opts.Actor, Message: message, Snapshot: snapshot}, commitFiles(r.Sync, commit))
	if err != nil {
		return nil, s.configErr(err, list, r.Sync)
	}
	res.Version, res.Changed, res.Diff = applied.ID, applied.Changed, applied.Diff
	return res, nil
}

func (s *Service) GuardConflicts(ctx context.Context, g Guard) ([]FileConflict, error) {
	list, r, _, err := s.guardBundle(ctx, g)
	if err != nil {
		return nil, err
	}
	return r.Sync.unsynced(list), nil
}

func (s *Service) guardBundle(ctx context.Context, g Guard) ([]Site, Renderer, edge.Bundle, error) {
	list, err := s.List(ctx)
	if err != nil {
		return nil, Renderer{}, edge.Bundle{}, err
	}
	r, err := s.renderer(ctx)
	if err != nil {
		return nil, r, edge.Bundle{}, err
	}
	r.Guard = g
	all, err := s.withPanel(ctx, list)
	if err != nil {
		return nil, r, edge.Bundle{}, err
	}
	b := r.Bundle(all)
	return list, r, b, nil
}

func (s *Service) ApplyPanel(ctx context.Context, opts Options, panel []Site, commit edge.Commit) (*Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.List(ctx)
	if err != nil {
		return nil, err
	}
	all := slices.Concat(list, panel)
	if err := conflicts(all); err != nil {
		return nil, err
	}
	r, err := s.renderer(ctx)
	if err != nil {
		return nil, err
	}
	b := r.Bundle(all)
	r.Sync.logErrors("")
	snapshot, err := json.Marshal(snapshotOf(list, r.Sync))
	if err != nil {
		return nil, err
	}
	applied, err := s.edge.Apply(ctx, b, edge.Meta{Actor: opts.Actor, Message: "panel access changed", Snapshot: snapshot}, commitFiles(r.Sync, commit))
	if errors.Is(err, edge.ErrNotDeployed) {
		return &Result{}, s.st.Tx(ctx, func(q *db.Queries) error { return commit(ctx, q) })
	}
	if err != nil {
		return nil, s.configErr(err, list, r.Sync)
	}
	return &Result{Version: applied.ID, Changed: applied.Changed, Diff: applied.Diff}, nil
}

func (s *Service) Refresh(ctx context.Context, message string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.edge.Refresh(ctx, edge.Meta{Actor: "system", Message: message})
	if errors.Is(err, edge.ErrNotDeployed) {
		return nil
	}
	return s.configErr(err, nil, nil)
}

func commitFiles(fs *fileSync, commit edge.Commit) edge.Commit {
	return func(ctx context.Context, q *db.Queries) error {
		if commit != nil {
			if err := commit(ctx, q); err != nil {
				return err
			}
		}
		return fs.save(ctx, q, false)
	}
}

func (s *Service) configErr(err error, list []Site, fs *fileSync) error {
	if errors.Is(err, edge.ErrQUICOff) {
		return invalid("spec.tls.http3", "HTTP/3 is off in the web server settings; turn QUIC on there first")
	}
	var te *edge.TestError
	if !errors.As(err, &te) {
		return err
	}
	ce := &ConfigError{File: te.File, Line: te.Line, Output: te.Output}
	if dir, file := filepath.Split(te.File); dir == "http.d/" || dir == "stream.d/" {
		ce.Site = strings.TrimSuffix(file, ".conf")
		for _, site := range list {
			if f, ok := fs.out[site.ID]; ok && site.Name == ce.Site {
				ce.Field = fieldAt(f.SiteFile, te.Line)
			}
		}
	}
	return ce
}

func (s *Service) prepare(ctx context.Context, site *Site, users []AuthUser, known []Upstream) error {
	if err := hashUsers(site.Spec.AuthUsers, users); err != nil {
		return err
	}
	v := s.validator(ctx)
	v.known = known
	return v.site(site)
}

func (s *Service) Create(ctx context.Context, in Site, opts Options) (*Result, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	now := store.Now()
	site := in
	if err := Reserved(site.Name); err != nil {
		return nil, err
	}
	site.ID, site.NodeID, site.CreatedAt, site.UpdatedAt = id.String(), store.LocalNode, now, now
	defaultHeaders(&site)
	if err := s.prepare(ctx, &site, nil, nil); err != nil {
		return nil, err
	}
	spec, err := json.Marshal(site.Spec)
	if err != nil {
		return nil, err
	}
	return s.change(ctx, opts, "create site "+site.Name, func(list []Site) ([]Site, *Site, error) {
		return append(list, site), &site, nil
	}, func(q *db.Queries) error {
		return q.InsertSite(ctx, db.InsertSiteParams{
			ID: site.ID, NodeID: site.NodeID, Name: site.Name, Type: string(site.Type), Enabled: boolInt(site.Enabled),
			Spec: string(spec), CreatedAt: now, UpdatedAt: now,
		})
	})
}

func (s *Service) Update(ctx context.Context, id string, in Site, opts Options) (*Result, error) {
	cur, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	var site Site
	var spec []byte
	return s.change(ctx, opts, "update site "+cur.Name, func(list []Site) ([]Site, *Site, error) {
		i, err := pickSite(list, id, opts.Base)
		if err != nil {
			return nil, nil, err
		}
		site = list[i]
		prev := site.Spec
		site.Type, site.Enabled, site.Spec, site.UpdatedAt = in.Type, in.Enabled, in.Spec, nextStamp(site.UpdatedAt)
		if err := s.prepare(ctx, &site, prev.AuthUsers, prev.Upstreams); err != nil {
			return nil, nil, err
		}
		if spec, err = json.Marshal(site.Spec); err != nil {
			return nil, nil, err
		}
		list[i] = site
		return list, &site, nil
	}, func(q *db.Queries) error {
		return updateSite(ctx, q, site, spec)
	})
}

func updateSite(ctx context.Context, q *db.Queries, site Site, spec []byte) error {
	n, err := q.UpdateSite(ctx, db.UpdateSiteParams{Type: string(site.Type), Enabled: boolInt(site.Enabled), Spec: string(spec), UpdatedAt: site.UpdatedAt, ID: site.ID})
	if err == nil && n == 0 {
		err = ErrNotFound
	}
	return err
}

func (s *Service) SetMaintenance(ctx context.Context, id string, on bool, opts Options) (bool, error) {
	cur, err := s.Get(ctx, id)
	if err != nil {
		return false, err
	}
	var (
		site Site
		spec []byte
		prev bool
	)
	verb := "end maintenance of "
	if on {
		verb = "maintenance for "
	}
	_, err = s.change(ctx, opts, verb+cur.Name, func(list []Site) ([]Site, *Site, error) {
		i, err := pickSite(list, id, time.Time{})
		if err != nil {
			return nil, nil, err
		}
		site = list[i]
		prev = site.Spec.Maintenance
		site.Spec.Maintenance, site.UpdatedAt = on, nextStamp(site.UpdatedAt)
		if spec, err = json.Marshal(site.Spec); err != nil {
			return nil, nil, err
		}
		list[i] = site
		return list, &site, nil
	}, func(q *db.Queries) error {
		return updateSite(ctx, q, site, spec)
	})
	return prev, err
}

func (s *Service) Delete(ctx context.Context, id string, opts Options) (*Result, error) {
	cur, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	res, err := s.change(ctx, opts, "delete site "+cur.Name, func(list []Site) ([]Site, *Site, error) {
		i, err := pickSite(list, id, time.Time{})
		if err != nil {
			return nil, nil, err
		}
		site := list[i]
		return slices.Delete(list, i, i+1), &site, nil
	}, func(q *db.Queries) error {
		_, err := q.DeleteSite(ctx, id)
		return err
	})
	if err == nil && !opts.DryRun {
		if err := os.RemoveAll(Renderer{Paths: s.edge.Paths()}.CacheDir(cur.Name)); err != nil {
			slog.Warn("remove site cache", "site", cur.Name, "err", err)
		}
	}
	return res, err
}

func (s *Service) Rollback(ctx context.Context, versionID string, opts Options) (*Result, error) {
	v, err := s.edge.Version(ctx, versionID)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrVersionNotFound
	}
	if err != nil {
		return nil, err
	}
	var snap []snapSite
	if err := json.Unmarshal([]byte(v.Snapshot), &snap); err != nil {
		return nil, fmt.Errorf("version %s has no usable snapshot: %w", versionID, err)
	}
	if snap == nil {
		return nil, fmt.Errorf("version %s has no sites snapshot", versionID)
	}
	s.mu.Lock()
	res, err := s.rollbackLocked(ctx, versionID, v.Snapshot, snap, opts)
	s.mu.Unlock()
	if res == nil || opts.DryRun || s.afterRollback == nil {
		return res, err
	}
	if aerr := s.afterRollback(ctx); aerr != nil {
		return res, errors.Join(err, fmt.Errorf("sites were restored, app addresses were not: %w", aerr))
	}
	return res, err
}

func (s *Service) rollbackLocked(ctx context.Context, versionID, raw string, snap []snapSite, opts Options) (*Result, error) {
	ctx, adoptNotes, err := s.edge.AdoptVersion(ctx, versionID)
	if err != nil {
		return nil, err
	}
	r, err := s.renderer(ctx)
	if err != nil {
		return nil, err
	}
	for i := range snap {
		if snap[i].File != nil {
			snap[i].File = new(upgradeStored(*snap[i].File))
		}
	}
	legacySnap(r, raw, snap)
	snapshot, files, notes, err := s.restoreSet(ctx, r, snap)
	if err != nil {
		return nil, err
	}
	opts.files = files
	notes = append(adoptNotes, notes...)
	res, err := s.changeLocked(ctx, opts, "rollback to "+versionID, func([]Site) ([]Site, *Site, error) {
		return snapshot, nil, nil
	}, func(q *db.Queries) error {
		if err := q.DeleteNodeSites(ctx, store.LocalNode); err != nil {
			return err
		}
		for _, site := range snapshot {
			spec, err := json.Marshal(site.Spec)
			if err != nil {
				return err
			}
			if err := q.InsertSite(ctx, db.InsertSiteParams{
				ID: site.ID, NodeID: store.LocalNode, Name: site.Name, Type: string(site.Type), Enabled: boolInt(site.Enabled),
				Spec: string(spec), CreatedAt: site.CreatedAt, UpdatedAt: site.UpdatedAt,
			}); err != nil {
				return err
			}
		}
		return s.edge.SaveAdopted(ctx, q)
	})
	if err != nil {
		return nil, err
	}
	rctx := ctx
	if opts.DryRun {
		files := opts.files
		rctx = edge.WithPreview(ctx, func(ctx context.Context) (edge.Bundle, []byte, error) { return s.sourceOf(ctx, snapshot, files) })
	}
	restored, err := s.restoreConf(rctx, versionID, edge.Meta{Actor: opts.Actor, Message: "rollback main configuration to " + versionID}, opts.DryRun)
	switch {
	case errors.Is(err, edge.ErrInvalid):
		restored.Notes = append(restored.Notes, "the main configuration was kept: "+err.Error())
	case err != nil && opts.DryRun:
		return res, fmt.Errorf("the main configuration cannot be restored: %w", err)
	case errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, edge.ErrActivation):
		res.Notes = append(notes, restored.Notes...)
		return res, fmt.Errorf("sites were restored, the main configuration was kept: %w", err)
	case err != nil:
		restored.Notes = append(restored.Notes, "sites were restored, the main configuration was kept: "+err.Error())
	}
	switch {
	case opts.DryRun && restored.Diff != "":
		res.Diff = restored.Diff + res.idle
	case !opts.DryRun:
		res.Diff += restored.Diff
	}
	res.Notes = append(notes, restored.Notes...)
	res.Changed = res.Changed || restored.Diff != ""
	return res, nil
}

func legacySnap(r Renderer, raw string, snap []snapSite) {
	var specs []struct {
		Spec json.RawMessage `json:"spec"`
	}
	if err := json.Unmarshal([]byte(raw), &specs); err != nil || len(specs) != len(snap) {
		return
	}
	for i := range snap {
		conf := ""
		if snap[i].File != nil {
			conf = snap[i].File.Conf
		}
		site := snap[i].Site
		if spec, _, ok, err := legacyRoutes(specs[i].Spec, conf, func(sp Spec, l legacyLocation) string {
			site.Spec = sp
			return r.legacyText(site, l)
		}); err == nil && ok {
			snap[i].Spec = spec
		}
	}
}

func (s *Service) restoreSet(ctx context.Context, r Renderer, snap []snapSite) ([]Site, map[string]SiteFile, []string, error) {
	current, err := s.List(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	snapshot := make([]Site, 0, len(snap))
	files := map[string]SiteFile{}
	var notes []string
	for _, x := range snap {
		site := x.Site
		i := slices.IndexFunc(current, func(c Site) bool { return c.ID == site.ID })
		var known []Upstream
		if i >= 0 {
			known = current[i].Spec.Upstreams
		}
		err := s.prepare(ctx, &site, nil, known)
		if errors.Is(err, ErrInvalid) {
			if i < 0 {
				notes = append(notes, fmt.Sprintf("site %s is not restored: %v", site.Name, err))
				continue
			}
			notes = append(notes, fmt.Sprintf("site %s keeps its current settings: %v", site.Name, err))
			snapshot = append(snapshot, current[i])
			if f, ok := r.Sync.files[site.ID]; ok {
				files[site.ID] = f
			}
			continue
		}
		if err != nil {
			return nil, nil, nil, err
		}
		snapshot = append(snapshot, site)
		if x.File != nil {
			files[x.ID] = wrapFile(*x.File, shellRoutes(site))
		}
	}
	return snapshot, files, notes, nil
}

func (s *Service) SetAfterRollback(f func(context.Context) error) { s.afterRollback = f }

func (s *Service) SetGeoIP(f func(context.Context) (country, asn string)) { s.geo = f }

func (s *Service) SetInboundHint(f func(context.Context) string) { s.inbound = f }

func siteDirs(r Renderer, site Site) error {
	base := r.Paths.Sites
	if err := os.MkdirAll(base, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if _, err := mkdirMissing(root, base, filepath.Join(base, site.Name)); err != nil {
		return err
	}
	main := r.root(site, "")
	created := false
	for _, dir := range r.fileRoots(site) {
		made, err := mkdirMissing(root, base, dir)
		if err != nil {
			return err
		}
		created = created || (dir == main && made)
	}
	if site.Type != TypeStatic || !created {
		return nil
	}
	dir := main
	name := "this site"
	if len(site.Spec.Domains) > 0 {
		name = html.EscapeString(site.Spec.Domains[0])
	}
	page := "<!doctype html>\n<meta charset=\"utf-8\">\n<title>" + name + "</title>\n<p>" + name + " works.</p>\n"
	rel, _ := filepath.Rel(base, filepath.Join(dir, "index.html"))
	f, err := root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write([]byte(page)); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(0o644); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func mkdirMissing(root *os.Root, base, dir string) (bool, error) {
	rel, err := filepath.Rel(base, dir)
	if err != nil || rel == "." || !filepath.IsLocal(rel) {
		return false, fmt.Errorf("site directory %s is outside %s", dir, base)
	}
	created := false
	d := ""
	for part := range strings.SplitSeq(rel, string(filepath.Separator)) {
		d = filepath.Join(d, part)
		err := root.Mkdir(d, 0o755)
		if errors.Is(err, fs.ErrExist) {
			fi, err := root.Stat(d)
			if err != nil {
				return false, err
			}
			if !fi.IsDir() {
				return false, fmt.Errorf("%s is not a directory", filepath.Join(base, d))
			}
			created = false
			continue
		}
		if err != nil {
			return false, err
		}
		if err := root.Chmod(d, 0o755); err != nil {
			return false, err
		}
		created = true
	}
	return created, nil
}

func (s *Service) touch(ctx context.Context, id string, opts Options, message string) (*Result, error) {
	var site Site
	return s.change(ctx, opts, message, func(list []Site) ([]Site, *Site, error) {
		i, err := pickSite(list, id, opts.Base)
		if err != nil {
			return nil, nil, err
		}
		site = list[i]
		if opts.conf != "" {
			cur, err := s.Config(ctx, id)
			if err != nil {
				return nil, nil, err
			}
			if cur.Hash != opts.conf {
				return nil, nil, ErrStale
			}
		}
		if conf, ok := opts.edits[id]; ok {
			r, err := s.renderer(ctx)
			if err != nil {
				return nil, nil, err
			}
			site = s.adoptSite(ctx, r, list, site, conf)
		}
		site.UpdatedAt = nextStamp(site.UpdatedAt)
		list[i] = site
		return list, &site, nil
	}, func(q *db.Queries) error {
		spec, err := json.Marshal(site.Spec)
		if err != nil {
			return err
		}
		return updateSite(ctx, q, site, spec)
	})
}

func (s *Service) SetConf(ctx context.Context, id, conf string, opts Options) (*Result, error) {
	cur, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if !opts.Sudo {
		return nil, ErrSudoRequired
	}
	ctxName := nginxconf.CtxHTTP
	if cur.Type == TypeStream {
		ctxName = nginxconf.CtxStream
	}
	if err := validRaw("conf", conf, ctxName); err != nil {
		return nil, err
	}
	conf = dematerialize(strings.TrimRight(conf, "\n") + "\n")
	opts.edits = map[string]string{id: conf}
	return s.touch(ctx, id, opts, "edit configuration of site "+cur.Name)
}

func (s *Service) SetRouteText(ctx context.Context, id string, l Location, text string, opts Options) (*Result, error) {
	if !opts.Sudo {
		return nil, ErrSudoRequired
	}
	if opts.Base.IsZero() {
		cur, err := s.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		opts.Base = cur.UpdatedAt
	}
	cfg, err := s.Config(ctx, id)
	if err != nil {
		return nil, err
	}
	f, err := nginxconf.ParseString(cfg.Content)
	if err != nil {
		return nil, err
	}
	n := locationNode(f, l)
	if n == nil {
		return nil, invalid("path", "the site file has no block for this route: this edits the text of an existing route; add a new one to spec.locations")
	}
	text = strings.TrimSpace(text)
	if err := validRaw("text", text, nginxconf.CtxServer); err != nil {
		return nil, err
	}
	if nodes := rawNodes(text); len(nodes) != 1 || nodes[0].Name != "location" {
		return nil, invalid("text", "must be one location block")
	}
	next, err := f.Replace(n, text)
	if err != nil {
		return nil, invalid("text", "%v", err)
	}
	return s.SetConf(ctx, id, string(next.Src), opts)
}

func (s *Service) ApplyGenerator(ctx context.Context, id string, opts Options) (*Result, error) {
	cur, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	opts.update = id
	return s.touch(ctx, id, opts, "apply panel update to site "+cur.Name)
}

func usesHTTP3(s Site) bool {
	return s.Type != TypeStream && s.Spec.TLS != nil && s.Spec.TLS.HTTP3
}

func (s *Service) HTTP3Sites(ctx context.Context) ([]string, error) {
	list, err := s.List(ctx)
	if err != nil {
		return nil, err
	}
	settings, err := s.edge.Settings(ctx)
	if err != nil {
		return nil, err
	}
	r := Renderer{QUIC: settings.QUIC()}
	if s.certs != nil {
		r.Certs = s.certs.Files
	}
	var out []string
	for _, site := range list {
		if site.Enabled && site.Type != TypeStream && r.http3(site) {
			out = append(out, site.Name)
		}
	}
	return out, nil
}

func confHash(text string) string { return textx.SHA256Hex([]byte(text)) }

func pickSite(list []Site, id string, base time.Time) (int, error) {
	i := slices.IndexFunc(list, func(x Site) bool { return x.ID == id })
	if i < 0 {
		return -1, ErrNotFound
	}
	if !base.IsZero() && !list[i].UpdatedAt.Equal(base) {
		return -1, ErrStale
	}
	return i, nil
}
