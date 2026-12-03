package egress

import (
	"context"
	"encoding/hex"
	"errors"
	"math/bits"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/resolver"
)

func item(code string, args ...string) OutboundPlanItem {
	if args == nil {
		args = []string{}
	}
	return OutboundPlanItem{Code: code, Args: args}
}

func (s *Service) prereq(ctx context.Context) OutboundPrereq {
	var out OutboundPrereq
	if s.agent() == AgentOff {
		out.Connections = "agent"
	}
	if _, _, err := s.d.DockerDNS(ctx); err != nil {
		out.DNS = "docker"
	}
	return out
}

func (s *Service) routeOverlap(p netip.Prefix) string {
	raw, err := s.d.Host.ReadFile("/proc/net/route")
	if err != nil {
		return ""
	}
	for line := range strings.Lines(string(raw)) {
		f := strings.Fields(line)
		if len(f) < 8 || f[0] == "Iface" || f[1] == "00000000" {
			continue
		}
		dst, err1 := hex.DecodeString(f[1])
		mask, err2 := hex.DecodeString(f[7])
		if err1 != nil || err2 != nil || len(dst) != 4 || len(mask) != 4 {
			continue
		}
		a := netip.AddrFrom4([4]byte{dst[3], dst[2], dst[1], dst[0]})
		size := 0
		for _, m := range mask {
			size += bits.OnesCount8(m)
		}
		if size > 0 && netip.PrefixFrom(a, size).Masked().Overlaps(p) {
			return f[0]
		}
	}
	return ""
}

