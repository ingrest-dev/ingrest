package firewall

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
)

type FirewallSystemRule struct {
	Action     string   `json:"action" enum:"accept,drop"`
	Match      string   `json:"match" doc:"Ports with protocol, or ICMP types"`
	Family     string   `json:"family" enum:"any,ipv4,ipv6"`
	Sources    []string `json:"sources,omitempty"`
	Interfaces []string `json:"interfaces,omitempty"`
	Reason     string   `json:"reason"`
	Containers bool     `json:"containers,omitempty" doc:"Matches published container ports only"`
	Plumbing   bool     `json:"plumbing,omitempty" doc:"Standard host traffic accepted before user rules whatever they say (IPv6 neighbour discovery, DHCPv6 replies); the UI hides it"`
}

func systemRules(in renderInput) []FirewallSystemRule {
	if !in.Config.Enabled {
		return []FirewallSystemRule{}
	}
	out := []FirewallSystemRule{
		{Action: "accept", Match: "icmpv6 nd, mld", Family: FamilyIPv6, Reason: "ipv6 neighbour discovery", Plumbing: true},
		{Action: "accept", Match: "546/udp", Family: FamilyIPv6, Sources: []string{"fe80::/10"}, Reason: "dhcpv6", Plumbing: true},
	}
	if in.Resolver != "" {
		out = append(out, FirewallSystemRule{Action: "accept", Match: "53/tcp, udp", Family: FamilyIPv4, Interfaces: slices.Concat(containerIfaces, in.Bridges), Reason: "container dns " + in.Resolver})
	}
	if !in.Config.Containers {
		return out
	}
	for _, p := range in.Peers {
		v4, v6 := p.addrs()
		match, reason := fmt.Sprintf("%d/tcp", p.Port), p.Name+" replication"
		if sources := slices.Concat(v4, v6); len(sources) > 0 {
			out = append(out, FirewallSystemRule{Action: "accept", Match: match, Family: FamilyAny, Sources: sources, Reason: reason, Containers: true})
		}
		out = append(out, FirewallSystemRule{Action: "drop", Match: match, Family: FamilyAny, Reason: reason, Containers: true})
	}
	return out
}

func (s *Service) systemRules(ctx context.Context, cfg Config) []FirewallSystemRule {
	var bridges []string
	if s.env.Bridges != nil {
		var err error
		if bridges, err = s.env.Bridges(ctx); err != nil {
			slog.Warn("docker bridges", "err", err)
		}
	}
	return systemRules(renderInput{Config: cfg, Resolver: resolverOf(ctx, s.env), Bridges: bridges, Peers: s.peerPorts(ctx)})
}
