package egress

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/resolver"
)

type Conn struct {
	At       time.Time
	Workload string
	Binary   string
	IP       netip.Addr
	Port     uint16
}

type connStats struct {
	mu     sync.Mutex
	events int64
	last   time.Time
}

func (c *connStats) add(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events++
	if at.After(c.last) {
		c.last = at
	}
}

func outbound(dst netip.Addr, local []netip.Addr, bridges []netip.Prefix, skip netip.Prefix) bool {
	if !dst.IsValid() || dst.IsLoopback() || dst.IsMulticast() || dst.IsLinkLocalUnicast() || dst.IsUnspecified() {
		return false
	}
	if skip.IsValid() && skip.Contains(dst) {
		return false
	}
	if slices.Contains(local, dst) {
		return false
	}
	return !slices.ContainsFunc(bridges, func(p netip.Prefix) bool { return p.Contains(dst) })
}

var rootlessNet = []string{"slirp4netns", "pasta", "pasta.avx2", "rootlesskit", "vpnkit"}

func (s *Service) Observe(c Conn) {
	ign := s.ignored(context.Background())
	if !ign.conn || c.Workload == "" {
		return
	}
	if c.Workload == WorkloadHost && slices.Contains(rootlessNet, path.Base(c.Binary)) {
		return
	}
	dst := c.IP.Unmap()
	local, bridges := s.hostNet(s.tables.bridgeList()...)
	if !outbound(dst, local, bridges, ign.subnet) {
		return
	}
	if c.Workload == WorkloadHost && c.Port == 53 && ign.upstream[dst] {
		return
	}
	s.stats.add(c.At)
	s.buf.addFlow(destKey{workload: c.Workload, binary: c.Binary, ip: dst, port: c.Port, proto: "tcp"})
}

func (s *Service) agent() string {
	if s.d.Agent == nil {
		return AgentOff
	}
	return s.d.Agent()
}

func (s *Service) connStatus(st stored) OutboundConnStatus {
	out := OutboundConnStatus{Enabled: st.Conn.Enabled, Settings: st.ConnCfg, Agent: s.agent()}
	if !st.Conn.Enabled {
		return out
	}
	s.stats.mu.Lock()
	defer s.stats.mu.Unlock()
	out.Events = s.stats.events
	if !s.stats.last.IsZero() {
		at := s.stats.last
		out.LastEvent = &at
	}
	return out
}

type ignoredDests struct {
	version  uint64
	ok       bool
	conn     bool
	subnet   netip.Prefix
	upstream map[netip.Addr]bool
}

func (s *Service) ignored(ctx context.Context) ignoredDests {
	v := s.version.Load()
	s.skipMu.Lock()
	cached := s.skip
	s.skipMu.Unlock()
	if cached.ok && cached.version == v {
		return cached
	}
	st, err := s.load(ctx)
	if err != nil {
		return ignoredDests{}
	}
	var skip netip.Prefix
	if st.DNS.Subnet != "" {
		skip, _ = parseSubnet(st.DNS.Subnet)
	}
	ups := map[netip.Addr]bool{}
	if st.DNS.Enabled {
		for _, list := range [][]string{st.DNSConfig.Upstreams, st.DNSConfig.Fallback, st.DNSConfig.Bootstrap} {
			for _, u := range list {
				if a, err := netip.ParseAddr(u); err == nil {
					ups[a] = true
				}
			}
		}
	}
	out := ignoredDests{version: v, ok: true, conn: st.Conn.Enabled, subnet: skip, upstream: ups}
	s.skipMu.Lock()
	s.skip = out
	s.skipMu.Unlock()
	return out
}

func nftScript(sets, rules string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "add table inet %s\n", resolver.NftTable)
	fmt.Fprintf(&b, "add chain inet %s forward { type filter hook forward priority filter; policy accept; }\n", resolver.NftTable)
	fmt.Fprintf(&b, "flush chain inet %s forward\n", resolver.NftTable)
	b.WriteString(sets)
	b.WriteString(rules)
	return b.String()
}

func (s *Service) nftPath() string { return s.d.Data + "/dns/egress.nft" }

