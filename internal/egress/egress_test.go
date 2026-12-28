package egress

import (
	"context"
	"errors"
	"maps"
	"net/netip"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/resolver"
)

func testTables() *tables {
	t := newTables()
	web := containers.ContainerSummary{Name: "web", Runtime: "docker", State: "running", Networks: []containers.ContainerNetworkItem{{IP: "172.17.0.2"}}}
	db := containers.ContainerSummary{Name: "db-1", Stack: "shop", Service: "db", Runtime: "docker", State: "running", Networks: []containers.ContainerNetworkItem{{IP: "172.18.0.2"}}}
	rl := containers.ContainerSummary{Name: "x", Runtime: "docker@rl1", State: "running", Networks: []containers.ContainerNetworkItem{{IP: "172.17.0.9"}}}
	t.setContainers([]containers.ContainerSummary{web, db, rl}, time.Now())
	return t
}

func TestBufferRestoreMerges(t *testing.T) {
	b := newBuffer()
	k := destKey{workload: "w", binary: "/usr/bin/curl"}
	b.addFlow(k)
	b.addStat(resolver.Stat{StatKey: resolver.StatKey{Workload: "w", Name: "a"}, Count: 2})
	d, n := b.take()
	b.addFlow(k)
	b.restore(d, n)
	d, n = b.take()
	if d[k].conns != 2 || n[nameKey{"w", "a"}].queries != 2 {
		t.Fatalf("%+v %+v", d[k], n)
	}
}

func TestGoneContainerKeepsItsIP(t *testing.T) {
	tb := testTables()
	now := time.Now()
	tb.setContainers(nil, now)
	if tb.attribute(WorkloadUnknown, "172.17.0.2") != "container:web" {
		t.Fatal("a stopped container must stay attributable for a while")
	}
	if _, ok := tb.clients()["172.17.0.2"]; ok {
		t.Fatal("a stopped container is not a live client")
	}
	tb.setContainers(nil, now.Add(ipGrace+time.Second))
	tb.setContainers(nil, now.Add(ipGrace+2*time.Second))
	if tb.attribute(WorkloadUnknown, "172.17.0.2") != WorkloadUnknown {
		t.Fatal("the address must be forgotten after the grace period")
	}
}

func TestJoinPrefersOwnWorkload(t *testing.T) {
	tb := testTables()
	now := time.Now()
	tb.addAnswers([]resolver.Answer{{Workload: "a", IP: "1.1.1.1", Name: "a.test", At: now}, {Workload: "b", IP: "2.2.2.2", Name: "b.test", At: now}}, now)
	if n, u := tb.name("a", "1.1.1.1"); n != "a.test" || u {
		t.Fatal(n, u)
	}
	if n, u := tb.name("a", "2.2.2.2"); n != "b.test" || !u {
		t.Fatal(n, u)
	}
	if n, _ := tb.name("a", "3.3.3.3"); n != "" {
		t.Fatal(n)
	}
	tb.addAnswers(nil, now.Add(2*answerWindow))
	if n, _ := tb.name("a", "1.1.1.1"); n != "" {
		t.Fatal("old answers must expire")
	}
	tb.addAnswers([]resolver.Answer{{Workload: "a", IP: "4.4.4.4", Name: "long.test", TTL: 6 * 3600, At: now}}, now)
	tb.addAnswers(nil, now.Add(2*answerWindow))
	if n, _ := tb.name("a", "4.4.4.4"); n != "long.test" {
		t.Fatal("an answer lives as long as its TTL")
	}
	tb.addAnswers([]resolver.Answer{{Workload: "a", IP: "4.4.4.4", Name: "long.test", TTL: 30 * 24 * 3600, At: now}}, now)
	tb.addAnswers(nil, now.Add(answerMax+time.Minute))
	if n, _ := tb.name("a", "4.4.4.4"); n != "" {
		t.Fatal("long TTLs are capped")
	}
}

