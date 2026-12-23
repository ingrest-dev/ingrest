package panel

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/netifs"
	"github.com/ingrest-dev/ingrest/internal/server"
)

const (
	FamilyAny  = config.FamilyAny
	FamilyIPv4 = config.FamilyIPv4
	FamilyIPv6 = config.FamilyIPv6
)

type PanelListen struct {
	Family     string   `json:"family" enum:"any,ipv4,ipv6,both" doc:"IP versions the panel port accepts: any, ipv4 or ipv6; both is the old name of any"`
	Interfaces []string `json:"interfaces" maxItems:"32" doc:"Network interfaces the panel port accepts connections on; empty accepts them on every interface"`
}

func (s *Service) interfacesWith(chosen []string) []netifs.HostInterface {
	list := s.d.Interfaces
	if list == nil {
		list = netifs.List
	}
	return list(chosen...)
}

func (s *Service) listenView() PanelListen {
	fam := s.d.Config.ListenFamily
	if fam == "" {
		fam = FamilyAny
	}
	return PanelListen{Family: fam, Interfaces: append([]string{}, s.d.Config.ListenInterfaces...)}
}

func familyOf(a netip.Addr) string {
	if a.Is4() {
		return FamilyIPv4
	}
	return FamilyIPv6
}

type listenPlan struct {
	family     string
	interfaces []string
	edgeOnly   bool
	edgeURL    string
	changed    bool
	confirm    bool
}

func (s *Service) planListen(ctx context.Context, in *PanelListen, edgeOnly, local bool) (listenPlan, error) {
	cfg := s.d.Config
	p := listenPlan{family: cfg.ListenFamily, interfaces: cfg.ListenInterfaces, edgeOnly: cfg.ListenEdgeOnly}
	if in == nil && edgeOnly == cfg.ListenEdgeOnly {
		return p, nil
	}
	if in == nil {
		in = &PanelListen{Family: cfg.ListenFamily, Interfaces: cfg.ListenInterfaces}
	}
	fam := in.Family
	switch fam {
	case FamilyAny, "":
		fam = ""
	case FamilyIPv4, FamilyIPv6:
	default:
		return p, invalid("listen.family", "must be any, ipv4 or ipv6")
	}
	names := slices.Clone(in.Interfaces)
	slices.Sort(names)
	names = slices.Compact(names)
	current := slices.Sorted(slices.Values(cfg.ListenInterfaces))
	same := fam == cfg.ListenFamily && slices.Equal(names, current)
	if same && edgeOnly == cfg.ListenEdgeOnly {
		return p, nil
	}
	if !same && cfg.ListenHostFixed() {
		return p, invalid("listen", "listen in %s is pinned to an address; set it to :%s there to choose interfaces and IP versions", cfg.Path(), s.portString())
	}
	host := s.interfacesWith(names)
	for i, name := range names {
		if !config.ValidInterface(name) || !slices.Contains(current, name) && !hasIface(host, name) {
			return p, invalid(fmt.Sprintf("listen.interfaces[%d]", i), "no interface %s on this server", name)
		}
	}
	if len(names) == 0 {
		names = nil
	}
	next := listenPlan{family: fam, interfaces: names, edgeOnly: edgeOnly, changed: true}
	switch {
	case local:
	case edgeOnly:
		next.confirm = !cfg.ListenEdgeOnly && !server.ViaEdge(ctx) && !server.OnPublic(ctx)
	default:
		if a := server.LocalAddr(ctx); a.IsValid() && !server.OnPublic(ctx) && !s.reaches(ctx, next, a) {
			next.confirm = true
		}
	}
	return next, nil
}

func (s *Service) reaches(ctx context.Context, p listenPlan, a netip.Addr) bool {
	a = a.Unmap()
	if p.family != "" && familyOf(a) != p.family {
		return false
	}
	if len(p.interfaces) == 0 {
		return true
	}
	if name := server.ListenDevice(ctx); name != "" {
		return slices.Contains(p.interfaces, name)
	}
	name := netifs.Owner(s.interfacesWith(p.interfaces), a)
	return name != "" && (slices.Contains(p.interfaces, name) || slices.Contains(p.interfaces, masterOf(name)))
}

var sysNet = "/sys/class/net"

func masterOf(name string) string {
	target, err := os.Readlink(filepath.Join(sysNet, name, "master"))
	if err != nil {
		return ""
	}
	return filepath.Base(target)
}

func (s *Service) portString() string {
	_, port, _ := net.SplitHostPort(s.d.Config.Listen)
	return port
}

func (s *Service) applyListen(prev []string) error {
	if s.d.SetBinds == nil {
		return nil
	}
	binds := s.d.Config.Binds()
	s.d.SetBinds(binds)
	if s.d.Listening == nil || len(binds) == 0 {
		return nil
	}
	open := s.d.Listening()
	if slices.ContainsFunc(binds, func(b string) bool { return slices.Contains(open, b) }) {
		return nil
	}
	s.d.SetBinds(prev)
	return invalid("listen", "the panel could not listen on %s", strings.Join(binds, ", "))
}

func (s *Service) InterfaceURLs() []string {
	if len(s.d.Config.ListenInterfaces) == 0 || s.d.Config.ListenEdgeOnly {
		return nil
	}
	var out []string
	for _, h := range s.urlHosts() {
		out = append(out, "https://"+net.JoinHostPort(h, s.portString())+s.d.Config.EntryPath)
	}
	return out
}

func (s *Service) urlHosts() []string {
	return s.urlHostsFor(s.d.Config.ListenFamily, s.d.Config.ListenInterfaces)
}

func (s *Service) outward(hosts []string) []string {
	if s.d.Outward == nil {
		return hosts
	}
	return s.d.Outward(hosts)
}

func (s *Service) urlHostsFor(family string, names []string) []string {
	return s.outward(s.boundHosts(family, names))
}

func (s *Service) boundHosts(family string, names []string) []string {
	cfg := s.d.Config
	host, _, _ := net.SplitHostPort(cfg.Listen)
	if cfg.ListenHostFixed() {
		return []string{host}
	}
	if family == "" && len(names) == 0 {
		if s.d.HostIP != nil {
			if ip := s.d.HostIP(); ip != "" {
				return []string{ip}
			}
		}
		return nil
	}
	if len(names) == 0 && s.d.HostIP != nil {
		if ip, err := netip.ParseAddr(s.d.HostIP()); err == nil && familyOf(ip.Unmap()) == family {
			return []string{ip.Unmap().String()}
		}
	}
	v4, v6 := firstAddrs(s.interfacesWith(names), names, family)
	var out []string
	for _, h := range []string{v4, v6} {
		if h != "" {
			out = append(out, h)
		}
	}
	return out
}

func hasIface(list []netifs.HostInterface, name string) bool {
	_, ok := netifs.Find(list, name)
	return ok
}

func firstAddrs(ifaces []netifs.HostInterface, names []string, family string) (v4, v6 string) {
	for _, i := range ifaces {
		if len(names) > 0 && !slices.Contains(names, i.Name) {
			continue
		}
		for _, raw := range i.Addresses {
			a, err := netip.ParseAddr(raw.Address)
			if err != nil || !a.IsGlobalUnicast() {
				continue
			}
			if a.Is4() && v4 == "" && family != FamilyIPv6 {
				v4 = a.String()
			}
			if a.Is6() && v6 == "" && family != FamilyIPv4 {
				v6 = a.String()
			}
		}
	}
	return v4, v6
}
