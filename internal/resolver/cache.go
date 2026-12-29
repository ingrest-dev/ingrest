package resolver

import (
	"container/list"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/miekg/dns"
)

const (
	maxCacheBytes = 32 << 20
	entryOverhead = 256
)

type cacheEntry struct {
	key     string
	wire    []byte
	stored  time.Time
	expires time.Time
	stale   time.Time
}

func (e *cacheEntry) bytes() int { return len(e.wire) + 2*len(e.key) + entryOverhead }

func (e *cacheEntry) msg() *dns.Msg {
	m := new(dns.Msg)
	if m.Unpack(e.wire) != nil {
		return nil
	}
	return m
}

type cache struct {
	mu    sync.Mutex
	size  int
	bytes int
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
	packed := *m
	packed.Compress = true
	wire, err := packed.Pack()
	if err != nil {
		return
	}
	now := c.now()
	e := &cacheEntry{key: key, wire: slices.Clone(wire), stored: now, expires: now.Add(time.Duration(ttl) * time.Second)}
	e.stale = e.expires.Add(c.stale)
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		c.remove(el)
	}
	c.items[key] = c.order.PushFront(e)
	c.bytes += e.bytes()
	for c.order.Len() > c.size || c.bytes > maxCacheBytes {
		c.remove(c.order.Back())
	}
}

func (c *cache) remove(el *list.Element) {
	e := c.order.Remove(el).(*cacheEntry)
	delete(c.items, e.key)
	c.bytes -= e.bytes()
}

func (c *cache) find(key string) *cacheEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		return nil
	}
	e := el.Value.(*cacheEntry)
	now := c.now()
	if now.After(e.stale) {
		c.remove(el)
		return nil
	}
	if now.Before(e.expires) {
		c.order.MoveToFront(el)
	}
	return e
}

func (c *cache) get(key string) (*dns.Msg, bool) {
	now := c.now()
	e := c.find(key)
	if e == nil || !now.Before(e.expires) {
		return nil, false
	}
	m := e.msg()
	if m == nil {
		return nil, false
	}
	var age uint32
	if d := now.Sub(e.stored) / time.Second; d > 0 && d < math.MaxUint32 {
		age = uint32(d)
	}
	return aged(m, age), true
}

func (c *cache) getStale(key string) (*dns.Msg, bool) {
	e := c.find(key)
	if e == nil {
		return nil, false
	}
	m := e.msg()
	if m == nil {
		return nil, false
	}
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
	for _, set := range [][]dns.RR{m.Answer, m.Ns, m.Extra} {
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
	return m
}

func (c *cache) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.order.Len()
}
