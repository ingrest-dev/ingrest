package egress

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/resolver"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	FindingNew     = "new_destination"
	FindingNoDNS   = "no_dns"
	FindingEntropy = "entropy"
	FindingNX      = "nxdomain"
	FindingBlock   = "would_block"
	maxFindings    = 500
	nxMinimum      = 100
	nxFactor       = 5
	findingWindow  = time.Hour
)

type Finding struct {
	Kind     string    `json:"kind"`
	Workload string    `json:"workload"`
	Target   string    `json:"target"`
	At       time.Time `json:"at"`
}

func (s *Service) addFindings(list []Finding) {
	if len(list) == 0 {
		return
	}
	s.findMu.Lock()
	defer s.findMu.Unlock()
	for _, f := range list {
		i := slices.IndexFunc(s.findings, func(o Finding) bool {
			return o.Kind == f.Kind && o.Workload == f.Workload && (o.Target == f.Target || f.Kind == FindingNX)
		})
		if i >= 0 {
			s.findings[i].At, s.findings[i].Target = f.At, f.Target
			continue
		}
		s.findings = append(s.findings, f)
	}
	if len(s.findings) > maxFindings {
		s.findings = s.findings[len(s.findings)-maxFindings:]
	}
}

func (s *Service) Recent(kind string) []Finding {
	cut := s.now().Add(-findingWindow)
	s.findMu.Lock()
	defer s.findMu.Unlock()
	var out []Finding
	for _, f := range s.findings {
		if f.Kind == kind && f.At.After(cut) {
			out = append(out, f)
		}
	}
	return out
}

func destTarget(k destKey, host string) string {
	if host == "" {
		host = k.ip.String()
	}
	return fmt.Sprintf("%s:%d", host, k.port)
}

func outsidePolicy(k destKey, host string, policies map[string]OutboundPolicy, now time.Time) []Finding {
	pol, ok := policies[k.workload]
	if !ok || pol.Mode == ModeOff || pol.allows(host, k.ip) {
		return nil
	}
	return []Finding{{Kind: FindingBlock, Workload: k.workload, Target: destTarget(k, host), At: now}}
}

func (s *Service) judge(ctx context.Context, q *db.Queries, k destKey, host string, uncertain bool, asn int64, st stored, now time.Time) []Finding {
	var out []Finding
	target := destTarget(k, host)
	cut := now.AddDate(0, 0, -st.ConnCfg.LearnDays)
	known, err := q.EgressKnownBefore(ctx, db.EgressKnownBeforeParams{NodeID: store.LocalNode, Workload: k.workload, FirstSeen: cut})
	if err != nil || known == 0 {
		return out
	}
	if seen, err := peerKnown(ctx, q, k, host, asn, now); err != nil || !seen {
		out = append(out, Finding{Kind: FindingNew, Workload: k.workload, Target: target, At: now})
	}
	if st.DNS.Enabled && host == "" && !uncertain && !k.ip.IsPrivate() {
		out = append(out, Finding{Kind: FindingNoDNS, Workload: k.workload, Target: target, At: now})
	}
	return out
}

func peerKnown(ctx context.Context, q *db.Queries, k destKey, host string, asn int64, now time.Time) (bool, error) {
	var n int64
	var err error
	switch {
	case host != "":
		n, err = q.EgressHostKnown(ctx, db.EgressHostKnownParams{NodeID: store.LocalNode, Workload: k.workload, Binary: k.binary, Host: host, Port: int64(k.port), Proto: k.proto, FirstSeen: now})
	case asn != 0:
		n, err = q.EgressASNKnown(ctx, db.EgressASNKnownParams{NodeID: store.LocalNode, Workload: k.workload, Binary: k.binary, Asn: asn, Port: int64(k.port), Proto: k.proto, FirstSeen: now})
	}
	return n > 0, err
}

func (s *Service) keepResolved(ctx context.Context, st stored, list []Finding) []Finding {
	if !slices.ContainsFunc(list, func(f Finding) bool { return f.Kind == FindingNoDNS }) {
		return list
	}
	bypass := map[string]bool{}
	pending, err := s.pending(ctx, st)
	for _, c := range pending {
		if strings.HasPrefix(c.Workload, prefixRootless) {
			bypass[c.Workload+"/"+c.Name] = true
			continue
		}
		bypass[c.Workload] = true
	}
	settled := s.now().Sub(s.started) >= answerWindow
	return slices.DeleteFunc(list, func(f Finding) bool {
		if f.Kind != FindingNoDNS {
			return false
		}
		if f.Workload == WorkloadHost {
			return !st.DNS.Host || !settled
		}
		return err != nil || !settled || bypass[f.Workload]
	})
}

