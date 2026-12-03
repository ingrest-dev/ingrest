package edge

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/resolver"
)

const (
	ResolvConf    = "/etc/resolv.conf"
	MagicDNS      = "100.100.100.100"
	ResolverValid = "30s"
	maxResolvers  = 4
)

type Resolver struct {
	Servers []string `json:"servers" doc:"Effective resolvers used by the web server"`
	Custom  bool     `json:"custom" doc:"Servers come from the panel settings instead of the host resolv.conf"`
	Host    []string `json:"host" doc:"Nameservers found in the host resolv.conf"`
}

func HostResolvers(data []byte) []string {
	var out []string
	for _, a := range resolver.Nameservers(data) {
		if a.Zone() == "" {
			out = append(out, a.String())
		}
	}
	return out
}

func normalizeResolver(s string) (string, error) {
	if addr, err := netip.ParseAddr(s); err == nil && addr.Zone() == "" {
		return addr.String(), nil
	}
	ap, err := netip.ParseAddrPort(s)
	if err != nil || ap.Addr().Zone() != "" || ap.Port() == 0 {
		return "", fmt.Errorf("%w: resolver %q must be an IP address with an optional port", ErrInvalid, s)
	}
	if ap.Port() == 53 {
		return ap.Addr().String(), nil
	}
	return ap.String(), nil
}

func ResolverAddr(s string) string {
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.String()
	}
	return net.JoinHostPort(s, "53")
}

func (m *Manager) Resolvers(s Settings) Resolver { return m.resolvers(s) }

func (m *Manager) resolvers(s Settings) Resolver {
	data, _ := m.host.ReadFile(ResolvConf)
	r := Resolver{Host: HostResolvers(data)}
	if r.Host == nil {
		r.Host = []string{}
	}
	r.Servers, r.Custom = r.Host, len(s.Resolver) > 0
	if r.Custom {
		r.Servers = s.Resolver
	}
	return r
}

func (m *Manager) Resolver(ctx context.Context) (Resolver, error) {
	s, err := m.Settings(ctx)
	if err != nil {
		return Resolver{}, err
	}
	return m.resolvers(s), nil
}

func (m *Manager) resolverDirective(s Settings) string {
	servers := m.resolvers(s).Servers
	if len(servers) == 0 {
		return ""
	}
	parts := make([]string, 0, len(servers)+2)
	for _, srv := range servers {
		if addr, err := netip.ParseAddr(srv); err == nil && addr.Is6() {
			srv = "[" + srv + "]"
		}
		parts = append(parts, srv)
	}
	parts = append(parts, "valid="+ResolverValid)
	if !m.IPv6(s) {
		parts = append(parts, "ipv6=off")
	}
	return strings.Join(parts, " ")
}

func (m *Manager) SetResolver(ctx context.Context, servers []string, meta Meta, dryRun bool) (string, error) {
	norm := make([]string, 0, len(servers))
	for _, srv := range servers {
		n, err := normalizeResolver(strings.TrimSpace(srv))
		if err != nil {
			return "", err
		}
		norm = append(norm, n)
	}
	if len(norm) > maxResolvers {
		return "", fmt.Errorf("%w: at most %d resolvers", ErrInvalid, maxResolvers)
	}
	return m.change(ctx, func(s *Settings) { s.Resolver = norm }, meta, dryRun)
}
