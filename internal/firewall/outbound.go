package firewall

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"maps"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/netmatch"
)

const (
	maxOutbound  = 200
	listPrefix   = netmatch.ListPrefix
	chainOutFwd  = "outbound_forward"
	chainOutHost = "outbound_host"

	workloadDebounce = 200 * time.Millisecond

	TargetAll       = "all"
	TargetContainer = "container"
	TargetNetwork   = "network"
	TargetUser      = "user"
	TargetHost      = "host"
)

var targetNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

type DenyTarget struct {
	Kind string `json:"kind" enum:"all,container,network,user,host" doc:"all covers containers and rootless users, not the host"`
	Name string `json:"name,omitempty" maxLength:"128" doc:"Container, Docker network or rootless user"`
}

type OutboundDeny struct {
	ID           string     `json:"id,omitempty" doc:"Assigned on save"`
	Disabled     bool       `json:"disabled,omitempty"`
	Comment      string     `json:"comment,omitempty" maxLength:"128"`
	Target       DenyTarget `json:"target"`
	Destinations []string   `json:"destinations,omitempty" doc:"IP addresses, CIDRs, @country:XX, @asn:NNN or @list:<id>; empty matches every destination"`
	Protocol     string     `json:"protocol" enum:"tcp,udp,any"`
	Ports        string     `json:"ports,omitempty" maxLength:"256" doc:"Port, range or list; empty matches every port"`
	Action       string     `json:"action" enum:"drop,reject,only" doc:"only allows the listed destinations and drops the rest of the matching traffic; a container, network or user target, one rule per target"`
}

type Workloads struct {
	Containers map[string][]netip.Addr
	Rootless   []string
	HostNet    []string
	Bridges    map[string]string
	Users      map[string]int
}

type HostNeed struct {
	Name     string
	Addr     netip.Addr
	Protocol string
	Port     int
}

func normalizeDestination(c *Config, s string) (string, error) {
	s = strings.TrimSpace(s)
	if id, ok := strings.CutPrefix(s, listPrefix); ok {
		for _, l := range c.Lists {
			if l.ID == id {
				if l.Disabled {
					return "", fmt.Errorf("list %q is turned off", l.Name)
				}
				return s, nil
			}
		}
		return "", fmt.Errorf("%q is not a subscribed list", id)
	}
	low := strings.ToLower(s)
	if strings.HasPrefix(s, "@") && !strings.HasPrefix(low, countryPrefix) && !strings.HasPrefix(low, asnPrefix) {
		return "", fmt.Errorf("%q: use a country, an AS number or a list", s)
	}
	return normalizeSource(s)
}

func normalizeOutbound(c *Config) error {
	if len(c.Outbound) > maxOutbound {
		return invalid("outbound", "at most %d rules", maxOutbound)
	}
	seen := map[string]bool{}
	only := map[DenyTarget]bool{}
	for i := range c.Outbound {
		r := &c.Outbound[i]
		f := fmt.Sprintf("outbound[%d]", i)
		if err := normalizeEntry(f, seen, &r.ID, &r.Comment, ""); err != nil {
			return err
		}
		switch r.Target.Kind {
		case TargetAll, TargetHost:
			r.Target.Name = ""
		case TargetContainer, TargetNetwork, TargetUser:
			if !targetNameRe.MatchString(r.Target.Name) {
				return invalid(f+".target.name", "a name of letters, digits, dots, dashes or underscores is required")
			}
		default:
			return invalid(f+".target.kind", "must be all, container, network, user or host")
		}
		if r.Protocol == "" {
			r.Protocol = "any"
		}
		if !slices.Contains([]string{"tcp", "udp", "any"}, r.Protocol) {
			return invalid(f+".protocol", "must be tcp, udp or any")
		}
		if r.Action == "" {
			r.Action = "drop"
		}
		if !slices.Contains([]string{"drop", "reject", "only"}, r.Action) {
			return invalid(f+".action", "must be drop, reject or only")
		}
		ports, err := parsePorts(r.Ports)
		if err != nil {
			return invalid(f+".ports", "%v", err)
		}
		r.Ports = joinPorts(ports)
		if len(r.Destinations) > maxSources {
			return invalid(f+".destinations", "at most %d destinations", maxSources)
		}
		var dests []string
		for j, d := range r.Destinations {
			n, err := normalizeDestination(c, d)
			if err != nil {
				return invalid(fmt.Sprintf("%s.destinations[%d]", f, j), "%v", err)
			}
			if !slices.Contains(dests, n) {
				dests = append(dests, n)
			}
		}
		r.Destinations = dests
		if r.Action == "only" {
			if r.Target.Kind == TargetAll || r.Target.Kind == TargetHost {
				return invalid(f+".action", "only works for a container, a network or a rootless user")
			}
			if len(dests) == 0 {
				return invalid(f+".destinations", "list the destinations this rule allows")
			}
			if !r.Disabled && only[r.Target] {
				return invalid(f+".target.name", "this target already has an only rule: add the destinations there")
			}
			only[r.Target] = !r.Disabled || only[r.Target]
		}
		if len(dests) == 0 && r.Ports == "" && (r.Target.Kind == TargetAll || r.Target.Kind == TargetHost) {
			return invalid(f, "this rule would cut every connection: set a destination or a port")
		}
	}
	if len(c.Outbound) == 0 {
		c.Outbound = nil
	}
	return nil
}

