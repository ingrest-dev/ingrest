package firewall

import (
	"context"
	"log/slog"
	"net/netip"
	"slices"

	"github.com/ingrest-dev/ingrest/internal/httpx"
)

func (s *Service) OnPanelAccess(fn func(*httpx.PrefixSet)) { s.panelAccess = fn }

func (s *Service) panelSet(ctx context.Context, cfg Config) *httpx.PrefixSet {
	set, _ := s.panelSources(ctx, cfg)
	return set
}

func (s *Service) panelSources(ctx context.Context, cfg Config) (*httpx.PrefixSet, []string) {
	sources := cfg.accessOf(ServicePanel)
	held := []string{}
	if len(sources) == 0 {
		return nil, held
	}
	sub := Config{Lists: cfg.Lists, Access: []PortAccess{{Service: ServicePanel, Sources: sources}}}
	in := s.freshData(ctx, sub)
	var out []netip.Prefix
	for _, src := range sources {
		if !onlySet(src) {
			out = append(out, prefixOf(src))
			continue
		}
		list := in.sourcePrefixes(src)
		if kept := s.readOnly(src); !s.acceptData.Load() && shrunk(list, kept) {
			list = kept
			held = append(held, sourceName(cfg, src))
		}
		out = append(out, list...)
	}
	return httpx.NewPrefixSet(out), held
}

func (s *Service) panelView(ctx context.Context, cfg Config) *httpx.PrefixSet {
	set, held := s.panelSources(ctx, cfg)
	if !cfg.Enabled && s.env.ListsDir != "" {
		s.reportHeld(held)
	}
	if set != nil && set.Len() == 0 {
		if last := s.panelLast.Load(); last != nil {
			slog.Warn("firewall: panel sources hold no addresses, the last panel access set stays")
			return last
		}
		slog.Warn("firewall: panel sources hold no addresses, only the local socket reaches the panel; ingrest firewall reset opens it")
	}
	s.panelLast.Store(set)
	return set
}

func (s *Service) publishPanel(ctx context.Context, cfg Config) {
	set := s.panelView(ctx, cfg)
	if s.panelAccess != nil {
		s.panelAccess(set)
	}
}

func (s *Service) PanelAccess(ctx context.Context) (*httpx.PrefixSet, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	confirmed, pending, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	return s.panelView(ctx, effective(confirmed, pending)), nil
}

func (s *Service) checkPanel(ctx context.Context, cfg Config, ip netip.Addr) error {
	set := s.panelSet(ctx, cfg)
	if set == nil && s.env.PanelKept != nil {
		set, _ = s.env.PanelKept()
	}
	if !set.Contains(ip) {
		return invalid(accessFieldOf(cfg, ServicePanel), "this would block your own address %s from the panel; add it to the panel sources", ip)
	}
	return nil
}

func (s *Service) AdoptPanelSources(ctx context.Context, sources []string) (bool, error) {
	if len(sources) == 0 {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	confirmed, pending, err := s.load(ctx)
	if err != nil {
		return false, err
	}
	if len(confirmed.accessOf(ServicePanel)) > 0 {
		return false, nil
	}
	adopt := func(c *Config) error {
		if len(c.accessOf(ServicePanel)) > 0 {
			return nil
		}
		c.Access = append(slices.Clone(c.Access), PortAccess{Service: ServicePanel, Sources: sources})
		return normalize(c)
	}
	if err := adopt(&confirmed); err != nil {
		return false, err
	}
	if pending != nil {
		if err := adopt(&pending.Config); err != nil {
			return false, err
		}
	}
	return true, s.save(ctx, confirmed, pending)
}

func withoutPanel(c Config) Config {
	c.Access = slices.DeleteFunc(slices.Clone(c.Access), func(a PortAccess) bool { return a.Service == ServicePanel })
	return c
}
