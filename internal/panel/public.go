package panel

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/netifs"
	"github.com/ingrest-dev/ingrest/internal/randutil"
	"github.com/ingrest-dev/ingrest/internal/sites"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/tlsutil"
)

const WarnPublicOff = "public_off"

func (s *Service) loadPublic(ctx context.Context) (domainSetting, error) {
	var ds domainSetting
	_, err := store.LoadJSON(ctx, s.d.Store.Q, publicKey, &ds)
	return ds, err
}

func (s *Service) EdgeDomain(ctx context.Context) (string, error) {
	ds, err := s.load(ctx)
	if err != nil || !ds.viaEdge() {
		return "", err
	}
	return ds.Domain, nil
}

func (s *Service) PanelCertificate(ctx context.Context) string {
	ds, _ := s.load(ctx)
	return ds.Certificate
}

func (s *Service) ApplyPanelCert(ctx context.Context) error {
	if s.d.Server == nil {
		return nil
	}
	ds, err := s.load(ctx)
	if err != nil {
		return err
	}
	if ds.Domain == "" || ds.Certificate == "" || s.d.CertFor == nil {
		return s.d.Server.SetPanelCert("", "", "")
	}
	chain, key, err := s.d.CertFor(ctx, ds.Certificate, ds.Domain)
	if err != nil {
		_ = s.d.Server.SetPanelCert("", "", "")
		return err
	}
	return s.d.Server.SetPanelCert(ds.Domain, chain, key)
}

func (s *Service) PublicCertificate(ctx context.Context) string {
	if s.d.Server == nil || s.d.Server.PublicAddr() == "" {
		return ""
	}
	ds, _ := s.loadPublic(ctx)
	return ds.Certificate
}

func (s *Service) PublicOff() []string {
	if s.d.Server != nil && s.d.Server.PublicAddr() != "" {
		return nil
	}
	return []string{WarnPublicOff}
}

func (s *Service) ApplyPublic(ctx context.Context) error {
	ds, err := s.loadPublic(ctx)
	if err != nil || ds.Certificate == "" || s.d.CertFor == nil {
		return err
	}
	chain, key, err := s.d.CertFor(ctx, ds.Certificate, ds.Domain)
	if err != nil {
		return err
	}
	return s.d.Server.SetPublicCert(chain, key)
}

func (s *Service) publicView(ctx context.Context) (*PanelPublic, string) {
	addr := ""
	if s.d.Server != nil {
		addr = s.d.Server.PublicAddr()
	}
	if addr == "" {
		return &PanelPublic{}, ""
	}
	ds, _ := s.loadPublic(ctx)
	_, p, _ := net.SplitHostPort(addr)
	port, _ := strconv.Atoi(p)
	closed := s.d.Config.PublicEdgeOnly
	pub := &PanelPublic{Enabled: true, Port: port, Domain: ds.Domain, Certificate: ds.Certificate, WebServer: new(ds.viaEdge()), Family: familyOfHost(addr), EdgeOnly: new(closed), Interfaces: slices.Clone(s.d.Config.PublicInterfaces), Path: s.d.Config.PublicPath}
	if ds.viaEdge() {
		if ready, _ := s.certReady(ctx, ds.Certificate); ready || closed {
			return pub, "https://" + ds.Domain
		}
	}
	host := ds.Domain
	if host == "" {
		host, _, _ = net.SplitHostPort(addr)
		wild := host == ""
		if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
			wild = true
		}
		switch ifaces := s.d.Config.PublicInterfaces; {
		case wild && len(ifaces) > 0:
			up := slices.DeleteFunc(s.interfacesWith(ifaces), func(i netifs.HostInterface) bool { return !i.Up })
			v4, v6 := firstAddrs(up, ifaces, pub.Family)
			host = cmp.Or(v4, v6)
		case wild && s.d.HostIP != nil:
			host = s.d.HostIP()
		}
		if host != "" {
			host = s.outward([]string{host})[0]
		}
	}
	if host == "" {
		return pub, ""
	}
	return pub, "https://" + net.JoinHostPort(host, p)
}

