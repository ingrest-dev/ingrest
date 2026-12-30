package firewall

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/httpx"
	"github.com/ingrest-dev/ingrest/internal/server"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type Caller struct {
	IP     netip.Addr
	Ports  []int
	Iface  string
	Panel  netip.Addr
	public bool
	edge   bool
}

func (c Caller) panelAddr() netip.Addr {
	if c.public {
		return netip.Addr{}
	}
	if c.IP.IsValid() && len(c.Ports) > 0 {
		return c.IP
	}
	return c.Panel
}

func CallerFrom(ctx context.Context, ip netip.Addr, panelPort int) Caller {
	c := Caller{IP: ip.Unmap()}
	if !c.IP.IsValid() || c.IP.IsLoopback() {
		return Caller{}
	}
	if panelPort > 0 {
		c.Ports = append(c.Ports, panelPort)
	}
	a, ok := ctx.Value(http.LocalAddrContextKey).(net.Addr)
	if !ok {
		return c
	}
	if _, unix := a.(*net.UnixAddr); unix {
		c.edge = true
		if !slices.Contains(c.Ports, 443) {
			c.Ports = append(c.Ports, 443)
		}
		return c
	}
	local, err := netip.ParseAddrPort(a.String())
	if err != nil {
		return c
	}
	if local.Addr().Unmap().IsLoopback() {
		c.edge = true
		if !slices.Contains(c.Ports, 443) {
			c.Ports = append(c.Ports, 443)
		}
		return c
	}
	if p := int(local.Port()); !slices.Contains(c.Ports, p) {
		c.Ports = append(c.Ports, p)
	}
	if c.Iface = server.ListenDevice(ctx); c.Iface == "" {
		c.Iface = ifaceOf(local.Addr().Unmap())
	}
	return c
}

func ifaceOf(addr netip.Addr) string {
	if names := loadHostIfaces().addrs[addr]; len(names) > 0 {
		return names[0]
	}
	return ""
}

type accessInput struct {
	cfg     Config
	ess     []Port
	allow   []netip.Prefix
	block   []netip.Prefix
	lists   map[string][]netip.Prefix
	country string
	asn     uint32
	keep    []netip.Addr
	trusted []netip.Prefix
	ssh     []int
	proto   string
	forward bool
	caller  Caller
	port    int
	acme    bool
}

func inAny(list []netip.Prefix, ip netip.Addr) bool {
	return slices.ContainsFunc(list, func(p netip.Prefix) bool { return p.Contains(ip) })
}

func blockedBy(in accessInput) string {
	if !in.cfg.Enabled {
		return ""
	}
	last := trace(in)
	if step := last[len(last)-1]; step.Verdict == VerdictDrop {
		return step.Field
	}
	return ""
}

func (in accessInput) excepted() bool {
	return len(in.cfg.Exceptions) > 0 && sourceMatches(in.cfg.Exceptions, in)
}

func (s *Service) lookup(in *accessInput) {
	if s.env.Country != nil {
		in.country = strings.ToUpper(s.env.Country(in.caller.IP))
	}
	if s.env.ASN != nil {
		in.asn = s.env.ASN(in.caller.IP)
	}
}

func sourceMatches(sources []string, in accessInput) bool {
	if len(sources) == 0 {
		return true
	}
	ip, country, allow, block := in.caller.IP, in.country, in.allow, in.block
	for _, s := range sources {
		switch {
		case s == "@"+SetAllow:
			if inAny(allow, ip) {
				return true
			}
		case s == "@"+SetBlock:
			if inAny(block, ip) {
				return true
			}
		case strings.HasPrefix(s, countryPrefix):
			if country != "" && strings.TrimPrefix(s, countryPrefix) == country {
				return true
			}
		case strings.HasPrefix(s, asnPrefix):
			if in.asn != 0 && strings.TrimPrefix(s, asnPrefix) == strconv.FormatUint(uint64(in.asn), 10) {
				return true
			}
		case strings.HasPrefix(s, listPrefix):
			if inAny(in.lists[strings.TrimPrefix(s, listPrefix)], ip) {
				return true
			}
		default:
			if prefixOf(s).Contains(ip) {
				return true
			}
		}
	}
	return false
}

type FirewallLockout struct {
	Field   string `json:"field" doc:"Setting that blocks the address: rules[i], access[i], geo_block, asn_block, lists[i], policy or panel"`
	Address string `json:"address" doc:"Your own address as the firewall sees it"`
	Port    int    `json:"port,omitempty" doc:"Port that would drop it; omitted for the panel sources"`
	Message string `json:"message"`
}

func (s *Service) Lockouts(ctx context.Context, cfg Config, caller Caller) ([]FirewallLockout, error) {
	return s.lockouts(ctx, cfg, caller, netip.Prefix{})
}