func (s *Service) leftoverSets(ctx context.Context, keep []string) string {
	data, err := s.d.Host.NftOutput(ctx, "-j", "-t", "list", "sets", "inet", resolver.NftTable)
	if err != nil {
		return ""
	}
	var doc struct {
		Nftables []struct {
			Set *struct {
				Name  string `json:"name"`
				Table string `json:"table"`
			} `json:"set"`
		} `json:"nftables"`
	}
	if json.Unmarshal(data, &doc) != nil {
		return ""
	}
	var b strings.Builder
	for _, item := range doc.Nftables {
		if item.Set == nil || item.Set.Table != resolver.NftTable || slices.Contains(keep, item.Set.Name) {
			continue
		}
		if strings.HasPrefix(item.Set.Name, "allow_") || strings.HasPrefix(item.Set.Name, "deny_") {
			fmt.Fprintf(&b, "delete set inet %s %s\n", resolver.NftTable, item.Set.Name)
		}
	}
	return b.String()
}

func (s *Service) applyNft(ctx context.Context) error {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	return s.applyLocked(ctx)
}

func (s *Service) applyLocked(ctx context.Context) error {
	if !s.tables.ready() {
		return nil
	}
	pol, err := s.policyRules(ctx)
	if err != nil {
		return err
	}
	script := nftScript(pol.sets, pol.rules)
	if err := s.d.Host.Nft(ctx, script+s.leftoverSets(ctx, pol.names)); err != nil {
		return err
	}
	if pol.sets == "" {
		return ignoreMissing(s.d.Host.RemoveFile(s.nftPath()))
	}
	return s.d.Host.WriteFile(s.nftPath(), []byte(script), 0o600)
}

func (s *Service) addSets(ctx context.Context) error {
	pol, err := s.policyRules(ctx)
	if err != nil || pol.sets == "" {
		return err
	}
	return s.d.Host.Nft(ctx, fmt.Sprintf("add table inet %s\n%s", resolver.NftTable, pol.sets))
}

func (s *Service) restoreSets(ctx context.Context) {
	if err := s.ctl.RestoreSets(ctx); err != nil {
		slog.Debug("restore egress sets", "err", err)
	}
}

func (s *Service) checkTable(ctx context.Context) {
	if _, err := s.d.Host.NftOutput(ctx, "list", "chain", "inet", resolver.NftTable, "forward"); err == nil {
		return
	}
	slog.Warn("egress nft table is gone, restoring it")
	if err := s.applyNft(ctx); err != nil {
		slog.Error("egress nft", "err", err)
		return
	}
	s.restoreSets(ctx)
}

func (s *Service) startConn(ctx context.Context) error {
	if err := s.loadContainers(ctx); err != nil {
		slog.Warn("egress workloads", "err", err)
	}
	if err := s.applyNft(ctx); err != nil {
		return err
	}
	s.restoreSets(ctx)
	return nil
}

func (s *Service) stopConn(ctx context.Context) error {
	return errors.Join(
		ignoreMissing(s.d.Host.RemoveFile(s.nftPath())),
		s.d.Host.Nft(ctx, fmt.Sprintf("add table inet %[1]s\ndelete table inet %[1]s\n", resolver.NftTable)),
	)
}

func (s *Service) dropConntrack(ctx context.Context) error {
	if _, err := s.d.Host.ReadFile(SysctlFile); err != nil {
		return ignoreMissing(err)
	}
	st, err := s.load(ctx)
	if err != nil {
		return err
	}
	t := resolver.NftTable
	err = errors.Join(
		ignoreMissing(s.d.Host.WriteFile(AcctPath, []byte(strconv.Itoa(st.Conn.PrevAcct)+"\n"), 0o644)),
		s.d.Host.Nft(ctx, fmt.Sprintf("add table inet %[1]s\nadd chain inet %[1]s output { type filter hook output priority mangle; policy accept; }\ndelete chain inet %[1]s output\n", t)),
	)
	if err != nil {
		return err
	}
	if err := ignoreMissing(s.d.Host.RemoveFile(SysctlFile)); err != nil {
		return err
	}
	st.Conn.PrevAcct = 0
	return s.save(ctx, st)
}

func ignoreMissing(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
