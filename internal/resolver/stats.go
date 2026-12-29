package resolver

import (
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/miekg/dns"
)

type StatKey struct {
	Workload string `json:"workload"`
	Name     string `json:"name"`
	Rcode    string `json:"rcode"`
	Source   string `json:"source,omitempty"`
}

type Stat struct {
	StatKey
	Count     uint64 `json:"count"`
	Cached    uint64 `json:"cached"`
	Blocked   uint64 `json:"blocked"`
	LatencyUs uint64 `json:"latency_us"`
}

type Answer struct {
	Workload string    `json:"workload"`
	IP       string    `json:"ip"`
	Name     string    `json:"name"`
	Source   string    `json:"source,omitempty"`
	TTL      uint32    `json:"ttl"`
	At       time.Time `json:"at"`
}

type RawQuery struct {
	At       time.Time `json:"at"`
	Workload string    `json:"workload"`
	Name     string    `json:"name"`
	Type     string    `json:"type"`
	Rcode    string    `json:"rcode"`
	Source   string    `json:"source"`
}

type Drain struct {
	Seq     uint64    `json:"seq"`
	From    time.Time `json:"from"`
	To      time.Time `json:"to"`
	Stats   []Stat    `json:"stats"`
	Answers []Answer  `json:"answers"`
}

type ResolverTotals struct {
	Queries  uint64 `json:"queries"`
	Cached   uint64 `json:"cached"`
	Stale    uint64 `json:"stale"`
	Refused  uint64 `json:"refused"`
	Failures uint64 `json:"failures"`
	Dropped  uint64 `json:"dropped"`
}

type recorder struct {
	mu      sync.Mutex
	since   time.Time
	stats   map[StatKey]*Stat
	names   map[string]int
	answers map[[2]string]Answer
	raw     []RawQuery
	pending *Drain
	seq     uint64
	totals  ResolverTotals
	logging bool
}

func newRecorder(now time.Time) *recorder {
	return &recorder{since: now, stats: map[StatKey]*Stat{}, names: map[string]int{}, answers: map[[2]string]Answer{}}
}

func normName(n string) string { return strings.ToLower(strings.TrimSuffix(n, ".")) }

func rcodeName(c int) string {
	if s, ok := dns.RcodeToString[c]; ok {
		return s
	}
	return "RCODE" + strconv.Itoa(c)
}

type query struct {
	workload string
	source   string
	name     string
	qtype    uint16
	rcode    int
	cached   bool
	blocked  bool
	stale    bool
	latency  time.Duration
	answers  *dns.Msg
	at       time.Time
}

func (r *recorder) stat(key StatKey) *Stat {
	if st := r.stats[key]; st != nil {
		return st
	}
	limit := MaxStats
	if r.names[key.Workload] >= MaxWorkloadStats || len(r.stats) >= MaxStats {
		key.Name = OtherNames
		limit += MaxWorkloadStats
		if st := r.stats[key]; st != nil {
			return st
		}
	}
	if len(r.stats) >= limit {
		return nil
	}
	st := &Stat{StatKey: key}
	r.stats[key] = st
	r.names[key.Workload]++
	return st
}

func (r *recorder) add(q query) {
	key := StatKey{Workload: q.workload, Name: normName(q.name), Rcode: rcodeName(q.rcode)}
	if key.Name == "" {
		return
	}
	src := ""
	if q.workload == WorkloadUnknown {
		src = q.source
		key.Source = src
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.totals.Queries++
	if q.cached {
		r.totals.Cached++
	}
	if q.stale {
		r.totals.Stale++
	}
	st := r.stat(key)
	if st == nil {
		r.totals.Dropped++
	} else {
		st.Count++
		if q.latency > 0 {
			st.LatencyUs += uint64(q.latency / time.Microsecond)
		}
		if q.cached {
			st.Cached++
		}
		if q.blocked {
			st.Blocked++
		}
	}
	if r.logging {
		r.raw = append(r.raw, RawQuery{At: q.at, Workload: q.workload, Name: key.Name, Type: dns.TypeToString[q.qtype], Rcode: key.Rcode, Source: q.source})
		if len(r.raw) > MaxRaw {
			r.raw = r.raw[len(r.raw)-MaxRaw:]
		}
	}
	if q.answers == nil || q.blocked {
		return
	}
	for _, rr := range q.answers.Answer {
		ip, ttl := "", rr.Header().Ttl
		switch a := rr.(type) {
		case *dns.A:
			ip = a.A.String()
		case *dns.AAAA:
			ip = a.AAAA.String()
		}
		if ip == "" {
			continue
		}
		k := [2]string{q.workload, ip}
		if _, ok := r.answers[k]; !ok && len(r.answers) >= MaxAnswers {
			r.totals.Dropped++
			continue
		}
		r.answers[k] = Answer{Workload: q.workload, IP: ip, Name: key.Name, Source: src, TTL: ttl, At: q.at}
	}
}

func (r *recorder) count(refused, failed bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if refused {
		r.totals.Refused++
	}
	if failed {
		r.totals.Failures++
	}
}

func (r *recorder) snapshot() ResolverTotals {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.totals
}

func (r *recorder) setLogging(on bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logging = on
	if !on {
		r.raw = nil
	}
}

func (r *recorder) rawLog() []RawQuery {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.raw)
}

func (r *recorder) clear(now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.raw, r.pending = nil, nil
	r.since = now
	r.stats, r.names = map[StatKey]*Stat{}, map[string]int{}
	r.answers = map[[2]string]Answer{}
}

func (r *recorder) drain(now time.Time) *Drain {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pending != nil {
		return r.pending
	}
	r.seq++
	d := &Drain{Seq: r.seq, From: r.since, To: now, Stats: make([]Stat, 0, len(r.stats)), Answers: make([]Answer, 0, len(r.answers))}
	for _, s := range r.stats {
		d.Stats = append(d.Stats, *s)
	}
	for _, a := range r.answers {
		d.Answers = append(d.Answers, a)
	}
	r.since = now
	r.stats, r.names = map[StatKey]*Stat{}, map[string]int{}
	r.answers = map[[2]string]Answer{}
	r.pending = d
	return d
}

func (r *recorder) ack(seq uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pending != nil && r.pending.Seq == seq {
		r.pending = nil
	}
}
