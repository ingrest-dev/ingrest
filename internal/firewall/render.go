package firewall

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	Table          = "ingrest"
	KeyBlocklist   = "blocklist"
	KeySSHRate     = "ssh_rate"
	KeyPolicy      = "policy"
	KeyGeo         = "geo"
	KeyASN         = "asn"
	chainIntel     = "intel"
	setACME        = "acme_open"
	KeyACME        = "acme"
	ServicePanel   = "panel"
	ServiceWeb     = "web"
	ServicePublic  = "public"
	siteServicePfx = "site:"
	accessKeyPfx   = "access:"
	ruleKeyPrefix  = "rule:"
	listKeyPrefix  = "list:"
)

var containerIfaces = []string{"docker*", "br-*", "cni*"}

type entry struct {
	Set     string
	CIDR    string
	Expires time.Time
}

type renderInput struct {
	Config     Config
	Bridges    []string
	Essentials []Port
	SSHPorts   []int
	Entries    []entry
	Countries  map[string][]netip.Prefix
	ASNs       map[uint32][]netip.Prefix
	Lists      map[string][]netip.Prefix
	Protected  []netip.Addr
	Trusted    []netip.Prefix
	Now        time.Time
	Resolver   string
	Workloads  Workloads
	ACMEUntil  time.Time
	Peers      []PeerPort
	Uplinks    []string
	Ephemeral  [2]int
}

func countrySet(code string) string { return "country_" + strings.ToLower(code) }

func asnSet(n uint32) string { return fmt.Sprintf("asn_%d_", n) }

func listSet(i int) string { return fmt.Sprintf("list_%d_", i) }

func (in renderInput) activeLists() []int {
	var out []int
	for i, l := range in.Config.Lists {
		if !l.Disabled {
			out = append(out, i)
		}
	}
	return out
}

func prefixSet(w *writer, name string, prefixes []netip.Prefix) {
	for _, fam := range []string{"4", "6"} {
		w.open("set %s%s", name, fam)
		w.line("type ipv%s_addr", fam)
		w.line("flags interval")
		var elems []string
		for _, r := range intelRanges([]intelSource{{prefixes: prefixes}}, fam == "6") {
			elems = append(elems, r.String())
		}
		if len(elems) > 0 {
			w.line("elements = { %s }", strings.Join(elems, ", "))
		}
		w.close()
	}
}

func (in renderInput) hasIntel() bool {
	return len(in.Config.GeoBlock) > 0 || len(in.Config.ASNBlock) > 0 || slices.ContainsFunc(in.activeLists(), func(i int) bool { return !in.Config.Lists[i].source() })
}

func (in renderInput) gatesACME() bool {
	return in.Config.gatesACME()
}

func (c Config) gatesACME() bool {
	return (renderInput{Config: c}).hasIntel() || len(c.accessOf(ServiceWeb)) > 0
}

func intelChain(w *writer, in renderInput) {
	if !in.hasIntel() {
		return
	}
	intelHitChains(w, in)
	w.open("chain %s", chainIntel)
	w.field("exceptions")
	sourceLines(w, in.Config, Rule{}, in.Config.Exceptions, "", "return")
	trustedSkip(w, in, true)
	w.field("acme_window")
	w.line("tcp dport @%s fib daddr type local counter return comment %q", setACME, KeyACME)
	w.line("goto %s", chainIntelDrop)
	w.close()
}

func intelJump(w *writer, in renderInput) {
	if in.hasIntel() {
		w.line("jump %s", chainIntel)
	}
}

type writer struct {
	b     strings.Builder
	depth int
	drops *dropTargets
}

func (w *writer) line(format string, args ...any) {
	w.b.WriteString(strings.Repeat("    ", w.depth))
	fmt.Fprintf(&w.b, format, args...)
	w.b.WriteByte('\n')
}

func (w *writer) open(format string, args ...any) {
	w.line(format+" {", args...)
	w.depth++
}

func (w *writer) close() {
	w.depth--
	w.line("}")
}

func (w *writer) field(name string) { w.line("# field: %s", name) }

func resetScript() string {
	return "table inet " + Table + "\ndelete table inet " + Table + "\n"
}

