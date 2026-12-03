package firewall

import (
	"context"
	"net/netip"
	"slices"
)

func (s *Service) peerPorts(ctx context.Context) []PeerPort {
	if s.env.PeerPorts == nil {
		return nil
	}
	return s.env.PeerPorts(ctx)
}

func (s *Service) checkPeers(ctx context.Context, cfg Config) error {
	if cfg.Enabled && cfg.Containers {
		return nil
	}
	peers := s.peerPorts(ctx)
	if len(peers) == 0 {
		return nil
	}
	field := "enabled"
	if cfg.Enabled {
		field = "containers"
	}
	return invalid(field, "%s keeps port %d open only to its replicas: remove the replication endpoint first", peers[0].Name, peers[0].Port)
}

func (s *Service) isPeer(ctx context.Context, ip netip.Addr) bool {
	ip = ip.Unmap()
	for _, p := range s.peerPorts(ctx) {
		if slices.ContainsFunc(p.Sources, func(a netip.Addr) bool { return a.Unmap() == ip }) {
			return true
		}
	}
	return false
}

func (s *Service) PeerAddrs(ctx context.Context) []netip.Addr {
	var out []netip.Addr
	for _, p := range s.peerPorts(ctx) {
		for _, a := range p.Sources {
			if !slices.Contains(out, a.Unmap()) {
				out = append(out, a.Unmap())
			}
		}
	}
	return out
}

func (s *Service) FiltersContainers(ctx context.Context) (bool, error) {
	s.mu.Lock()
	confirmed, pending, err := s.load(ctx)
	s.mu.Unlock()
	if err != nil {
		return false, err
	}
	ok := confirmed.Enabled && confirmed.Containers
	if pending != nil {
		ok = ok && pending.Config.Enabled && pending.Config.Containers
	}
	return ok, nil
}

func peerExposure(list []Exposure, cfg Config, peers []PeerPort) {
	if !cfg.Enabled || !cfg.Containers {
		return
	}
	for i := range list {
		e := &list[i]
		at := slices.IndexFunc(peers, func(p PeerPort) bool { return p.Port == e.Port })
		if e.Container == "" || e.Protocol != "tcp" || at < 0 {
			continue
		}
		st := StatusBlocked
		if len(peers[at].Sources) > 0 {
			st = StatusRestricted
		}
		for j := range e.Families {
			if e.Families[j].Status != StatusLocal {
				e.Families[j].Status, e.Families[j].Via = st, "replication"
			}
		}
		if e.Status != StatusLocal {
			e.Status, e.Via = st, "replication"
		}
	}
}
