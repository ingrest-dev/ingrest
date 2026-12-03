package resolver

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/AdguardTeam/dnsproxy/upstream"
	"github.com/miekg/dns"
)

type fakeUp struct {
	calls int
	err   error
	ttl   uint32
}

func (f *fakeUp) Address() string { return "fake" }
func (f *fakeUp) Close() error    { return nil }
func (f *fakeUp) Exchange(_ context.Context, m *dns.Msg) (*dns.Msg, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	r := new(dns.Msg)
	r.SetReply(m)
	r.Answer = []dns.RR{&dns.A{Hdr: dns.RR_Header{Name: m.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: f.ttl}, A: net.ParseIP("1.2.3.4")}}
	return r, nil
}

var _ upstream.Upstream = (*fakeUp)(nil)

func q(name string) *dns.Msg {
	m := new(dns.Msg)
	m.SetQuestion(dns.Fqdn(name), dns.TypeA)
	return m
}

func testState(ups ...*fakeUp) (*Server, *state) {
	s := New()
	f := &forwarder{}
	for _, u := range ups {
		f.links = append(f.links, &link{u: u, st: UpstreamStatus{Healthy: true}})
	}
	st := &state{cfg: &Config{Subnet: "10.253.0.0/24", Clients: map[string]string{"172.17.0.2": "container:web"}, Addresses: map[string]string{"10.253.0.9": "rootless:rl1"}}, fwd: f, cache: newCache(10, time.Hour)}
	return s, st
}

var (
	dstShared = netip.MustParseAddr("10.253.0.1")
	srcWeb    = netip.MustParseAddr("172.17.0.2")
)

func TestWorkload(t *testing.T) {
	_, st := testState()
	local := func(a netip.Addr) bool { return a.String() == "192.168.1.5" }
	for _, c := range []struct{ dst, src, want string }{
		{"10.253.0.1", "172.17.0.2", "container:web"},
		{"10.253.0.9", "10.253.0.9", "rootless:rl1"},
		{"10.253.0.9", "172.17.0.2", "container:web"},
		{"10.253.0.9", "172.17.0.77", WorkloadUnknown},
		{"10.253.0.9", "127.0.0.1", "rootless:rl1"},
		{"10.253.0.9", "192.168.1.5", "rootless:rl1"},
		{"10.253.0.1", "127.0.0.1", WorkloadHost},
		{"10.253.0.1", "192.168.1.5", WorkloadHost},
		{"10.253.0.1", "172.17.0.9", WorkloadUnknown},
	} {
		if got := st.cfg.workload(netip.MustParseAddr(c.dst), netip.MustParseAddr(c.src), local); got != c.want {
			t.Errorf("%s %s: got %s", c.dst, c.src, got)
		}
	}
}

func TestCacheAndStale(t *testing.T) {
	u := &fakeUp{ttl: 60}
	s, st := testState(u)
	now := time.Now()
	st.cache.now = func() time.Time { return now }
	if r, q1 := s.resolve(q("a.test"), st, dstShared, srcWeb); r == nil || q1.cached {
		t.Fatal("first query must go upstream")
	}
	r, q2 := s.resolve(q("a.test"), st, dstShared, srcWeb)
	if !q2.cached || r == nil || u.calls != 1 {
		t.Fatalf("second query must be cached: %+v calls %d", q2, u.calls)
	}
	now = now.Add(2 * time.Minute)
	u.err = errors.New("down")
	r, q3 := s.resolve(q("a.test"), st, dstShared, srcWeb)
	if r == nil || !q3.stale || r.Answer[0].Header().Ttl != 30 {
		t.Fatalf("expected a stale answer: %v %+v", r, q3)
	}
	if r, _ := s.resolve(q("b.test"), st, dstShared, srcWeb); r != nil {
		t.Fatal("no stale entry, must fail")
	}
}

