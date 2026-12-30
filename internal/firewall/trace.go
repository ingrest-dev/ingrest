package firewall

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

const (
	StepFail2ban  = "fail2ban"
	StepAllowlist = "allowlist"
	StepBans      = "bans"
	StepIntel     = "intel"
	StepSSHRate   = "ssh_rate"
	StepRules     = "rules"
	StepEssential = "essential"
	StepPolicy    = "policy"

	VerdictPass   = "pass"
	VerdictAccept = "accept"
	VerdictDrop   = "drop"
	VerdictLimit  = "limit"
	VerdictSkip   = "skip"
)

type TraceStep struct {
	Step    string `json:"step" enum:"fail2ban,allowlist,bans,intel,ssh_rate,rules,essential,policy"`
	Verdict string `json:"verdict" enum:"pass,accept,drop,limit,skip" doc:"pass goes on to the next step, limit passes up to the SSH rate, skip means the step does not run here"`
	Field   string `json:"field,omitempty" doc:"Configuration field that decided, such as rules[2]"`
	Detail  string `json:"detail,omitempty"`
}

type Trace struct {
	Enabled bool        `json:"enabled"`
	Allowed bool        `json:"allowed"`
	Country string      `json:"country,omitempty"`
	ASN     uint32      `json:"asn,omitempty"`
	Steps   []TraceStep `json:"steps"`
}

func trace(in accessInput) []TraceStep {
	c, ip := in.cfg, in.caller.IP
	proto := protoOf(in.proto)
	steps := make([]TraceStep, 0, 7)
	add := func(step, verdict, field, detail string) []TraceStep {
		steps = append(steps, TraceStep{Step: step, Verdict: verdict, Field: field, Detail: detail})
		return steps
	}
	redirect := -1
	if !in.forward {
		redirect = slices.IndexFunc(c.Forwards, func(f Forward) bool {
			return !f.Disabled && !f.remote() && f.Protocol == proto && f.Port == in.port && (f.Interface == "" || f.Interface == in.caller.Iface)
		})
		if redirect >= 0 {
			in.port = c.Forwards[redirect].TargetPort
		}
	}
	if inAny(in.allow, ip) {
		return add(StepAllowlist, VerdictAccept, SetAllow, "")
	}
	add(StepAllowlist, VerdictPass, "", "")
	if inAny(in.block, ip) {
		return add(StepBans, VerdictDrop, SetBlock, "")
	}
	add(StepBans, VerdictPass, "", "")
	switch {
	case in.excepted():
		add(StepIntel, VerdictPass, "exceptions", "excepted")
	case in.trustedBot() && (renderInput{Config: c}).hasIntel():
		add(StepIntel, VerdictPass, KeyTrusted, "trusted bot")
	case in.acme && !in.forward && proto == "tcp" && in.port == 80 && (renderInput{Config: c}).hasIntel():
		add(StepIntel, VerdictPass, "acme_window", "certificate validation")
	case in.country != "" && slices.Contains(c.GeoBlock, in.country):
		return add(StepIntel, VerdictDrop, "geo_block", in.country)
	case in.asn != 0 && slices.Contains(c.ASNBlock, in.asn):
		return add(StepIntel, VerdictDrop, "asn_block", fmt.Sprintf("AS%d", in.asn))
	default:
		for i, l := range c.Lists {
			if !l.Disabled && !l.source() && inAny(in.lists[l.ID], ip) {
				return add(StepIntel, VerdictDrop, fmt.Sprintf("lists[%d]", i), l.Name)
			}
		}
		add(StepIntel, VerdictPass, "", "")
	}
	if !in.forward && proto == "tcp" && c.SSHRate > 0 && slices.Contains(in.ssh, in.port) {
		add(StepSSHRate, VerdictLimit, "ssh_rate", strconv.Itoa(c.SSHRate))
	}
	for i, r := range c.Rules {
		if r.Disabled || !portMatches(r, proto, in.port) || !r.matchesFamily(ip.Is6()) || (r.Interface != "" && r.Interface != in.caller.Iface) {
			continue
		}
		f := fmt.Sprintf("rules[%d]", i)
		if r.Action == "only" {
			if slices.Contains(in.keep, ip) || sourceMatches(r.Sources, in) {
				return add(StepRules, VerdictAccept, f, r.Comment)
			}
			return add(StepRules, VerdictDrop, f, r.Comment)
		}
		if !sourceMatches(r.Sources, in) {
			continue
		}
		if r.Action == "accept" {
			return add(StepRules, VerdictAccept, f, r.Comment)
		}
		return add(StepRules, VerdictDrop, f, r.Comment)
	}
	if redirect >= 0 && !limitedTarget(c.Forwards[redirect], in.ess) {
		return add(StepRules, VerdictAccept, fmt.Sprintf("forwards[%d]", redirect), c.Forwards[redirect].Comment)
	}
	for i, f := range c.Forwards {
		if in.forward && !f.Disabled && f.remote() && f.Protocol == proto && f.Port == in.port && (f.Interface == "" || f.Interface == in.caller.Iface) {
			return add(StepRules, VerdictAccept, fmt.Sprintf("forwards[%d]", i), f.Comment)
		}
	}
	add(StepRules, VerdictPass, "", "")
	if in.forward {
		add(StepEssential, VerdictSkip, "", "")
	} else {
		if i := slices.IndexFunc(in.ess, func(p Port) bool { return p.Protocol == proto && p.Port == in.port }); i >= 0 {
			p := in.ess[i]
			kept := p.Service == ServicePanel && inAny(in.trusted, ip) || p.Service != ServicePanel && slices.Contains(in.keep, ip)
			switch {
			case len(p.Interfaces) > 0 && !slices.Contains(p.Interfaces, in.caller.Iface):
				return add(StepEssential, VerdictDrop, ServicePanel, "interface "+strings.Join(p.Interfaces, ", "))
			case len(p.Sources) > 0 && in.acme && p.Service == ServiceWeb && proto == "tcp" && in.port == 80:
				return add(StepEssential, VerdictAccept, "acme_window", "certificate validation")
			case len(p.Sources) > 0 && !kept && sitePort(p.Service) && geoSources(p.Sources) && in.trustedBot():
				return add(StepEssential, VerdictAccept, accessFieldOf(in.cfg, p.Service), "trusted bot")
			case len(p.Sources) > 0 && !kept && !sourceMatches(p.Sources, in):
				return add(StepEssential, VerdictDrop, accessFieldOf(in.cfg, p.Service), p.Service)
			}
			return add(StepEssential, VerdictAccept, "", "")
		}
		add(StepEssential, VerdictPass, "", "")
	}
	if c.Policy == "drop" {
		return add(StepPolicy, VerdictDrop, "policy", "")
	}
	return add(StepPolicy, VerdictAccept, "", "")
}

