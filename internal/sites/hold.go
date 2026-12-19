package sites

import (
	"context"
	"fmt"
	"slices"
	"sync"
)

type siteHold struct {
	name    string
	domains []string
}

func (s *Service) Hold(ctx context.Context, name string, domains []string) (func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, l := range list {
		if l.Name == name {
			return nil, fmt.Errorf("%w: %s", ErrNameTaken, name)
		}
		for _, d := range domains {
			if slices.Contains(l.Spec.Domains, d) {
				return nil, invalid("spec.domains", "%s is used by site %s", d, l.Name)
			}
		}
	}
	if err := s.heldBy(Site{Name: name, Spec: Spec{Domains: domains}}, nil, ""); err != nil {
		return nil, err
	}
	h := &siteHold{name: name, domains: slices.Clone(domains)}
	s.holds = append(s.holds, h)
	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.holds = slices.DeleteFunc(s.holds, func(x *siteHold) bool { return x == h })
		})
	}, nil
}

func (s *Service) heldBy(site Site, old *Site, own string) error {
	for _, h := range s.holds {
		if h.name == own {
			continue
		}
		if site.Name == h.name && (old == nil || old.Name != site.Name) {
			return invalid("name", "a site named %s is being moved here from another server", h.name)
		}
		for i, d := range site.Spec.Domains {
			if slices.Contains(h.domains, d) && (old == nil || !slices.Contains(old.Spec.Domains, d)) {
				return invalid(fmt.Sprintf("spec.domains[%d]", i), "%s is being moved here with site %s", d, h.name)
			}
		}
	}
	return nil
}

func (s *Service) heldBefore(list []Site) map[string]Site {
	if len(s.holds) == 0 {
		return nil
	}
	out := make(map[string]Site, len(list))
	for _, x := range list {
		out[x.ID] = Site{Name: x.Name, Spec: Spec{Domains: slices.Clone(x.Spec.Domains)}}
	}
	return out
}

func (s *Service) checkHolds(before map[string]Site, next []Site, own string) error {
	if len(s.holds) == 0 {
		return nil
	}
	for _, site := range next {
		var old *Site
		if x, ok := before[site.ID]; ok {
			old = &x
		}
		if err := s.heldBy(site, old, own); err != nil {
			return err
		}
	}
	return nil
}