func (s *Service) freePublicPort(ctx context.Context, host string, panelPort int) (int, error) {
	for range 50 {
		port := randutil.Int(20000, 60000)
		if port == s.port() || port == panelPort {
			continue
		}
		if portFree(ctx, host, port) == nil {
			return port, nil
		}
	}
	return 0, ErrPortInUse
}

type publicPlan struct {
	off        bool
	closed     bool
	addr       string
	ifaces     []string
	ds         domainSetting
	chain, key string
}

func (s *Service) planPublic(ctx context.Context, in *PanelPublic, panelPort int) (*publicPlan, error) {
	if in == nil || s.d.Server == nil {
		return nil, nil
	}
	cur := s.d.Server.PublicAddr()
	if !in.Enabled {
		if cur == "" {
			return nil, nil
		}
		return &publicPlan{off: true}, nil
	}
	addr, err := s.publicAddr(ctx, in, cur, panelPort)
	if err != nil {
		return nil, err
	}
	plan := &publicPlan{addr: addr, ifaces: s.d.Config.PublicInterfaces}
	if in.Interfaces != nil {
		if plan.ifaces, err = publicIfaces(in.Interfaces); err != nil {
			return nil, err
		}
	}
	domain, err := parseDomain("public.domain", in.Domain)
	if err != nil {
		return nil, err
	}
	var prev domainSetting
	if domain != "" && in.WebServer == nil && cur != "" {
		if prev, err = s.loadPublic(ctx); err != nil {
			return nil, err
		}
	}
	if domain != "" {
		plan.ds = domainSetting{Domain: domain, Certificate: in.Certificate, WebServer: inheritWebServer(domain, in.WebServer, prev)}
	}
	if len(plan.ifaces) > 0 && config.HostFixed(addr) {
		return nil, invalid("public.interfaces", "the public port is pinned to %s; interfaces need it to listen on every address of a family", addr)
	}
	if len(plan.ifaces) > 0 && plan.ds.viaEdge() {
		field := "public.web_server"
		if len(in.Interfaces) > 0 {
			field = "public.interfaces"
		}
		return nil, invalid(field, "the web server serves the public domain on 443 on every interface, so the interfaces of the public port would not limit it; turn the web server off for the domain or clear the interfaces")
	}
	if err := s.planClosed(ctx, plan, in.EdgeOnly, cur); err != nil {
		return nil, err
	}
	if err := s.planCert(ctx, plan); err != nil {
		return nil, err
	}
	return plan, nil
}

func (s *Service) publicAddr(ctx context.Context, in *PanelPublic, cur string, panelPort int) (string, error) {
	host, curPort, err := net.SplitHostPort(cur)
	if err != nil {
		host, _, _ = net.SplitHostPort(s.d.Config.Listen)
	}
	curHost := host
	if in.Family != "" {
		if host, err = familyHost(host, in.Family); err != nil {
			return "", err
		}
	}
	port := in.Port
	switch {
	case port == 0 && cur != "":
		port, _ = strconv.Atoi(curPort)
	case port == 0:
		p, err := s.freePublicPort(ctx, host, panelPort)
		if err != nil {
			return "", &fielderr.Error{Field: "public.port", Msg: "no free port found", Err: ErrInvalid}
		}
		port = p
	case port < 1 || port > 65535:
		return "", invalid("public.port", "must be between 1 and 65535")
	case port == 80 || port == 443:
		return "", invalid("public.port", "80 and 443 belong to the web server")
	case port == s.port() || port == panelPort:
		return "", invalid("public.port", "must differ from the panel port")
	case strconv.Itoa(port) != curPort:
		if err := portFree(ctx, host, port); err != nil {
			return "", &fielderr.Error{Field: "public.port", Msg: err.Error(), Err: ErrInvalid}
		}
	}
	if strconv.Itoa(port) == curPort && host == curHost {
		return cur, nil
	}
	return net.JoinHostPort(host, strconv.Itoa(port)), nil
}