func accessFieldOf(cfg Config, service string) string {
	if i := slices.IndexFunc(cfg.Access, func(a PortAccess) bool { return a.Service == service }); i >= 0 {
		return fmt.Sprintf("access[%d]", i)
	}
	return "access"
}

func protoOf(proto string) string {
	if proto == "" {
		return "tcp"
	}
	return proto
}

func (s *Service) accessFor(ctx context.Context, cfg Config, caller Caller) (accessInput, error) {
	ssh := s.sshPorts(ctx)
	ess, err := s.essentialsFor(ctx, ssh)
	if err != nil {
		return accessInput{}, err
	}
	caller.IP = caller.IP.WithZone("")
	in := accessInput{cfg: cfg, ess: withAccess(ess, cfg), ssh: ssh, caller: caller, lists: s.listPrefixes(ctx, cfg)}
	for _, set := range []string{SetAllow, SetBlock} {
		entries, err := s.Entries(ctx, set)
		if err != nil {
			return accessInput{}, err
		}
		for _, e := range entries {
			if set == SetAllow {
				in.allow = append(in.allow, prefixOf(e.CIDR))
			} else {
				in.block = append(in.block, prefixOf(e.CIDR))
			}
		}
	}
	s.lookup(&in)
	in.keep = s.protected(ctx)
	in.trusted = s.trusted()
	return in, nil
}

func (s *Service) Trace(ctx context.Context, address string, port int, proto string, forward bool) (*Trace, error) {
	ip, err := netip.ParseAddr(strings.TrimSpace(address))
	if err != nil {
		return nil, invalid("address", "IP address expected")
	}
	ip = ip.Unmap()
	if port < 1 || port > 65535 {
		return nil, invalid("port", "must be between 1 and 65535")
	}
	s.mu.Lock()
	confirmed, pending, err := s.load(ctx)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	cfg := effective(confirmed, pending)
	in, err := s.accessFor(ctx, cfg, Caller{IP: ip})
	if err != nil {
		return nil, err
	}
	in.port, in.proto, in.forward = port, proto, forward
	in.acme = !s.acmeWindow().IsZero()
	out := &Trace{Enabled: cfg.Enabled && (!forward || cfg.Containers), Country: in.country, ASN: in.asn}
	first := TraceStep{Step: StepFail2ban, Verdict: VerdictSkip}
	if !forward && protoOf(proto) == "tcp" && slices.Contains(in.ssh, port) {
		first.Verdict = VerdictPass
		if s.env.Fail2banJail != nil {
			if jail := s.env.Fail2banJail(ctx, ip); jail != "" {
				first.Verdict, first.Detail = VerdictDrop, jail
			}
		}
	}
	out.Steps = []TraceStep{first}
	switch {
	case first.Verdict == VerdictDrop:
	case !out.Enabled:
		out.Allowed = true
	default:
		out.Steps = append(out.Steps, trace(in)...)
		out.Allowed = out.Steps[len(out.Steps)-1].Verdict != VerdictDrop
	}
	return out, nil
}