func activeOutbound(list []OutboundDeny) []OutboundDeny {
	return slices.DeleteFunc(slices.Clone(list), func(r OutboundDeny) bool { return r.Disabled })
}

func needsWorkloads(list []OutboundDeny) bool {
	return slices.ContainsFunc(list, func(r OutboundDeny) bool { return !r.Disabled && r.Target.Kind != TargetHost })
}

func containerSet(name string) string {
	sum := sha256.Sum256([]byte(name))
	return "ob_" + hex.EncodeToString(sum[:6]) + "_"
}

type matchPart struct {
	fam  string
	text string
}

func destinationParts(in renderInput, r OutboundDeny) []matchPart {
	if len(r.Destinations) == 0 {
		return []matchPart{{}}
	}
	var out []matchPart
	var v4, v6 []string
	for _, d := range r.Destinations {
		switch {
		case strings.HasPrefix(d, countryPrefix):
			name := countrySet(strings.TrimPrefix(d, countryPrefix))
			out = append(out, matchPart{"4", "ip daddr @" + name + "4"}, matchPart{"6", "ip6 daddr @" + name + "6"})
		case strings.HasPrefix(d, asnPrefix):
			if n, err := strconv.ParseUint(strings.TrimPrefix(d, asnPrefix), 10, 32); err == nil {
				name := asnSet(uint32(n))
				out = append(out, matchPart{"4", "ip daddr @" + name + "4"}, matchPart{"6", "ip6 daddr @" + name + "6"})
			}
		case strings.HasPrefix(d, listPrefix):
			id := strings.TrimPrefix(d, listPrefix)
			i := slices.IndexFunc(in.Config.Lists, func(l IPList) bool { return l.ID == id })
			if i >= 0 {
				out = append(out, matchPart{"4", "ip daddr @" + listSet(i) + "4"}, matchPart{"6", "ip6 daddr @" + listSet(i) + "6"})
			}
		case isV6(d):
			v6 = append(v6, d)
		default:
			v4 = append(v4, d)
		}
	}
	if len(v4) > 0 {
		out = append(out, matchPart{"4", "ip daddr " + addrSet(v4)})
	}
	if len(v6) > 0 {
		out = append(out, matchPart{"6", "ip6 daddr " + addrSet(v6)})
	}
	return out
}

func exceptParts(parts []matchPart) []matchPart {
	var out []matchPart
	for _, fam := range []struct{ fam, proto string }{{"4", "ipv4"}, {"6", "ipv6"}} {
		var texts []string
		for _, p := range parts {
			if p.fam == fam.fam {
				texts = append(texts, strings.Replace(p.text, " daddr ", " daddr != ", 1))
			}
		}
		if len(texts) == 0 {
			texts = []string{"meta nfproto " + fam.proto}
		}
		out = append(out, matchPart{fam.fam, strings.Join(texts, " ")})
	}
	return out
}

func coversDNS(r OutboundDeny) bool {
	if r.Ports == "" {
		return true
	}
	ports, err := parsePorts(r.Ports)
	return err == nil && slices.ContainsFunc(ports, func(p portRange) bool { return p.contains(53) })
}

func userSet(in renderInput) string {
	uids := slices.Sorted(maps.Values(in.Workloads.Users))
	if len(uids) == 0 {
		return ""
	}
	parts := make([]string, len(uids))
	for i, u := range uids {
		parts[i] = strconv.Itoa(u)
	}
	if len(parts) == 1 {
		return "meta skuid " + parts[0]
	}
	return "meta skuid { " + strings.Join(parts, ", ") + " }"
}

func forwardSources(in renderInput, r OutboundDeny) []matchPart {
	switch r.Target.Kind {
	case TargetContainer:
		set := containerSet(r.Target.Name)
		return []matchPart{{"4", "ip saddr @" + set + "4"}, {"6", "ip6 saddr @" + set + "6"}}
	case TargetNetwork:
		if br := in.Workloads.Bridges[r.Target.Name]; br != "" {
			return []matchPart{{"", fmt.Sprintf("iifname %q", br)}}
		}
	case TargetAll:
		var out []matchPart
		for _, iface := range slices.Concat(containerIfaces, in.Bridges) {
			out = append(out, matchPart{"", fmt.Sprintf("iifname %q", iface)})
		}
		return out
	}
	return nil
}

