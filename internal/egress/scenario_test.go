package egress

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/resolver"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

type world struct {
	s          *Service
	h          *fakeHost
	st         *store.Store
	sock       string
	log        []string
	reloadErr  bool
	statusErr  bool
	docker     []string
	list       []containers.ContainerSummary
	failed     []string
	listErr    error
	servers    []string
	serversErr error
	users      []RootlessUser
	usersErr   error
	userDNS    map[string][]string
	dockerFail func(dns []string) error
	userFail   func(user string, dns []string) error
	mark       string
	markErr    error
	acks       []string
	ackErr     bool
	drain      resolver.Drain
	build      string
	loaded     string
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{h: &fakeHost{files: map[string]string{}}, userDNS: map[string][]string{}}
	w.h.log = &w.log
	st := storetest.Open(t)
	w.st = st
	w.sock = filepath.Join(t.TempDir(), "c.sock")
	var lc net.ListenConfig
	l, err := lc.Listen(t.Context(), "unix", w.sock)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(rw http.ResponseWriter, _ *http.Request) {
		if w.statusErr {
			http.Error(rw, "down", http.StatusInternalServerError)
			return
		}
		build := w.build
		if build == "" {
			build = resolver.Build()
		}
		_ = json.NewEncoder(rw).Encode(resolver.Status{Running: true, Build: build})
	})
	mux.HandleFunc("POST /reload", func(rw http.ResponseWriter, _ *http.Request) {
		w.h.mu.Lock()
		defer w.h.mu.Unlock()
		w.log = append(w.log, "reload")
		if w.reloadErr {
			http.Error(rw, "bad", http.StatusUnprocessableEntity)
			return
		}
		if b, err := os.ReadFile(w.s.configPath()); err == nil {
			w.loaded = string(b)
		}
		rw.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /clear", func(rw http.ResponseWriter, _ *http.Request) {
		if w.statusErr {
			http.Error(rw, "down", http.StatusInternalServerError)
			return
		}
		rw.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /drain", func(rw http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(rw).Encode(w.drain)
	})
	mux.HandleFunc("POST /drain/{seq}/ack", func(rw http.ResponseWriter, r *http.Request) {
		w.acks = append(w.acks, r.PathValue("seq"))
		if w.ackErr {
			http.Error(rw, "down", http.StatusInternalServerError)
			return
		}
		rw.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /raw", func(rw http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(rw).Encode([]resolver.RawQuery{
			{Workload: "unknown", Name: "old.test", Source: "172.17.0.2"},
			{Workload: "host", Name: "new.test"},
		})
	})
	mux.HandleFunc("POST /sets/restore", func(rw http.ResponseWriter, _ *http.Request) {
		w.h.mu.Lock()
		defer w.h.mu.Unlock()
		w.log = append(w.log, "restore")
		rw.WriteHeader(http.StatusNoContent)
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	w.servers = []string{"10.253.0.1"}
	w.s = w.service(t.TempDir())
	w.list = []containers.ContainerSummary{{ID: "a", Name: "web", Runtime: "docker", State: "running", Networks: []containers.ContainerNetworkItem{{IP: "172.17.0.2"}}}}
	w.s.tables.setContainers(w.list, time.Now())
	return w
}

func (w *world) service(data string) *Service {
	return &Service{
		ctl: resolver.NewClient(w.sock), wake: make(chan struct{}, 1), tables: newTables(), buf: newBuffer(), now: time.Now,
		hostNet: func(...string) ([]netip.Addr, []netip.Prefix) {
			return []netip.Addr{netip.MustParseAddr("192.168.1.5"), netip.MustParseAddr("172.17.0.1")}, []netip.Prefix{netip.MustParsePrefix("172.17.0.0/16"), netip.MustParsePrefix("172.18.0.0/16")}
		},
		probe: func(context.Context, string) error { return nil },
		d: Deps{
			Store: w.st, Host: w.h, Data: data, Drift: drift.New(),
			Binary: func() (string, error) { return os.Executable() },
			Containers: func(context.Context) (containers.Inventory, error) {
				return containers.Inventory{Items: w.list, Failed: w.failed}, w.listErr
			},
			Servers: func(context.Context, containers.ContainerSummary) ([]string, error) {
				return w.servers, w.serversErr
			},
			DockerDNS: func(context.Context) ([]string, bool, error) { return w.docker, true, nil },
			SetDocker: func(_ context.Context, dns []string, _ bool, _ func(string)) error {
				if w.dockerFail != nil {
					return w.dockerFail(dns)
				}
				w.docker = dns
				return nil
			},
			Users:   func(context.Context) ([]RootlessUser, error) { return w.users, w.usersErr },
			UserDNS: func(_ context.Context, user string) ([]string, error) { return w.userDNS[user], nil },
			SetUserDNS: func(_ context.Context, user string, dns []string, _ bool) error {
				w.userDNS[user] = dns
				if w.userFail != nil {
					return w.userFail(user, dns)
				}
				return nil
			},
			DaemonMark: func(context.Context, string) (string, error) { return "1" + w.mark, w.markErr },
		},
	}
}

func (w *world) state(t *testing.T, fn func(st *stored)) {
	t.Helper()
	st := defaults()
	st.DNSConfig.Upstreams = []string{"192.168.1.1"}
	fn(&st)
	if err := w.s.save(t.Context(), st); err != nil {
		t.Fatal(err)
	}
}

func dnsOn(st *stored) {
	st.DNS.Enabled, st.DNS.Subnet, st.Conn.Enabled = true, "10.253.0.0/24", true
}

func enforcePolicy(mode string) OutboundPolicyInput {
	return OutboundPolicyInput{Mode: mode, Domains: []string{"ok.test"}, CIDRs: []string{}}
}

func indexOf(list []string, sub string) int {
	return slices.IndexFunc(list, func(v string) bool { return strings.Contains(v, sub) })
}

func TestSecondEnableKeepsPreviousDocker(t *testing.T) {
	w := newWorld(t)
	w.docker = []string{"10.253.0.1"}
	w.state(t, func(st *stored) { dnsOn(st); st.DNS.PrevDocker = []string{"1.1.1.1"} })
	if err := w.s.enableDNS(t.Context(), OutboundDNSApply{Enable: true}, func(string) {}); err != nil {
		t.Fatal(err)
	}
	st, _ := w.s.load(t.Context())
	if !slices.Equal(st.DNS.PrevDocker, []string{"1.1.1.1"}) {
		t.Fatalf("the saved Docker DNS was lost: %v", st.DNS.PrevDocker)
	}
}

func TestFailedEnableKeepsPassthroughResolver(t *testing.T) {
	w := newWorld(t)
	w.state(t, func(st *stored) {
		st.DNS.Passthrough, st.DNS.Subnet, st.DNS.PrevDocker = true, "10.253.0.0/24", []string{"1.1.1.1"}
	})
	w.statusErr = true
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if err := w.s.enableDNS(ctx, OutboundDNSApply{Enable: true, Subnet: "10.253.0.0/24"}, func(string) {}); err == nil {
		t.Fatal("expected a failure")
	}
	if w.h.files[UnitPath] == "" {
		t.Fatal("running containers still use the resolver, the unit must stay")
	}
	st, _ := w.s.load(t.Context())
	if !st.DNS.Passthrough || st.DNS.Enabled {
		t.Fatalf("state changed: %+v", st.DNS)
	}
}

func TestEnforceBlocksTurningThingsOff(t *testing.T) {
	w := newWorld(t)
	w.state(t, dnsOn)
	ctx := t.Context()
	if _, err := w.s.SavePolicy(ctx, "container:web", enforcePolicy(ModeEnforce)); err != nil {
		t.Fatal(err)
	}
	dns, err := w.s.PlanDNS(ctx, OutboundDNSApply{})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := w.s.PlanConn(ctx, OutboundConnApply{})
	if err != nil {
		t.Fatal(err)
	}
	if len(dns.Blockers) != 1 || dns.Blockers[0].Code != "dns_enforce" || dns.Blockers[0].Args[0] != "container:web" {
		t.Fatalf("%+v", dns.Blockers)
	}
	if len(conn.Blockers) != 1 || conn.Blockers[0].Code != "conn_enforce" {
		t.Fatalf("%+v", conn.Blockers)
	}
	if err := w.s.DeletePolicy(ctx, "container:web"); err != nil {
		t.Fatal(err)
	}
	if dns, err = w.s.PlanDNS(ctx, OutboundDNSApply{}); err != nil || len(dns.Blockers) != 0 {
		t.Fatalf("%v %+v", err, dns)
	}
}

func TestPolicyAppliesInOrder(t *testing.T) {
	w := newWorld(t)
	w.state(t, dnsOn)
	if _, err := w.s.SavePolicy(t.Context(), "container:web", enforcePolicy(ModeEnforce)); err != nil {
		t.Fatal(err)
	}
	sets, reload, rules := indexOf(w.log, "add set"), indexOf(w.log, "reload"), indexOf(w.log, "add rule")
	if sets < 0 || reload < sets || rules < reload {
		t.Fatalf("sets must exist before the resolver fills them, and rules must come last: %q", w.log)
	}
	if strings.Contains(w.log[sets], "add rule") {
		t.Fatal("the first step must not add drop rules")
	}
	if !strings.Contains(w.h.files[w.s.nftPath()], "add rule") {
		t.Fatal("the script must be kept for the next boot")
	}
	if err := w.s.DeletePolicy(t.Context(), "container:web"); err != nil {
		t.Fatal(err)
	}
	if _, ok := w.h.files[w.s.nftPath()]; ok {
		t.Fatal("nothing to restore at boot any more")
	}
}

func TestSavePolicyRollsBack(t *testing.T) {
	w := newWorld(t)
	w.state(t, dnsOn)
	ctx := t.Context()
	if _, err := w.s.SavePolicy(ctx, "container:web", enforcePolicy(ModeReport)); err != nil {
		t.Fatal(err)
	}
	w.reloadErr = true
	if _, err := w.s.SavePolicy(ctx, "container:web", enforcePolicy(ModeEnforce)); err == nil {
		t.Fatal("expected a failure")
	}
	list, _ := w.s.policies(ctx)
	if len(list) != 1 || list[0].Mode != ModeReport {
		t.Fatalf("the old policy must come back: %+v", list)
	}
	w.reloadErr = false
	if err := w.s.pushConfig(ctx); err != nil {
		t.Fatal(err)
	}
	if w.log[len(w.log)-1] != "reload" {
		t.Fatalf("a failed reload must be retried: %q", w.log)
	}
}

func TestPoliciesWithDNSOff(t *testing.T) {
	w := newWorld(t)
	w.state(t, func(*stored) {})
	ctx := t.Context()
	row := db.UpsertEgressPolicyParams{ID: "p", NodeID: store.LocalNode, Workload: "container:web", Mode: ModeReport, Domains: "[]", Cidrs: "[]", UpdatedAt: store.Now()}
	if err := w.s.d.Store.Q.UpsertEgressPolicy(ctx, row); err != nil {
		t.Fatal(err)
	}
	if err := w.s.DeletePolicy(ctx, "container:web"); err != nil {
		t.Fatalf("removing a policy with everything off must work: %v", err)
	}
	if indexOf(w.log, "add table") >= 0 || indexOf(w.log, "reload") >= 0 {
		t.Fatalf("nothing may touch the host: %q", w.log)
	}
}

func TestLeftoverSetsAreRemoved(t *testing.T) {
	w := newWorld(t)
	w.state(t, dnsOn)
	keep := setName("container:web")
	w.h.sets = `{"nftables":[{"set":{"name":"` + keep + `4","table":"ingrest-egress"}},{"set":{"name":"allow_old_4","table":"ingrest-egress"}},{"set":{"name":"deny_old_4","table":"ingrest-egress"}},{"set":{"name":"allow_x","table":"ingrest"}},{"set":{"name":"allowlist4","table":"ingrest-egress"}}]}`
	if _, err := w.s.SavePolicy(t.Context(), "container:web", enforcePolicy(ModeEnforce)); err != nil {
		t.Fatal(err)
	}
	got := w.log[indexOf(w.log, "add rule")]
	for _, want := range []string{"delete set inet ingrest-egress allow_old_4", "delete set inet ingrest-egress deny_old_4"} {
		if !strings.Contains(got, want) {
			t.Fatal(got)
		}
	}
	for _, not := range []string{keep + "4\n", "allow_x", "allowlist4"} {
		if strings.Contains(got, "delete set inet ingrest-egress "+not) {
			t.Fatal(got)
		}
	}
}

func TestStoppedWorkloadKeepsItsSets(t *testing.T) {
	w := newWorld(t)
	w.state(t, dnsOn)
	ctx := t.Context()
	if _, err := w.s.SavePolicy(ctx, "container:web", enforcePolicy(ModeEnforce)); err != nil {
		t.Fatal(err)
	}
	w.s.tables.setContainers(nil, time.Now())
	pol, err := w.s.policyRules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(pol.sets, "add set") || pol.rules != "" {
		t.Fatalf("the resolver may still add to the sets: %+v", pol)
	}
}

func TestUnloadedTablesKeepRules(t *testing.T) {
	w := newWorld(t)
	w.state(t, dnsOn)
	w.s.tables = newTables()
	if err := w.s.applyNft(t.Context()); err != nil {
		t.Fatal(err)
	}
	if indexOf(w.log, "flush chain") >= 0 {
		t.Fatal("without the container list the running rules must stay")
	}
}

func TestLongWorkloadFitsComment(t *testing.T) {
	w := newWorld(t)
	w.state(t, dnsOn)
	name := strings.Repeat("a", 180)
	w.list[0].Name = name
	w.s.tables.setContainers(w.list, time.Now())
	if _, err := w.s.SavePolicy(t.Context(), "container:"+name, enforcePolicy(ModeEnforce)); err != nil {
		t.Fatal(err)
	}
	if got := w.log[indexOf(w.log, "add rule")]; strings.Contains(got, "comment \"container:") {
		t.Fatal(got)
	}
}

func TestHostNetworkHasNoPolicy(t *testing.T) {
	w := newWorld(t)
	w.state(t, dnsOn)
	w.list[0].HostNetwork = true
	_, err := w.s.SavePolicy(t.Context(), "container:web", enforcePolicy(ModeReport))
	var fe *fielderr.Error
	if !errors.As(err, &fe) || fe.Field != "workload" {
		t.Fatalf("got %v", err)
	}
}

func TestNoDNSFindingOnlyForResolverUsers(t *testing.T) {
	w := newWorld(t)
	w.state(t, dnsOn)
	ctx := t.Context()
	st, _ := w.s.load(ctx)
	found := func(names ...string) []Finding {
		out := []Finding{{Kind: FindingNew, Workload: "container:web", Target: "x"}}
		for _, n := range names {
			out = append(out, Finding{Kind: FindingNoDNS, Workload: n, Target: "x"})
		}
		return out
	}
	w.s.started = time.Now()
	if got := w.s.keepResolved(ctx, st, found("container:web")); len(got) != 1 {
		t.Fatalf("right after a restart nothing is known about names: %+v", got)
	}
	w.s.started = time.Now().Add(-2 * answerWindow)
	if got := w.s.keepResolved(ctx, st, found("container:web")); len(got) != 2 {
		t.Fatalf("%+v", got)
	}
	if got := w.s.keepResolved(ctx, st, found(WorkloadHost)); len(got) != 1 {
		t.Fatalf("the host does not use the resolver here: %+v", got)
	}
	st.DNS.Host = true
	if got := w.s.keepResolved(ctx, st, found(WorkloadHost)); len(got) != 2 {
		t.Fatalf("%+v", got)
	}
	w.servers = []string{"1.1.1.1"}
	if got := w.s.keepResolved(ctx, st, found("container:web")); len(got) != 1 {
		t.Fatalf("a container that has not picked the resolver up: %+v", got)
	}
	w.list = append(w.list, containers.ContainerSummary{ID: "b", Name: "app", Runtime: "docker@alice", State: "running"})
	if got := w.s.keepResolved(ctx, st, found("rootless:alice/app")); len(got) != 1 {
		t.Fatalf("a rootless container that bypasses the resolver: %+v", got)
	}
	if got := w.s.keepResolved(ctx, st, found("rootless:alice/db")); len(got) != 2 {
		t.Fatalf("one bypassing container must not hide the other containers of its user: %+v", got)
	}
	w.servers = []string{"10.253.0.1"}
	if got := w.s.keepResolved(ctx, st, found("rootless:alice/app")); len(got) != 2 {
		t.Fatalf("%+v", got)
	}
}

func TestDisableClearsDrift(t *testing.T) {
	w := newWorld(t)
	w.state(t, func(st *stored) { dnsOn(st); st.DNS.PrevDocker = []string{"1.1.1.1"} })
	w.s.d.Drift.Set(drift.Item{Key: "egress.unit", Code: "dns_stopped", At: time.Now()})
	if err := w.s.disableDNS(t.Context(), OutboundDNSApply{}, func(string) {}); err != nil {
		t.Fatal(err)
	}
	if len(w.s.d.Drift.List()) != 0 {
		t.Fatal(w.s.d.Drift.List())
	}
}

func TestRawQueriesNewestFirstAndAttributed(t *testing.T) {
	w := newWorld(t)
	w.state(t, func(st *stored) { dnsOn(st); st.DNSConfig.LogRaw = true })
	got, _, err := w.s.RawQueries(t.Context(), Filter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Name != "new.test" || got[1].Workload != "container:web" {
		t.Fatalf("%+v", got)
	}
	if got, _, _ = w.s.RawQueries(t.Context(), Filter{Query: "OLD", Limit: 10}); len(got) != 1 || got[0].Name != "old.test" {
		t.Fatalf("%+v", got)
	}
	if got, _, _ = w.s.RawQueries(t.Context(), Filter{Workload: "container:web"}); len(got) != 1 {
		t.Fatalf("%+v", got)
	}
	w.state(t, func(st *stored) { dnsOn(st) })
	if got, _, _ = w.s.RawQueries(t.Context(), Filter{}); len(got) != 0 {
		t.Fatalf("the log is off: %+v", got)
	}
}

func TestSavingSettingsWakesTheLoop(t *testing.T) {
	w := newWorld(t)
	w.state(t, func(*stored) {})
	if _, err := w.s.SaveConn(t.Context(), OutboundConnSettings{Retention: 30, LearnDays: 1}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-w.s.wake:
	default:
		t.Fatal("the loop keeps the old settings otherwise")
	}
}

func TestStaleBinaryRestartsResolver(t *testing.T) {
	w := newWorld(t)
	w.state(t, dnsOn)
	st, _ := w.s.load(t.Context())
	unit, _, _ := w.s.unit()
	w.h.files[UnitPath] = string(unit)
	if err := w.s.ensureUnit(t.Context(), st); err != nil {
		t.Fatal(err)
	}
	if indexOf(w.h.calls, "restart") >= 0 {
		t.Fatalf("same build must only reload: %q", w.h.calls)
	}
}

func TestRawPollingKeepsTheShownListWhole(t *testing.T) {
	t0 := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	row := func(i int) resolver.RawQuery {
		return resolver.RawQuery{At: t0.Add(time.Duration(i) * time.Second), Name: fmt.Sprintf("n%d.test", i)}
	}
	all := func(*resolver.RawQuery) bool { return true }
	var ring []resolver.RawQuery
	var shown []resolver.RawQuery
	poll := func(limit int) {
		after := time.Time{}
		if len(shown) > 0 {
			after = shown[0].At
		}
		got, reset := pickRaw(ring, after, limit, all)
		if reset {
			shown = got
		} else {
			shown = append(got, shown...)
		}
		if len(shown) > limit {
			shown = shown[:limit]
		}
		want := []resolver.RawQuery{}
		for _, r := range slices.Backward(ring) {
			if len(want) == limit {
				break
			}
			want = append(want, r)
		}
		if !slices.Equal(shown, want) {
			t.Fatalf("ring %d rows, shown %v, want %v", len(ring), shown, want)
		}
	}
	steps := []func(){
		func() {},
		func() { ring = append(ring, row(1), row(2)) },
		func() {},
		func() { ring = append(ring, row(3)) },
		func() { ring = nil },
		func() {},
		func() { ring = append(ring, row(4)) },
		func() { ring = append(ring, row(5), row(6), row(7), row(8), row(9)) },
		func() { ring = ring[3:] },
		func() { ring = append(ring[2:], row(10), row(11)) },
		func() { ring = []resolver.RawQuery{row(20)} },
	}
	for _, step := range steps {
		step()
		poll(3)
	}
}

func TestResolverHelperSequence(t *testing.T) {
	w := newWorld(t)
	w.state(t, dnsOn)
	st, _ := w.s.load(t.Context())
	var installed string
	var helperErr error
	w.s.d.Helper = func(dir string) (string, error) {
		if helperErr != nil {
			return "", helperErr
		}
		installed = filepath.Join(dir, "ingrest-dns")
		return installed, nil
	}
	if err := os.MkdirAll(w.s.helperDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	writeHelper := func(body string, at time.Time) {
		t.Helper()
		p := filepath.Join(w.s.helperDir(), "ingrest-dns")
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
	panel, _ := os.Executable()
	step := func(name, exec string, restart bool) {
		t.Helper()
		w.h.calls = nil
		if err := w.s.ensureUnit(t.Context(), st); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		unit := w.h.files[UnitPath]
		if !strings.Contains(unit, "ExecStart="+exec+" --config ") {
			t.Fatalf("%s: unit runs\n%s\nwant %s", name, unit, exec)
		}
		if !strings.Contains(unit, "GOMEMLIMIT=64MiB") {
			t.Fatalf("%s: memory limit\n%s", name, unit)
		}
		if got := indexOf(w.h.calls, "restart") >= 0; got != restart {
			t.Fatalf("%s: restart %v, want %v: %q", name, got, restart, w.h.calls)
		}
	}
	t0 := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	helper := filepath.Join(w.s.helperDir(), "ingrest-dns")

	writeHelper("v1", t0)
	step("first start uses the small binary", helper, true)
	w.build = resolver.FileBuild(helper)
	step("same binary only reloads", helper, false)
	writeHelper("v2 with a fix", t0.Add(time.Hour))
	step("a new helper after a panel update restarts it", helper, true)
	w.build = resolver.FileBuild(helper)
	step("settled again", helper, false)
	helperErr = errors.New("embedded resolver is built for EM_AARCH64, not amd64")
	w.build = resolver.Build()
	step("a broken helper falls back to the panel binary", panel+" dns-proxy", true)
	step("fallback is stable", panel+" dns-proxy", false)
	helperErr = nil
	step("helper back", helper, true)
	if err := w.s.removeUnit(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	if _, ok := w.h.files[UnitPath]; ok {
		t.Fatal("unit kept after disable")
	}
	if !slices.Contains(w.h.removed, helper) {
		t.Fatalf("helper not removed on disable: %q", w.h.removed)
	}
}

func TestHostDNSReplacesOtherServers(t *testing.T) {
	w := newWorld(t)
	w.state(t, func(st *stored) { dnsOn(st); st.DNS.Host = true })
	restarts := func() int {
		n := 0
		for _, c := range w.h.calls {
			if strings.Contains(c, "restart systemd-resolved") {
				n++
			}
		}
		return n
	}
	check := func(step string, wantRestarts int) {
		t.Helper()
		body := w.h.files[ResolvedCfg]
		want := "[Resolve]\nDNS=\nDNS=10.253.0.1\nFallbackDNS=\nDomains=~.\n"
		if body != want {
			t.Fatalf("%s: drop-in\n%s\nwant\n%s", step, body, want)
		}
		if got := restarts(); got != wantRestarts {
			t.Fatalf("%s: resolved restarted %d times, want %d: %q", step, got, wantRestarts, w.h.calls)
		}
	}
	w.h.files[ResolvedCfg] = "[Resolve]\nDNS=10.253.0.1\nDomains=~.\n"
	w.restartPanel(t)
	check("old drop-in that only appended the resolver", 1)
	w.restartPanel(t)
	check("second panel start", 1)
	w.state(t, func(st *stored) { dnsOn(st); st.DNS.Host = false })
	w.restartPanel(t)
	check("host capture off is not touched by the panel start", 1)
}
