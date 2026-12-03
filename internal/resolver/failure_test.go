package resolver

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"
)

type rcodeUp struct {
	rcode int
	calls int
}

func (u *rcodeUp) Address() string { return "rcode" }
func (u *rcodeUp) Close() error    { return nil }
func (u *rcodeUp) Exchange(_ context.Context, m *dns.Msg) (*dns.Msg, error) {
	u.calls++
	r := new(dns.Msg)
	r.SetRcode(m, u.rcode)
	return r, nil
}

func TestBadRcodeFailsOver(t *testing.T) {
	for _, code := range []int{dns.RcodeServerFailure, dns.RcodeRefused} {
		up, fb := &rcodeUp{rcode: code}, &fakeUp{ttl: 60}
		s, st := testState()
		st.cache = nil
		st.fwd.links = []*link{{u: up, st: UpstreamStatus{Healthy: true}}, {u: fb, st: UpstreamStatus{Fallback: true, Healthy: true}}}
		for i := range failLimit {
			r, _ := s.resolve(q("a.test"), st, dstShared, srcWeb)
			if r == nil || r.Rcode != dns.RcodeSuccess || len(r.Answer) != 1 {
				t.Fatalf("%d: the fallback must answer: %v", i, r)
			}
		}
		got := st.fwd.status()[0]
		if got.Healthy || got.Errors != failLimit || got.LastError == "" {
			t.Fatalf("the link must read unhealthy: %+v", got)
		}
	}
}

func TestBadRcodeUsesStaleThenReply(t *testing.T) {
	up := &rcodeUp{rcode: dns.RcodeSuccess}
	fresh := &fakeUp{ttl: 60}
	s, st := testState(fresh)
	now := time.Now()
	st.cache.now = func() time.Time { return now }
	if r, _ := s.resolve(q("a.test"), st, dstShared, srcWeb); r == nil {
		t.Fatal("first query")
	}
	now = now.Add(2 * time.Minute)
	up.rcode = dns.RcodeServerFailure
	st.fwd.links = []*link{{u: up, st: UpstreamStatus{Healthy: true}}}
	r, res := s.resolve(q("a.test"), st, dstShared, srcWeb)
	if r == nil || !res.stale || r.Rcode != dns.RcodeSuccess || len(r.Answer) != 1 {
		t.Fatalf("a stale answer beats SERVFAIL: %v %+v", r, res)
	}
	r, res = s.resolve(q("b.test"), st, dstShared, srcWeb)
	if r == nil || res.stale || r.Rcode != dns.RcodeServerFailure {
		t.Fatalf("with nothing stale the upstream reply goes back: %v %+v", r, res)
	}
}

func TestPassthroughKeepsUpstreamReply(t *testing.T) {
	s, st := testState()
	st.cfg.Passthrough = true
	st.fwd.links = []*link{{u: &rcodeUp{rcode: dns.RcodeRefused}, st: UpstreamStatus{Healthy: true}}}
	r, _ := s.resolve(q("a.test"), st, dstShared, srcWeb)
	if r == nil || r.Rcode != dns.RcodeRefused {
		t.Fatalf("%v", r)
	}
}

type nftModel struct {
	sets map[string][]string
	fail error
}

func (m *nftModel) run(_ context.Context, script string) error {
	if m.fail != nil {
		return m.fail
	}
	for line := range strings.Lines(script) {
		f := strings.Fields(line)
		switch {
		case len(f) >= 5 && f[0] == "flush" && f[1] == "set":
			delete(m.sets, f[4])
		case len(f) >= 7 && f[0] == "add" && f[1] == "element":
			if !slices.Contains(m.sets[f[4]], f[6]) {
				m.sets[f[4]] = append(m.sets[f[4]], f[6])
			}
		}
	}
	return nil
}

func answerFor(name, ip string, ttl uint32) *dns.Msg {
	r := new(dns.Msg)
	r.SetQuestion(dns.Fqdn(name), dns.TypeA)
	r.Answer = []dns.RR{&dns.A{Hdr: dns.RR_Header{Name: dns.Fqdn(name), Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: ttl}, A: net.ParseIP(ip)}}
	return r
}

