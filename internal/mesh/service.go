package mesh

import (
	"context"
	"log/slog"
	"net/netip"
	"slices"
	"sync"
	"time"
)

const pollInterval = 10 * time.Second

type MeshStatus struct {
	Interfaces []MeshInterface `json:"interfaces"`
	Clients    []MeshClient    `json:"clients"`
}

type Deps struct {
	Host      Host
	OnAddrs   func(ctx context.Context, changed []string)
	OnChange  func(op string)
	Reconcile func()
}

const suffixTTL = time.Minute

type Service struct {
	suffixMu sync.Mutex
	suffix   string
	suffixAt time.Time
	d        Deps
	mu       sync.Mutex
	last     map[string][]string
}

func NewService(d Deps) *Service {
	if d.Host == nil {
		d.Host = OSHost{}
	}
	return &Service{d: d}
}

func (s *Service) Init(context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.last = s.snapshot()
}

func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(pollInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.tick(ctx)
		}
	}
}

func (s *Service) tick(ctx context.Context) {
	s.mu.Lock()
	cur := s.snapshot()
	var changed []string
	for name, addrs := range cur {
		if !slices.Equal(addrs, s.last[name]) {
			changed = append(changed, name)
		}
	}
	for name := range s.last {
		if _, ok := cur[name]; !ok {
			changed = append(changed, name)
		}
	}
	s.last = cur
	s.mu.Unlock()
	if s.d.Reconcile != nil {
		s.d.Reconcile()
	}
	if len(changed) > 0 {
		slices.Sort(changed)
		if s.d.OnAddrs != nil {
			s.d.OnAddrs(ctx, changed)
		}
		s.changed("meshAddresses")
	}
}

func (s *Service) changed(op string) {
	if s.d.OnChange != nil {
		s.d.OnChange(op)
	}
}

func (s *Service) snapshot() map[string][]string {
	ifs, err := s.d.Host.Interfaces()
	if err != nil {
		slog.Warn("mesh interfaces", "err", err)
	}
	out := map[string][]string{}
	for _, i := range ifs {
		a := slices.Clone(i.Addresses)
		slices.Sort(a)
		if !i.Up {
			a = nil
		}
		out[i.Name] = a
	}
	return out
}

func (s *Service) Addrs(name string) []netip.Addr {
	ifs, _ := s.d.Host.Interfaces()
	var out []netip.Addr
	for _, i := range ifs {
		if i.Name != name || !i.Up {
			continue
		}
		for _, a := range i.Addresses {
			if ip, err := netip.ParseAddr(a); err == nil {
				out = append(out, ip)
			}
		}
	}
	slices.SortFunc(out, func(a, b netip.Addr) int { return a.Compare(b) })
	return out
}

func (s *Service) Status(ctx context.Context) (*MeshStatus, error) {
	ifs, err := s.d.Host.Interfaces()
	if err != nil {
		return nil, err
	}
	if ifs == nil {
		ifs = []MeshInterface{}
	}
	cs, _ := clients(ctx, s.d.Host)
	if cs == nil {
		cs = []MeshClient{}
	}
	return &MeshStatus{Interfaces: ifs, Clients: cs}, nil
}

func (s *Service) Peers(ctx context.Context) []MeshPeer {
	_, peers := clients(ctx, s.d.Host)
	if peers == nil {
		peers = []MeshPeer{}
	}
	return peers
}

func (s *Service) TailnetSuffix(ctx context.Context) string {
	s.suffixMu.Lock()
	defer s.suffixMu.Unlock()
	if time.Since(s.suffixAt) < suffixTTL {
		return s.suffix
	}
	s.suffix, s.suffixAt = "", time.Now()
	cs, _ := clients(ctx, s.d.Host)
	for _, c := range cs {
		if c.Kind == KindTailscale && c.State == "Running" && c.DNSSuffix != "" {
			s.suffix = c.DNSSuffix
			break
		}
	}
	return s.suffix
}
