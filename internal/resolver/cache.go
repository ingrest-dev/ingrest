package resolver

import (
	"container/list"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/miekg/dns"
)

type cacheEntry struct {
	key     string
	msg     *dns.Msg
	stored  time.Time
	expires time.Time
	stale   time.Time
}

type cache struct {
	mu    sync.Mutex
	size  int
	stale time.Duration
	order *list.List
	items map[string]*list.Element
	now   func() time.Time
}

func newCache(size int, stale time.Duration) *cache {
	if size <= 0 {
		size = DefaultCacheSize
	}
	return &cache{size: size, stale: stale, order: list.New(), items: map[string]*list.Element{}, now: time.Now}
}

func cacheKey(q dns.Question, do bool) string {
	return strings.ToLower(q.Name) + "|" + strconv.Itoa(int(q.Qtype)) + "|" + strconv.Itoa(int(q.Qclass)) + "|" + strconv.FormatBool(do)
}

func minTTL(m *dns.Msg) (uint32, bool) {
	var ttl uint32
	found := false
	for _, set := range [][]dns.RR{m.Answer, m.Ns} {
		for _, rr := range set {
			if rr.Header().Rrtype == dns.TypeOPT {
				continue
			}
			t := rr.Header().Ttl
			if soa, ok := rr.(*dns.SOA); ok && soa.Minttl < t {
				t = soa.Minttl
			}
			if !found || t < ttl {
				ttl, found = t, true
			}
		}
	}
	return ttl, found
}

func (c *cache) put(key string, m *dns.Msg) {
	if m.Truncated || (m.Rcode != dns.RcodeSuccess && m.Rcode != dns.RcodeNameError) {
		return
	}
	ttl, ok := minTTL(m)
	if !ok || ttl == 0 {
		return
	}
	now := c.now()
	e := &cacheEntry{key: key, msg: m.Copy(), stored: now, expires: now.Add(time.Duration(ttl) * time.Second)}
	e.stale = e.expires.Add(c.stale)
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		el.Value = e
		c.order.MoveToFront(el)
		return
	}
	c.items[key] = c.order.PushFront(e)
	for c.order.Len() > c.size {
		last := c.order.Back()
		c.order.Remove(last)
		delete(c.items, last.Value.(*cacheEntry).key)
	}
}

func (c *cache) get(key string) (*dns.Msg, bool) {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		return nil, false
	}
	e := el.Value.(*cacheEntry)
	if !now.Before(e.expires) {
		return nil, false
	}
	c.order.MoveToFront(el)
	var age uint32
	if d := now.Sub(e.stored) / time.Second; d > 0 && d < math.MaxUint32 {
		age = uint32(d)
	}
	return aged(e.msg, age), true
}

func (c *cache) getStale(key string) (*dns.Msg, bool) {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		return nil, false
	}
	e := el.Value.(*cacheEntry)
	if now.After(e.stale) {
		c.order.Remove(el)
		delete(c.items, key)
		return nil, false
	}
	m := e.msg.Copy()
	for _, set := range [][]dns.RR{m.Answer, m.Ns, m.Extra} {
		for _, rr := range set {
			if rr.Header().Rrtype != dns.TypeOPT {
				rr.Header().Ttl = 30
			}
		}
	}
	return m, true
}

func aged(m *dns.Msg, age uint32) *dns.Msg {
	out := m.Copy()
	for _, set := range [][]dns.RR{out.Answer, out.Ns, out.Extra} {
		for _, rr := range set {
			h := rr.Header()
			if h.Rrtype == dns.TypeOPT {
				continue
			}
			if h.Ttl > age {
				h.Ttl -= age
			} else {
				h.Ttl = 1
			}
		}
	}
	return out
}

func (c *cache) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.order.Len()
}