func policyConfig(domains ...string) *Config {
	c := &Config{Subnet: "10.253.0.0/24", Fallback: []string{"9.9.9.9"}, Enforce: map[string]EnforcedWorkload{}}
	if domains != nil {
		c.Enforce["container:web"] = EnforcedWorkload{Set: "allow_w_4", Set6: "allow_w_6", Domain: domains}
	}
	return c
}

func TestPolicyEditsKeepSetsInStep(t *testing.T) {
	s := New()
	t.Cleanup(s.Close)
	m := &nftModel{sets: map[string][]string{}}
	s.nft = m.run
	answers := map[string]string{"a.test": "1.1.1.1", "b.test": "2.2.2.2", "c.a.test": "3.3.3.3"}
	ask := func() {
		st := s.st.Load()
		for name, ip := range answers {
			s.enforce(st, "container:web", name, answerFor(name, ip, 86400))
		}
	}
	steps := []struct {
		name    string
		domains []string
		want    []string
	}{
		{"enforce", []string{"a.test", "b.test"}, []string{"1.1.1.1", "2.2.2.2"}},
		{"remove a domain", []string{"a.test"}, []string{"1.1.1.1"}},
		{"add it back", []string{"a.test", "b.test"}, []string{"1.1.1.1", "2.2.2.2"}},
		{"wildcard", []string{"*.a.test"}, []string{"1.1.1.1", "3.3.3.3"}},
		{"report mode", nil, nil},
		{"enforce again", []string{"b.test"}, []string{"2.2.2.2"}},
	}
	for _, step := range steps {
		if err := s.Apply(policyConfig(step.domains...)); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if step.domains == nil {
			m.sets = map[string][]string{}
			continue
		}
		ask()
		got := slices.Sorted(slices.Values(m.sets["allow_w_4"]))
		if !slices.Equal(got, step.want) {
			t.Fatalf("%s: set holds %v, want %v", step.name, got, step.want)
		}
		for key, e := range s.sets.items {
			if !domainAllowed(step.domains, e.name) {
				t.Fatalf("%s: %s stays cached", step.name, key)
			}
		}
	}
}

func TestShrinkKeepsCurrentAddressesAtomically(t *testing.T) {
	s := New()
	t.Cleanup(s.Close)
	var scripts []string
	s.nft = func(_ context.Context, script string) error { scripts = append(scripts, script); return nil }
	if err := s.Apply(policyConfig("a.test", "b.test")); err != nil {
		t.Fatal(err)
	}
	s.enforce(s.st.Load(), "container:web", "a.test", answerFor("a.test", "1.1.1.1", 60))
	s.enforce(s.st.Load(), "container:web", "b.test", answerFor("b.test", "2.2.2.2", 60))
	scripts = nil
	if err := s.Apply(policyConfig("a.test")); err != nil {
		t.Fatal(err)
	}
	if len(scripts) != 1 {
		t.Fatalf("one transaction expected: %q", scripts)
	}
	got := scripts[0]
	if !strings.HasPrefix(got, "flush set inet "+NftTable+" allow_w_4\n") || !strings.Contains(got, "1.1.1.1") || strings.Contains(got, "2.2.2.2") {
		t.Fatal(got)
	}
}

func TestFailedRevokeIsReported(t *testing.T) {
	s := New()
	t.Cleanup(s.Close)
	m := &nftModel{sets: map[string][]string{}}
	s.nft = m.run
	if err := s.Apply(policyConfig("a.test", "b.test")); err != nil {
		t.Fatal(err)
	}
	m.fail = errors.New("nft down")
	if err := s.Apply(policyConfig("a.test")); err == nil {
		t.Fatal("an address that stays allowed must not read as success")
	}
}

func TestSetTimeoutIsCapped(t *testing.T) {
	s := New()
	var script string
	s.nft = func(_ context.Context, v string) error { script = v; return nil }
	st := &state{enforced: map[string]EnforcedWorkload{"w": {Set: "s4", Domain: []string{"a.test"}}}}
	s.enforce(st, "w", "a.test", answerFor("a.test", "1.1.1.1", 86400))
	if !strings.Contains(script, "timeout "+strconv.Itoa(maxSetTTL)+"s") {
		t.Fatal(script)
	}
}

