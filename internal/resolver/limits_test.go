package resolver

import (
	"context"
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"
)

func textMsg(name string, parts int) *dns.Msg {
	m := new(dns.Msg).SetQuestion(name, dns.TypeTXT)
	m.Response = true
	txt := make([]string, parts)
	for i := range txt {
		txt[i] = strings.Repeat("x", 200)
	}
	m.Answer = []dns.RR{&dns.TXT{Hdr: dns.RR_Header{Name: name, Rrtype: dns.TypeTXT, Class: dns.ClassINET, Ttl: 300}, Txt: txt}}
	return m
}

func TestCacheIsBoundedByBytes(t *testing.T) {
	c := newCache(100000, time.Hour)
	for i := range 5000 {
		m := textMsg(fmt.Sprintf("n%d.big.test.", i), 60)
		c.put(cacheKey(m.Question[0], false), m)
	}
	if c.bytes > maxCacheBytes || c.len() == 0 || c.len() >= 5000 {
		t.Fatalf("%d entries, %d bytes", c.len(), c.bytes)
	}
	last := textMsg("n4999.big.test.", 60)
	if _, ok := c.get(cacheKey(last.Question[0], false)); !ok {
		t.Fatal("the newest answer must stay")
	}
	for c.order.Len() > 0 {
		c.remove(c.order.Back())
	}
	if c.bytes != 0 || len(c.items) != 0 {
		t.Fatalf("the byte count drifted: %d", c.bytes)
	}
}

func TestCacheKeepsAnswers(t *testing.T) {
	c := newCache(10, time.Hour)
	m := answerMsg("a.test", 60, "1.2.3.4", "1.2.3.5")
	key := cacheKey(m.Question[0], false)
	c.put(key, m)
	c.put(key, m)
	got, ok := c.get(key)
	if !ok || len(got.Answer) != 2 || got.Answer[1].String() != m.Answer[1].String() || c.len() != 1 {
		t.Fatalf("%v", got)
	}
}

type heldUp struct{ release chan struct{} }

func (u *heldUp) Address() string { return "held" }
func (u *heldUp) Close() error    { return nil }
func (u *heldUp) Exchange(_ context.Context, m *dns.Msg) (*dns.Msg, error) {
	<-u.release
	return new(dns.Msg).SetReply(m), nil
}

func TestOneSourceCannotHoldEveryQuery(t *testing.T) {
	u := &heldUp{release: make(chan struct{})}
	s, st := testState()
	st.cfg.Clients["172.17.0.3"] = "container:api"
	st.fwd.links = []*link{{u: u, st: UpstreamStatus{Healthy: true}}}
	s.waiting = newSlots(3, 5)
	other := netip.MustParseAddr("172.17.0.3")
	type result struct{ r *dns.Msg }
	done := make(chan result, 10)
	ask := func(name string, src netip.Addr) {
		r, _ := s.resolve(q(name), st, dstShared, src)
		done <- result{r}
	}
	for i := range 3 {
		go ask(fmt.Sprintf("s%d.test", i), srcWeb)
	}
	waitUsed(t, s, 3)
	if r, _ := s.resolve(q("more.test"), st, dstShared, srcWeb); r != nil {
		t.Fatal("a source over its share must be turned away at once")
	}
	go ask("o.test", other)
	waitUsed(t, s, 4)
	close(u.release)
	for range 4 {
		if got := <-done; got.r == nil {
			t.Fatal("a query within the share must be answered")
		}
	}
	waitUsed(t, s, 0)
	if r, _ := s.resolve(q("more.test"), st, dstShared, srcWeb); r == nil {
		t.Fatal("the share must be free again")
	}
}

func waitUsed(t *testing.T, s *Server, want int) {
	t.Helper()
	for range 500 {
		s.waiting.mu.Lock()
		used := s.waiting.used
		s.waiting.mu.Unlock()
		if used == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("never reached %d waiting queries", want)
}

func TestStaleAnswerWhenTheShareIsUsedUp(t *testing.T) {
	u := &fakeUp{ttl: 60}
	s, st := testState(u)
	now := time.Now()
	st.cache.now = func() time.Time { return now }
	s.resolve(q("a.test"), st, dstShared, srcWeb)
	now = now.Add(2 * time.Minute)
	s.waiting = newSlots(0, 0)
	if r, qr := s.resolve(q("a.test"), st, dstShared, srcWeb); r == nil || !qr.stale || u.calls != 1 {
		t.Fatalf("%v %+v", r, qr)
	}
}

func TestStatsFoldNamesOverTheShare(t *testing.T) {
	now := time.Now()
	r := newRecorder(now)
	for i := range MaxWorkloadStats + 50 {
		r.add(query{workload: "w", name: fmt.Sprintf("n%d.test.", i), at: now})
	}
	r.add(query{workload: "other", name: "a.test.", at: now})
	r.add(query{workload: "w", name: "n1.test.", at: now})
	count := map[string]uint64{}
	for _, st := range r.drain(now).Stats {
		count[st.Workload+" "+st.Name] += st.Count
	}
	if len(count) != MaxWorkloadStats+2 || count["w *"] != 50 || count["other a.test"] != 1 || count["w n1.test"] != 2 {
		t.Fatalf("%d keys, folded %d", len(count), count["w *"])
	}
	r.add(query{workload: "w", name: "fresh.test.", at: now})
	if st := r.stats[StatKey{Workload: "w", Name: "fresh.test", Rcode: "NOERROR"}]; st == nil {
		t.Fatal("a drain must free the share")
	}
}