func hostSources(in renderInput, r OutboundDeny) []matchPart {
	switch r.Target.Kind {
	case TargetHost:
		return []matchPart{{}}
	case TargetUser:
		if uid, ok := in.Workloads.Users[r.Target.Name]; ok {
			return []matchPart{{"", "meta skuid " + strconv.Itoa(uid)}}
		}
	case TargetAll:
		if set := userSet(in); set != "" {
			return []matchPart{{"", set}}
		}
	}
	return nil
}

func peerMatch(in renderInput) string {
	var parts []string
	for _, iface := range slices.Concat(containerIfaces, in.Bridges) {
		parts = append(parts, fmt.Sprintf("oifname != %q", iface))
	}
	return strings.Join(parts, " ")
}

func joinMatch(parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(p string) bool { return p == "" }), " ")
}

func outboundLines(in renderInput, sources func(renderInput, OutboundDeny) []matchPart, prefix string) []string {
	var out []string
	for _, only := range []bool{false, true} {
		for i, r := range in.Config.Outbound {
			if r.Disabled || (r.Action == "only") != only {
				continue
			}
			l4 := strings.TrimSpace(l4Match(Rule{Protocol: r.Protocol, Ports: r.Ports}, false))
			action, parts := r.Action, destinationParts(in, r)
			if only {
				action, parts = "drop", exceptParts(parts)
			}
			verdict := fmt.Sprintf("counter %s comment %q", action, ruleKeyPrefix+r.ID)
			field := fmt.Sprintf("# field: outbound[%d]", i)
			for _, src := range sources(in, r) {
				if only && coversDNS(r) {
					out = append(out, field, joinMatch(src.text, prefix, "ct state new", "meta l4proto { tcp, udp } th dport 53 accept"))
				}
				for _, dst := range parts {
					if src.fam != "" && dst.fam != "" && src.fam != dst.fam {
						continue
					}
					out = append(out, field, joinMatch(src.text, prefix, "ct state new", dst.text, l4, verdict))
				}
			}
		}
	}
	return out
}

func renderOutboundSets(w *writer, in renderInput) {
	var names []string
	for _, r := range in.Config.Outbound {
		if !r.Disabled && r.Target.Kind == TargetContainer && !slices.Contains(names, r.Target.Name) {
			names = append(names, r.Target.Name)
		}
	}
	for _, name := range names {
		v4, v6 := splitAddrs(in.Workloads.Containers[name])
		for fam, elems := range [][]string{v4, v6} {
			fam := strconv.Itoa(4 + 2*fam)
			w.open("set %s%s", containerSet(name), fam)
			w.line("type ipv%s_addr", fam)
			if len(elems) > 0 {
				w.line("elements = { %s }", strings.Join(elems, ", "))
			}
			w.close()
		}
	}
}

func splitAddrs(list []netip.Addr) (v4, v6 []string) {
	for _, a := range list {
		if a.Is6() {
			v6 = append(v6, a.String())
		} else {
			v4 = append(v4, a.String())
		}
	}
	slices.Sort(v4)
	slices.Sort(v6)
	return v4, v6
}

func renderOutboundChains(w *writer, in renderInput) {
	if lines := outboundLines(in, forwardSources, peerMatch(in)); len(lines) > 0 {
		w.open("chain %s", chainOutFwd)
		w.line("type filter hook forward priority filter - 1; policy accept;")
		for _, l := range lines {
			w.line("%s", l)
		}
		w.close()
	}
	if lines := outboundLines(in, hostSources, `oifname != "lo"`); len(lines) > 0 {
		w.open("chain %s", chainOutHost)
		w.line("type filter hook output priority filter; policy accept;")
		for _, l := range lines {
			w.line("%s", l)
		}
		w.close()
	}
}

func outboundCovers(r OutboundDeny, need HostNeed, country func(netip.Addr) string, asn func(netip.Addr) uint32, lists map[string][]netip.Prefix) bool {
	if r.Protocol != "any" && r.Protocol != need.Protocol {
		return false
	}
	if r.Ports != "" {
		ports, err := parsePorts(r.Ports)
		if err != nil || !slices.ContainsFunc(ports, func(p portRange) bool { return p.contains(need.Port) }) {
			return false
		}
	}
	if len(r.Destinations) == 0 {
		return true
	}
	for _, d := range r.Destinations {
		switch {
		case strings.HasPrefix(d, countryPrefix):
			if country != nil && country(need.Addr) == strings.TrimPrefix(d, countryPrefix) {
				return true
			}
		case strings.HasPrefix(d, asnPrefix):
			if asn != nil && strconv.FormatUint(uint64(asn(need.Addr)), 10) == strings.TrimPrefix(d, asnPrefix) {
				return true
			}
		case strings.HasPrefix(d, listPrefix):
			for _, p := range lists[strings.TrimPrefix(d, listPrefix)] {
				if p.Contains(need.Addr) {
					return true
				}
			}
		default:
			if prefixOf(d).Contains(need.Addr) {
				return true
			}
		}
	}
	return false
}