func TestAllocUsers(t *testing.T) {
	p := netip.MustParsePrefix("10.253.0.0/24")
	got, _ := allocUsers(p, map[string]string{"b": "10.253.0.2"}, []RootlessUser{{Name: "a"}, {Name: "b"}, {Name: "c"}})
	if got["b"] != "10.253.0.2" || got["a"] != "10.253.0.3" || got["c"] != "10.253.0.4" {
		t.Fatal(got)
	}
	small := netip.MustParsePrefix("10.253.0.0/30")
	if got, err := allocUsers(small, nil, []RootlessUser{{Name: "a"}, {Name: "b"}, {Name: "c"}, {Name: "d"}, {Name: "e"}}); err == nil || len(got) >= 5 {
		t.Fatal("allocation must stop at the end of the subnet", got)
	}
}

func TestSettings(t *testing.T) {
	d := defaults().DNSConfig
	if err := d.normalize(); err == nil {
		t.Fatal("no upstreams must fail")
	}
	for _, u := range []string{"1.1.1.1", "tls://dns.example", "https://dns.example/dns-query", "quic://dns.example", "1.1.1.1:5353"} {
		d.Upstreams = []string{u}
		if err := d.normalize(); err != nil {
			t.Fatal(u, err)
		}
	}
	for _, u := range []string{"ftp://x", "dns.example", "tls://", "tls://a b"} {
		d.Upstreams = []string{u}
		if err := d.normalize(); err == nil {
			t.Fatal(u)
		}
	}
	c := OutboundConnSettings{Retention: 3, LearnDays: 7}
	if err := c.normalize(); err == nil {
		t.Fatal("learning longer than retention never ends")
	}
	p := netip.MustParsePrefix("10.253.0.0/24")
	for _, u := range []string{"10.253.0.1", "udp://10.253.0.7", "10.253.0.1:53"} {
		if !loopsBack(u, p, false) {
			t.Fatal(u)
		}
	}
	if loopsBack("127.0.0.53", p, false) || !loopsBack("127.0.0.53", p, true) || loopsBack("127.0.0.1:5353", p, true) || loopsBack("tls://dns.quad9.net", p, true) {
		t.Fatal("stub")
	}
	for _, c := range []string{"10.253.0.0/15", "10.253.0.0/30", "8.8.8.0/24", "fd00::/64", "bad"} {
		if _, err := parseSubnet(c); err == nil {
			t.Fatal(c)
		}
	}
}

func TestCategory(t *testing.T) {
	for name, want := range map[string]string{"o1.ingest.sentry.io": "telemetry", "api.stripe.com": "payments", "pool.supportxmr.com": "mining", "cdn.example.cloudfront.net": "cdn", "example.com": ""} {
		if got := Category(name); got != want {
			t.Fatal(name, got)
		}
	}
}

func TestSuspiciousName(t *testing.T) {
	if !suspiciousName("a8f3k29dj4h1x7z0q5w2e6r9t.evil.test") {
		t.Fatal("random label")
	}
	for _, n := range []string{"www.example.com", "very-long-but-normal-service-name.example.com", "registry-1.docker.io"} {
		if suspiciousName(n) {
			t.Fatal(n)
		}
	}
}

func TestPolicyAllows(t *testing.T) {
	p := OutboundPolicy{Domains: []string{"api.test", "*.cdn.test"}, CIDRs: []string{"10.0.0.0/8", "1.2.3.4"}}
	ip := netip.MustParseAddr("8.8.8.8")
	for h, want := range map[string]bool{"api.test": true, "x.cdn.test": true, "cdn.test": true, "xcdn.test": false, "other.test": false, "": false} {
		if p.allows(h, ip) != want {
			t.Fatal(h)
		}
	}
	if !p.allows("", netip.MustParseAddr("10.1.1.1")) || !p.allows("", netip.MustParseAddr("1.2.3.4")) {
		t.Fatal("cidrs")
	}
}

