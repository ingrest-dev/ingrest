package resolver

import (
	"net"
	"net/netip"
	"strings"

	"github.com/miekg/dns"
)

const (
	ActionBlock    = "block"
	ActionOverride = "override"
	overrideTTL    = 60
)

func NameMatches(pattern, name string) bool {
	if rest, ok := strings.CutPrefix(pattern, "*."); ok {
		return name == rest || strings.HasSuffix(name, "."+rest)
	}
	return name == pattern
}

func Match(rules []Rule, workload, name string) *Rule {
	name = normName(name)
	var global *Rule
	for i := range rules {
		r := &rules[i]
		if !NameMatches(strings.ToLower(r.Name), name) {
			continue
		}
		if r.Workload == workload && workload != "" {
			return r
		}
		if r.Workload == "" && global == nil {
			global = r
		}
	}
	return global
}

func applyRule(req *dns.Msg, r *Rule) *dns.Msg {
	m := new(dns.Msg)
	m.SetReply(req)
	m.RecursionAvailable = true
	if r.Action == ActionBlock {
		m.Rcode = dns.RcodeNameError
		return m
	}
	q := req.Question[0]
	for _, s := range r.Answers {
		ip, err := netip.ParseAddr(s)
		if err != nil {
			continue
		}
		hdr := dns.RR_Header{Name: q.Name, Class: dns.ClassINET, Ttl: overrideTTL}
		switch {
		case ip.Is4() && q.Qtype == dns.TypeA:
			hdr.Rrtype = dns.TypeA
			m.Answer = append(m.Answer, &dns.A{Hdr: hdr, A: net.IP(ip.AsSlice())})
		case ip.Is6() && q.Qtype == dns.TypeAAAA:
			hdr.Rrtype = dns.TypeAAAA
			m.Answer = append(m.Answer, &dns.AAAA{Hdr: hdr, AAAA: net.IP(ip.AsSlice())})
		}
	}
	return m
}
