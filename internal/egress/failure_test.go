package egress

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/resolver"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

var errHost = errors.New("host call failed")

const subnet = "10.253.0.0/24"

var silent = func(string) {}

func apply() OutboundDNSApply {
	return OutboundDNSApply{Enable: true, Subnet: subnet, Upstreams: []string{"192.168.1.1"}}
}

func (w *world) names(servers []string) bool {
	return usesSubnet(servers, netip.MustParsePrefix(subnet))
}

func (w *world) check(t *testing.T, step string) {
	t.Helper()
	st, err := w.s.load(t.Context())
	if err != nil {
		t.Fatalf("%s: %v", step, err)
	}
	named := w.names(w.docker) || strings.Contains(w.h.files[ResolvedCfg], "10.253.")
	for _, dns := range w.userDNS {
		named = named || w.names(dns)
	}
	if named && w.h.files[UnitPath] == "" {
		t.Fatalf("%s: something names the resolver and the unit is gone: docker %v users %v", step, w.docker, w.userDNS)
	}
	if named && !st.DNS.Enabled && !st.DNS.Passthrough && st.DNS.Enabling == nil {
		t.Fatalf("%s: the panel forgot a changed host: %+v", step, st.DNS)
	}
	if w.names(st.DNS.PrevDocker) {
		t.Fatalf("%s: previous Docker DNS is the resolver: %v", step, st.DNS.PrevDocker)
	}
	for user, dns := range st.DNS.PrevUsers {
		if w.names(dns) {
			t.Fatalf("%s: previous DNS of %s is the resolver: %v", step, user, dns)
		}
	}
	if st.DNS.Enabling != nil && w.names(st.DNS.Enabling.PrevDocker) {
		t.Fatalf("%s: record names the resolver", step)
	}
	if !st.DNS.Enabled && !st.DNS.Passthrough && st.DNS.Enabling == nil && w.h.files[UnitPath] != "" {
		t.Fatalf("%s: the unit outlived the state", step)
	}
	if st.DNS.Enabling == nil && (st.DNS.Enabled || st.DNS.Passthrough) && w.h.files[UnitPath] == "" {
		t.Fatalf("%s: state says on, there is no unit", step)
	}
}