func TestFailoverOrder(t *testing.T) {
	bad, good, fb := &fakeUp{err: errors.New("x")}, &fakeUp{ttl: 5}, &fakeUp{ttl: 5}
	s, st := testState(bad, good)
	st.fwd.links = append(st.fwd.links, &link{u: fb, st: UpstreamStatus{Fallback: true, Healthy: true}})
	st.cache = nil
	for i := range 4 {
		if r, _ := s.resolve(q("c.test"), st, dstShared, srcWeb); r == nil {
			t.Fatal(i)
		}
	}
	if bad.calls != failLimit || good.calls != 4 || fb.calls != 0 {
		t.Fatalf("calls bad=%d good=%d fb=%d", bad.calls, good.calls, fb.calls)
	}
	good.err = errors.New("y")
	if r, _ := s.resolve(q("d.test"), st, dstShared, srcWeb); r == nil || fb.calls != 1 {
		t.Fatal("fallback must answer when the main upstreams fail")
	}
}

func TestRules(t *testing.T) {
	u := &fakeUp{ttl: 5}
	s, st := testState(u)
	st.cfg.Rules = []Rule{
		{Workload: "", Name: "*.bad.test", Action: ActionBlock},
		{Workload: "container:web", Name: "api.test", Action: ActionOverride, Answers: []string{"10.0.0.1"}},
	}
	r, st1 := s.resolve(q("x.bad.test"), st, dstShared, srcWeb)
	if r.Rcode != dns.RcodeNameError || !st1.blocked {
		t.Fatalf("block: %v", r)
	}
	r, _ = s.resolve(q("api.test"), st, dstShared, srcWeb)
	if a, ok := r.Answer[0].(*dns.A); !ok || a.A.String() != "10.0.0.1" {
		t.Fatalf("override: %v", r)
	}
	r, _ = s.resolve(q("api.test"), st, dstShared, netip.MustParseAddr("172.17.0.3"))
	if len(r.Answer) == 0 || r.Answer[0].(*dns.A).A.String() != "1.2.3.4" {
		t.Fatalf("override must apply to its workload only: %v", r)
	}
	if u.calls != 1 {
		t.Fatalf("rules must not reach the upstream: %d", u.calls)
	}
}

func TestPassthroughSkipsStatsAndCache(t *testing.T) {
	u := &fakeUp{ttl: 60}
	s, st := testState(u)
	st.cfg.Passthrough = true
	st.cfg.Rules = []Rule{{Name: "a.test", Action: ActionBlock}}
	st.cache = nil
	s.resolve(q("a.test"), st, dstShared, srcWeb)
	s.resolve(q("a.test"), st, dstShared, srcWeb)
	if u.calls != 2 {
		t.Fatalf("calls %d", u.calls)
	}
}