func render(in renderInput) string {
	if !in.Config.Enabled {
		return resetScript()
	}
	var w writer
	w.b.WriteString(resetScript())
	c := in.Config
	w.open("table inet %s", Table)
	for _, set := range []string{SetAllow, SetBlock} {
		for _, fam := range []string{"4", "6"} {
			w.open("set %s%s", set, fam)
			w.line("type ipv%s_addr", fam)
			w.line("flags interval, timeout")
			if elems := setElements(in.Entries, set, fam == "6", in.Now); len(elems) > 0 {
				w.line("elements = { %s }", strings.Join(elems, ", "))
			}
			w.close()
		}
	}
	for _, code := range c.referenced(countryPrefix) {
		prefixSet(&w, countrySet(code), in.Countries[code])
	}
	for _, n := range c.ASNs() {
		prefixSet(&w, asnSet(n), in.ASNs[n])
	}
	listRefs := c.referenced(listPrefix)
	for _, i := range in.activeLists() {
		if l := c.Lists[i]; l.source() || slices.Contains(listRefs, l.ID) {
			prefixSet(&w, listSet(i), in.Lists[l.ID])
		}
	}
	if bots := in.bots(); len(bots) > 0 {
		prefixSet(&w, setTrusted, bots)
	}
	if in.hasIntel() {
		intelMaps(&w, in)
	}
	renderOutboundSets(&w, in)
	rate := c.SSHRate > 0 && len(in.SSHPorts) > 0
	if rate {
		for _, fam := range []string{"4", "6"} {
			w.open("set ssh_meter%s", fam)
			w.line("type ipv%s_addr", fam)
			w.line("flags dynamic, timeout")
			w.line("timeout 1m")
			w.close()
		}
	}

	if in.gatesACME() {
		w.open("set %s", setACME)
		w.line("type inet_service")
		w.line("flags timeout")
		if left := in.ACMEUntil.Sub(in.Now); left >= time.Second {
			w.line("elements = { 80 timeout %ds }", int(left.Seconds()))
		}
		w.close()
	}
	body := writer{depth: w.depth}
	if c.DropLog {
		body.drops = &dropTargets{}
	}
	renderChains(&body, in, rate)
	dropChains(&w, body.drops)
	w.b.WriteString(body.b.String())
	w.close()
	return w.b.String()
}

func renderChains(w *writer, in renderInput, rate bool) {
	c := in.Config
	intelChain(w, in)
	earlyChains(w, in)
	w.open("chain input")
	w.line("type filter hook input priority filter; policy accept;")
	w.line("iif lo accept")
	setVerdicts(w)
	w.line("ct state established,related accept")
	if c.Policy == "drop" {
		w.line("ct state invalid drop")
	}
	intelJump(w, in)
	w.line("icmpv6 type { nd-router-solicit, nd-router-advert, nd-neighbor-solicit, nd-neighbor-advert, mld-listener-query, mld-listener-report, mld2-listener-report } accept")
	w.line("ip6 saddr fe80::/10 udp dport 546 accept")
	if c.AllowPing {
		w.line("icmp type echo-request accept")
		w.line("icmpv6 type echo-request accept")
	}
	if rate {
		w.field("ssh_rate")
		ports := portSet(in.SSHPorts)
		v := w.verdict("drop", KeySSHRate)
		w.line("tcp dport %s ct state new add @ssh_meter4 { ip saddr limit rate over %d/minute } counter %s comment %q", ports, c.SSHRate, v, KeySSHRate)
		w.line("tcp dport %s ct state new add @ssh_meter6 { ip6 saddr limit rate over %d/minute } counter %s comment %q", ports, c.SSHRate, v, KeySSHRate)
	}
	if in.Resolver != "" {
		for _, iface := range slices.Concat(containerIfaces, in.Bridges) {
			w.line("iifname %q ip daddr %s meta l4proto { tcp, udp } th dport 53 accept", iface, in.Resolver)
		}
	}
	rules(w, in, false)
	forwardAccepts(w, c.Forwards, false, in.Essentials)
	for _, p := range in.Essentials {
		if p.limited() {
			w.field(accessFieldOf(in.Config, p.Service))
			limitedPort(w, in, p)
		}
	}
	if tcp, udp := essentialPorts(in.Essentials); len(tcp) > 0 || len(udp) > 0 {
		if len(tcp) > 0 {
			w.line("tcp dport %s accept", portSet(tcp))
		}
		if len(udp) > 0 {
			w.line("udp dport %s accept", portSet(udp))
		}
	}
	if c.Policy == "drop" {
		w.field("policy")
		w.line("counter %s comment %q", w.verdict("drop", KeyPolicy), KeyPolicy)
	}
	w.close()

	if c.Containers {
		w.open("chain forward")
		w.line("type filter hook forward priority filter; policy accept;")
		setVerdicts(w)
		w.line("ct state established,related accept")
		w.line("ct status & dnat == 0 accept")
		for _, iface := range slices.Concat(containerIfaces, in.Bridges) {
			w.line("iifname %q accept", iface)
		}
		peerLines(w, in.Peers)
		intelJump(w, in)
		rules(w, in, true)
		forwardAccepts(w, c.Forwards, true, nil)
		if c.Policy == "drop" {
			w.field("policy")
			w.line("counter %s comment %q", w.verdict("drop", KeyPolicy), KeyPolicy)
		}
		w.close()
	}
	renderOutboundChains(w, in)
}