func TestUpstreamChangeDropsCache(t *testing.T) {
	s := New()
	t.Cleanup(s.Close)
	c := policyConfig()
	c.Upstreams, c.Cache = []string{"1.1.1.1"}, CacheConfig{Enabled: true, Size: 100, Stale: 60}
	if err := s.Apply(c); err != nil {
		t.Fatal(err)
	}
	first := s.st.Load().cache
	same := *c
	same.Rules = []Rule{{Name: "x"}}
	if err := s.Apply(&same); err != nil {
		t.Fatal(err)
	}
	if s.st.Load().cache != first {
		t.Fatal("a rule change must keep the cache")
	}
	moved := *c
	moved.Upstreams = []string{"10.0.0.1"}
	if err := s.Apply(&moved); err != nil {
		t.Fatal(err)
	}
	if s.st.Load().cache == first {
		t.Fatal("answers of the old upstream survived")
	}
}

func TestFailedListenFreesPorts(t *testing.T) {
	s := New()
	s.port = "15353"
	if err := s.listen([]string{"127.0.0.2", "192.0.2.1"}); err == nil {
		t.Skip("this host can bind a TEST-NET address")
	}
	var lc net.ListenConfig
	pc, err := lc.ListenPacket(t.Context(), "udp", "127.0.0.2:15353")
	if err != nil {
		t.Fatalf("the first socket leaked: %v", err)
	}
	_ = pc.Close()
	tl, err := lc.Listen(t.Context(), "tcp", "127.0.0.2:15353")
	if err != nil {
		t.Fatalf("the first socket leaked: %v", err)
	}
	_ = tl.Close()
}

func TestCheckUpstreamAgreesWithForwarder(t *testing.T) {
	for _, addr := range []string{
		"1.1.1.1", "1.1.1.1:5353", "[2606:4700::1111]:53", "udp://1.1.1.1", "tcp://1.1.1.1:53",
		"tls://dns.example", "tls://dns.example:853", "tls://host:99999", "tls://host:port",
		"https://dns.example/dns-query", "https://bad host/", "quic://dns.example", "quic://", "udp://", "tls://",
	} {
		_, ferr := newForwarder(&Config{Upstreams: []string{addr}})
		if cerr := CheckUpstream(addr); (cerr == nil) != (ferr == nil) {
			t.Errorf("%s: check %v, forwarder %v", addr, cerr, ferr)
		}
	}
}

func TestBadUpstreamDoesNotStopStart(t *testing.T) {
	c := &Config{
		Subnet: "10.253.0.0/24", Upstreams: []string{"tls://host:99999", "1.1.1.1"}, Fallback: []string{"9.9.9.9"},
		Routes: []Route{{Domain: "a.test", Upstreams: []string{"tls://host:99999"}}},
	}
	s := New()
	t.Cleanup(s.Close)
	if err := s.Apply(c); err == nil {
		t.Fatal("a reload must still refuse it")
	}
	if err := s.Apply(c.dropBadUpstreams()); err != nil {
		t.Fatalf("the unit would die here: %v", err)
	}
	got := s.Status().Upstreams
	if len(got) != 2 || got[0].Address != "1.1.1.1" || !got[1].Fallback {
		t.Fatalf("%+v", got)
	}
	if len(c.Upstreams) != 2 {
		t.Fatal("the stored config must stay as it is")
	}
	if _, err := s.st.Load().fwd.exchange(t.Context(), q("x.a.test"), time.Now); err == nil {
		t.Fatal("a route without servers must fail rather than leak to public DNS")
	}
}