func (s *Service) planClosed(ctx context.Context, plan *publicPlan, edgeOnly *bool, cur string) error {
	was := s.d.Config.PublicEdgeOnly && cur != ""
	plan.closed = was
	if edgeOnly != nil {
		plan.closed = *edgeOnly
	}
	if !plan.closed {
		return nil
	}
	prev, err := s.loadPublic(ctx)
	if err != nil {
		return err
	}
	switch {
	case was && !plan.ds.viaEdge():
		return invalid("public.web_server", "the public port is closed, so the web server is the only way in; open the port first")
	case !was || prev != plan.ds:
		return s.checkEdgeOnly(ctx, "public.edge_only", plan.ds)
	}
	return nil
}

func (s *Service) planCert(ctx context.Context, plan *publicPlan) error {
	if plan.ds.Certificate == "" {
		return nil
	}
	if s.d.CertFor == nil {
		return invalid("public.certificate", "certificates are not available")
	}
	var err error
	if plan.chain, plan.key, err = s.d.CertFor(ctx, plan.ds.Certificate, plan.ds.Domain); err != nil {
		return invalid("public.certificate", "%s", err.Error())
	}
	if _, err := tlsutil.NewReloader(plan.chain, plan.key); err != nil {
		return invalid("public.certificate", "%s", err.Error())
	}
	return nil
}

func (s *Service) applyPublicOff(ctx context.Context, prevPub, main domainSetting, actor string) error {
	cfg := s.d.Config
	next := *cfg
	next.PublicListen, next.PublicEdgeOnly, next.PublicInterfaces = "", false, nil
	if err := next.Save(cfg.Path()); err != nil {
		return err
	}
	if prevPub.viaEdge() {
		drop := func(ctx context.Context, q *db.Queries) error { return q.DeleteSetting(ctx, publicKey) }
		if _, err := s.d.Sites.ApplyPanel(ctx, sites.Options{Actor: actor}, s.sitesFor(main, domainSetting{}), drop); err != nil {
			return errors.Join(err, cfg.Save(cfg.Path()))
		}
	}
	cfg.PublicListen, cfg.PublicEdgeOnly, cfg.PublicInterfaces = "", false, nil
	_ = s.d.Server.SetPublic("", nil, false)
	_ = s.d.Server.SetPublicCert("", "")
	if err := s.d.Store.Q.DeleteSetting(ctx, publicKey); err != nil {
		slog.Warn("public address setting", "err", err)
	}
	return nil
}

func (s *Service) applyPublic(ctx context.Context, plan *publicPlan, actor string) (bool, error) {
	if plan == nil {
		return false, nil
	}
	cfg := s.d.Config
	cur := s.d.Server.PublicAddr()
	prevPub, err := s.publicSetting(ctx)
	if err != nil {
		return false, err
	}
	main, err := s.load(ctx)
	if err != nil {
		return false, err
	}
	if plan.off {
		if err := s.applyPublicOff(ctx, prevPub, main, actor); err != nil {
			return false, err
		}
		return true, nil
	}
	was := cfg.PublicEdgeOnly && cur != ""
	keep := plan.closed && was
	next := *cfg
	next.PublicListen, next.PublicEdgeOnly, next.PublicInterfaces = plan.addr, plan.closed, plan.ifaces
	if next.PublicTLS.Cert == "" || next.PublicTLS.Key == "" {
		next.PublicTLS = config.PublicTLSPaths(cfg.Dir())
	}
	if err := ensureOwnCert(next.PublicTLS); err != nil {
		return false, err
	}
	if err := s.d.Server.SetPublicOwn(next.PublicTLS.Cert, next.PublicTLS.Key); err != nil {
		return false, err
	}
	moved := plan.addr != cur || keep != was || !slices.Equal(plan.ifaces, cfg.PublicInterfaces)
	if moved {
		if err := s.d.Server.SetPublic(plan.addr, plan.ifaces, keep); err != nil {
			return false, &fielderr.Error{Field: "public.port", Msg: "the port cannot be opened: " + err.Error(), Err: ErrInvalid}
		}
	}
	undo := func() {
		if moved || plan.closed != keep {
			_ = s.d.Server.SetPublic(cur, cfg.PublicInterfaces, was)
		}
	}
	if err := next.Save(cfg.Path()); err != nil {
		undo()
		return false, err
	}
	save := func(ctx context.Context, q *db.Queries) error {
		return store.SaveJSON(ctx, q, publicKey, plan.ds)
	}
	err = publicSiteErr(s.commitSetting(ctx, actor, prevPub, plan.ds, save, func() ([]sites.Site, error) {
		return s.sitesFor(main, plan.ds), nil
	}))
	if err != nil {
		undo()
		return false, errors.Join(err, cfg.Save(cfg.Path()))
	}
	if plan.closed != keep {
		_ = s.d.Server.SetPublic(plan.addr, plan.ifaces, true)
	}
	prevIfaces := cfg.PublicInterfaces
	cfg.PublicListen, cfg.PublicTLS, cfg.PublicEdgeOnly, cfg.PublicInterfaces = next.PublicListen, next.PublicTLS, next.PublicEdgeOnly, next.PublicInterfaces
	changed := plan.addr != cur || plan.closed != was || !slices.Equal(plan.ifaces, prevIfaces)
	if err := s.d.Server.SetPublicCert(plan.chain, plan.key); err != nil {
		return changed, invalid("public.certificate", "%s", err.Error())
	}
	return changed, nil
}

