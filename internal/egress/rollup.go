package egress

import (
	"context"
	"log/slog"
	"math"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/resolver"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const maxBuffered = 50000

type destKey struct {
	workload string
	binary   string
	ip       netip.Addr
	port     uint16
	proto    string
}

type destVal struct {
	conns int64
}

type nameKey struct{ workload, name string }

type nameVal struct {
	queries, nxdomain, servfail, blocked, cached int64
	latencyUs                                    int64
}

type buffer struct {
	mu    sync.Mutex
	dests map[destKey]*destVal
	names map[nameKey]*nameVal
}

func newBuffer() *buffer {
	return &buffer{dests: map[destKey]*destVal{}, names: map[nameKey]*nameVal{}}
}

func (b *buffer) addFlow(k destKey) {
	b.mu.Lock()
	defer b.mu.Unlock()
	v := b.dests[k]
	if v == nil {
		if len(b.dests) >= maxBuffered {
			return
		}
		v = &destVal{}
		b.dests[k] = v
	}
	v.conns++
}

func (b *buffer) addStat(st resolver.Stat) {
	b.mu.Lock()
	defer b.mu.Unlock()
	k := nameKey{st.Workload, st.Name}
	v := b.names[k]
	if v == nil {
		if len(b.names) >= maxBuffered {
			return
		}
		v = &nameVal{}
		b.names[k] = v
	}
	n := clampInt(st.Count)
	v.queries += n
	v.cached += clampInt(st.Cached)
	v.blocked += clampInt(st.Blocked)
	v.latencyUs += clampInt(st.LatencyUs)
	switch st.Rcode {
	case "NXDOMAIN":
		v.nxdomain += n
	case "SERVFAIL":
		v.servfail += n
	}
}

func (b *buffer) restore(dests map[destKey]*destVal, names map[nameKey]*nameVal) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for k, v := range dests {
		if have := b.dests[k]; have != nil {
			have.conns += v.conns
		} else if len(b.dests) < maxBuffered {
			b.dests[k] = v
		}
	}
	for k, v := range names {
		if have := b.names[k]; have != nil {
			have.queries += v.queries
			have.nxdomain += v.nxdomain
			have.servfail += v.servfail
			have.blocked += v.blocked
			have.cached += v.cached
			have.latencyUs += v.latencyUs
		} else if len(b.names) < maxBuffered {
			b.names[k] = v
		}
	}
}

func (b *buffer) take() (map[destKey]*destVal, map[nameKey]*nameVal) {
	b.mu.Lock()
	defer b.mu.Unlock()
	d, n := b.dests, b.names
	b.dests, b.names = map[destKey]*destVal{}, map[nameKey]*nameVal{}
	return d, n
}

type drainMark struct {
	seq  uint64
	from time.Time
}

func (s *Service) drainDNS(ctx context.Context) {
	d, err := s.ctl.Drain(ctx)
	if err != nil {
		slog.Debug("dns drain", "err", err)
		return
	}
	mark := drainMark{seq: d.Seq, from: d.From}
	if s.drained.seq == mark.seq && s.drained.from.Equal(mark.from) {
		if err := s.ctl.Ack(ctx, d.Seq); err != nil {
			slog.Debug("dns drain ack", "err", err)
		}
		return
	}
	if slices.ContainsFunc(d.Stats, func(st resolver.Stat) bool { return st.Workload == WorkloadUnknown && st.Source != "" }) {
		if st, err := s.load(ctx); err == nil {
			s.refreshTables(ctx, st)
		}
	}
	for i := range d.Answers {
		d.Answers[i].Workload = s.tables.attribute(d.Answers[i].Workload, d.Answers[i].Source)
	}
	s.tables.addAnswers(d.Answers, s.now())
	for _, st := range d.Stats {
		st.Workload = s.tables.attribute(st.Workload, st.Source)
		s.buf.addStat(st)
	}
	s.drained = mark
	if err := s.ctl.Ack(ctx, d.Seq); err != nil {
		slog.Debug("dns drain ack", "err", err)
	}
}

func (s *Service) flush(ctx context.Context, st stored) {
	s.flushMu.Lock()
	defer s.flushMu.Unlock()
	dests, names := s.buf.take()
	if len(dests) == 0 && len(names) == 0 {
		return
	}
	now := store.Now()
	hour := now.Truncate(time.Hour)
	type hourly struct {
		conns, queries, nx, sf, blocked, cached int64
	}
	stats := map[string]*hourly{}
	stat := func(w string) *hourly {
		if stats[w] == nil {
			stats[w] = &hourly{}
		}
		return stats[w]
	}
	policies, err := s.policyMap(ctx)
	if err != nil {
		slog.Error("egress flush", "err", err)
		s.buf.restore(dests, names)
		return
	}
	var found []Finding
	err = s.d.Store.Tx(ctx, func(q *db.Queries) error {
		for k, v := range dests {
			host, uncertain := s.tables.name(k.workload, k.ip.String())
			var geo struct {
				asn          int64
				org, country string
			}
			if s.d.GeoIP != nil {
				g := s.d.GeoIP(k.ip)
				geo.asn, geo.org, geo.country = int64(g.ASN), g.Org, g.Country
			}
			id, err := uuid.NewV7()
			if err != nil {
				return err
			}
			first, err := q.AddEgressDestination(ctx, db.AddEgressDestinationParams{
				ID: id.String(), NodeID: store.LocalNode, Workload: k.workload, Binary: k.binary, Host: host, Uncertain: boolInt(uncertain), IP: k.ip.String(), Port: int64(k.port), Proto: k.proto,
				Asn: geo.asn, Org: geo.org, Country: geo.country, Category: Category(host), Conns: v.conns, FirstSeen: now, LastSeen: now,
			})
			if err != nil {
				return err
			}
			h := stat(k.workload)
			h.conns += v.conns
			found = append(found, outsidePolicy(k, host, policies, now)...)
			if first.Equal(now) {
				found = append(found, s.judge(ctx, q, k, host, uncertain, geo.asn, st, now)...)
			}
		}
		for k, v := range names {
			id, err := uuid.NewV7()
			if err != nil {
				return err
			}
			first, err := q.AddDNSName(ctx, db.AddDNSNameParams{
				ID: id.String(), NodeID: store.LocalNode, Workload: k.workload, Name: k.name, Category: Category(k.name), Queries: v.queries, Nxdomain: v.nxdomain, Servfail: v.servfail,
				Blocked: v.blocked, Cached: v.cached, LatencyUs: v.latencyUs, FirstSeen: now, LastSeen: now,
			})
			if err != nil {
				return err
			}
			h := stat(k.workload)
			h.queries += v.queries
			h.nx += v.nxdomain
			h.sf += v.servfail
			h.blocked += v.blocked
			h.cached += v.cached
			if first.Equal(now) && suspiciousName(k.name) {
				found = append(found, Finding{Kind: FindingEntropy, Workload: k.workload, Target: k.name, At: now})
			}
		}
		for w, h := range stats {
			err := q.AddEgressStat(ctx, db.AddEgressStatParams{NodeID: store.LocalNode, Workload: w, Hour: hour, Conns: h.conns, Queries: h.queries, Nxdomain: h.nx, Servfail: h.sf, Blocked: h.blocked, Cached: h.cached})
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		slog.Error("egress flush", "err", err)
		s.buf.restore(dests, names)
		return
	}
	s.addFindings(s.keepResolved(ctx, st, found))
	s.nxSpikes(names, s.search(ctx), now)
	s.changed()
}

func clampInt(v uint64) int64 {
	if v > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(v)
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}