func TestNftScriptKeepsDynamicSets(t *testing.T) {
	got := nftScript("add set inet ingrest-egress x4 { type ipv4_addr; flags timeout; }\n", "add rule x\n")
	if !strings.Contains(got, "add rule x") || strings.Contains(got, "ct mark") || strings.Contains(got, " output ") {
		t.Fatal(got)
	}
	if strings.Contains(got, "delete table") || strings.Contains(got, "flush set inet ingrest-egress x4") {
		t.Fatal("re-applying must not drop addresses the resolver added")
	}
}

type fakeHost struct {
	mu       sync.Mutex
	files    map[string]string
	calls    []string
	sets     string
	log      *[]string
	inactive bool
	fail     func(call string) error
	runFail  func(call string) error
	removed  []string
}

func (f *fakeHost) failed(call string) error {
	if f.fail != nil {
		return f.fail(call)
	}
	return nil
}

func (f *fakeHost) ReadFile(p string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if v, ok := f.files[p]; ok {
		return []byte(v), nil
	}
	return nil, os.ErrNotExist
}

func (f *fakeHost) WriteFile(p string, d []byte, _ os.FileMode) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[p] = string(d)
	return nil
}

func (f *fakeHost) RemoveFile(p string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = append(f.removed, p)
	delete(f.files, p)
	return nil
}

func (f *fakeHost) ListDir(dir string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for p := range f.files {
		if d, n := path.Split(p); strings.TrimSuffix(d, "/") == dir {
			out = append(out, n)
		}
	}
	if len(out) == 0 {
		return nil, os.ErrNotExist
	}
	return out, nil
}

func (f *fakeHost) Systemctl(_ context.Context, a ...string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "systemctl "+strings.Join(a, " "))
	return f.failed("systemctl " + strings.Join(a, " "))
}

func (f *fakeHost) UnitActive(_ context.Context, u string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.files[UnitPath] != "" && u == Unit && !f.inactive
}

func (f *fakeHost) Run(_ context.Context, n string, a ...string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, n+" "+strings.Join(a, " "))
	if n == "systemd-detect-virt" {
		return errors.New("none")
	}
	if f.runFail != nil {
		return f.runFail(n + " " + strings.Join(a, " "))
	}
	return nil
}

func (f *fakeHost) Nft(_ context.Context, s string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "nft "+s)
	if f.log != nil {
		*f.log = append(*f.log, "nft "+s)
	}
	return f.failed("nft " + s)
}

func (f *fakeHost) NftOutput(_ context.Context, a ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if slices.Equal(a, []string{"-j", "-t", "list", "sets", "inet", resolver.NftTable}) {
		return []byte(f.sets), nil
	}
	return nil, nil
}

func TestStaleDaemons(t *testing.T) {
	marks := map[string]string{"docker": "100", "docker@rl1": "200"}
	s := &Service{d: Deps{
		DaemonMark: func(_ context.Context, r string) (string, error) { return marks[r], nil },
		Users:      func(context.Context) ([]RootlessUser, error) { return []RootlessUser{{Name: "rl1", UID: 1000}}, nil },
	}}
	var st stored
	users := []RootlessUser{{Name: "rl1", UID: 1000}}
	s.markStale(context.Background(), &st, users, true, false)
	if got := s.staleDaemons(context.Background(), st); len(got) != 1 || got[0] != "docker@rl1" {
		t.Fatalf("restarted root daemon reported: %v", got)
	}
	s.markStale(context.Background(), &st, users, false, false)
	if got := s.staleDaemons(context.Background(), st); len(got) != 2 {
		t.Fatalf("got %v", got)
	}
	marks["docker"] = "101"
	if got := s.staleDaemons(context.Background(), st); len(got) != 1 || got[0] != "docker@rl1" {
		t.Fatalf("restart not noticed: %v", got)
	}
	st.DNS.Stale["docker@gone"] = "1"
	if got := s.staleDaemons(context.Background(), st); len(got) != 1 {
		t.Fatalf("removed user kept: %v", got)
	}
}