func ensureOwnCert(t config.TLS) error {
	_, certErr := os.Stat(t.Cert)
	_, keyErr := os.Stat(t.Key)
	if certErr == nil && keyErr == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(t.Cert), 0o700); err != nil {
		return err
	}
	return tlsutil.GenerateNeutral(t.Cert, t.Key)
}

func (s *Service) notifyAccess(ctx context.Context) {
	if s.d.OnAccess != nil {
		s.d.OnAccess(ctx)
	}
}

func familyOfHost(addr string) string {
	host, _, _ := net.SplitHostPort(addr)
	switch host {
	case "0.0.0.0":
		return FamilyIPv4
	case "::":
		return FamilyIPv6
	}
	return FamilyAny
}

func familyHost(host, family string) (string, error) {
	want := map[string]string{FamilyAny: "", FamilyIPv4: "0.0.0.0", FamilyIPv6: "::"}
	h, ok := want[family]
	if !ok {
		return "", invalid("public.family", "must be any, ipv4 or ipv6")
	}
	switch host {
	case "", "0.0.0.0", "::":
		return h, nil
	}
	if familyOfHost(net.JoinHostPort(host, "0")) == family {
		return host, nil
	}
	return "", invalid("public.family", "the public port is pinned to %s in the config; set public_listen to :<port> there to choose IP versions", host)
}

func (s *Service) edgeClash(ctx context.Context, main domainSetting, plan *publicPlan) error {
	field := "domain"
	var pub domainSetting
	switch {
	case plan == nil:
		p, err := s.publicSetting(ctx)
		if err != nil {
			return err
		}
		pub = p
	case !plan.off:
		pub, field = plan.ds, "public.web_server"
	}
	if main.viaEdge() && pub.viaEdge() && main.Domain == pub.Domain {
		return invalid(field, "the web server serves %s for the panel and for the public address at once; use another domain for one of them", main.Domain)
	}
	return nil
}

func publicIfaces(in []string) ([]string, error) {
	for i, name := range in {
		if !config.ValidInterface(name) {
			return nil, invalid(fmt.Sprintf("public.interfaces[%d]", i), "%q is not an interface name", name)
		}
	}
	names := slices.Clone(in)
	slices.Sort(names)
	names = slices.Compact(names)
	if len(names) == 0 {
		return nil, nil
	}
	return names, nil
}

func (s *Service) PublicViaEdge(ctx context.Context) bool {
	pub, err := s.publicSetting(ctx)
	if err != nil || !pub.viaEdge() {
		return false
	}
	ready, _ := s.certReady(ctx, pub.Certificate)
	return ready
}

func publicSiteErr(err error) error {
	var fe *fielderr.Error
	if errors.As(err, &fe) && errors.Is(err, sites.ErrInvalid) {
		return &fielderr.Error{Field: "public.domain", Msg: fe.Msg, Err: ErrInvalid}
	}
	return err
}
