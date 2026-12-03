package resolver

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/miekg/dns"
)

const (
	NftTable   = "ingrest-egress"
	setTimeout = 3 * time.Second
	minSetTTL  = 300
	maxSetTTL  = 3600
	maxSetKeys = 100000
)

type setEntry struct {
	set, ip string
	name    string
	refresh time.Time
	expires time.Time
}

type setCache struct {
	mu    sync.Mutex
	items map[string]setEntry
}

func runNft(ctx context.Context, script string) error {
	cmd := exec.CommandContext(ctx, "nft", "-f", "-")
	cmd.Stdin = strings.NewReader(script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func elementScript(set, ip string, ttl int) string {
	el := "element inet " + NftTable + " " + set
	return fmt.Sprintf("add %[1]s { %[2]s }\ndelete %[1]s { %[2]s }\nadd %[1]s { %[2]s timeout %[3]ds }\n", el, ip, ttl)
}

func domainAllowed(domains []string, name string) bool {
	name = normName(name)
	for _, d := range domains {
		if NameMatches(strings.ToLower(d), name) {
			return true
		}
	}
	return false
}

func (c *setCache) due(set, ip string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.items[set+"|"+ip]
	return !ok || !now.Before(e.refresh)
}

func (c *setCache) mark(list []setEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items == nil || len(c.items)+len(list) > maxSetKeys {
		c.items = map[string]setEntry{}
	}
	for _, e := range list {
		c.items[e.set+"|"+e.ip] = e
	}
}

func (c *setCache) live(now time.Time, sets map[string]bool) []setEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	maps.DeleteFunc(c.items, func(_ string, e setEntry) bool { return !now.Before(e.expires) || !sets[e.set] })
	return slices.Collect(maps.Values(c.items))
}

func (c *setCache) retain(sets map[string]bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	maps.DeleteFunc(c.items, func(_ string, e setEntry) bool { return !sets[e.set] })
}

func (c *setCache) revoke(sets map[string]bool, allowed func(string) bool, now time.Time) []setEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	maps.DeleteFunc(c.items, func(_ string, e setEntry) bool { return sets[e.set] && !allowed(e.name) })
	var out []setEntry
	for _, e := range c.items {
		if sets[e.set] && now.Before(e.expires) {
			out = append(out, e)
		}
	}
	return out
}

func (c *setCache) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.items = nil
}

func (s *Server) enforce(st *state, workload, name string, resp *dns.Msg) {
	e, ok := st.enforced[workload]
	if !ok || resp.Rcode != dns.RcodeSuccess || !domainAllowed(e.Domain, name) {
		return
	}
	now := s.now()
	var script strings.Builder
	var added []setEntry
	for _, rr := range resp.Answer {
		ip, set := "", ""
		switch a := rr.(type) {
		case *dns.A:
			ip, set = a.A.String(), e.Set
		case *dns.AAAA:
			ip, set = a.AAAA.String(), e.Set6
		}
		if ip == "" || set == "" || !s.sets.due(set, ip, now) {
			continue
		}
		ttl := min(max(int(rr.Header().Ttl), minSetTTL), maxSetTTL)
		life := time.Duration(ttl) * time.Second
		script.WriteString(elementScript(set, ip, ttl))
		added = append(added, setEntry{set: set, ip: ip, name: name, refresh: now.Add(life / 2), expires: now.Add(life)})
	}
	if len(added) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), setTimeout)
	defer cancel()
	if err := s.nft(ctx, script.String()); err != nil {
		slog.Error("add addresses to egress set", "workload", workload, "err", err)
		return
	}
	s.sets.mark(added)
}

func lostDomains(was, now []string) bool {
	return slices.ContainsFunc(was, func(d string) bool { return !slices.Contains(now, d) })
}

func (s *Server) revoke(old, next map[string]EnforcedWorkload) error {
	now := s.now()
	var script strings.Builder
	for workload, was := range old {
		cur, ok := next[workload]
		if !ok || !lostDomains(was.Domain, cur.Domain) {
			continue
		}
		fmt.Fprintf(&script, "flush set inet %[1]s %[2]s\nflush set inet %[1]s %[3]s\n", NftTable, cur.Set, cur.Set6)
		sets := map[string]bool{cur.Set: true, cur.Set6: true}
		keep := func(name string) bool { return domainAllowed(cur.Domain, name) }
		for _, e := range s.sets.revoke(sets, keep, now) {
			script.WriteString(elementScript(e.set, e.ip, max(int(e.expires.Sub(now)/time.Second), 1)))
		}
	}
	if script.Len() == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), setTimeout)
	defer cancel()
	return s.nft(ctx, script.String())
}

func (s *Server) restoreSets(ctx context.Context) error {
	st := s.st.Load()
	if st == nil {
		return nil
	}
	names := map[string]bool{}
	for _, e := range st.enforced {
		names[e.Set], names[e.Set6] = true, true
	}
	now := s.now()
	var script strings.Builder
	for _, e := range s.sets.live(now, names) {
		script.WriteString(elementScript(e.set, e.ip, max(int(e.expires.Sub(now)/time.Second), 1)))
	}
	if script.Len() == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, setTimeout)
	defer cancel()
	if err := s.nft(ctx, script.String()); err != nil {
		s.sets.reset()
		return err
	}
	return nil
}