func peerLines(w *writer, peers []PeerPort) {
	for _, p := range peers {
		v4, v6 := p.addrs()
		if len(v4) > 0 {
			w.line("ip saddr { %s } meta l4proto tcp ct original proto-dst %d accept", strings.Join(v4, ", "), p.Port)
		}
		if len(v6) > 0 {
			w.line("ip6 saddr { %s } meta l4proto tcp ct original proto-dst %d accept", strings.Join(v6, ", "), p.Port)
		}
		w.line("meta l4proto tcp ct original proto-dst %d drop", p.Port)
	}
}

func (p PeerPort) addrs() (v4, v6 []string) {
	for _, a := range p.Sources {
		if a.Unmap().Is4() {
			v4 = append(v4, a.Unmap().String())
		} else {
			v6 = append(v6, a.String())
		}
	}
	return v4, v6
}

func setVerdicts(w *writer) {
	w.line("ip saddr @%s4 accept", SetAllow)
	w.line("ip6 saddr @%s6 accept", SetAllow)
	v := w.verdict("drop", KeyBlocklist)
	w.line("ip saddr @%s4 ct direction original counter %s comment %q", SetBlock, v, KeyBlocklist)
	w.line("ip6 saddr @%s6 ct direction original counter %s comment %q", SetBlock, v, KeyBlocklist)
}

func setElements(entries []entry, set string, v6 bool, now time.Time) []string {
	var out []string
	for _, e := range entries {
		if e.Set != set || isV6(e.CIDR) != v6 {
			continue
		}
		if e.Expires.IsZero() {
			out = append(out, e.CIDR)
			continue
		}
		left := int(e.Expires.Sub(now).Seconds())
		if left <= 0 {
			continue
		}
		out = append(out, fmt.Sprintf("%s timeout %ds", e.CIDR, left))
	}
	return out
}

func isV6(cidr string) bool {
	addr, _, _ := strings.Cut(cidr, "/")
	a, err := netip.ParseAddr(addr)
	return err == nil && a.Is6()
}

func limitedPort(w *writer, in renderInput, p Port) {
	on := ""
	if len(p.Interfaces) > 0 {
		on = ifaceMatch(p.Interfaces) + " "
	}
	dport := fmt.Sprintf("%s dport %d ", protoOf(p.Protocol), p.Port)
	if len(p.Sources) == 0 {
		w.line("%s%saccept", on, dport)
	} else {
		var keep []string
		if p.Service == ServicePanel {
			for _, t := range in.Trusted {
				if t = t.Masked(); t.IsSingleIP() {
					keep = append(keep, t.Addr().Unmap().String())
				} else {
					keep = append(keep, t.String())
				}
			}
		} else {
			for _, ip := range in.Protected {
				if !ip.IsLoopback() {
					keep = append(keep, ip.String())
				}
			}
		}
		sourceLines(w, in.Config, Rule{}, keep, on+dport, "accept")
		trustedAccess(w, in, p, on+dport)
		if on == "" && (p.Service == ServiceWeb || strings.HasPrefix(p.Service, siteServicePfx)) {
			for _, iface := range slices.Concat(containerIfaces, in.Bridges) {
				w.line("iifname %q %saccept", iface, dport)
			}
		}
		sourceLines(w, in.Config, Rule{}, p.Sources, on+dport, "accept")
		if p.Service == ServiceWeb && p.Protocol == "tcp" && p.Port == 80 {
			w.line("%stcp dport @%s counter accept comment %q", on, setACME, KeyACME)
		}
	}
	key := accessKeyPfx + p.Service
	w.line("%scounter %s comment %q", dport, w.verdict("drop", key), key)
}

func ifaceMatch(names []string) string {
	if len(names) == 1 {
		return fmt.Sprintf("iifname %q", names[0])
	}
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = fmt.Sprintf("%q", n)
	}
	return "iifname { " + strings.Join(quoted, ", ") + " }"
}

func essentialPorts(ports []Port) (tcp, udp []int) {
	for _, p := range ports {
		if p.limited() {
			continue
		}
		if p.Protocol == "udp" {
			udp = append(udp, p.Port)
		} else {
			tcp = append(tcp, p.Port)
		}
	}
	return tcp, udp
}