func TestRecorderDrain(t *testing.T) {
	now := time.Now()
	r := newRecorder(now)
	m := new(dns.Msg)
	m.SetQuestion("a.test.", dns.TypeA)
	m.Answer = []dns.RR{&dns.A{Hdr: dns.RR_Header{Name: "a.test.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 9}, A: net.ParseIP("1.2.3.4")}}
	for range 3 {
		r.add(query{workload: "w", name: "A.Test.", answers: m, at: now, cached: true})
	}
	r.add(query{workload: "w", name: "b.test.", rcode: dns.RcodeNameError, at: now})
	d := r.drain(now)
	if len(d.Stats) != 2 || len(d.Answers) != 1 || d.Answers[0].Name != "a.test" {
		t.Fatalf("%+v", d)
	}
	r.add(query{workload: "w", name: "c.test.", at: now})
	if again := r.drain(now); again.Seq != d.Seq || len(again.Stats) != 2 {
		t.Fatal("a batch the panel did not confirm must be sent again")
	}
	r.ack(d.Seq)
	if d2 := r.drain(now); len(d2.Stats) != 1 || d2.Stats[0].Name != "c.test" {
		t.Fatalf("drain must move on after the ack: %+v", d2)
	}
	if tot := r.snapshot(); tot.Queries != 5 || tot.Cached != 3 {
		t.Fatalf("totals survive a drain: %+v", tot)
	}
}

func TestRawLogSurvivesDrainAndClears(t *testing.T) {
	now := time.Now()
	r := newRecorder(now)
	r.setLogging(true)
	r.add(query{workload: "w", name: "a.test.", at: now})
	r.ack(r.drain(now).Seq)
	if got := r.rawLog(); len(got) != 1 {
		t.Fatalf("drain must keep the log: %v", got)
	}
	r.clear(now)
	if len(r.rawLog()) != 0 || len(r.drain(now).Stats) != 0 {
		t.Fatal("clear must drop everything")
	}
	r.add(query{workload: "w", name: "a.test.", at: now})
	r.setLogging(false)
	if len(r.rawLog()) != 0 {
		t.Fatal("turning the log off must drop it")
	}
}

func negative(name string) *dns.Msg {
	m := new(dns.Msg)
	m.SetQuestion(dns.Fqdn(name), dns.TypeA)
	m.Response, m.Rcode = true, dns.RcodeNameError
	m.Ns = []dns.RR{&dns.SOA{Hdr: dns.RR_Header{Name: "test.", Rrtype: dns.TypeSOA, Class: dns.ClassINET, Ttl: 60}, Ns: "ns.test.", Mbox: "a.test.", Minttl: 60}}
	m.SetEdns0(1232, false)
	return m
}

type nxUp struct{ fakeUp }

func (f *nxUp) Exchange(_ context.Context, m *dns.Msg) (*dns.Msg, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	return negative(m.Question[0].Name), nil
}

func TestNegativeAnswerStaysNegative(t *testing.T) {
	u := &nxUp{}
	s, st := testState()
	st.fwd.links = []*link{{u: u, st: UpstreamStatus{Healthy: true}}}
	now := time.Now()
	st.cache.now = func() time.Time { return now }
	for i, want := range []bool{false, true} {
		r, qr := s.resolve(q("gone.test"), st, dstShared, srcWeb)
		if r.Rcode != dns.RcodeNameError || qr.cached != want {
			t.Fatalf("query %d: rcode %d cached %v", i, r.Rcode, qr.cached)
		}
		if r.IsEdns0() != nil {
			t.Fatal("a client without EDNS must not get an OPT record")
		}
	}
	now = now.Add(2 * time.Minute)
	u.err = errors.New("down")
	r, qr := s.resolve(q("gone.test"), st, dstShared, srcWeb)
	if !qr.stale || r.Rcode != dns.RcodeNameError {
		t.Fatalf("stale negative answer: %+v rcode %d", qr, r.Rcode)
	}
}

type slowUp struct {
	fakeUp
	release chan struct{}
}

func (f *slowUp) Exchange(ctx context.Context, m *dns.Msg) (*dns.Msg, error) {
	<-f.release
	return f.fakeUp.Exchange(ctx, m)
}

func TestStaleAnswerBeatsSlowUpstream(t *testing.T) {
	u := &slowUp{fakeUp: fakeUp{ttl: 60}, release: make(chan struct{}, 2)}
	s, st := testState()
	st.fwd.links = []*link{{u: u, st: UpstreamStatus{Healthy: true}}}
	now := time.Now()
	st.cache.now = func() time.Time { return now }
	u.release <- struct{}{}
	s.resolve(q("a.test"), st, dstShared, srcWeb)
	now = now.Add(2 * time.Minute)
	start := time.Now()
	r, qr := s.resolve(q("a.test"), st, dstShared, srcWeb)
	if !qr.stale || r == nil || time.Since(start) > 3*time.Second {
		t.Fatalf("stale answer must arrive before the client gives up: %+v after %v", qr, time.Since(start))
	}
	close(u.release)
}

type nftLog struct {
	scripts []string
	err     error
}

func (n *nftLog) run(_ context.Context, script string) error {
	n.scripts = append(n.scripts, script)
	return n.err
}

func answerMsg(name string, ttl uint32, ips ...string) *dns.Msg {
	m := new(dns.Msg)
	m.SetQuestion(dns.Fqdn(name), dns.TypeA)
	for _, ip := range ips {
		m.Answer = append(m.Answer, &dns.A{Hdr: dns.RR_Header{Name: dns.Fqdn(name), Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: ttl}, A: net.ParseIP(ip)})
	}
	return m
}

func enforced() (*Server, *state, *nftLog, *time.Time) {
	s, st := testState()
	log := &nftLog{}
	s.nft = log.run
	now := time.Now()
	s.now = func() time.Time { return now }
	st.enforced = map[string]EnforcedWorkload{"w": {Set: "a4", Domain: []string{"*.ok.test"}}}
	s.st.Store(st)
	return s, st, log, &now
}

func TestEnforceFillsSetBeforeAnswer(t *testing.T) {
	s, st, log, _ := enforced()
	m := answerMsg("x.ok.test", 9, "1.2.3.4", "1.2.3.5")
	s.enforce(st, "w", "x.ok.test.", m)
	s.enforce(st, "w", "x.ok.test.", m)
	s.enforce(st, "w", "other.test.", m)
	if len(log.scripts) != 1 {
		t.Fatalf("%v", log.scripts)
	}
	for _, want := range []string{
		"add element inet " + NftTable + " a4 { 1.2.3.4 }\ndelete element inet " + NftTable + " a4 { 1.2.3.4 }\nadd element inet " + NftTable + " a4 { 1.2.3.4 timeout 300s }",
		"a4 { 1.2.3.5 timeout 300s }",
	} {
		if !strings.Contains(log.scripts[0], want) {
			t.Fatalf("%q lacks %q", log.scripts[0], want)
		}
	}
}

func TestEnforceKeepsAliveNameInSet(t *testing.T) {
	s, st, log, now := enforced()
	m := answerMsg("x.ok.test", 9, "1.2.3.4")
	for _, step := range []time.Duration{0, 100, 60, 100, 60} {
		*now = now.Add(step * time.Second)
		s.enforce(st, "w", "x.ok.test.", m)
	}
	if len(log.scripts) != 3 {
		t.Fatalf("the element must be renewed after half of its life: %d", len(log.scripts))
	}
	if !strings.Contains(log.scripts[1], "delete element") {
		t.Fatal("renewing must replace the element, a plain add keeps the old timeout")
	}
}

func TestEnforceRetriesAfterFailure(t *testing.T) {
	s, st, log, _ := enforced()
	m := answerMsg("x.ok.test", 9, "1.2.3.4")
	log.err = errors.New("no such set")
	s.enforce(st, "w", "x.ok.test.", m)
	log.err = nil
	s.enforce(st, "w", "x.ok.test.", m)
	if len(log.scripts) != 2 {
		t.Fatalf("a failed add must not count as done: %d", len(log.scripts))
	}
}

func TestRestoreSetsAfterTableRecreated(t *testing.T) {
	s, st, log, now := enforced()
	s.enforce(st, "w", "x.ok.test.", answerMsg("x.ok.test", 9, "1.2.3.4"))
	s.sets.mark([]setEntry{{set: "old4", ip: "9.9.9.9", refresh: now.Add(time.Hour), expires: now.Add(time.Hour)}})
	*now = now.Add(100 * time.Second)
	log.scripts = nil
	if err := s.restoreSets(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(log.scripts) != 1 || !strings.Contains(log.scripts[0], "a4 { 1.2.3.4 timeout 200s }") || strings.Contains(log.scripts[0], "old4") {
		t.Fatalf("%v", log.scripts)
	}
	log.err = errors.New("no such set")
	if err := s.restoreSets(context.Background()); err == nil {
		t.Fatal("the failure must be reported")
	}
	log.err = nil
	log.scripts = nil
	s.enforce(st, "w", "x.ok.test.", answerMsg("x.ok.test", 9, "1.2.3.4"))
	if len(log.scripts) != 1 {
		t.Fatal("after a failed restore nothing may count as present")
	}
}

func TestNameMatches(t *testing.T) {
	if !NameMatches("*.a.test", "b.a.test") || !NameMatches("*.a.test", "a.test") || !NameMatches("a.test", "a.test") || NameMatches("*.a.test", "xa.test") {
		t.Fatal("match")
	}
}

func TestListenKeepsOldAddressesOnFailure(t *testing.T) {
	s := New()
	s.listeners["127.0.0.2"] = &listener{udp: &dns.Server{}, tcp: &dns.Server{}}
	if err := s.listen([]string{"not-an-address"}); err == nil {
		t.Fatal("expected an error")
	}
	if _, ok := s.listeners["127.0.0.2"]; !ok {
		t.Fatal("a failed change must leave the running listeners alone")
	}
}

type recordUpstream struct {
	name string
	hits []string
	err  error
}

func (u *recordUpstream) Exchange(_ context.Context, m *dns.Msg) (*dns.Msg, error) {
	u.hits = append(u.hits, m.Question[0].Name)
	if u.err != nil {
		return nil, u.err
	}
	return new(dns.Msg).SetReply(m), nil
}

func (u *recordUpstream) Address() string { return u.name }
func (u *recordUpstream) Close() error    { return nil }

func TestRoutesSendDomainsToTheirServers(t *testing.T) {
	public := &recordUpstream{name: "public"}
	tail := &recordUpstream{name: "tail"}
	deep := &recordUpstream{name: "deep"}
	f := &forwarder{
		links: []*link{{u: public, st: UpstreamStatus{Address: "public", Healthy: true}}},
		routes: []route{
			{domain: "a.tail.ts.net.", fwd: &forwarder{links: []*link{{u: deep, st: UpstreamStatus{Address: "deep", Domain: "a.tail.ts.net"}}}}},
			{domain: "tail.ts.net.", fwd: &forwarder{links: []*link{{u: tail, st: UpstreamStatus{Address: "tail", Domain: "tail.ts.net"}}}}},
		},
	}
	ask := func(name string) error {
		_, err := f.exchange(t.Context(), new(dns.Msg).SetQuestion(dns.Fqdn(name), dns.TypeA), time.Now)
		return err
	}
	for _, name := range []string{"box.TAIL.ts.net", "tail.ts.net", "x.a.tail.ts.net", "example.com", "nottail.ts.net"} {
		if err := ask(name); err != nil {
			t.Fatal(err)
		}
	}
	if len(tail.hits) != 2 || len(deep.hits) != 1 || len(public.hits) != 2 {
		t.Fatalf("tail %v deep %v public %v", tail.hits, deep.hits, public.hits)
	}

	tail.err = errors.New("down")
	if err := ask("box.tail.ts.net"); err == nil {
		t.Fatal("no error from a failed route")
	}
	if len(public.hits) != 2 {
		t.Fatalf("a tailnet name leaked to public DNS: %v", public.hits)
	}
	if st := f.status(); len(st) != 3 {
		t.Fatalf("status %+v", st)
	}
}

func TestSameRoutes(t *testing.T) {
	a := []Route{{Domain: "tail.ts.net", Upstreams: []string{"100.100.100.100"}}}
	if !sameRoutes(a, []Route{{Domain: "tail.ts.net", Upstreams: []string{"100.100.100.100"}}}) || !sameRoutes(nil, nil) {
		t.Fatal("equal routes differ")
	}
	if sameRoutes(a, nil) || sameRoutes(a, []Route{{Domain: "tail.ts.net", Upstreams: []string{"10.0.0.1"}}}) {
		t.Fatal("changed routes look equal")
	}
}