func (s *Service) PlanDNS(ctx context.Context, in OutboundDNSApply) (*OutboundPlan, error) {
	st, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	pr := s.prereq(ctx)
	plan := &OutboundPlan{Feature: "dns", Enable: in.Enable, Changes: []OutboundPlanItem{}, Conflicts: []OutboundPlanItem{}, Blockers: []OutboundPlanItem{}, Restart: []string{}, Daemons: []string{}, HostDNS: "other"}
	if s.resolved(ctx) {
		plan.HostDNS = "resolved"
	}
	dockerDNS, live, derr := s.d.DockerDNS(ctx)
	plan.LiveRestore = live
	users, err := s.d.Users(ctx)
	if err != nil {
		return nil, err
	}
	if derr == nil && !live {
		plan.Daemons = append(plan.Daemons, runtimeDocker)
	}
	if derr == nil && live {
		plan.Changes = append(plan.Changes, item("dns_docker_restart"))
	}
	for _, u := range users {
		plan.Daemons = append(plan.Daemons, rootlessPrefix+u.Name)
	}
	if in.Enable && s.foreignFirewall(ctx) {
		plan.Conflicts = append(plan.Conflicts, item("dns_firewall"))
	}
	if !in.Enable {
		if st.DNS.Enabled {
			blocked, err := s.enforced(ctx)
			if err != nil {
				return nil, err
			}
			if len(blocked) > 0 {
				plan.Blockers = append(plan.Blockers, item("dns_enforce", strings.Join(blocked, ", ")))
			}
		}
		plan.Changes = append(plan.Changes, item("dns_restore_docker", strings.Join(st.DNS.PrevDocker, ", ")))
		if st.DNS.Host {
			plan.Changes = append(plan.Changes, item("dns_restore_host"))
		}
		pending, err := s.usersOfResolver(ctx, st)
		if pending == nil && err != nil {
			return nil, err
		}
		for _, c := range pending {
			plan.Restart = append(plan.Restart, c.Name)
		}
		if len(pending) > 0 {
			plan.Changes = append(plan.Changes, item("dns_passthrough", strconv.Itoa(len(pending))))
		} else {
			plan.Changes = append(plan.Changes, item("dns_remove_unit", Unit))
		}
		return plan, nil
	}
	if st.DNS.Enabled {
		plan.Blockers = append(plan.Blockers, item("dns_already_on"))
		return plan, nil
	}
	if pr.DNS != "" {
		plan.Blockers = append(plan.Blockers, item("dns_no_docker"))
		return plan, nil
	}
	p, err := parseSubnet(orDefault(in.Subnet, DefaultSubnet))
	if err != nil {
		return nil, err
	}
	addr := nthAddr(p, 1).String()
	plan.Subnet, plan.Address = p.String(), addr
	if st.DNS.Passthrough && st.DNS.Subnet != p.String() {
		plan.Blockers = append(plan.Blockers, item("dns_passthrough_subnet", st.DNS.Subnet))
	}
	if !st.DNS.Passthrough || st.DNS.Subnet != p.String() {
		if name := resolver.OverlappingInterface(p); name != "" {
			plan.Blockers = append(plan.Blockers, item("dns_subnet_interface", p.String(), name))
		}
		if name := s.routeOverlap(p); name != "" {
			plan.Blockers = append(plan.Blockers, item("dns_subnet_route", p.String(), name))
		}
	}
	plan.Upstreams = in.Upstreams
	if len(plan.Upstreams) == 0 {
		plan.Upstreams = st.DNSConfig.Upstreams
	}
	if len(plan.Upstreams) == 0 {
		plan.Upstreams = s.hostUpstreams(p)
	}
	if len(plan.Upstreams) == 0 {
		plan.Blockers = append(plan.Blockers, item("dns_no_upstream"))
	}
	for _, u := range plan.Upstreams {
		if !validUpstream(u) {
			plan.Blockers = append(plan.Blockers, item("dns_bad_upstream", u))
		} else if loopsBack(u, p, in.Host) {
			plan.Blockers = append(plan.Blockers, item("dns_upstream_loop", u))
		}
	}
	plan.Changes = append(plan.Changes, item("dns_unit", Unit, addr), item("dns_route", p.String()), item("dns_docker", addr))
	addresses, aerr := allocUsers(p, st.DNS.Users, users)
	if aerr != nil {
		plan.Blockers = append(plan.Blockers, item("dns_subnet_full", p.String()))
	}
	for _, u := range users {
		if addr := addresses[u.Name]; addr != "" {
			plan.Changes = append(plan.Changes, item("dns_user", u.Name, addr))
		}
	}
	if in.Host {
		plan.Changes = append(plan.Changes, item("dns_host", addr))
	}
	if len(dockerDNS) > 0 {
		plan.Conflicts = append(plan.Conflicts, item("dns_docker_set", strings.Join(dockerDNS, ", ")))
	}
	if in.Host && plan.HostDNS != "resolved" {
		plan.Blockers = append(plan.Blockers, item("dns_host_no_resolved"))
	}
	if suffix := s.tailnet(ctx); suffix != "" {
		if !slices.ContainsFunc(st.DNSConfig.Routes, func(r OutboundDNSRoute) bool { return r.Domain == suffix }) {
			plan.Changes = append(plan.Changes, item("dns_tailnet", suffix, MagicDNS))
		}
	} else if _, err := os.Stat("/sys/class/net/tailscale0"); err == nil {
		plan.Conflicts = append(plan.Conflicts, item("dns_tailscale"))
	}
	if raw, err := s.d.Host.ReadFile("/etc/resolv.conf"); err == nil && strings.Contains(string(raw), "cloud-init") && !slices.Contains(resolver.Nameservers(raw), netip.MustParseAddr("127.0.0.53")) {
		plan.Conflicts = append(plan.Conflicts, item("dns_cloud_init"))
	}
	inv, err := s.d.Containers(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range inv.Items {
		if c.State != "running" || c.HostNetwork {
			continue
		}
		plan.Restart = append(plan.Restart, c.Name)
	}
	return plan, nil
}

func (s *Service) enforced(ctx context.Context) ([]string, error) {
	list, err := s.policies(ctx)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, p := range list {
		if p.Mode == ModeEnforce {
			out = append(out, p.Workload)
		}
	}
	return out, nil
}

func (s *Service) usersOfResolver(ctx context.Context, st stored) ([]OutboundContainer, error) {
	if !st.DNS.Enabled {
		return s.pending(ctx, st)
	}
	next := st
	next.DNS.Enabled = false
	return s.pending(ctx, next)
}

type OutboundConnApply struct {
	Enable bool `json:"enable"`
}

func (s *Service) PlanConn(ctx context.Context, in OutboundConnApply) (*OutboundPlan, error) {
	st, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	plan := &OutboundPlan{Feature: "connections", Enable: in.Enable, Changes: []OutboundPlanItem{}, Conflicts: []OutboundPlanItem{}, Blockers: []OutboundPlanItem{}, Restart: []string{}, Daemons: []string{}, HostDNS: "other"}
	if !in.Enable {
		blocked, err := s.enforced(ctx)
		if err != nil {
			return nil, err
		}
		if len(blocked) > 0 {
			plan.Blockers = append(plan.Blockers, item("conn_enforce", strings.Join(blocked, ", ")))
		}
		plan.Changes = append(plan.Changes, item("conn_stop"))
		return plan, nil
	}
	if st.Conn.Enabled {
		plan.Blockers = append(plan.Blockers, item("conn_already_on"))
		return plan, nil
	}
	if s.agent() == AgentOff {
		plan.Blockers = append(plan.Blockers, item("conn_agent"))
		return plan, nil
	}
	plan.Changes = append(plan.Changes, item("conn_events"), item("conn_nft"))
	return plan, nil
}

func (s *Service) SubmitConn(ctx context.Context, in OutboundConnApply, actor string) (string, error) {
	plan, err := s.PlanConn(ctx, in)
	if err != nil {
		return "", err
	}
	if len(plan.Blockers) > 0 {
		return "", invalid("enable", "%s", plan.Blockers[0].Code)
	}
	j, err := s.d.Runner.Submit(ctx, jobs.Spec{Kind: JobConn, Target: "connections", LockKey: "egress", Actor: actor, Params: in})
	if err != nil {
		return "", err
	}
	return j.ID, nil
}

func (s *Service) runConnJob(ctx context.Context, run *jobs.Run) (any, error) {
	var in OutboundConnApply
	if err := run.Params(&in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.poke()
	defer s.changed()
	st, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	if !in.Enable {
		if err := s.refuseEnforced(ctx, "conn_enforce"); err != nil {
			return nil, err
		}
	}
	if in.Enable {
		if st.Conn.Enabled {
			run.Log("Connection tracking is already on")
			return nil, nil
		}
		run.Log("Adding the nftables table for allowlists")
		if err := s.startConn(ctx); err != nil {
			return nil, errors.Join(err, s.stopConn(context.WithoutCancel(ctx)))
		}
		st.Conn.Enabled = true
		if err := s.save(ctx, st); err != nil {
			return nil, errors.Join(err, s.stopConn(context.WithoutCancel(ctx)))
		}
		run.Log("Connection tracking is on: the runtime agent reports outbound TCP connections")
		return nil, nil
	}
	run.Log("Removing the nftables table")
	err = s.stopConn(ctx)
	st.Conn.Enabled = false
	if serr := s.save(ctx, st); serr != nil {
		return nil, serr
	}
	return nil, err
}

func (s *Service) foreignFirewall(ctx context.Context) bool {
	if s.d.Host.UnitActive(ctx, "firewalld.service") {
		return true
	}
	data, err := s.d.Host.ReadFile("/etc/ufw/ufw.conf")
	return err == nil && strings.Contains(string(data), "ENABLED=yes")
}
