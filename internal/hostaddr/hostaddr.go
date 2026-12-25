package hostaddr

import (
	"context"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/hostres"
	"github.com/ingrest-dev/ingrest/internal/netifs"
	"github.com/ingrest-dev/ingrest/internal/store"
)

const (
	SettingKey    = "host.external_address"
	lookupTimeout = 2 * time.Second
)

type setting struct {
	Address   string `json:"address,omitempty"`
	Interface string `json:"interface,omitempty"`
	Dismissed bool   `json:"dismissed,omitempty"`
}

type ExternalAddress struct {
	Address          string `json:"address,omitempty" doc:"Public IPv4 address set by hand; empty when none is set or the server has moved to another address since"`
	InterfaceAddress string `json:"interface_address,omitempty" doc:"IPv4 address of this server's network interface that the external address leads to"`
	BehindNAT        bool   `json:"behind_nat" doc:"The network interfaces hold only private IPv4 addresses, so the panel cannot tell the public one by itself"`
	Dismissed        bool   `json:"dismissed" doc:"The hint to set an external address is hidden: this server has none"`
	Suggested        string `json:"suggested,omitempty" doc:"Likely external address: the one the panel domain points to, or the one set before the server moved. Check it first: a domain behind a CDN points to the CDN"`
}

type ExternalAddressInput struct {
	Address   string `json:"address" maxLength:"15" doc:"Public IPv4 address that leads to this server; empty removes it"`
	Dismissed bool   `json:"dismissed,omitempty" doc:"Hide the hint for a server without an external address; ignored when address is set"`
}

type Deps struct {
	Store    *store.Store
	Addrs    func() []netip.Addr
	Domains  func(ctx context.Context) ([]string, error)
	Lookup   func(ctx context.Context, host string) ([]netip.Addr, error)
	OnChange func()
}

type Service struct {
	d   Deps
	mu  sync.Mutex
	cur atomic.Pointer[setting]
}

func New(ctx context.Context, d Deps) *Service {
	if d.Addrs == nil {
		d.Addrs = Interfaces
	}
	if d.Lookup == nil {
		d.Lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
		}
	}
	s := &Service{d: d}
	var v setting
	if _, err := store.LoadJSON(ctx, d.Store.Q, SettingKey, &v); err != nil {
		slog.Warn("external address", "err", err)
		v = setting{}
	}
	s.cur.Store(&v)
	return s
}

func Interfaces() []netip.Addr {
	var out []netip.Addr
	for _, a := range hostres.GlobalAddrs(netifs.MeshName) {
		out = append(out, a.Addr)
	}
	return out
}

func Primary(addrs []netip.Addr) string {
	first := ""
	for _, a := range addrs {
		if !a.Is4() {
			continue
		}
		if hostres.PublicAddr(a) {
			return a.String()
		}
		if first == "" {
			first = a.String()
		}
	}
	return first
}

func behindNAT(addrs []netip.Addr) bool {
	p, err := netip.ParseAddr(Primary(addrs))
	return err == nil && !hostres.PublicAddr(p)
}

func (v setting) fits(addrs []netip.Addr) bool {
	if v.Interface == "" {
		return Primary(addrs) == ""
	}
	return slices.ContainsFunc(addrs, func(a netip.Addr) bool { return a.String() == v.Interface })
}

func (s *Service) External() string {
	if v := s.cur.Load(); v.Address != "" && v.fits(s.d.Addrs()) {
		return v.Address
	}
	return ""
}

func (s *Service) Interface() string { return Primary(s.d.Addrs()) }

func (s *Service) All() []netip.Addr {
	out := s.d.Addrs()
	if ext, err := netip.ParseAddr(s.External()); err == nil && !slices.Contains(out, ext) {
		out = append(slices.Clone(out), ext)
	}
	return out
}

func (s *Service) Main() string {
	if ext := s.External(); ext != "" {
		return ext
	}
	return s.Interface()
}

func (s *Service) Hosts(hosts []string) []string {
	if s.External() == "" {
		return hosts
	}
	return s.cur.Load().prepend(hosts)
}

func (v setting) prepend(hosts []string) []string {
	if v.Address == "" || v.Interface == "" || !slices.Contains(hosts, v.Interface) || slices.Contains(hosts, v.Address) {
		return hosts
	}
	return append([]string{v.Address}, hosts...)
}

func StoredHosts(ctx context.Context, st *store.Store, hosts []string, everywhere bool) []string {
	var v setting
	if _, err := store.LoadJSON(ctx, st.Q, SettingKey, &v); err != nil {
		return hosts
	}
	if everywhere && v.Address != "" && v.fits(Interfaces()) && !slices.Contains(hosts, v.Address) {
		return append([]string{v.Address}, hosts...)
	}
	return v.prepend(hosts)
}

func (s *Service) save(ctx context.Context, v setting) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := store.SaveJSON(ctx, s.d.Store.Q, SettingKey, v); err != nil {
		return err
	}
	s.cur.Store(&v)
	return nil
}

func (s *Service) View(ctx context.Context) ExternalAddress {
	v, addrs := s.cur.Load(), s.d.Addrs()
	fits := v.fits(addrs)
	out := ExternalAddress{InterfaceAddress: Primary(addrs), BehindNAT: behindNAT(addrs), Dismissed: v.Dismissed && fits}
	if v.Address != "" && fits {
		out.Address, out.InterfaceAddress = v.Address, v.Interface
		return out
	}
	if out.BehindNAT && !out.Dismissed {
		if out.Suggested = s.fromDomains(ctx); out.Suggested == "" {
			out.Suggested = v.Address
		}
	}
	return out
}

func (s *Service) fromDomains(ctx context.Context) string {
	if s.d.Domains == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	domains, err := s.d.Domains(ctx)
	if err != nil {
		return ""
	}
	for _, d := range domains {
		if d == "" {
			continue
		}
		ips, err := s.d.Lookup(ctx, d)
		if err != nil || len(ips) != 1 {
			continue
		}
		if ip := ips[0].Unmap(); ip.Is4() && hostres.PublicAddr(ip) {
			return ip.String()
		}
	}
	return ""
}

func (s *Service) Set(ctx context.Context, in ExternalAddressInput) (ExternalAddress, error) {
	next := setting{Interface: Primary(s.d.Addrs())}
	if raw := strings.TrimSpace(in.Address); raw != "" {
		ip, err := netip.ParseAddr(raw)
		if err != nil || !ip.Is4() {
			return ExternalAddress{}, fielderr.New(nil, "address", "enter an IPv4 address, for example 198.51.100.7")
		}
		if !hostres.PublicAddr(ip) {
			return ExternalAddress{}, fielderr.New(nil, "address", "this is not a public address: enter the one the server is reached at from the internet")
		}
		next.Address = ip.String()
	} else {
		next.Dismissed = in.Dismissed
	}
	if err := s.save(ctx, next); err != nil {
		return ExternalAddress{}, err
	}
	if s.d.OnChange != nil {
		s.d.OnChange()
	}
	return s.View(ctx), nil
}
