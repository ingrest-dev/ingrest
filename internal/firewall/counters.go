package firewall

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	counterBucket = time.Hour
	countersKeep  = 8 * 24 * time.Hour
)

type Counter struct {
	Key     string `json:"key" doc:"rule:<id>, access:<service>, blocklist, ssh_rate, policy, geo, asn or list:<id>"`
	Packets int64  `json:"packets"`
	Bytes   int64  `json:"bytes"`
}

type counterValue struct{ packets, bytes int64 }

type nftRules struct {
	Nftables []struct {
		Rule *struct {
			Chain   string                       `json:"chain"`
			Handle  int64                        `json:"handle"`
			Comment string                       `json:"comment"`
			Expr    []map[string]json.RawMessage `json:"expr"`
		} `json:"rule"`
	} `json:"nftables"`
}

type ruleCounter struct {
	line  string
	key   string
	value counterValue
}

func parseCounters(out []byte) ([]ruleCounter, error) {
	var doc nftRules
	if err := json.Unmarshal(out, &doc); err != nil {
		return nil, err
	}
	var res []ruleCounter
	for _, item := range doc.Nftables {
		r := item.Rule
		if r == nil || r.Comment == "" {
			continue
		}
		for _, e := range r.Expr {
			raw, ok := e["counter"]
			if !ok {
				continue
			}
			var c struct {
				Packets int64 `json:"packets"`
				Bytes   int64 `json:"bytes"`
			}
			if err := json.Unmarshal(raw, &c); err != nil {
				return nil, err
			}
			res = append(res, ruleCounter{line: fmt.Sprintf("%s/%d", r.Chain, r.Handle), key: r.Comment, value: counterValue{c.Packets, c.Bytes}})
		}
	}
	return res, nil
}

func (s *Service) readCounters(ctx context.Context) ([]ruleCounter, error) {
	out, err := s.nft.Run(ctx, "", "-j", "-t", "list", "table", "inet", Table)
	if err != nil {
		return nil, err
	}
	return parseCounters(out)
}

func (s *Service) sampleCounters(ctx context.Context) error {
	s.mu.Lock()
	confirmed, pending, err := s.load(ctx)
	if err != nil || !effective(confirmed, pending).Enabled || !s.nft.Available() {
		s.mu.Unlock()
		return err
	}
	if s.counterGen != s.installs || s.counterPrev == nil {
		s.counterPrev = map[string]counterValue{}
		s.counterGen = s.installs
	}
	list, err := s.readCounters(ctx)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	deltas := map[string]counterValue{}
	for _, c := range list {
		prev := s.counterPrev[c.line]
		d := counterValue{c.value.packets - prev.packets, c.value.bytes - prev.bytes}
		if d.packets < 0 || d.bytes < 0 {
			d = c.value
		}
		s.counterPrev[c.line] = c.value
		if d.packets == 0 && d.bytes == 0 {
			continue
		}
		sum := deltas[c.key]
		deltas[c.key] = counterValue{sum.packets + d.packets, sum.bytes + d.bytes}
	}
	s.mu.Unlock()
	if len(deltas) == 0 {
		return nil
	}
	bucket := s.now().UTC().Truncate(counterBucket)
	return s.st.Tx(ctx, func(q *db.Queries) error {
		for key, d := range deltas {
			if err := q.AddFirewallCounters(ctx, db.AddFirewallCountersParams{NodeID: store.LocalNode, RuleKey: key, Bucket: bucket, Packets: d.packets, Bytes: d.bytes}); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Service) Counters(ctx context.Context, hours int) ([]Counter, error) {
	since := s.now().UTC().Add(-time.Duration(hours) * time.Hour).Truncate(counterBucket)
	rows, err := s.st.Q.SumFirewallCounters(ctx, db.SumFirewallCountersParams{NodeID: store.LocalNode, Bucket: since})
	if err != nil {
		return nil, err
	}
	out := make([]Counter, 0, len(rows))
	for _, r := range rows {
		out = append(out, Counter{Key: r.RuleKey, Packets: r.Packets, Bytes: r.Bytes})
	}
	return out, nil
}

func (s *Service) purgeHistory(ctx context.Context) {
	now := s.now().UTC()
	if err := s.st.Q.PurgeFirewallCounters(ctx, now.Add(-countersKeep)); err != nil {
		slog.Error("purge firewall counters", "err", err)
	}
	if err := s.st.Q.PurgeFirewallBans(ctx, now.Add(-BanMemory)); err != nil {
		slog.Error("purge firewall ban history", "err", err)
	}
}
