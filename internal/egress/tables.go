package egress

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/resolver"
)

const (
	ipGrace      = 5 * time.Minute
	answerWindow = time.Hour
	answerMax    = 24 * time.Hour
)

type ipEntry struct {
	workload string
	gone     time.Time
}

type answer struct {
	name  string
	until time.Time
}

type tables struct {
	mu     sync.RWMutex
	ips    map[netip.Addr]ipEntry
	byIP   map[string]answer
	byPair map[[2]string]answer
	loaded bool
	bridge []string
}

func newTables() *tables {
	return &tables{ips: map[netip.Addr]ipEntry{}, byIP: map[string]answer{}, byPair: map[[2]string]answer{}}
}

func containerWorkload(c containers.ContainerSummary) string {
	if c.Stack != "" && c.Service != "" {
		return prefixStack + c.Stack + "/" + c.Service
	}
	return prefixContainer + c.Name
}

func rootful(c containers.ContainerSummary) bool { return c.Runtime == runtimeDocker }

func (t *tables) setContainers(list []containers.ContainerSummary, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.loaded = true
	live := map[netip.Addr]bool{}
	for _, c := range list {
		if !rootful(c) || c.HostNetwork || c.State != "running" {
			continue
		}
		w := containerWorkload(c)
		for _, n := range c.Networks {
			for _, addr := range []string{n.IP, n.IPv6} {
				if ip, err := netip.ParseAddr(addr); err == nil {
					t.ips[ip] = ipEntry{workload: w}
					live[ip] = true
				}
			}
		}
	}
	for ip, e := range t.ips {
		switch {
		case live[ip]:
		case e.gone.IsZero():
			e.gone = now
			t.ips[ip] = e
		case now.Sub(e.gone) > ipGrace:
			delete(t.ips, ip)
		}
	}
}

func (t *tables) setBridges(names []string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if slices.Equal(t.bridge, names) {
		return false
	}
	t.bridge = names
	return true
}

func (t *tables) bridgeList() []string {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.bridge
}

func (t *tables) ready() bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.loaded
}

func (t *tables) clients() map[string]string {
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make(map[string]string, len(t.ips))
	for ip, e := range t.ips {
		if e.gone.IsZero() {
			out[ip.String()] = e.workload
		}
	}
	return out
}

func (t *tables) containerIPs(workload string) []netip.Addr {
	t.mu.RLock()
	defer t.mu.RUnlock()
	var out []netip.Addr
	for ip, e := range t.ips {
		if e.gone.IsZero() && e.workload == workload {
			out = append(out, ip)
		}
	}
	slices.SortFunc(out, netip.Addr.Compare)
	return out
}

func (t *tables) attribute(workload, source string) string {
	if workload != WorkloadUnknown || source == "" {
		return workload
	}
	ip, err := netip.ParseAddr(source)
	if err != nil {
		return workload
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	if e, ok := t.ips[ip]; ok {
		return e.workload
	}
	return workload
}

func (t *tables) addAnswers(list []resolver.Answer, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, a := range list {
		life := min(max(time.Duration(a.TTL)*time.Second, answerWindow), answerMax)
		v := answer{name: a.Name, until: a.At.Add(life)}
		t.byPair[[2]string{a.Workload, a.IP}] = v
		t.byIP[a.IP] = v
	}
	expired := func(_ string, v answer) bool { return now.After(v.until) }
	maps.DeleteFunc(t.byIP, expired)
	maps.DeleteFunc(t.byPair, func(k [2]string, v answer) bool { return expired(k[0], v) })
}

func (t *tables) forgetAnswers() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.byIP, t.byPair = map[string]answer{}, map[[2]string]answer{}
}

func dnsWorkload(w string) string {
	if rest, ok := strings.CutPrefix(w, prefixRootless); ok {
		if user, _, ok := strings.Cut(rest, "/"); ok {
			return prefixRootless + user
		}
	}
	return w
}

func (t *tables) name(workload, ip string) (string, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if a, ok := t.byPair[[2]string{workload, ip}]; ok {
		return a.name, false
	}
	if d := dnsWorkload(workload); d != workload {
		if a, ok := t.byPair[[2]string{d, ip}]; ok {
			return a.name, false
		}
	}
	if a, ok := t.byIP[ip]; ok {
		return a.name, true
	}
	return "", false
}

