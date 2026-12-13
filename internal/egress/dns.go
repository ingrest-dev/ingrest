package egress

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/netip"
	"os"
	"slices"
	"strings"
	"text/template"
	"time"

	"github.com/miekg/dns"

	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/egress/dnsbin"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/resolver"
)

var unitTmpl = template.Must(template.New("unit").Parse(`[Unit]
Description=DNS resolver for Ingrest
After=local-fs.target
Before=docker.service
StartLimitIntervalSec=0

[Service]
Type=simple
ExecStartPre=-/usr/sbin/nft -f {{.Nft}}
ExecStart={{.Exec}} --config {{.Config}} --control {{.Control}}
Restart=always
RestartSec=1
RuntimeDirectory=ingrest-dns
RuntimeDirectoryMode=0750
UMask=0077
Environment=GOMEMLIMIT=64MiB
NoNewPrivileges=yes
CapabilityBoundingSet=CAP_NET_BIND_SERVICE CAP_NET_ADMIN
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
LockPersonality=yes
RestrictRealtime=yes
RestrictSUIDSGID=yes
MemoryMax=256M

[Install]
WantedBy=multi-user.target
`))

func (s *Service) helperDir() string { return s.d.Data + "/dns/bin" }

func (s *Service) resolverExec() (path, exec string, err error) {
	if s.d.Helper != nil {
		p, err := s.d.Helper(s.helperDir())
		if err != nil {
			slog.Warn("dns resolver binary, falling back to the panel binary", "err", err)
		}
		if p != "" {
			return p, p, nil
		}
	}
	bin, err := s.d.Binary()
	return bin, bin + " dns-proxy", err
}

func (s *Service) unit() ([]byte, string, error) {
	path, exec, err := s.resolverExec()
	if err != nil {
		return nil, "", err
	}
	var b bytes.Buffer
	err = unitTmpl.Execute(&b, map[string]string{"Exec": exec, "Config": s.configPath(), "Control": Control, "Nft": s.nftPath()})
	return b.Bytes(), path, err
}