func portSet(ports []int) string {
	ports = slices.Clone(ports)
	slices.Sort(ports)
	ports = slices.Compact(ports)
	if len(ports) == 1 {
		return strconv.Itoa(ports[0])
	}
	parts := make([]string, len(ports))
	for i, p := range ports {
		parts[i] = strconv.Itoa(p)
	}
	return "{ " + strings.Join(parts, ", ") + " }"
}

func rules(w *writer, in renderInput, forward bool) {
	c := in.Config
	for i, r := range c.Rules {
		if r.Disabled {
			continue
		}
		match := portMatch(r, forward)
		key := ruleKeyPrefix + r.ID
		verdict := fmt.Sprintf("counter %s comment %q", w.verdict(r.Action, key), key)
		w.field(fmt.Sprintf("rules[%d]", i))
		if r.Action == "only" {
			var keep []string
			for _, ip := range in.Protected {
				keep = append(keep, ip.String())
			}
			sourceLines(w, c, r, keep, match, "accept")
			sourceLines(w, c, r, r.Sources, match, "accept")
			w.line("%scounter %s comment %q", match, w.verdict("drop", key), key)
			continue
		}
		if len(r.Sources) == 0 {
			w.line("%s%s", match, verdict)
			continue
		}
		sourceLines(w, c, r, r.Sources, match, verdict)
	}
}

func sourceLines(w *writer, c Config, r Rule, sources []string, match, verdict string) {
	fw := familyWriter{w: w, r: r}
	var v4, v6 []string
	for _, s := range sources {
		switch {
		case strings.HasPrefix(s, countryPrefix):
			fw.set(countrySet(strings.TrimPrefix(s, countryPrefix)), match, verdict)
		case strings.HasPrefix(s, asnPrefix):
			n, _ := strconv.ParseUint(strings.TrimPrefix(s, asnPrefix), 10, 32)
			fw.set(asnSet(uint32(n)), match, verdict)
		case strings.HasPrefix(s, listPrefix):
			id := strings.TrimPrefix(s, listPrefix)
			if k := slices.IndexFunc(c.Lists, func(l IPList) bool { return l.ID == id }); k >= 0 {
				fw.set(listSet(k), match, verdict)
			}
		case strings.HasPrefix(s, "@"):
			fw.set(strings.TrimPrefix(s, "@"), match, verdict)
		case isV6(s):
			v6 = append(v6, s)
		default:
			v4 = append(v4, s)
		}
	}
	if len(v4) > 0 {
		fw.v4("ip saddr %s %s%s", addrSet(v4), match, verdict)
	}
	if len(v6) > 0 {
		fw.v6("ip6 saddr %s %s%s", addrSet(v6), match, verdict)
	}
}

type familyWriter struct {
	w *writer
	r Rule
}

func (f familyWriter) v4(format string, args ...any) {
	if f.r.matchesFamily(false) {
		f.w.line(format, args...)
	}
}

func (f familyWriter) v6(format string, args ...any) {
	if f.r.matchesFamily(true) {
		f.w.line(format, args...)
	}
}

func (f familyWriter) set(set, match, verdict string) {
	f.v4("ip saddr @%s4 %s%s", set, match, verdict)
	f.v6("ip6 saddr @%s6 %s%s", set, match, verdict)
}

func addrSet(list []string) string {
	if len(list) == 1 {
		return list[0]
	}
	return "{ " + strings.Join(list, ", ") + " }"
}

func portMatch(r Rule, forward bool) string {
	m := ""
	if r.Family == FamilyIPv4 || r.Family == FamilyIPv6 {
		m = "meta nfproto " + r.Family + " "
	}
	if r.Interface != "" {
		m += fmt.Sprintf("iifname %q ", r.Interface)
	}
	return m + l4Match(r, forward)
}

func l4Match(r Rule, forward bool) string {
	proto := r.Protocol
	if r.Ports == "" {
		if proto == "any" {
			return ""
		}
		return "meta l4proto " + proto + " "
	}
	ports := r.Ports
	if strings.Contains(ports, ",") {
		ports = "{ " + strings.ReplaceAll(ports, ",", ", ") + " }"
	}
	l4 := proto
	if proto == "any" {
		l4 = "{ tcp, udp }"
	}
	if forward {
		return fmt.Sprintf("meta l4proto %s ct original proto-dst %s ", l4, ports)
	}
	if proto == "any" {
		return fmt.Sprintf("meta l4proto %s th dport %s ", l4, ports)
	}
	return fmt.Sprintf("%s dport %s ", proto, ports)
}

func resolverOf(ctx context.Context, env Env) string {
	if env.Resolver == nil {
		return ""
	}
	return env.Resolver(ctx)
}