func (s *Service) loadContainers(ctx context.Context) error {
	inv, err := s.d.Containers(ctx)
	if err != nil {
		return err
	}
	if slices.Contains(inv.Failed, runtimeDocker) {
		return errors.New("no complete container list from docker, keeping the last one")
	}
	s.tables.setContainers(inv.Items, s.now())
	return nil
}

func (s *Service) loadBridges(ctx context.Context) {
	if s.d.Bridges == nil {
		return
	}
	names, err := s.d.Bridges(ctx)
	if err != nil {
		slog.Warn("docker bridges", "err", err)
		return
	}
	if s.tables.setBridges(names) {
		if err := s.refreshFirewall(ctx); err != nil {
			slog.Error("firewall", "err", err)
		}
	}
}

func (s *Service) enforcing(ctx context.Context) bool {
	list, err := s.enforced(ctx)
	return err == nil && len(list) > 0
}

func (s *Service) refreshTables(ctx context.Context, st stored) {
	if err := s.loadContainers(ctx); err != nil {
		slog.Warn("egress workloads", "err", err)
		return
	}
	s.loadBridges(ctx)
	users, uerr := s.d.Users(ctx)
	if uerr != nil {
		slog.Warn("rootless users", "err", uerr)
	}
	if st.Conn.Enabled {
		if err := s.applyNft(ctx); err != nil {
			slog.Error("egress nft", "err", err)
		}
	}
	if st.DNS.Enabled {
		if uerr == nil {
			if err := s.assignUsers(ctx, users); err != nil {
				slog.Error("rootless resolver addresses", "err", err)
			}
		}
		if err := s.pushConfig(ctx); err != nil {
			slog.Error("dns resolver config", "err", err)
		}
	}
}

func (s *Service) resolverConfig(ctx context.Context, st stored) (*resolver.Config, error) {
	p, err := parseSubnet(st.DNS.Subnet)
	if err != nil {
		return nil, err
	}
	shared := nthAddr(p, 1).String()
	c := &resolver.Config{
		Subnet: p.String(), Listen: []string{shared}, Addresses: map[string]string{}, Clients: s.tables.clients(),
		Passthrough: st.DNS.Passthrough, Upstreams: st.DNSConfig.Upstreams, Fallback: st.DNSConfig.Fallback, Routes: dnsRoutes(st.DNSConfig.Routes), Bootstrap: st.DNSConfig.Bootstrap,
		Cache:  resolver.CacheConfig{Enabled: st.DNSConfig.Cache, Size: min(st.DNSConfig.CacheSize, maxCacheSize), Stale: st.DNSConfig.StaleHours * 3600},
		LogRaw: st.DNSConfig.LogRaw, Rules: []resolver.Rule{}, Enforce: map[string]resolver.EnforcedWorkload{}, Bridges: s.tables.bridgeList(),
	}
	for _, user := range slices.Sorted(maps.Keys(st.DNS.Users)) {
		c.Listen = append(c.Listen, st.DNS.Users[user])
		c.Addresses[st.DNS.Users[user]] = prefixRootless + user
	}
	if st.DNS.Passthrough {
		return c, nil
	}
	rules, err := s.rules(ctx)
	if err != nil {
		return nil, err
	}
	for _, r := range rules {
		if r.Enabled {
			c.Rules = append(c.Rules, resolver.Rule{ID: r.ID, Workload: r.Workload, Name: r.Name, Action: r.Action, Answers: r.Answers})
		}
	}
	policies, err := s.policies(ctx)
	if err != nil {
		return nil, err
	}
	for _, pol := range policies {
		if pol.Mode == ModeEnforce {
			set := setName(pol.Workload)
			c.Enforce[pol.Workload] = resolver.EnforcedWorkload{Set: set + "4", Set6: set + "6", Domain: pol.Domains}
		}
	}
	return c, nil
}

func (s *Service) pushConfig(ctx context.Context) error {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	return s.pushLocked(ctx)
}

func (s *Service) pushLocked(ctx context.Context) error {
	st, err := s.load(ctx)
	if err != nil {
		return err
	}
	if !st.DNS.Enabled && !st.DNS.Passthrough {
		return nil
	}
	c, err := s.resolverConfig(ctx, st)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if slices.Equal(s.lastCfg, raw) {
		return nil
	}
	if err := resolver.SaveConfig(s.configPath(), c); err != nil {
		return err
	}
	if err := s.ctl.Reload(ctx); err != nil {
		s.lastCfg = nil
		return err
	}
	s.lastCfg = raw
	return nil
}