type PanelListen struct {
	Port             int
	Interfaces       []string
	Closed           bool
	PublicPort       int
	PublicInterfaces []string
	Trusted          []netip.Prefix
}

func (s *Service) LockoutsIn(ctx context.Context, st *store.Store, allowIPs []string, ports []int, edge bool, listen *PanelListen) ([]FirewallLockout, error) {
	env := s.env
	if listen != nil {
		l := *listen
		env.PanelPort = l.Port
		env.PanelAudience = func() Audience { return Audience{Trusted: l.Trusted, Interfaces: l.Interfaces, Closed: l.Closed} }
		env.PublicPort = func() int { return l.PublicPort }
		env.PublicInterfaces = func() []string { return l.PublicInterfaces }
	}
	other := NewService(st, nil, env)
	cfg, _, err := other.load(ctx)
	if err != nil {
		return nil, err
	}
	caller := s.caller(ctx)
	if ports != nil && caller.IP.IsValid() {
		caller.Ports, caller.edge = slices.Clone(ports), edge
	}
	out, err := other.Lockouts(ctx, cfg, caller)
	if err != nil {
		return nil, err
	}
	ip := caller.panelAddr()
	if len(allowIPs) == 0 || !ip.IsValid() {
		return out, nil
	}
	prefixes, err := config.ParsePrefixes(allowIPs)
	if err != nil || !httpx.NewPrefixSet(prefixes).Contains(ip) {
		out = append(out, FirewallLockout{Field: "allow_ips", Address: ip.String(), Message: fmt.Sprintf("allow_ips in the restored config.yaml would block your own address %s from the panel", ip)})
	}
	return out, nil
}

func (s *Service) CheckAccess(ctx context.Context, cfg Config, caller Caller) error {
	return s.checkAccess(ctx, cfg, caller, netip.Prefix{})
}

func (s *Service) checkAccess(ctx context.Context, cfg Config, caller Caller, without netip.Prefix) error {
	locks, err := s.lockouts(ctx, cfg, caller, without)
	if err != nil || len(locks) == 0 {
		return err
	}
	return invalid(locks[0].Field, "%s", locks[0].Message)
}

func (s *Service) lockouts(ctx context.Context, cfg Config, caller Caller, without netip.Prefix) ([]FirewallLockout, error) {
	var out []FirewallLockout
	if ip := caller.panelAddr(); ip.IsValid() && !s.panelAllows(ctx, cfg, ip) {
		out = append(out, FirewallLockout{
			Field: accessFieldOf(cfg, ServicePanel), Address: ip.String(),
			Message: fmt.Sprintf("this would block your own address %s from the panel; add it to the panel sources", ip),
		})
	}
	if !caller.IP.IsValid() || len(caller.Ports) == 0 || !cfg.Enabled {
		return out, nil
	}
	in, err := s.accessFor(ctx, cfg, caller)
	if err != nil {
		return nil, err
	}
	if i := slices.Index(in.allow, without); without.IsValid() && i >= 0 {
		in.allow = slices.Delete(in.allow, i, i+1)
	}
	for _, port := range caller.Ports {
		if caller.public && port == s.panelPort() {
			continue
		}
		if i := slices.IndexFunc(in.ess, func(p Port) bool { return p.Protocol == "tcp" && p.Port == port }); i >= 0 && caller.edge && len(in.ess[i].Interfaces) > 0 {
			continue
		}
		in.port = port
		if field := blockedBy(in); field != "" {
			if field == "blocklist" {
				field = "rules"
			}
			out = append(out, FirewallLockout{
				Field: field, Address: caller.IP.String(), Port: port,
				Message: fmt.Sprintf("this would block your own address %s on port %d; add it to the allowlist or change the setting", caller.IP, port),
			})
		}
	}
	return out, nil
}

func (s *Service) removalAllowed(ctx context.Context, r db.FirewallEntry, caller Caller) error {
	if r.SetName != SetAllow || !caller.IP.IsValid() || len(caller.Ports) == 0 {
		return nil
	}
	p := prefixOf(r.Cidr)
	if !p.Contains(caller.IP) {
		return nil
	}
	confirmed, pending, err := s.load(ctx)
	if err != nil {
		return err
	}
	cfgs := []Config{confirmed}
	if pending != nil {
		cfgs = append(cfgs, pending.Config)
	}
	for _, cfg := range cfgs {
		if s.checkAccess(ctx, cfg, caller, netip.Prefix{}) != nil {
			continue
		}
		err := s.checkAccess(ctx, cfg, caller, p)
		if _, ok := errors.AsType[*fielderr.Error](err); ok {
			return invalid("cidr", "%s lets your own address %s in; without it the firewall would block you", r.Cidr, caller.IP)
		}
		if err != nil {
			return err
		}
	}
	return nil
}