func (s *Service) ensureUnit(ctx context.Context, st stored) error {
	c, err := s.resolverConfig(ctx, st)
	if err != nil {
		return err
	}
	if err := resolver.SaveConfig(s.configPath(), c); err != nil {
		return err
	}
	unit, exe, err := s.unit()
	if err != nil {
		return err
	}
	old, err := s.d.Host.ReadFile(UnitPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if bytes.Equal(old, unit) && s.d.Host.UnitActive(ctx, Unit) {
		if res, err := s.ctl.Status(ctx); err == nil && res.Build != resolver.FileBuild(exe) {
			return s.d.Host.Systemctl(ctx, "restart", Unit)
		}
		return s.ctl.Reload(ctx)
	}
	if err := s.d.Host.WriteFile(UnitPath, unit, 0o644); err != nil {
		return err
	}
	if err := s.d.Host.Systemctl(ctx, "daemon-reload"); err != nil {
		return err
	}
	if err := s.d.Host.Systemctl(ctx, "enable", Unit); err != nil {
		return err
	}
	return s.d.Host.Systemctl(ctx, "restart", Unit)
}

func (s *Service) removeUnit(ctx context.Context, subnet string) error {
	_, rerr := s.d.Host.ReadFile(UnitPath)
	if !errors.Is(rerr, os.ErrNotExist) {
		if err := s.d.Host.Systemctl(ctx, "disable", "--now", Unit); err != nil {
			return err
		}
	}
	err := errors.Join(
		ignoreMissing(s.d.Host.RemoveFile(UnitPath)),
		s.d.Host.Systemctl(ctx, "daemon-reload"),
		ignoreMissing(s.d.Host.RemoveFile(s.configPath())),
		ignoreMissing(s.d.Host.RemoveFile(s.helperDir()+"/"+dnsbin.Name)),
	)
	if err != nil {
		return err
	}
	if subnet != "" {
		if err := s.d.Host.Run(ctx, "ip", "route", "del", "local", subnet, "dev", "lo"); err != nil && !strings.Contains(err.Error(), "No such process") {
			return fmt.Errorf("remove the local route of %s: %w", subnet, err)
		}
	}
	return nil
}

func probeResolver(ctx context.Context, addr string) error {
	c := &dns.Client{Timeout: 2 * time.Second}
	m := new(dns.Msg)
	m.SetQuestion(".", dns.TypeNS)
	_, _, err := c.ExchangeContext(ctx, m, addr+":53")
	return err
}

func (s *Service) waitResolver(ctx context.Context, addr string) error {
	var last error
	for range 40 {
		if _, err := s.ctl.Status(ctx); err == nil {
			if err := s.probe(ctx, addr); err == nil {
				return nil
			} else {
				last = err
			}
		} else {
			last = err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	return fmt.Errorf("the resolver did not start: %w", last)
}

type OutboundDNSApply struct {
	Enable    bool     `json:"enable"`
	Subnet    string   `json:"subnet,omitempty" doc:"Default 10.253.0.0/24"`
	Upstreams []string `json:"upstreams,omitempty" maxItems:"8" doc:"Default: the servers this host uses now"`
	Fallback  []string `json:"fallback,omitempty"`
	Restart   bool     `json:"restart,omitempty" doc:"Restart Docker so containers pick the change up"`
	Host      bool     `json:"host,omitempty" doc:"Point systemd-resolved of this host at the resolver"`
}

func (s *Service) SubmitDNS(ctx context.Context, in OutboundDNSApply, actor string) (string, error) {
	plan, err := s.PlanDNS(ctx, in)
	if err != nil {
		return "", err
	}
	if len(plan.Blockers) > 0 {
		return "", invalid("enable", "%s", plan.Blockers[0].Code)
	}
	j, err := s.d.Runner.Submit(ctx, jobs.Spec{Kind: JobDNS, Target: "dns", LockKey: "egress", Actor: actor, Params: in})
	if err != nil {
		return "", err
	}
	return j.ID, nil
}

func (s *Service) runDNSJob(ctx context.Context, run *jobs.Run) (any, error) {
	var in OutboundDNSApply
	if err := run.Params(&in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.poke()
	defer s.changed()
	if in.Enable {
		return nil, s.enableDNS(ctx, in, run.Log)
	}
	st, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	if st.DNS.Enabled {
		if err := s.refuseEnforced(ctx, "dns_enforce"); err != nil {
			return nil, err
		}
	}
	return nil, s.disableDNS(ctx, in, run.Log)
}

func (s *Service) refuseEnforced(ctx context.Context, code string) error {
	blocked, err := s.enforced(ctx)
	if err != nil {
		return err
	}
	if len(blocked) > 0 {
		return invalid("enable", "%s", code)
	}
	return nil
}

func (s *Service) enableDNS(ctx context.Context, in OutboundDNSApply, log func(string)) (err error) {
	st, err := s.loadSettled(ctx, log)
	if err != nil {
		return err
	}
	if st.DNS.Enabled {
		log("DNS is already on")
		return nil
	}
	orig := st
	p, err := parseSubnet(orDefault(in.Subnet, DefaultSubnet))
	if err != nil {
		return err
	}
	shared := nthAddr(p, 1).String()
	if len(in.Upstreams) > 0 {
		st.DNSConfig.Upstreams = in.Upstreams
	} else if len(st.DNSConfig.Upstreams) == 0 {
		st.DNSConfig.Upstreams = s.hostUpstreams(p)
	}
	if len(in.Fallback) > 0 {
		st.DNSConfig.Fallback = in.Fallback
	}
	st.DNSConfig.Routes = tailnetRoute(st.DNSConfig.Routes, s.tailnet(ctx))
	if err := st.DNSConfig.normalize(); err != nil {
		return err
	}
	if err := st.DNSConfig.checkLoops(p, in.Host); err != nil {
		return err
	}
	current, live, err := s.d.DockerDNS(ctx)
	if err != nil {
		return err
	}
	users, err := s.d.Users(ctx)
	if err != nil {
		return err
	}
	addresses, err := allocUsers(p, st.DNS.Users, users)
	if err != nil {
		return err
	}
	restartRoot := in.Restart || live
	rec := &enabling{Subnet: p.String(), Restart: in.Restart, RestartRoot: restartRoot, PrevDocker: withoutSubnet(current, p), PrevUsers: map[string][]string{}}
	if st.DNS.Passthrough {
		rec.PrevDocker = st.DNS.PrevDocker
		maps.Copy(rec.PrevUsers, st.DNS.PrevUsers)
	}
	for _, u := range users {
		old, err := s.d.UserDNS(ctx, u.Name)
		if err != nil {
			return err
		}
		if _, ok := rec.PrevUsers[u.Name]; !ok {
			rec.PrevUsers[u.Name] = withoutSubnet(old, p)
		}
	}
	orig.DNS.Enabling = rec
	if err := s.save(ctx, orig); err != nil {
		return err
	}
	st.DNS.PrevDocker, st.DNS.PrevUsers, st.DNS.Users = rec.PrevDocker, rec.PrevUsers, addresses
	st.DNS.Enabled, st.DNS.Passthrough, st.DNS.Subnet, st.DNS.Host = true, false, p.String(), in.Host
	defer func() {
		if err == nil {
			return
		}
		log("Rolling back: " + err.Error())
		s.enabling.Store("")
		if rerr := s.undoEnabling(context.WithoutCancel(ctx), orig, log); rerr != nil {
			log("Rollback is incomplete and will be retried: " + rerr.Error())
			err = errors.Join(err, rerr)
		}
	}()

	log("Starting " + Unit + " on " + shared)
	if rerr := s.loadContainers(ctx); rerr != nil {
		slog.Warn("egress workloads", "err", rerr)
	}
	if err := s.ensureUnit(ctx, st); err != nil {
		return err
	}
	if err := s.waitResolver(ctx, shared); err != nil {
		return err
	}
	s.enabling.Store(p.String())
	defer s.enabling.Store("")
	if err := s.refreshFirewall(ctx); err != nil {
		return err
	}
	log("Pointing Docker at the resolver")
	if err := s.d.SetDocker(ctx, []string{shared}, restartRoot, log); err != nil {
		return err
	}
	for _, u := range users {
		log("Pointing rootless user " + u.Name + " at " + st.DNS.Users[u.Name])
		if err := s.d.SetUserDNS(ctx, u.Name, []string{st.DNS.Users[u.Name]}, in.Restart); err != nil {
			return err
		}
	}
	if in.Host {
		log("Pointing systemd-resolved at the resolver")
		if err := s.hostDNS(ctx, shared); err != nil {
			return err
		}
	}
	s.markStale(ctx, &st, users, restartRoot, in.Restart)
	if err := s.save(ctx, st); err != nil {
		return err
	}
	log("DNS is on")
	if len(st.DNS.Stale) > 0 {
		log("Docker keeps the old servers until it restarts. Containers need a restart to pick the resolver up.")
	}
	return nil
}

func (s *Service) loadSettled(ctx context.Context, log func(string)) (stored, error) {
	st, err := s.load(ctx)
	if err != nil || st.DNS.Enabling == nil {
		return st, err
	}
	if err := s.undoEnabling(ctx, st, log); err != nil {
		return st, err
	}
	return s.load(ctx)
}

func (s *Service) undoEnabling(ctx context.Context, st stored, log func(string)) error {
	rec := st.DNS.Enabling
	p, err := parseSubnet(rec.Subnet)
	if err != nil {
		return err
	}
	var errs []error
	if on, rerr := s.hostPointsAt(nthAddr(p, 1).String()); rerr != nil {
		errs = append(errs, rerr)
	} else if on {
		log("Restoring systemd-resolved")
		errs = append(errs, s.hostDNSOff(ctx))
	}
	for _, user := range slices.Sorted(maps.Keys(rec.PrevUsers)) {
		cur, rerr := s.d.UserDNS(ctx, user)
		if rerr != nil {
			errs = append(errs, rerr)
			continue
		}
		if usesSubnet(cur, p) {
			log("Restoring DNS of rootless user " + user)
			errs = append(errs, s.d.SetUserDNS(ctx, user, rec.PrevUsers[user], rec.Restart))
		}
	}
	cur, _, rerr := s.d.DockerDNS(ctx)
	switch {
	case rerr != nil:
		errs = append(errs, rerr)
	case usesSubnet(cur, p):
		log("Restoring Docker DNS settings")
		errs = append(errs, s.d.SetDocker(ctx, rec.PrevDocker, rec.RestartRoot, log))
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	if st.DNS.Passthrough {
		err = s.ensureUnit(ctx, st)
	} else {
		err = s.removeUnit(ctx, rec.Subnet)
	}
	if err != nil {
		return err
	}
	s.cfgMu.Lock()
	s.lastCfg = nil
	s.cfgMu.Unlock()
	st.DNS.Enabling = nil
	return errors.Join(s.save(ctx, st), s.refreshFirewall(ctx))
}

func (s *Service) recoverEnabling(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.load(ctx)
	if err != nil || st.DNS.Enabling == nil {
		return err
	}
	slog.Warn("finishing an interrupted dns enable")
	defer s.poke()
	defer s.changed()
	return s.undoEnabling(ctx, st, func(msg string) { slog.Info(msg) })
}

func (s *Service) disableDNS(ctx context.Context, in OutboundDNSApply, log func(string)) error {
	st, err := s.loadSettled(ctx, log)
	if err != nil {
		return err
	}
	if !st.DNS.Enabled {
		if st.DNS.Passthrough {
			return s.finishLocked(ctx, st)
		}
		return nil
	}
	_, live, err := s.d.DockerDNS(ctx)
	if err != nil {
		return err
	}
	users, err := s.d.Users(ctx)
	if err != nil {
		return err
	}
	restartRoot := in.Restart || live
	log("Restoring Docker DNS settings")
	errs := []error{s.d.SetDocker(ctx, st.DNS.PrevDocker, restartRoot, log)}
	for _, u := range users {
		old, ok := st.DNS.PrevUsers[u.Name]
		if !ok {
			continue
		}
		log("Restoring DNS of rootless user " + u.Name)
		errs = append(errs, s.d.SetUserDNS(ctx, u.Name, old, in.Restart))
	}
	if st.DNS.Host {
		log("Restoring systemd-resolved")
		errs = append(errs, s.hostDNSOff(ctx))
	}
	if err := errors.Join(errs...); err != nil {
		log("DNS stays on, run the change again")
		return err
	}
	if err := s.namedByHost(ctx, st); err != nil {
		log("DNS stays on, run the change again")
		return err
	}
	s.clearDrift()
	st.DNS.Enabled, st.DNS.Passthrough, st.DNS.Host = false, true, false
	s.markStale(ctx, &st, users, restartRoot, in.Restart)
	if err := s.save(ctx, st); err != nil {
		return err
	}
	if err := s.pushConfig(ctx); err != nil {
		errs = append(errs, err)
	}
	pending, err := s.pending(ctx, st)
	stale := s.staleDaemons(ctx, st)
	if err == nil && len(pending) == 0 && len(stale) == 0 {
		log("No container uses the resolver, removing it")
		errs = append(errs, s.finishLocked(ctx, st))
	} else {
		log(fmt.Sprintf("%d running containers and %d Docker daemons still use the resolver. It stays in pass-through mode until they restart.", len(pending), len(stale)))
	}
	return errors.Join(errs...)
}

func (s *Service) namedByHost(ctx context.Context, st stored) error {
	p, err := parseSubnet(st.DNS.Subnet)
	if err != nil {
		return err
	}
	cur, _, err := s.d.DockerDNS(ctx)
	if err != nil {
		return err
	}
	if usesSubnet(cur, p) {
		return fmt.Errorf("docker still points at the resolver: %s", strings.Join(cur, ", "))
	}
	users, err := s.d.Users(ctx)
	if err != nil {
		return err
	}
	for _, u := range users {
		if _, ok := st.DNS.PrevUsers[u.Name]; !ok {
			continue
		}
		cur, err := s.d.UserDNS(ctx, u.Name)
		if err != nil {
			return err
		}
		if usesSubnet(cur, p) {
			return fmt.Errorf("rootless user %s still points at the resolver", u.Name)
		}
	}
	on, err := s.hostPointsAt(nthAddr(p, 1).String())
	if err != nil {
		return err
	}
	if on {
		return errors.New("systemd-resolved still points at the resolver")
	}
	return nil
}

func (s *Service) clearDrift() {
	if s.d.Drift == nil {
		return
	}
	for _, key := range []string{"egress.docker", "egress.unit", "egress.host"} {
		s.d.Drift.Clear(key)
	}
}

func (s *Service) finishLocked(ctx context.Context, st stored) error {
	if err := s.namedByHost(ctx, st); err != nil {
		return err
	}
	if err := s.removeUnit(ctx, st.DNS.Subnet); err != nil {
		return err
	}
	s.clearDrift()
	s.cfgMu.Lock()
	s.lastCfg = nil
	s.cfgMu.Unlock()
	st.DNS.Passthrough, st.DNS.Users, st.DNS.PrevUsers, st.DNS.PrevDocker, st.DNS.Stale = false, nil, nil, nil, nil
	return errors.Join(s.save(ctx, st), s.refreshFirewall(ctx))
}

func (s *Service) finishPassthrough(ctx context.Context) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.load(ctx)
	if err != nil || !st.DNS.Passthrough {
		return false
	}
	if err := s.settleMarks(ctx, &st); err != nil {
		slog.Error("save docker daemon state", "err", err)
		return false
	}
	pending, err := s.pending(ctx, st)
	if err != nil {
		slog.Warn("dns resolver stays in pass-through", "err", err)
		return false
	}
	if len(pending) > 0 || len(s.staleDaemons(ctx, st)) > 0 {
		return false
	}
	if err := s.finishLocked(ctx, st); err != nil {
		slog.Error("remove dns resolver", "err", err)
		return false
	}
	s.changed()
	return true
}

func allocUsers(p netip.Prefix, have map[string]string, users []RootlessUser) (map[string]string, error) {
	out := map[string]string{}
	used := map[string]bool{}
	for _, u := range users {
		if a := have[u.Name]; a != "" && p.Contains(netip.MustParseAddr(a)) {
			out[u.Name] = a
			used[a] = true
		}
	}
	n := 2
	for _, u := range users {
		if out[u.Name] != "" {
			continue
		}
		for {
			a := nthAddr(p, n)
			n++
			if !p.Contains(a) {
				return out, invalid("subnet", "%s has no free address for rootless user %s", p, u.Name)
			}
			if !used[a.String()] {
				out[u.Name] = a.String()
				used[a.String()] = true
				break
			}
		}
	}
	return out, nil
}

func (s *Service) assignUsers(ctx context.Context, users []RootlessUser) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.load(ctx)
	if err != nil || !st.DNS.Enabled {
		return err
	}
	p, err := parseSubnet(st.DNS.Subnet)
	if err != nil {
		return err
	}
	next, err := allocUsers(p, st.DNS.Users, users)
	if err != nil {
		return err
	}
	if maps.Equal(next, st.DNS.Users) {
		return nil
	}
	if st.DNS.PrevUsers == nil {
		st.DNS.PrevUsers = map[string][]string{}
	}
	if st.DNS.Users == nil {
		st.DNS.Users = map[string]string{}
	}
	for _, name := range slices.Sorted(maps.Keys(next)) {
		addr := next[name]
		if st.DNS.Users[name] == addr {
			continue
		}
		old, err := s.d.UserDNS(ctx, name)
		if err != nil {
			return err
		}
		if _, ok := st.DNS.PrevUsers[name]; !ok || !usesSubnet(old, p) {
			st.DNS.PrevUsers[name] = withoutSubnet(old, p)
		}
		if err := s.save(ctx, st); err != nil {
			return err
		}
		if err := s.d.SetUserDNS(ctx, name, []string{addr}, false); err != nil {
			return err
		}
		st.DNS.Users[name] = addr
		if err := s.save(ctx, st); err != nil {
			return err
		}
	}
	st.DNS.Users = next
	return s.save(ctx, st)
}

func orDefault(s, d string) string {
	if strings.TrimSpace(s) == "" {
		return d
	}
	return s
}

func (s *Service) hostUpstreams(p netip.Prefix) []string {
	var out []string
	for _, path := range []string{"/run/systemd/resolve/resolv.conf", "/etc/resolv.conf"} {
		raw, err := s.d.Host.ReadFile(path)
		if err != nil {
			continue
		}
		for _, a := range resolver.Nameservers(raw) {
			if a.IsLoopback() || p.Contains(a) {
				continue
			}
			out = append(out, a.String())
		}
		if len(out) > 0 {
			break
		}
	}
	return slices.Compact(out)
}

func (s *Service) resolved(ctx context.Context) bool {
	return s.d.Host.UnitActive(ctx, "systemd-resolved.service")
}

func pointsAt(conf []byte, addr string) bool {
	for line := range strings.Lines(string(conf)) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "DNS="); ok && slices.Contains(strings.Fields(v), addr) {
			return true
		}
	}
	return false
}

func resolvedConf(addr string) string {
	return "[Resolve]\nDNS=\nDNS=" + addr + "\nFallbackDNS=\nDomains=~.\nDNSOverTLS=no\n"
}

func (s *Service) hostDNS(ctx context.Context, addr string) error {
	body := resolvedConf(addr)
	_, oldErr := s.d.Host.ReadFile(ResolvedOld)
	if cur, err := s.d.Host.ReadFile(ResolvedCfg); err == nil && string(cur) == body && errors.Is(oldErr, os.ErrNotExist) {
		return nil
	}
	if err := s.d.Host.WriteFile(ResolvedCfg, []byte(body), 0o644); err != nil {
		return err
	}
	if err := ignoreMissing(s.d.Host.RemoveFile(ResolvedOld)); err != nil {
		return err
	}
	return s.d.Host.Systemctl(ctx, "restart", "systemd-resolved.service")
}

func (s *Service) syncHostDNS(ctx context.Context, st stored) error {
	if !st.DNS.Enabled || !st.DNS.Host {
		return nil
	}
	addr, err := st.DNS.resolverAddr()
	if err != nil {
		return err
	}
	return s.hostDNS(ctx, addr.String())
}

func (s *Service) hostDNSOff(ctx context.Context) error {
	for _, p := range []string{ResolvedCfg, ResolvedOld} {
		if err := ignoreMissing(s.d.Host.RemoveFile(p)); err != nil {
			return err
		}
	}
	return s.d.Host.Systemctl(ctx, "restart", "systemd-resolved.service")
}

func usesSubnet(servers []string, p netip.Prefix) bool {
	return slices.ContainsFunc(servers, func(v string) bool {
		a, err := netip.ParseAddr(v)
		return err == nil && p.Contains(a)
	})
}

func withoutSubnet(servers []string, p netip.Prefix) []string {
	return slices.DeleteFunc(slices.Clone(servers), func(v string) bool { return usesSubnet([]string{v}, p) })
}

func (s *Service) pending(ctx context.Context, st stored) ([]OutboundContainer, error) {
	p, err := parseSubnet(st.DNS.Subnet)
	if err != nil {
		return nil, err
	}
	inv, err := s.d.Containers(ctx)
	if err != nil {
		return nil, err
	}
	out := []OutboundContainer{}
	var errs []error
	if len(inv.Failed) > 0 {
		errs = append(errs, fmt.Errorf("no complete container list from %s", strings.Join(inv.Failed, ", ")))
	}
	for _, c := range inv.Items {
		if (c.State != "running" && c.State != "paused") || c.HostNetwork {
			continue
		}
		servers, err := s.d.Servers(ctx, c)
		if err != nil {
			if !errors.Is(err, containers.ErrNotFound) {
				errs = append(errs, fmt.Errorf("%s: %w", c.Name, err))
			}
			continue
		}
		if servers == nil {
			continue
		}
		if usesSubnet(servers, p) == st.DNS.Enabled {
			continue
		}
		out = append(out, OutboundContainer{ID: c.ID, Name: c.Name, Runtime: c.Runtime, Workload: workloadOf(c)})
	}
	return out, errors.Join(errs...)
}

func workloadOf(c containers.ContainerSummary) string {
	if rootful(c) {
		return containerWorkload(c)
	}
	return prefixRootless + strings.TrimPrefix(c.Runtime, rootlessPrefix)
}

func (s *Service) reviveUnit(ctx context.Context) {
	if s.d.Host.UnitActive(ctx, Unit) {
		return
	}
	slog.Warn("dns resolver is not running, starting it")
	if err := s.d.Host.Systemctl(ctx, "restart", Unit); err != nil {
		slog.Error("start dns resolver", "err", err)
	}
}

func (s *Service) checkDrift(ctx context.Context, st stored) {
	if s.d.Drift == nil {
		return
	}
	addr, err := st.DNS.resolverAddr()
	if err != nil {
		return
	}
	shared := addr.String()
	current, _, err := s.d.DockerDNS(ctx)
	if err != nil {
		return
	}
	if !slices.Contains(current, shared) {
		s.d.Drift.Set(drift.Item{Key: "egress.docker", Code: "dns_docker", Args: []string{shared}, Link: "/outbound", At: s.now()})
	} else {
		s.d.Drift.Clear("egress.docker")
	}
	if !s.d.Host.UnitActive(ctx, Unit) {
		s.d.Drift.Set(drift.Item{Key: "egress.unit", Code: "dns_stopped", Args: []string{Unit}, Link: "/outbound", At: s.now()})
	} else {
		s.d.Drift.Clear("egress.unit")
	}
	if st.DNS.Host {
		s.checkHostDrift(shared)
	}
}

func (s *Service) checkHostDrift(shared string) {
	set := func(code string, args ...string) {
		s.d.Drift.Set(drift.Item{Key: "egress.host", Code: code, Args: args, Link: "/outbound", At: s.now()})
	}
	if raw, err := s.d.Host.ReadFile(ResolvedCfg); err != nil || !pointsAt(raw, shared) {
		set("dns_host", shared)
		return
	}
	eff, err := s.resolvedDNS()
	switch {
	case err != nil:
		return
	case !slices.Equal(eff.servers, []string{shared}):
		set("dns_host_override", eff.from, shared)
	case eff.tls == "yes" || eff.tls == "true":
		set("dns_host_override", eff.tlsFrom, shared)
	default:
		s.d.Drift.Clear("egress.host")
	}
}

func (s *Service) SaveDNS(ctx context.Context, in OutboundDNSSettings) (OutboundDNSSettings, error) {
	if err := in.normalize(); err != nil {
		return in, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.load(ctx)
	if err != nil {
		return in, err
	}
	if st.DNS.Subnet != "" {
		p, err := parseSubnet(st.DNS.Subnet)
		if err != nil {
			return in, err
		}
		if err := in.checkLoops(p, st.DNS.Host); err != nil {
			return in, err
		}
	}
	prev := st.DNSConfig
	st.DNSConfig = in
	if err := s.save(ctx, st); err != nil {
		return in, err
	}
	if st.DNS.Enabled {
		if err := s.pushConfig(ctx); err != nil {
			bg := context.WithoutCancel(ctx)
			st.DNSConfig = prev
			return in, errors.Join(err, s.save(bg, st), s.pushConfig(bg))
		}
	}
	s.changed()
	s.poke()
	return in, nil
}

func (s *Service) SaveConn(ctx context.Context, in OutboundConnSettings) (OutboundConnSettings, error) {
	if err := in.normalize(); err != nil {
		return in, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.load(ctx)
	if err != nil {
		return in, err
	}
	st.ConnCfg = in
	if err := s.save(ctx, st); err != nil {
		return in, err
	}
	s.changed()
	s.poke()
	return in, nil
}

func (s *Service) SubmitRestart(ctx context.Context, actor string) (string, error) {
	st, err := s.load(ctx)
	if err != nil {
		return "", err
	}
	if !st.DNS.Enabled && !st.DNS.Passthrough {
		return "", ErrDisabled
	}
	j, err := s.d.Runner.Submit(ctx, jobs.Spec{Kind: JobRestart, Target: "dns", LockKey: "egress", Actor: actor})
	if err != nil {
		return "", err
	}
	return j.ID, nil
}

const (
	runtimeDocker  = "docker"
	rootlessPrefix = "docker@"
	markUnknown    = "unknown"
)

func (s *Service) markStale(ctx context.Context, st *stored, users []RootlessUser, root, rootless bool) {
	st.DNS.Stale = nil
	mark := func(runtime string) {
		stamp, err := s.d.DaemonMark(ctx, runtime)
		if err != nil {
			slog.Warn("read docker daemon state", "runtime", runtime, "err", err)
			stamp = markUnknown
		}
		if st.DNS.Stale == nil {
			st.DNS.Stale = map[string]string{}
		}
		st.DNS.Stale[runtime] = stamp
	}
	if !root {
		mark(runtimeDocker)
	}
	if !rootless {
		for _, u := range users {
			mark(rootlessPrefix + u.Name)
		}
	}
}

func (s *Service) settleMarks(ctx context.Context, st *stored) error {
	changed := false
	for runtime, stamp := range st.DNS.Stale {
		if stamp != markUnknown {
			continue
		}
		if cur, err := s.d.DaemonMark(ctx, runtime); err == nil && cur != "" {
			st.DNS.Stale[runtime] = cur
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return s.save(ctx, *st)
}

func (s *Service) settle(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.load(ctx)
	if err == nil {
		err = s.settleMarks(ctx, &st)
	}
	if err != nil {
		slog.Error("save docker daemon state", "err", err)
	}
}

func (s *Service) staleDaemons(ctx context.Context, st stored) []string {
	out := []string{}
	if len(st.DNS.Stale) == 0 {
		return out
	}
	list, uerr := s.d.Users(ctx)
	users := map[string]bool{runtimeDocker: true}
	for _, u := range list {
		users[rootlessPrefix+u.Name] = true
	}
	for runtime, stamp := range st.DNS.Stale {
		if uerr == nil && !users[runtime] {
			continue
		}
		cur, err := s.d.DaemonMark(ctx, runtime)
		if err != nil || cur == stamp || stamp == markUnknown {
			out = append(out, runtime)
		}
	}
	slices.Sort(out)
	return out
}

func (s *Service) restartDaemon(ctx context.Context, st stored, runtime string, log func(string)) error {
	user, rootless := strings.CutPrefix(runtime, rootlessPrefix)
	if !rootless {
		dns := st.DNS.PrevDocker
		if st.DNS.Enabled {
			addr, err := st.DNS.resolverAddr()
			if err != nil {
				return err
			}
			dns = []string{addr.String()}
		}
		return s.d.SetDocker(ctx, dns, true, log)
	}
	dns := st.DNS.PrevUsers[user]
	if st.DNS.Enabled {
		dns = []string{st.DNS.Users[user]}
	}
	return s.d.SetUserDNS(ctx, user, dns, true)
}

func (s *Service) runRestartJob(ctx context.Context, run *jobs.Run) (any, error) {
	defer s.poke()
	defer s.changed()
	return nil, s.restartStale(ctx, run.Log)
}

func (s *Service) restartStale(ctx context.Context, log func(string)) error {
	st, err := s.load(ctx)
	if err != nil {
		return err
	}
	var errs []error
	stale := s.staleDaemons(ctx, st)
	running := map[string]containers.ContainerSummary{}
	inv, err := s.d.Containers(ctx)
	if err != nil {
		return fmt.Errorf("list containers before the restart: %w", err)
	}
	for _, c := range inv.Items {
		if c.State == "running" && slices.Contains(stale, c.Runtime) {
			running[c.ID] = c
		}
	}
	for _, runtime := range stale {
		log("Restarting " + runtime)
		if err := s.restartDaemon(ctx, st, runtime, log); err != nil {
			log(runtime + ": " + err.Error())
			errs = append(errs, err)
		}
	}
	targets := map[string]OutboundContainer{}
	if inv, err := s.d.Containers(ctx); err != nil {
		log("Listing containers after the restart failed: " + err.Error())
		errs = append(errs, fmt.Errorf("list containers after the restart: %w", err))
	} else {
		for _, c := range inv.Items {
			if old, ok := running[c.ID]; ok && c.State != "running" {
				targets[c.ID] = OutboundContainer{ID: old.ID, Name: old.Name, Runtime: old.Runtime}
			}
		}
	}
	pending, err := s.pending(ctx, st)
	if err != nil {
		errs = append(errs, err)
	}
	for _, c := range pending {
		targets[c.ID] = c
	}
	for _, c := range targets {
		log("Restarting " + c.Name)
		if err := s.d.Restart(ctx, c.Runtime, c.ID); err != nil {
			log(c.Name + ": " + err.Error())
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