func TestClientRawOverSocket(t *testing.T) {
	s := New()
	s.rec.setLogging(true)
	s.rec.add(query{name: "a.test.", workload: "w", source: "172.17.0.2", at: time.Now()})
	sock := filepath.Join(t.TempDir(), "c.sock")
	srv, err := s.control(sock, filepath.Join(t.TempDir(), "cfg"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	got, err := NewClient(sock).Raw(t.Context())
	if err != nil || len(got) != 1 {
		t.Fatalf("%v %+v", err, got)
	}
}

func TestCustomBridgeCounts(t *testing.T) {
	if bridgeInterface("lan0", nil) || !bridgeInterface("lan0", []string{"lan0"}) || !bridgeInterface("docker0", nil) || !bridgeInterface("br-1", nil) {
		t.Fatal("bridge match")
	}
}

type emptyUp struct{ calls int }

func (u *emptyUp) Address() string { return "empty" }
func (u *emptyUp) Close() error    { return nil }
func (u *emptyUp) Exchange(context.Context, *dns.Msg) (*dns.Msg, error) {
	u.calls++
	return nil, nil
}

func TestEmptyUpstreamReply(t *testing.T) {
	empty, fb := &emptyUp{}, &fakeUp{ttl: 60}
	s, st := testState()
	st.cache = nil
	st.fwd.links = []*link{{u: empty, st: UpstreamStatus{Healthy: true}}}
	if r, _ := s.resolve(q("a.test"), st, dstShared, srcWeb); r != nil {
		t.Fatalf("no answer to give: %v", r)
	}
	if got := st.fwd.status()[0]; got.Errors != 1 || got.LastError == "" {
		t.Fatalf("an empty reply is a failure: %+v", got)
	}
	st.fwd.links = append(st.fwd.links, &link{u: fb, st: UpstreamStatus{Fallback: true, Healthy: true}})
	if r, _ := s.resolve(q("b.test"), st, dstShared, srcWeb); r == nil || r.Rcode != dns.RcodeSuccess || len(r.Answer) != 1 {
		t.Fatalf("the fallback must answer: %v", r)
	}

	s, st = testState(&fakeUp{ttl: 60})
	now := time.Now()
	st.cache.now = func() time.Time { return now }
	if r, _ := s.resolve(q("c.test"), st, dstShared, srcWeb); r == nil {
		t.Fatal("first query")
	}
	now = now.Add(2 * time.Minute)
	st.fwd.links = []*link{{u: &emptyUp{}, st: UpstreamStatus{Healthy: true}}}
	r, res := s.resolve(q("c.test"), st, dstShared, srcWeb)
	if r == nil || !res.stale || len(r.Answer) != 1 {
		t.Fatalf("a stale answer beats an empty reply: %v %+v", r, res)
	}
	if r, _ := s.resolve(q("d.test"), st, dstShared, srcWeb); r != nil {
		t.Fatalf("nothing stale, nothing to answer: %v", r)
	}
	st.cfg.Passthrough = true
	if r, _ := s.resolve(q("e.test"), st, dstShared, srcWeb); r != nil {
		t.Fatalf("passthrough: %v", r)
	}
}

type idZeroUp struct {
	fakeUp
	zeroed  chan struct{}
	release chan struct{}
}

func (u *idZeroUp) Exchange(ctx context.Context, m *dns.Msg) (*dns.Msg, error) {
	id := m.Id
	m.Id = 0
	u.zeroed <- struct{}{}
	<-u.release
	m.Id = id
	return u.fakeUp.Exchange(ctx, m)
}

func TestStaleReplyKeepsTheClientID(t *testing.T) {
	s, st := testState(&fakeUp{ttl: 60})
	now := time.Now()
	st.cache.now = func() time.Time { return now }
	if r, _ := s.resolve(q("a.test"), st, dstShared, srcWeb); r == nil {
		t.Fatal("first query")
	}
	now = now.Add(2 * time.Minute)
	u := &idZeroUp{fakeUp: fakeUp{ttl: 60}, zeroed: make(chan struct{}, 1), release: make(chan struct{})}
	st.fwd.links = []*link{{u: u, st: UpstreamStatus{Healthy: true}}}
	req := q("a.test")
	req.Id = 4242
	type result struct {
		r   *dns.Msg
		res query
	}
	done := make(chan result, 1)
	go func() {
		r, res := s.resolve(req, st, dstShared, srcWeb)
		done <- result{r, res}
	}()
	<-u.zeroed
	got := <-done
	close(u.release)
	if got.r == nil || !got.res.stale || got.r.Id != 4242 {
		t.Fatalf("the stale reply must carry the client's id: %v %+v", got.r, got.res)
	}
}

type panicUp struct{}

func (panicUp) Address() string { return "panic" }
func (panicUp) Close() error    { return nil }
func (panicUp) Exchange(context.Context, *dns.Msg) (*dns.Msg, error) {
	panic("upstream bug")
}

type recWriter struct {
	msgs       []*dns.Msg
	panicFirst bool
	panicAll   bool
}

func (w *recWriter) LocalAddr() net.Addr {
	return &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 53}
}

func (w *recWriter) RemoteAddr() net.Addr {
	return &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 40000}
}