func (s *Service) nxSpikes(names map[nameKey]*nameVal, search []string, now time.Time) {
	count := map[string]int64{}
	for k, v := range names {
		if underSearch(k.name, search) {
			continue
		}
		count[k.workload] += v.nxdomain
	}
	s.findMu.Lock()
	if s.nxBase == nil {
		s.nxBase = map[string]int64{}
	}
	var found []Finding
	for w, n := range count {
		base := s.nxBase[w]
		if n >= nxMinimum && n >= base*nxFactor {
			found = append(found, Finding{Kind: FindingNX, Workload: w, Target: fmt.Sprint(n), At: now})
		}
		s.nxBase[w] = (base*7 + n) / 8
	}
	s.findMu.Unlock()
	s.addFindings(found)
}

func underSearch(name string, search []string) bool {
	name = strings.ToLower(strings.TrimSuffix(name, "."))
	return slices.ContainsFunc(search, func(d string) bool { return strings.HasSuffix(name, "."+d) })
}

func searchDomains(resolvConf []byte, tailnet string) []string {
	var out []string
	add := func(d string) {
		d = strings.ToLower(strings.Trim(d, "."))
		if d != "" && !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	for line := range strings.Lines(string(resolvConf)) {
		f := strings.Fields(line)
		if len(f) > 1 && (f[0] == "search" || f[0] == "domain") {
			for _, d := range f[1:] {
				add(d)
			}
		}
	}
	add(tailnet)
	return out
}

func (s *Service) search(ctx context.Context) []string {
	raw, _ := s.d.Host.ReadFile(ResolvConf)
	return searchDomains(raw, s.tailnet(ctx))
}

const (
	ModeOff     = "off"
	ModeReport  = "report"
	ModeEnforce = "enforce"
)

type OutboundPolicy struct {
	ID        string    `json:"id"`
	Workload  string    `json:"workload"`
	Mode      string    `json:"mode" enum:"off,report,enforce"`
	Domains   []string  `json:"domains" doc:"Allowed names; *.example.com covers the domain and its subdomains"`
	CIDRs     []string  `json:"cidrs" doc:"Allowed addresses or subnets"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (p OutboundPolicy) allows(host string, ip netip.Addr) bool {
	if host != "" {
		for _, d := range p.Domains {
			if resolver.NameMatches(d, host) {
				return true
			}
		}
	}
	for _, c := range p.CIDRs {
		if pfx, ok := cidrPrefix(c); ok && pfx.Contains(ip) {
			return true
		}
	}
	return false
}

func denyName(workload string) string {
	return "deny" + strings.TrimPrefix(setName(workload), "allow")
}

func setName(workload string) string {
	sum := sha256.Sum256([]byte(workload))
	return "allow_" + hex.EncodeToString(sum[:6]) + "_"
}

func deniedAddrs(data []byte) ([]netip.Addr, error) {
	var doc struct {
		Nftables []struct {
			Set *struct {
				Elem []json.RawMessage `json:"elem"`
			} `json:"set"`
		} `json:"nftables"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	var out []netip.Addr
	for _, item := range doc.Nftables {
		if item.Set == nil {
			continue
		}
		for _, raw := range item.Set.Elem {
			var plain string
			if json.Unmarshal(raw, &plain) != nil {
				var wrapped struct {
					Elem struct {
						Val string `json:"val"`
					} `json:"elem"`
				}
				if json.Unmarshal(raw, &wrapped) != nil {
					continue
				}
				plain = wrapped.Elem.Val
			}
			if a, err := netip.ParseAddr(plain); err == nil {
				out = append(out, a)
			}
		}
	}
	return out, nil
}

func (s *Service) checkDenied(ctx context.Context) {
	list, err := s.policies(ctx)
	if err != nil {
		return
	}
	now := s.now()
	var found []Finding
	for _, p := range list {
		if p.Mode != ModeEnforce {
			continue
		}
		for _, suffix := range []string{"4", "6"} {
			data, err := s.d.Host.NftOutput(ctx, "-j", "list", "set", "inet", resolver.NftTable, denyName(p.Workload)+suffix)
			if err != nil {
				continue
			}
			addrs, err := deniedAddrs(data)
			if err != nil {
				continue
			}
			for _, a := range addrs {
				target := a.String()
				if host, _ := s.tables.name(p.Workload, target); host != "" {
					target = host
				}
				found = append(found, Finding{Kind: FindingBlock, Workload: p.Workload, Target: target, At: now})
			}
		}
	}
	s.addFindings(found)
}