func TestDeniedAddrs(t *testing.T) {
	got, err := deniedAddrs([]byte(`{"nftables":[{"metainfo":{"version":"1.1.3"}},{"set":{"name":"deny_x_4","elem":[{"elem":{"val":"93.184.216.34","timeout":3600,"expires":3590}},"1.1.1.1"]}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].String() != "93.184.216.34" || got[1].String() != "1.1.1.1" {
		t.Fatalf("got %v", got)
	}
	if none, err := deniedAddrs([]byte(`{"nftables":[{"set":{"name":"deny_x_4"}}]}`)); err != nil || len(none) != 0 {
		t.Fatalf("empty set: %v %v", none, err)
	}
}

func TestOutsidePolicyCoversKnownDestinations(t *testing.T) {
	k := destKey{workload: "container:web", ip: netip.MustParseAddr("93.184.216.34"), port: 443, proto: "tcp"}
	policies := map[string]OutboundPolicy{"container:web": {Mode: ModeReport, Domains: []string{"good.example"}}}
	if got := outsidePolicy(k, "bad.example", policies, time.Now()); len(got) != 1 || got[0].Target != "bad.example:443" {
		t.Fatalf("got %v", got)
	}
	if got := outsidePolicy(k, "good.example", policies, time.Now()); len(got) != 0 {
		t.Fatalf("allowed name flagged: %v", got)
	}
	if got := outsidePolicy(k, "bad.example", nil, time.Now()); len(got) != 0 {
		t.Fatalf("no policy flagged: %v", got)
	}
}

func TestFindingsAreDeduplicated(t *testing.T) {
	s := &Service{}
	first, second := time.Now().Add(-time.Minute), time.Now()
	s.addFindings([]Finding{{Kind: FindingBlock, Workload: "w", Target: "t", At: first}})
	s.addFindings([]Finding{{Kind: FindingBlock, Workload: "w", Target: "t", At: second}, {Kind: FindingNew, Workload: "w", Target: "t", At: second}})
	if len(s.findings) != 2 || !s.findings[0].At.Equal(second) {
		t.Fatalf("got %+v", s.findings)
	}
}

func TestConnStopRemovesTable(t *testing.T) {
	h := &fakeHost{files: map[string]string{}}
	s := &Service{d: Deps{Host: h}, tables: newTables()}
	if err := s.stopConn(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(h.calls, "|"), "add table inet ingrest-egress\ndelete table inet ingrest-egress") {
		t.Fatal(h.calls)
	}
	if _, ok := h.files[AcctPath]; ok {
		t.Fatal("connection tracking must not touch conntrack accounting any more")
	}
}

func TestDNSRoutes(t *testing.T) {
	base := func(routes ...OutboundDNSRoute) *OutboundDNSSettings {
		return &OutboundDNSSettings{Upstreams: []string{"1.1.1.1"}, Fallback: []string{"9.9.9.9"}, Bootstrap: []string{"9.9.9.9"}, Retention: 30, Routes: routes}
	}
	ok := base(OutboundDNSRoute{Domain: " Tail.TS.net. ", Upstreams: []string{MagicDNS}})
	if err := ok.normalize(); err != nil || ok.Routes[0].Domain != "tail.ts.net" {
		t.Fatalf("%v %+v", err, ok.Routes)
	}
	var fe *fielderr.Error
	for field, bad := range map[string]OutboundDNSRoute{
		"routes[0].domain":       {Domain: ".", Upstreams: []string{MagicDNS}},
		"routes[0].upstreams":    {Domain: "a.b"},
		"routes[0].upstreams[0]": {Domain: "a.b", Upstreams: []string{"not an ip"}},
	} {
		if err := base(bad).normalize(); !errors.As(err, &fe) || fe.Field != field {
			t.Fatalf("%s: %v", field, err)
		}
	}
	twice := base(OutboundDNSRoute{Domain: "a.b", Upstreams: []string{MagicDNS}}, OutboundDNSRoute{Domain: "A.B", Upstreams: []string{MagicDNS}})
	if err := twice.normalize(); !errors.As(err, &fe) || fe.Field != "routes[1].domain" {
		t.Fatalf("twice: %v", err)
	}
	p := netip.MustParsePrefix("10.253.0.0/24")
	loop := base(OutboundDNSRoute{Domain: "a.b", Upstreams: []string{"10.253.0.1"}})
	if err := loop.checkLoops(p, false); !errors.As(err, &fe) || fe.Field != "routes[0].upstreams[0]" {
		t.Fatalf("loop: %v", err)
	}
	if got := tailnetRoute(nil, "tail.ts.net"); len(got) != 1 || got[0].Upstreams[0] != MagicDNS {
		t.Fatalf("tailnet %+v", got)
	}
	if got := tailnetRoute([]OutboundDNSRoute{{Domain: "tail.ts.net", Upstreams: []string{"10.0.0.5"}}}, "tail.ts.net"); len(got) != 1 {
		t.Fatalf("user route replaced: %+v", got)
	}
}

func TestObserveFiltersAndAttributes(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	at := time.Now()
	conn := func(workload, binary, ip string, port uint16) Conn {
		return Conn{At: at, Workload: workload, Binary: binary, IP: netip.MustParseAddr(ip), Port: port}
	}
	all := []Conn{
		conn("container:web", "/usr/bin/curl", "1.1.1.1", 443),
		conn("container:web", "/usr/bin/curl", "1.1.1.1", 443),
		conn("container:web", "/usr/bin/wget", "1.1.1.1", 443),
		conn("rootless:rl1/x", "/usr/bin/wget", "9.9.9.9", 80),
		conn("host", "/opt/ingrest/bin/ingrest", "::ffff:8.8.8.8", 443),
		conn("host", "/usr/bin/docker-proxy", "172.18.0.2", 5432),
		conn("container:web", "/usr/bin/php", "172.17.0.3", 3306),
		conn("container:web", "/usr/bin/php", "10.253.0.1", 53),
		conn("host", "/usr/lib/systemd/systemd-resolved", "192.168.1.1", 53),
		conn("host", "/usr/bin/nc", "192.168.1.1", 22),
		conn("host", "/usr/bin/nc", "192.168.1.5", 8080),
		conn("host", "/usr/bin/nc", "127.0.0.1", 80),
		conn("host", "/usr/bin/slirp4netns", "9.9.9.9", 80),
		conn("host", "/usr/bin/pasta.avx2", "9.9.9.9", 80),
		conn("", "/usr/bin/nc", "1.1.1.1", 80),
	}
	observe := func() map[destKey]int64 {
		for _, c := range all {
			w.s.Observe(c)
		}
		d, _ := w.s.buf.take()
		out := map[destKey]int64{}
		for k, v := range d {
			out[k] = v.conns
		}
		return out
	}
	key := func(workload, binary, ip string, port uint16) destKey {
		return destKey{workload: workload, binary: binary, ip: netip.MustParseAddr(ip), port: port, proto: "tcp"}
	}

	w.state(t, func(st *stored) { st.DNS.Enabled, st.DNS.Subnet = true, "10.253.0.0/24" })
	if got := observe(); len(got) != 0 {
		t.Fatalf("connections off: %v", got)
	}
	w.state(t, dnsOn)
	want := map[destKey]int64{
		key("container:web", "/usr/bin/curl", "1.1.1.1", 443):   2,
		key("container:web", "/usr/bin/wget", "1.1.1.1", 443):   1,
		key("rootless:rl1/x", "/usr/bin/wget", "9.9.9.9", 80):   1,
		key("host", "/opt/ingrest/bin/ingrest", "8.8.8.8", 443): 1,
		key("host", "/usr/bin/nc", "192.168.1.1", 22):           1,
	}
	if got := observe(); !maps.Equal(got, want) {
		t.Fatalf("on:\n got %v\nwant %v", got, want)
	}
	if st := w.s.connStatus(must(w.s.load(ctx))); st.Events != 6 || st.LastEvent == nil || !st.LastEvent.Equal(at) {
		t.Fatalf("%+v", st)
	}
	w.state(t, func(st *stored) { dnsOn(st); st.Conn.Enabled = false })
	if got := observe(); len(got) != 0 {
		t.Fatalf("turned off: %v", got)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