func (w *recWriter) WriteMsg(m *dns.Msg) error {
	if w.panicFirst || w.panicAll {
		w.panicFirst = false
		panic("pack failed")
	}
	w.msgs = append(w.msgs, m)
	return nil
}
func (w *recWriter) Write([]byte) (int, error) { return 0, errors.New("not used") }
func (w *recWriter) Close() error              { return nil }
func (w *recWriter) TsigStatus() error         { return nil }
func (w *recWriter) TsigTimersOnly(bool)       {}
func (w *recWriter) Hijack()                   {}

func TestPanicsAnswerServfail(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		s, st := testState()
		s.nft = func(context.Context, string) error { return nil }
		st.cfg.Passthrough = passthrough
		st.fwd.links = []*link{{u: panicUp{}, st: UpstreamStatus{Healthy: true}}}
		s.st.Store(st)
		for i := range 3 {
			w := &recWriter{}
			req := q("a.test")
			req.Id = uint16(100 + i)
			s.handle(w, req)
			if len(w.msgs) != 1 || w.msgs[0].Rcode != dns.RcodeServerFailure || w.msgs[0].Id != req.Id {
				t.Fatalf("passthrough %v, query %d: want one SERVFAIL, got %v", passthrough, i, w.msgs)
			}
		}
	}
}

func TestPanickingUpstreamFailsOver(t *testing.T) {
	s, st := testState()
	st.cache = nil
	st.fwd.links = []*link{
		{u: panicUp{}, st: UpstreamStatus{Healthy: true}},
		{u: &fakeUp{ttl: 60}, st: UpstreamStatus{Fallback: true, Healthy: true}},
	}
	if r, _ := s.resolve(q("a.test"), st, dstShared, srcWeb); r == nil || r.Rcode != dns.RcodeSuccess || len(r.Answer) != 1 {
		t.Fatalf("the fallback must answer after a panicking upstream: %v", r)
	}
	if got := st.fwd.status()[0]; got.Errors != 1 || got.LastError == "" {
		t.Fatalf("a panic is an upstream failure: %+v", got)
	}
}

func TestPanicInTheReplyWriteAnswersServfail(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		s, st := testState(&fakeUp{ttl: 60})
		s.nft = func(context.Context, string) error { return nil }
		st.cfg.Passthrough = passthrough
		s.st.Store(st)
		w := &recWriter{panicFirst: true}
		req := q("a.test")
		req.Id = 77
		s.handle(w, req)
		if len(w.msgs) != 1 || w.msgs[0].Rcode != dns.RcodeServerFailure || w.msgs[0].Id != 77 {
			t.Fatalf("passthrough %v: want one SERVFAIL, got %v", passthrough, w.msgs)
		}
		w = &recWriter{}
		s.handle(w, req)
		if len(w.msgs) != 1 || w.msgs[0].Rcode != dns.RcodeSuccess {
			t.Fatalf("passthrough %v: the next query must answer: %v", passthrough, w.msgs)
		}
	}
}

func TestPanicInEveryWriteKeepsServing(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		s, st := testState(&fakeUp{ttl: 60})
		s.nft = func(context.Context, string) error { return nil }
		st.cfg.Passthrough = passthrough
		s.st.Store(st)
		for range 2 {
			s.handle(&recWriter{panicAll: true}, q("a.test"))
		}
		w := &recWriter{}
		s.handle(w, q("a.test"))
		if len(w.msgs) != 1 || w.msgs[0].Rcode != dns.RcodeSuccess {
			t.Fatalf("passthrough %v: the next query must answer: %v", passthrough, w.msgs)
		}
	}
}