func outboundKey(r OutboundDeny) string {
	return fmt.Sprint(r.Target, r.Destinations, r.Protocol, r.Ports, r.Action)
}

func (s *Service) checkOutbound(ctx context.Context, cfg, old Config) error {
	known := map[string]bool{}
	for _, r := range activeOutbound(old.Outbound) {
		known[outboundKey(r)] = true
	}
	w := s.renderWorkloads(ctx, cfg)
	var needs []HostNeed
	var lists map[string][]netip.Prefix
	loaded := false
	for i, r := range cfg.Outbound {
		if r.Disabled || known[outboundKey(r)] {
			continue
		}
		f := fmt.Sprintf("outbound[%d]", i)
		switch r.Target.Kind {
		case TargetContainer:
			if slices.Contains(w.Rootless, r.Target.Name) {
				return invalid(f+".target.name", "%s runs under a rootless user: choose that user as the target", r.Target.Name)
			}
			if slices.Contains(w.HostNet, r.Target.Name) {
				return invalid(f+".target.name", "%s uses the host network: it counts as the host", r.Target.Name)
			}
		case TargetHost:
			if !loaded {
				loaded = true
				if s.env.HostNeeds != nil {
					needs = s.env.HostNeeds(ctx)
				}
				lists = s.listPrefixes(ctx, cfg)
			}
			for _, need := range needs {
				if outboundCovers(r, need, s.env.Country, s.env.ASN, lists) {
					return invalid(f, "this rule cuts the server off from %s (%s port %d)", need.Name, need.Addr, need.Port)
				}
			}
		}
	}
	return nil
}

func (s *Service) renderWorkloads(ctx context.Context, cfg Config) Workloads {
	if !needsWorkloads(cfg.Outbound) || s.env.Workloads == nil {
		return Workloads{}
	}
	w, err := s.env.Workloads(ctx)
	if err != nil {
		slog.Warn("firewall workloads, keeping the last ones", "err", err)
		return s.renderedLoads
	}
	return w
}

func workloadShape(w Workloads) string {
	return fmt.Sprint(w.Bridges, w.Users)
}

func (s *Service) WorkloadsChanged() {
	select {
	case s.workloads <- struct{}{}:
	default:
	}
}

func (s *Service) refreshWorkloads(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	confirmed, pending, err := s.load(ctx)
	if err != nil {
		slog.Warn("firewall state", "err", err)
		return
	}
	s.refreshWorkloadsLocked(ctx, effective(confirmed, pending))
}

func (s *Service) refreshWorkloadsLocked(ctx context.Context, cfg Config) {
	if !cfg.Enabled || !needsWorkloads(cfg.Outbound) || !s.nft.Available() {
		return
	}
	w := s.renderWorkloads(ctx, cfg)
	if workloadShape(w) != workloadShape(s.renderedLoads) {
		if err := s.installConfig(ctx, cfg); err != nil {
			slog.Warn("refresh outbound rules", "err", err)
		}
		return
	}
	var b strings.Builder
	done := map[string]bool{}
	for _, r := range activeOutbound(cfg.Outbound) {
		name := r.Target.Name
		if r.Target.Kind != TargetContainer || done[name] {
			continue
		}
		done[name] = true
		if slices.Equal(w.Containers[name], s.renderedLoads.Containers[name]) {
			continue
		}
		v4, v6 := splitAddrs(w.Containers[name])
		for fam, elems := range [][]string{v4, v6} {
			set := containerSet(name) + strconv.Itoa(4+2*fam)
			s.markDirty(set)
			fmt.Fprintf(&b, "flush set inet %s %s\n", Table, set)
			if len(elems) > 0 {
				fmt.Fprintf(&b, "add element inet %s %s { %s }\n", Table, set, strings.Join(elems, ", "))
			}
		}
	}
	if b.Len() == 0 {
		s.renderedLoads = w
		return
	}
	if out, err := s.nft.Run(ctx, b.String(), "-f", "-"); err != nil {
		slog.Warn("update outbound sets", "err", err, "out", string(out))
		return
	}
	s.renderedLoads = w
}