func (w *world) restartPanel(t *testing.T) {
	t.Helper()
	w.s = w.service(w.s.d.Data)
	if err := w.s.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestFailedDisableKeepsResolver(t *testing.T) {
	for _, part := range []string{"docker", "user", "host"} {
		t.Run(part, func(t *testing.T) {
			w := newWorld(t)
			w.docker = []string{"1.1.1.1"}
			w.users = []RootlessUser{{Name: "rl1", UID: 1000}}
			w.userDNS["rl1"] = []string{"8.8.8.8"}
			w.list = nil
			in := apply()
			in.Host = true
			if err := w.s.enableDNS(t.Context(), in, silent); err != nil {
				t.Fatal(err)
			}
			w.check(t, "enabled")
			switch part {
			case "docker":
				w.dockerFail = func([]string) error { return errHost }
			case "user":
				w.userFail = func(string, []string) error { return errHost }
				defer func() { w.userFail = nil }()
			case "host":
				w.h.fail = func(call string) error {
					if strings.Contains(call, "systemd-resolved") {
						return errHost
					}
					return nil
				}
			}
			if err := w.s.disableDNS(t.Context(), OutboundDNSApply{}, silent); err == nil {
				t.Fatal("expected a failure")
			}
			w.check(t, "failed disable")
			st, _ := w.s.load(t.Context())
			if !st.DNS.Enabled || !slices.Equal(st.DNS.PrevDocker, []string{"1.1.1.1"}) {
				t.Fatalf("the restore data is gone: %+v", st.DNS)
			}
			w.dockerFail, w.userFail, w.h.fail = nil, nil, nil
			if err := w.s.disableDNS(t.Context(), OutboundDNSApply{}, silent); err != nil {
				t.Fatal(err)
			}
			w.check(t, "second disable")
			if !slices.Equal(w.docker, []string{"1.1.1.1"}) || !slices.Equal(w.userDNS["rl1"], []string{"8.8.8.8"}) {
				t.Fatalf("docker %v users %v", w.docker, w.userDNS)
			}
			if _, ok := w.h.files[ResolvedCfg]; ok {
				t.Fatal("the resolved file stayed")
			}
		})
	}
}

func TestDisableRefusesWhileDockerStillNamesResolver(t *testing.T) {
	w := newWorld(t)
	w.docker = []string{"1.1.1.1"}
	w.list = nil
	if err := w.s.enableDNS(t.Context(), apply(), silent); err != nil {
		t.Fatal(err)
	}
	w.dockerFail = func([]string) error { return nil }
	if err := w.s.disableDNS(t.Context(), OutboundDNSApply{}, silent); err == nil {
		t.Fatal("a silently failed restore must be noticed")
	}
	w.check(t, "named")
}

func TestEnableRollbackRestoresStepThatFailedAfterWriting(t *testing.T) {
	for _, step := range []string{"docker", "user", "host"} {
		t.Run(step, func(t *testing.T) {
			w := newWorld(t)
			w.docker = []string{"1.1.1.1"}
			w.users = []RootlessUser{{Name: "rl1", UID: 1000}}
			w.userDNS["rl1"] = []string{"8.8.8.8"}
			in := apply()
			in.Host = true
			switch step {
			case "docker":
				failed := false
				w.dockerFail = func(dns []string) error {
					w.docker = dns
					if !failed {
						failed = true
						return errHost
					}
					return nil
				}
			case "user":
				failed := false
				w.userFail = func(string, []string) error {
					if !failed {
						failed = true
						return errHost
					}
					return nil
				}
			case "host":
				w.h.fail = func(call string) error {
					if strings.Contains(call, "restart systemd-resolved") && strings.Contains(w.h.files[ResolvedCfg], "DNS=") {
						w.h.fail = nil
						return errHost
					}
					return nil
				}
			}
			if err := w.s.enableDNS(t.Context(), in, silent); err == nil {
				t.Fatal("expected a failure")
			}
			w.check(t, "rolled back")
			st, _ := w.s.load(t.Context())
			if st.DNS.Enabled || st.DNS.Enabling != nil {
				t.Fatalf("%+v", st.DNS)
			}
			if !slices.Equal(w.docker, []string{"1.1.1.1"}) || !slices.Equal(w.userDNS["rl1"], []string{"8.8.8.8"}) {
				t.Fatalf("docker %v users %v", w.docker, w.userDNS)
			}
			if _, ok := w.h.files[ResolvedCfg]; ok {
				t.Fatal("resolved file stayed")
			}
			if w.h.files[UnitPath] != "" {
				t.Fatal("the unit stayed")
			}
		})
	}
}

func TestFailedRollbackKeepsRecordAndIsRetried(t *testing.T) {
	w := newWorld(t)
	w.docker = []string{"1.1.1.1"}
	w.dockerFail = func(dns []string) error {
		w.docker = []string{"10.253.0.1"}
		return errHost
	}
	if err := w.s.enableDNS(t.Context(), apply(), silent); err == nil {
		t.Fatal("expected a failure")
	}
	w.check(t, "docker is stopped")
	if w.h.files[UnitPath] == "" {
		t.Fatal("daemon.json still names the resolver, the unit must stay")
	}
	st, _ := w.s.load(t.Context())
	if st.DNS.Enabling == nil || w.s.ResolverSubnet(t.Context()) != subnet {
		t.Fatalf("%+v", st.DNS)
	}
	w.dockerFail = nil
	if err := w.s.recoverEnabling(t.Context()); err != nil {
		t.Fatal(err)
	}
	w.check(t, "recovered")
	if !slices.Equal(w.docker, []string{"1.1.1.1"}) || w.h.files[UnitPath] != "" {
		t.Fatalf("%v %q", w.docker, w.h.files[UnitPath])
	}
}

func TestPanelDeathDuringEnable(t *testing.T) {
	for _, stop := range []string{"docker", "user", "host"} {
		t.Run(stop, func(t *testing.T) {
			w := newWorld(t)
			w.docker = []string{"1.1.1.1"}
			w.users = []RootlessUser{{Name: "rl1", UID: 1000}}
			w.userDNS["rl1"] = []string{"8.8.8.8"}
			in := apply()
			in.Host = true
			switch stop {
			case "docker":
				w.dockerFail = func(dns []string) error {
					w.docker = dns
					panic("killed")
				}
			case "user":
				w.userFail = func(string, []string) error { panic("killed") }
			case "host":
				w.h.fail = func(call string) error {
					if strings.Contains(call, "systemd-resolved") {
						panic("killed")
					}
					return nil
				}
			}
			func() {
				defer func() { _ = recover() }()
				_ = w.s.enableDNS(t.Context(), in, silent)
			}()
			w.dockerFail, w.userFail, w.h.fail = nil, nil, nil
			w.check(t, "killed")
			w.restartPanel(t)
			w.check(t, "restarted")
			if !slices.Equal(w.docker, []string{"1.1.1.1"}) || !slices.Equal(w.userDNS["rl1"], []string{"8.8.8.8"}) || w.h.files[UnitPath] != "" {
				t.Fatalf("docker %v users %v unit %q", w.docker, w.userDNS, w.h.files[UnitPath])
			}
			if err := w.s.enableDNS(t.Context(), in, silent); err != nil {
				t.Fatal(err)
			}
			if err := w.s.disableDNS(t.Context(), OutboundDNSApply{}, silent); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(w.docker, []string{"1.1.1.1"}) {
				t.Fatalf("retry poisoned the previous value: %v", w.docker)
			}
		})
	}
}

func TestRecoveryFailureAtBootIsKept(t *testing.T) {
	w := newWorld(t)
	w.docker = []string{"1.1.1.1"}
	w.dockerFail = func(dns []string) error {
		w.docker = dns
		panic("killed")
	}
	func() {
		defer func() { _ = recover() }()
		_ = w.s.enableDNS(t.Context(), apply(), silent)
	}()
	w.dockerFail = func([]string) error { return errHost }
	w.restartPanel(t)
	w.check(t, "docker refuses at boot")
	w.dockerFail = nil
	if err := w.s.disableDNS(t.Context(), OutboundDNSApply{}, silent); err != nil {
		t.Fatal(err)
	}
	w.check(t, "user disabled")
	if !slices.Equal(w.docker, []string{"1.1.1.1"}) {
		t.Fatal(w.docker)
	}
}

func TestBadUpstreamNeverSaved(t *testing.T) {
	w := newWorld(t)
	w.state(t, dnsOn)
	in := OutboundDNSSettings{Upstreams: []string{"tls://host:99999"}, Fallback: []string{"9.9.9.9"}, Bootstrap: []string{"9.9.9.9"}, Retention: 30}
	if _, err := w.s.SaveDNS(t.Context(), in); !errors.Is(err, ErrInvalid) {
		t.Fatalf("got %v", err)
	}
	st, _ := w.s.load(t.Context())
	if !slices.Equal(st.DNSConfig.Upstreams, []string{"192.168.1.1"}) {
		t.Fatal(st.DNSConfig)
	}
}

func TestUpstreamValidationAgreesWithResolver(t *testing.T) {
	for _, u := range []string{"1.1.1.1", "1.1.1.1:53", "tls://dns.example", "tls://dns.example:853", "https://dns.example/q", "quic://dns.example", "tls://host:99999", "https://x:abc/", "quic://[::1", "tls://..", "bad", ""} {
		if validUpstream(u) != (resolver.CheckUpstream(u) == nil && u != "bad" && u != "") {
			t.Errorf("%q disagrees", u)
		}
	}
}

func TestNineUpstreamsRefused(t *testing.T) {
	d := OutboundDNSSettings{Upstreams: slices.Repeat([]string{"1.1.1.1"}, maxUpstreams+1), Fallback: []string{"9.9.9.9"}, Bootstrap: []string{"9.9.9.9"}, Retention: 30}
	if err := d.normalize(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("got %v", err)
	}
}

func TestSaveDNSRevertsWhenReloadFails(t *testing.T) {
	w := newWorld(t)
	w.state(t, dnsOn)
	w.reloadErr = true
	in := OutboundDNSSettings{Upstreams: []string{"10.0.0.1"}, Fallback: []string{"9.9.9.9"}, Bootstrap: []string{"9.9.9.9"}, Retention: 30}
	if _, err := w.s.SaveDNS(t.Context(), in); err == nil {
		t.Fatal("expected a failure")
	}
	st, _ := w.s.load(t.Context())
	if !slices.Equal(st.DNSConfig.Upstreams, []string{"192.168.1.1"}) {
		t.Fatalf("failed settings stayed: %v", st.DNSConfig.Upstreams)
	}
	raw, err := resolver.LoadConfig(w.s.configPath())
	if err != nil || !slices.Equal(raw.Upstreams, []string{"192.168.1.1"}) {
		t.Fatalf("%v %+v", err, raw)
	}
}

func TestDockerOutageKeepsPassthrough(t *testing.T) {
	w := newWorld(t)
	w.state(t, func(st *stored) { st.DNS.Passthrough, st.DNS.Subnet = true, subnet })
	w.h.files[UnitPath] = "unit"
	w.list, w.failed = nil, []string{"docker"}
	if w.s.finishPassthrough(t.Context()) {
		t.Fatal("no answer from Docker must not read as no containers")
	}
	w.failed = nil
	w.listErr = errHost
	if w.s.finishPassthrough(t.Context()) {
		t.Fatal("a list error must wait")
	}
	w.listErr = nil
	if !w.s.finishPassthrough(t.Context()) {
		t.Fatal("nothing uses it now")
	}
}

func TestUnreadableContainerKeepsPassthrough(t *testing.T) {
	w := newWorld(t)
	w.state(t, func(st *stored) { st.DNS.Passthrough, st.DNS.Subnet = true, subnet })
	w.h.files[UnitPath] = "unit"
	w.serversErr = errHost
	if w.s.finishPassthrough(t.Context()) {
		t.Fatal("an unknown container must count as a user")
	}
	w.serversErr = nil
	w.list[0].State = "paused"
	if w.s.finishPassthrough(t.Context()) {
		t.Fatal("a paused container resumes with the same address")
	}
	w.list[0].State = "exited"
	if !w.s.finishPassthrough(t.Context()) {
		t.Fatal("no user left")
	}
}

func TestPartialListKeepsEnforcedRules(t *testing.T) {
	w := newWorld(t)
	w.state(t, dnsOn)
	ctx := t.Context()
	if _, err := w.s.SavePolicy(ctx, "container:web", enforcePolicy(ModeEnforce)); err != nil {
		t.Fatal(err)
	}
	has := func() bool {
		pol, err := w.s.policyRules(ctx)
		return err == nil && strings.Contains(pol.rules, "ip saddr { 172.17.0.2 }")
	}
	st, _ := w.s.load(ctx)
	saved := w.list
	steps := []struct {
		name string
		edit func()
		keep bool
	}{
		{"docker gone", func() { w.list, w.failed = nil, []string{"docker"} }, true},
		{"one inspect failed", func() { w.list, w.failed = saved[:0], []string{"docker"} }, true},
		{"rootless down, docker complete", func() { w.list, w.failed = saved, []string{"docker@rl1"} }, true},
		{"list error", func() { w.list, w.listErr = nil, errHost }, true},
		{"answered, container gone", func() { w.list, w.failed, w.listErr = nil, nil, nil }, false},
		{"back", func() { w.list = saved }, true},
	}
	for _, step := range steps {
		step.edit()
		w.s.refreshTables(ctx, st)
		if got := has(); got != step.keep {
			t.Fatalf("%s: rule present %v", step.name, got)
		}
		script := w.h.files[w.s.nftPath()]
		if step.keep && !strings.Contains(script, "172.17.0.2") {
			t.Fatalf("%s: the boot script lost the workload: %s", step.name, script)
		}
	}
}

func TestDropIsNotOnSetUpdateRule(t *testing.T) {
	w := newWorld(t)
	w.state(t, dnsOn)
	if _, err := w.s.SavePolicy(t.Context(), "container:web", enforcePolicy(ModeEnforce)); err != nil {
		t.Fatal(err)
	}
	pol, _ := w.s.policyRules(t.Context())
	lines := slices.Collect(strings.Lines(pol.rules))
	var adds, drops int
	for _, l := range lines {
		add, drop := strings.Contains(l, "add @"), strings.Contains(l, " drop")
		if add && drop {
			t.Fatalf("a full set skips this drop: %s", l)
		}
		if add {
			adds++
		}
		if drop {
			drops++
		}
	}
	if adds != 1 || drops != 1 || !strings.Contains(lines[len(lines)-1], "drop") {
		t.Fatal(pol.rules)
	}
}

func TestIPv6AddressesReachRules(t *testing.T) {
	w := newWorld(t)
	w.state(t, dnsOn)
	w.list[0].Networks[0].IPv6 = "2001:db8::2"
	w.s.tables.setContainers(w.list, time.Now())
	if _, err := w.s.SavePolicy(t.Context(), "container:web", enforcePolicy(ModeEnforce)); err != nil {
		t.Fatal(err)
	}
	pol, _ := w.s.policyRules(t.Context())
	if !strings.Contains(pol.rules, "ip6 saddr { 2001:db8::2 }") || !strings.Contains(pol.rules, "ip saddr { 172.17.0.2 }") {
		t.Fatal(pol.rules)
	}
	if w.s.tables.clients()["2001:db8::2"] != "container:web" {
		t.Fatal(w.s.tables.clients())
	}
}

func TestResolverIsRevivedFromTheLoop(t *testing.T) {
	w := newWorld(t)
	unit, _, _ := w.s.unit()
	if !strings.Contains(string(unit), "StartLimitIntervalSec=0") {
		t.Fatal(string(unit))
	}
	w.h.files[UnitPath] = string(unit)
	w.s.reviveUnit(t.Context())
	if indexOf(w.h.calls, "restart") >= 0 {
		t.Fatal("a running unit must be left alone")
	}
	w.h.inactive = true
	w.s.reviveUnit(t.Context())
	if indexOf(w.h.calls, "restart "+Unit) < 0 {
		t.Fatal(w.h.calls)
	}
}

func TestPartialAssignKeepsOriginalDNS(t *testing.T) {
	w := newWorld(t)
	w.state(t, dnsOn)
	w.h.files[UnitPath] = "unit"
	w.users = []RootlessUser{{Name: "a", UID: 1}, {Name: "b", UID: 2}}
	w.userDNS["a"], w.userDNS["b"] = []string{"1.1.1.1"}, []string{"2.2.2.2"}
	w.userFail = func(user string, _ []string) error {
		if user == "b" {
			return errHost
		}
		return nil
	}
	ctx := t.Context()
	if err := w.s.assignUsers(ctx, w.users); err == nil {
		t.Fatal("expected a failure")
	}
	w.check(t, "b failed")
	w.userFail = nil
	if err := w.s.assignUsers(ctx, w.users); err != nil {
		t.Fatal(err)
	}
	st, _ := w.s.load(ctx)
	if !slices.Equal(st.DNS.PrevUsers["a"], []string{"1.1.1.1"}) || !slices.Equal(st.DNS.PrevUsers["b"], []string{"2.2.2.2"}) {
		t.Fatalf("%+v", st.DNS.PrevUsers)
	}
	if !w.names(w.userDNS["a"]) || !w.names(w.userDNS["b"]) || len(st.DNS.Users) != 2 {
		t.Fatalf("%v %v", w.userDNS, st.DNS.Users)
	}
}

func TestFailedUserLookupKeepsListeners(t *testing.T) {
	w := newWorld(t)
	w.state(t, func(st *stored) {
		dnsOn(st)
		st.DNS.Users = map[string]string{"rl1": "10.253.0.2"}
		st.DNS.PrevUsers = map[string][]string{"rl1": {"1.1.1.1"}}
	})
	w.usersErr = errHost
	st, _ := w.s.load(t.Context())
	w.s.refreshTables(t.Context(), st)
	after, _ := w.s.load(t.Context())
	if after.DNS.Users["rl1"] != "10.253.0.2" {
		t.Fatalf("%+v", after.DNS.Users)
	}
	cfg, err := resolver.LoadConfig(w.s.configPath())
	if err != nil || !slices.Contains(cfg.Listen, "10.253.0.2") {
		t.Fatalf("%v %+v", err, cfg)
	}
	if got := w.s.staleDaemons(t.Context(), stored{DNS: dnsState{Stale: map[string]string{"docker@rl1": "1"}}}); len(got) != 1 {
		t.Fatalf("an unknown user list must not read as a removed user: %v", got)
	}
}

func TestFailedMarkStaysStale(t *testing.T) {
	w := newWorld(t)
	w.state(t, func(st *stored) { st.DNS.Passthrough, st.DNS.Subnet = true, subnet })
	w.h.files[UnitPath] = "unit"
	w.list = nil
	st, _ := w.s.load(t.Context())
	w.markErr = errHost
	w.s.markStale(t.Context(), &st, nil, false, true)
	if err := w.s.save(t.Context(), st); err != nil {
		t.Fatal(err)
	}
	w.markErr = nil
	if got := w.s.staleDaemons(t.Context(), st); !slices.Equal(got, []string{"docker"}) {
		t.Fatalf("%v", got)
	}
	if w.s.finishPassthrough(t.Context()) {
		t.Fatal("no real restart was seen")
	}
	after, _ := w.s.load(t.Context())
	if after.DNS.Stale["docker"] != "1" {
		t.Fatalf("the mark must settle on a real value: %+v", after.DNS.Stale)
	}
}

func TestFullSubnet(t *testing.T) {
	w := newWorld(t)
	w.state(t, func(*stored) {})
	for i := range 15 {
		w.users = append(w.users, RootlessUser{Name: "u" + strconv.Itoa(i), UID: 1000 + i})
	}
	in := OutboundDNSApply{Enable: true, Subnet: "10.253.0.0/28", Upstreams: []string{"192.168.1.1"}}
	plan, err := w.s.PlanDNS(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(plan.Blockers, func(b OutboundPlanItem) bool { return b.Code == "dns_subnet_full" }) {
		t.Fatalf("%+v", plan.Blockers)
	}
	if err := w.s.enableDNS(t.Context(), in, silent); err == nil {
		t.Fatal("expected a refusal")
	}
	if _, ok := w.h.files[UnitPath]; ok {
		t.Fatal("nothing may be touched")
	}
	for _, dns := range w.userDNS {
		if slices.Contains(dns, "") {
			t.Fatal("an empty server was written")
		}
	}
}

func TestDisableJobRechecksEnforce(t *testing.T) {
	w := newWorld(t)
	w.state(t, dnsOn)
	ctx := t.Context()
	if err := w.s.refuseEnforced(ctx, "dns_enforce"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.SavePolicy(ctx, "container:web", enforcePolicy(ModeEnforce)); err != nil {
		t.Fatal(err)
	}
	if err := w.s.refuseEnforced(ctx, "dns_enforce"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("got %v", err)
	}
}

func TestFailedReloadUndoesRuleWrites(t *testing.T) {
	w := newWorld(t)
	w.state(t, dnsOn)
	ctx := t.Context()
	count := func() int {
		list, err := w.s.Rules(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	in := OutboundRuleInput{Name: "a.test", Action: "block", Enabled: true}
	kept, err := w.s.CreateRule(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	w.reloadErr = true
	if _, err := w.s.CreateRule(ctx, OutboundRuleInput{Name: "b.test", Action: "block", Enabled: true}); err == nil || count() != 1 {
		t.Fatalf("create: %v, rows %d", err, count())
	}
	if _, err := w.s.UpdateRule(ctx, kept.ID, OutboundRuleInput{Name: "c.test", Action: "block", Enabled: false}); err == nil {
		t.Fatal("update must fail")
	}
	list, _ := w.s.Rules(ctx)
	if list[0].Name != "a.test" || !list[0].Enabled {
		t.Fatalf("update stayed: %+v", list[0])
	}
	if err := w.s.DeleteRule(ctx, kept.ID); err == nil || count() != 1 {
		t.Fatalf("delete: %v rows %d", err, count())
	}
	w.reloadErr = false
	if err := w.s.DeleteRule(ctx, kept.ID); err != nil || count() != 0 {
		t.Fatalf("%v %d", err, count())
	}
	if err := w.s.DeleteRule(ctx, kept.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
}

func TestFailedDeletePolicyKeepsRow(t *testing.T) {
	w := newWorld(t)
	w.state(t, dnsOn)
	ctx := t.Context()
	saved, err := w.s.SavePolicy(ctx, "container:web", enforcePolicy(ModeEnforce))
	if err != nil {
		t.Fatal(err)
	}
	w.reloadErr = true
	if err := w.s.DeletePolicy(ctx, "container:web"); err == nil {
		t.Fatal("expected a failure")
	}
	list, _ := w.s.policies(ctx)
	if len(list) != 1 || list[0].ID != saved.ID {
		t.Fatalf("%+v", list)
	}
}

func TestSavePolicyReturnsStoredID(t *testing.T) {
	w := newWorld(t)
	w.state(t, dnsOn)
	ctx := t.Context()
	first, err := w.s.SavePolicy(ctx, "container:web", enforcePolicy(ModeReport))
	if err != nil {
		t.Fatal(err)
	}
	second, err := w.s.SavePolicy(ctx, "container:web", enforcePolicy(ModeEnforce))
	if err != nil {
		t.Fatal(err)
	}
	list, _ := w.s.policies(ctx)
	if second.ID != first.ID || list[0].ID != second.ID || second.Mode != ModeEnforce {
		t.Fatalf("%+v %+v %+v", first, second, list)
	}
}

func TestPolicyEditsRefillSets(t *testing.T) {
	w := newWorld(t)
	w.state(t, dnsOn)
	ctx := t.Context()
	for _, mode := range []string{ModeEnforce, ModeReport, ModeEnforce} {
		w.log = nil
		if _, err := w.s.SavePolicy(ctx, "container:web", enforcePolicy(mode)); err != nil {
			t.Fatal(err)
		}
		if indexOf(w.log, "restore") < 0 {
			t.Fatalf("%s: a recreated set stays empty: %q", mode, w.log)
		}
	}
}

func TestUninstalledUserDoesNotBlockDisable(t *testing.T) {
	w := newWorld(t)
	w.state(t, func(st *stored) {
		dnsOn(st)
		st.DNS.PrevDocker = []string{"1.1.1.1"}
		st.DNS.PrevUsers = map[string][]string{"gone": {"1.1.1.1"}}
	})
	w.h.files[UnitPath] = "unit"
	w.docker = []string{"10.253.0.1"}
	w.list = nil
	w.userFail = func(string, []string) error { return errHost }
	if err := w.s.disableDNS(t.Context(), OutboundDNSApply{}, silent); err != nil {
		t.Fatal(err)
	}
}

func TestFinishFailureKeepsPassthrough(t *testing.T) {
	w := newWorld(t)
	w.state(t, func(st *stored) { st.DNS.Passthrough, st.DNS.Subnet = true, subnet })
	w.h.files[UnitPath] = "unit"
	w.list = nil
	w.h.fail = func(call string) error {
		if strings.Contains(call, "disable") {
			return errHost
		}
		return nil
	}
	if w.s.finishPassthrough(t.Context()) {
		t.Fatal("the unit is still running")
	}
	st, _ := w.s.load(t.Context())
	if !st.DNS.Passthrough || w.h.files[UnitPath] == "" {
		t.Fatalf("%+v", st.DNS)
	}
	w.h.fail = nil
	if !w.s.finishPassthrough(t.Context()) {
		t.Fatal("retry must finish")
	}
	w.h.files[UnitPath] = ""
	delete(w.h.files, UnitPath)
	if err := w.s.removeUnit(t.Context(), subnet); err != nil {
		t.Fatalf("a removed unit must not fail the retry: %v", err)
	}
}

func TestFailedReenableKeepsUnitRunning(t *testing.T) {
	w := newWorld(t)
	w.state(t, func(st *stored) {
		st.DNS.Passthrough, st.DNS.Subnet, st.DNS.PrevDocker = true, subnet, []string{"1.1.1.1"}
	})
	unit, _, _ := w.s.unit()
	w.h.files[UnitPath] = string(unit)
	w.docker = []string{"1.1.1.1"}
	w.dockerFail = func([]string) error { return errHost }
	if err := w.s.enableDNS(t.Context(), apply(), silent); err == nil {
		t.Fatal("expected a failure")
	}
	if indexOf(w.h.calls, "disable") >= 0 {
		t.Fatalf("containers in pass-through lost DNS: %q", w.h.calls)
	}
	w.check(t, "failed re-enable")
}

func TestStopConnIgnoresMissingTable(t *testing.T) {
	w := newWorld(t)
	if err := w.s.stopConn(t.Context()); err != nil {
		t.Fatal(err)
	}
	if indexOf(w.h.calls, "add table inet "+resolver.NftTable+"\ndelete table") < 0 {
		t.Fatal(w.h.calls)
	}
}

func TestOverlapIsCheckedAfterFullDisable(t *testing.T) {
	w := newWorld(t)
	w.state(t, func(st *stored) { st.DNS.Subnet = subnet })
	w.h.files["/proc/net/route"] = "Iface Destination Gateway Flags RefCnt Use Metric Mask MTU Window IRTT\nbr-x 0000FD0A 00000000 0001 0 0 0 00FFFFFF 0 0 0\n"
	plan, err := w.s.PlanDNS(t.Context(), apply())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(plan.Blockers, func(b OutboundPlanItem) bool { return b.Code == "dns_subnet_route" }) {
		t.Fatalf("%+v", plan.Blockers)
	}
	w.state(t, func(st *stored) { st.DNS.Subnet, st.DNS.Passthrough = subnet, true })
	if plan, err = w.s.PlanDNS(t.Context(), apply()); err != nil || slices.ContainsFunc(plan.Blockers, func(b OutboundPlanItem) bool { return b.Code == "dns_subnet_route" }) {
		t.Fatalf("%v %+v", err, plan)
	}
}

func TestClearDataWithoutResolver(t *testing.T) {
	w := newWorld(t)
	w.state(t, dnsOn)
	w.s.buf.addFlow(destKey{workload: "w", ip: netip.MustParseAddr("1.1.1.1"), proto: "tcp"})
	w.s.flush(t.Context(), stored{})
	w.statusErr = true
	if err := w.s.ClearData(t.Context()); err == nil {
		t.Fatal("the resolver error must be reported")
	}
	ips, err := w.s.d.Store.Q.ListEgressIPs(t.Context(), db.ListEgressIPsParams{NodeID: store.LocalNode, Workload: "w"})
	if err != nil || len(ips) != 0 {
		t.Fatalf("%v %v", err, ips)
	}
}

func TestFailedAckDoesNotCountTwice(t *testing.T) {
	w := newWorld(t)
	w.state(t, dnsOn)
	from := time.Now().Truncate(time.Second)
	w.drain = resolver.Drain{Seq: 7, From: from, Stats: []resolver.Stat{{StatKey: resolver.StatKey{Workload: "w", Name: "a.test"}, Count: 3}}}
	w.ackErr = true
	w.s.drainDNS(t.Context())
	w.ackErr = false
	w.s.drainDNS(t.Context())
	_, names := w.s.buf.take()
	if got := names[nameKey{"w", "a.test"}].queries; got != 3 {
		t.Fatalf("counted %d", got)
	}
	if len(w.acks) != 2 {
		t.Fatalf("the repeat must still be acked: %v", w.acks)
	}
	w.drain = resolver.Drain{Seq: 7, From: from.Add(time.Hour), Stats: w.drain.Stats}
	w.s.drainDNS(t.Context())
	if _, names = w.s.buf.take(); names[nameKey{"w", "a.test"}] == nil {
		t.Fatal("a restarted resolver reuses sequence numbers")
	}
}

func TestPolicyErrorKeepsBuffer(t *testing.T) {
	w := newWorld(t)
	w.state(t, dnsOn)
	w.s.buf.addFlow(destKey{workload: "w", ip: netip.MustParseAddr("1.1.1.1"), proto: "tcp"})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	w.s.flush(ctx, stored{})
	dests, _ := w.s.buf.take()
	if len(dests) != 1 {
		t.Fatal("a failed query must not lose findings")
	}
}

func TestOutboundLifecycleReplay(t *testing.T) {
	w := newWorld(t)
	w.docker = []string{"1.1.1.1"}
	w.users = []RootlessUser{{Name: "rl1", UID: 1000}}
	w.userDNS["rl1"] = []string{"8.8.8.8"}
	ctx := t.Context()
	in := apply()
	in.Host = true
	w.s.d.Drift = drift.New()
	steps := []struct {
		name string
		run  func() error
		fail bool
	}{
		{"enable fails at docker", func() error {
			w.dockerFail = func([]string) error { return errHost }
			defer func() { w.dockerFail = nil }()
			return w.s.enableDNS(ctx, in, silent)
		}, true},
		{"enable", func() error { return w.s.enableDNS(ctx, in, silent) }, false},
		{"rootless user added", func() error {
			w.users = append(w.users, RootlessUser{Name: "rl2", UID: 1001})
			w.userDNS["rl2"] = []string{"4.4.4.4"}
			return w.s.assignUsers(ctx, w.users)
		}, false},
		{"disable fails at host", func() error {
			w.h.fail = func(call string) error {
				if strings.Contains(call, "systemd-resolved") {
					return errHost
				}
				return nil
			}
			defer func() { w.h.fail = nil }()
			return w.s.disableDNS(ctx, OutboundDNSApply{}, silent)
		}, true},
		{"disable to pass-through", func() error { return w.s.disableDNS(ctx, OutboundDNSApply{}, silent) }, false},
		{"docker outage on the tick", func() error {
			w.list, w.failed = nil, []string{"docker"}
			if w.s.finishPassthrough(ctx) {
				return errors.New("removed during an outage")
			}
			w.failed = nil
			return nil
		}, false},
		{"re-enable from pass-through fails", func() error {
			w.dockerFail = func([]string) error { return errHost }
			defer func() { w.dockerFail = nil }()
			return w.s.enableDNS(ctx, in, silent)
		}, true},
		{"re-enable", func() error { return w.s.enableDNS(ctx, in, silent) }, false},
		{"disable", func() error { return w.s.disableDNS(ctx, OutboundDNSApply{}, silent) }, false},
		{"tick finishes", func() error {
			w.servers, w.mark = []string{"1.1.1.1"}, "restarted"
			w.s.finishPassthrough(ctx)
			return nil
		}, false},
	}
	for _, step := range steps {
		err := step.run()
		if (err != nil) != step.fail {
			t.Fatalf("%s: %v", step.name, err)
		}
		w.check(t, step.name)
	}
	st, _ := w.s.load(ctx)
	if st.DNS.Enabled || st.DNS.Passthrough || w.h.files[UnitPath] != "" {
		t.Fatalf("%+v", st.DNS)
	}
	if !slices.Equal(w.docker, []string{"1.1.1.1"}) || !slices.Equal(w.userDNS["rl1"], []string{"8.8.8.8"}) || !slices.Equal(w.userDNS["rl2"], []string{"4.4.4.4"}) {
		t.Fatalf("docker %v users %v", w.docker, w.userDNS)
	}
}

func TestCustomBridgeIsNotExternal(t *testing.T) {
	w := newWorld(t)
	w.state(t, dnsOn)
	ctx := t.Context()
	names := []string{"lan0"}
	refreshed := 0
	w.s.d.Bridges = func(context.Context) ([]string, error) { return names, nil }
	w.s.d.Firewall = func(context.Context) error { refreshed++; return nil }
	w.s.loadBridges(ctx)
	w.s.loadBridges(ctx)
	if refreshed != 1 {
		t.Fatalf("the firewall follows changes only: %d", refreshed)
	}
	if _, err := w.s.SavePolicy(ctx, "container:web", enforcePolicy(ModeEnforce)); err != nil {
		t.Fatal(err)
	}
	pol, _ := w.s.policyRules(ctx)
	if !strings.Contains(pol.rules, `oifname != "lan0"`) {
		t.Fatal(pol.rules)
	}
	st, _ := w.s.load(ctx)
	cfg, err := w.s.resolverConfig(ctx, st)
	if err != nil || !slices.Equal(cfg.Bridges, names) {
		t.Fatalf("%v %+v", err, cfg)
	}
	w.s.d.Bridges = func(context.Context) ([]string, error) { return nil, errHost }
	w.s.loadBridges(ctx)
	if !slices.Equal(w.s.tables.bridgeList(), names) {
		t.Fatal("a failed read must keep the known bridges")
	}
}

func TestDropConntrackOnce(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	w.state(t, func(st *stored) { dnsOn(st); st.Conn.PrevAcct = 0 })
	w.h.files[SysctlFile] = "net.netfilter.nf_conntrack_acct = 1\n"
	w.h.files[AcctPath] = "1\n"
	if err := w.s.dropConntrack(ctx); err != nil {
		t.Fatal(err)
	}
	if w.h.files[AcctPath] != "0\n" {
		t.Fatalf("accounting must go back to the value before the panel: %q", w.h.files[AcctPath])
	}
	if _, ok := w.h.files[SysctlFile]; ok {
		t.Fatal("the sysctl file must be gone")
	}
	if indexOf(w.h.calls, "delete chain inet "+resolver.NftTable+" output") < 0 {
		t.Fatalf("the UID marking chain must be removed: %q", w.h.calls)
	}
	st, _ := w.s.load(ctx)
	if !st.Conn.Enabled || !st.DNS.Enabled {
		t.Fatalf("cleanup must keep the features on: %+v", st)
	}
	calls := len(w.h.calls)
	w.h.files[AcctPath] = "1\n"
	if err := w.s.dropConntrack(ctx); err != nil {
		t.Fatal(err)
	}
	if len(w.h.calls) != calls || w.h.files[AcctPath] != "1\n" {
		t.Fatal("a second start must not touch the host again")
	}
}

func TestRootlessConnFindsUserDNSName(t *testing.T) {
	tb := newTables()
	tb.addAnswers([]resolver.Answer{{Workload: "rootless:rl1", Name: "api.test", IP: "9.9.9.9", TTL: 60, At: time.Now()}}, time.Now())
	if name, uncertain := tb.name("rootless:rl1/x", "9.9.9.9"); name != "api.test" || uncertain {
		t.Fatalf("%q %v", name, uncertain)
	}
	if name, uncertain := tb.name("container:web", "9.9.9.9"); name != "api.test" || !uncertain {
		t.Fatalf("another workload must get an uncertain name: %q %v", name, uncertain)
	}
}
