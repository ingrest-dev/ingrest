package firewall

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	SetAllow = "allowlist"
	SetBlock = "blocklist"

	countryPrefix = "@country:"
	asnPrefix     = "@asn:"
	listSource    = "source"

	maxRules         = 500
	maxSources       = 64
	maxAccessSources = 128
	maxPorts         = 32
	maxLists         = 16
	maxGeo           = 250
	maxASNs          = 32
)

var (
	countryRe = regexp.MustCompile(`^[A-Z]{2}$`)
	ifaceRe   = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,15}$`)

	ErrInvalid   = errors.New("invalid firewall configuration")
	ErrNotFound  = errors.New("not found")
	ErrNoChange  = errors.New("no pending change")
	ErrListsBusy = errors.New("the lists are already being updated")
	ErrExpired   = errors.New("the change was not confirmed in time and has been reverted")

	errListed = errors.New("the address is already listed")
)

func listed(format string, args ...any) error {
	return &fielderr.Error{Field: "cidr", Msg: fmt.Sprintf(format, args...), Err: errors.Join(ErrInvalid, errListed)}
}

func invalid(field, format string, args ...any) error {
	return fielderr.New(ErrInvalid, field, format, args...)
}

type Config struct {
	Enabled        bool           `json:"enabled" doc:"When false the ingrest table is removed and no rules apply"`
	Policy         string         `json:"policy" enum:"accept,drop" doc:"Verdict for inbound traffic that no rule matched"`
	AllowPing      bool           `json:"allow_ping"`
	SSHRate        int            `json:"ssh_rate" minimum:"0" maximum:"1000" doc:"New SSH connections per minute per source address; 0 disables the limit"`
	Containers     bool           `json:"containers" doc:"Also filter ports published by Docker containers"`
	Rules          []Rule         `json:"rules"`
	GeoBlock       []string       `json:"geo_block,omitempty" doc:"Country codes dropped on every port before the rules; allowlisted addresses still pass. While a certificate is validated over HTTP-01, tcp/80 skips it for the order, at most 10 minutes"`
	Lists          []IPList       `json:"lists,omitempty" maxItems:"16" doc:"Reputation list subscriptions; their addresses are dropped on every port. While a certificate is validated over HTTP-01, tcp/80 skips block lists for the order, at most 10 minutes"`
	Exceptions     []string       `json:"exceptions,omitempty" maxItems:"64" doc:"Addresses, CIDRs, @country:XX, @asn:NNN and @list:<id> of source lists that skip geo_block, block lists and automatic bans; bans by hand, the SSH rate, rules and the policy still apply"`
	TrustedBotsOff bool           `json:"trusted_bots_off,omitempty" doc:"Stop letting trusted bots (search engines, AI crawlers, uptime monitors and service webhooks from a signed list of their published ranges) past country restrictions on site ports: geo_block, block lists, @country and @asn in web and site access. Address and list restrictions, rules and other ports never let them through; Shield country conditions and challenge mode follow this setting too"`
	Forwards       []Forward      `json:"forwards,omitempty" maxItems:"100" doc:"Port forwards; they keep working while the firewall is off"`
	Outbound       []OutboundDeny `json:"outbound,omitempty" maxItems:"200" doc:"Outbound deny rules; they stop working while the firewall is off"`
	DropLog        bool           `json:"drop_log,omitempty" doc:"Record inbound drops and rejects (address, rule, port) in the security logs; at most 10 packets a minute per address, 200 a second in all"`
	Access         []PortAccess   `json:"access,omitempty" maxItems:"64" doc:"Sources that reach the essential ports of a service; everyone else is dropped on them"`
}

type PortAccess struct {
	Service string   `json:"service" maxLength:"45" example:"ssh" doc:"panel (its port and every panel request, the domain included, even with the firewall off), public (the panel public port), nodes, ssh, web or site:<name> for the stream ports of a site; entries of sites that do not exist are dropped"`
	Sources []string `json:"sources" maxItems:"128" doc:"IP addresses, CIDRs, @country:XX, @asn:NNN or @list:<id> of a source list"`
}

type IPList struct {
	ID       string `json:"id,omitempty" doc:"Assigned on save"`
	Name     string `json:"name" maxLength:"64"`
	URL      string `json:"url" maxLength:"512" doc:"HTTPS URL of a plain text, netset or JSON lines list"`
	Disabled bool   `json:"disabled,omitempty"`
	Use      string `json:"use,omitempty" enum:"block,source" doc:"block drops the addresses on every port; source drops nothing and only serves rules. Private networks are kept in a source list"`
}

func (l IPList) source() bool { return l.Use == listSource }

type Rule struct {
	ID        string   `json:"id,omitempty" doc:"Assigned on save"`
	Disabled  bool     `json:"disabled,omitempty"`
	Comment   string   `json:"comment,omitempty" maxLength:"128"`
	Interface string   `json:"interface,omitempty" maxLength:"15" example:"tailscale0" doc:"Match only traffic arriving on this interface; empty matches every interface"`
	Family    string   `json:"family,omitempty" enum:"any,ipv4,ipv6" doc:"Address family the rule matches; any or empty matches IPv4 and IPv6"`
	Protocol  string   `json:"protocol" enum:"tcp,udp,any" doc:"any matches TCP and UDP when ports are set, every protocol otherwise"`
	Ports     string   `json:"ports,omitempty" maxLength:"256" doc:"Port, range or list: 22, 8000-8100, 80,443; empty matches every port"`
	Sources   []string `json:"sources,omitempty" doc:"IP addresses, CIDRs, @allowlist, @blocklist, @country:XX, @asn:NNN (GeoIP databases) or @list:<id> of a source list; empty matches every source"`
	Action    string   `json:"action" enum:"accept,drop,reject,only" doc:"only passes these sources and drops everyone else on these ports, essential ports included"`
}

type Port struct {
	Protocol   string   `json:"protocol" enum:"tcp,udp"`
	Port       int      `json:"port"`
	Reason     string   `json:"reason"`
	Service    string   `json:"service" doc:"Service whose access setting covers the port: panel, public, nodes, ssh, web or site:<name>"`
	Sources    []string `json:"sources,omitempty" doc:"Only these sources reach the port; empty with no interface means everyone"`
	Interfaces []string `json:"interfaces,omitempty" doc:"Only these network interfaces reach the port; sources, when set, apply on them too"`
}

const (
	FamilyAny  = "any"
	FamilyIPv4 = "ipv4"
	FamilyIPv6 = "ipv6"
)

func (r Rule) matchesFamily(v6 bool) bool {
	switch r.Family {
	case FamilyIPv4:
		return !v6
	case FamilyIPv6:
		return v6
	}
	return true
}

func familyName(f string) string {
	if f == FamilyIPv6 {
		return "IPv6"
	}
	return "IPv4"
}

func (p Port) limited() bool { return len(p.Sources) > 0 || len(p.Interfaces) > 0 }

type Audience struct {
	Trusted    []netip.Prefix
	Interfaces []string
	Closed     bool
}

func DefaultConfig() Config {
	return Config{Policy: "accept", AllowPing: true, Containers: true, Rules: []Rule{}}
}

type portRange struct{ lo, hi int }

func (p portRange) String() string {
	if p.lo == p.hi {
		return strconv.Itoa(p.lo)
	}
	return fmt.Sprintf("%d-%d", p.lo, p.hi)
}

func (p portRange) contains(port int) bool { return port >= p.lo && port <= p.hi }

func parsePorts(s string) ([]portRange, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	parts := strings.Split(s, ",")
	if len(parts) > maxPorts {
		return nil, fmt.Errorf("at most %d ports or ranges", maxPorts)
	}
	out := make([]portRange, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		lo, hi, isRange := strings.Cut(part, "-")
		a, err := parsePort(lo)
		if err != nil {
			return nil, err
		}
		b := a
		if isRange {
			if b, err = parsePort(hi); err != nil {
				return nil, err
			}
			if b <= a {
				return nil, fmt.Errorf("range %q must go up", part)
			}
		}
		out = append(out, portRange{a, b})
	}
	slices.SortFunc(out, func(x, y portRange) int { return x.lo - y.lo })
	for i := 1; i < len(out); i++ {
		if out[i].lo <= out[i-1].hi {
			return nil, fmt.Errorf("ports %s and %s overlap", out[i-1], out[i])
		}
	}
	return out, nil
}

func parsePort(s string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n < 1 || n > 65535 {
		return 0, fmt.Errorf("%q is not a port between 1 and 65535", s)
	}
	return n, nil
}

func normalizeSource(s string) (string, error) {
	s = strings.TrimSpace(s)
	switch s {
	case "@" + SetAllow, "@" + SetBlock:
		return s, nil
	}
	if id, ok := strings.CutPrefix(s, listPrefix); ok {
		if _, err := uuid.Parse(id); err != nil {
			return "", fmt.Errorf("%q: use @list: with the id of a list", s)
		}
		return s, nil
	}
	if num, ok := strings.CutPrefix(strings.ToLower(s), asnPrefix); ok {
		n, err := strconv.ParseUint(strings.TrimPrefix(num, "as"), 10, 32)
		if err != nil || n == 0 {
			return "", fmt.Errorf("%q: use @asn: with an AS number", s)
		}
		return asnPrefix + strconv.FormatUint(n, 10), nil
	}
	if code, ok := strings.CutPrefix(strings.ToLower(s), countryPrefix); ok {
		code = strings.ToUpper(code)
		if !countryRe.MatchString(code) {
			return "", fmt.Errorf("%q: use @country: with a two-letter ISO code", s)
		}
		return countryPrefix + code, nil
	}
	return normalizeCIDR(s)
}

func normalizeCIDR(s string) (string, error) {
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return "", fmt.Errorf("%q is not an IP address or CIDR", s)
		}
		p = p.Masked()
		if p.Addr().Is4In6() {
			return "", fmt.Errorf("%q: use a plain IPv4 CIDR", s)
		}
		if p.IsSingleIP() {
			return p.Addr().String(), nil
		}
		return p.String(), nil
	}
	a, err := netip.ParseAddr(s)
	if err != nil || a.Zone() != "" {
		return "", fmt.Errorf("%q is not an IP address or CIDR", s)
	}
	return a.Unmap().String(), nil
}

func normalizeEntry(f string, seen map[string]bool, id, comment *string, iface string) error {
	if *id == "" || seen[*id] {
		*id = uuid.Must(uuid.NewV7()).String()
	} else if _, err := uuid.Parse(*id); err != nil {
		return invalid(f+".id", "must be a UUID")
	}
	seen[*id] = true
	if strings.ContainsAny(strings.TrimSpace(*comment), "\n\r") {
		return invalid(f+".comment", "must be one line of at most 128 characters")
	}
	*comment = cleanComment(*comment)
	if utf8.RuneCountInString(*comment) > 128 {
		return invalid(f+".comment", "must be one line of at most 128 characters")
	}
	if iface != "" && !ifaceRe.MatchString(iface) {
		return invalid(f+".interface", "must be an interface name of 1-15 letters, digits, dots, dashes or underscores")
	}
	return nil
}

func cleanComment(s string) string { return strings.TrimSpace(textx.Printable(s)) }

func normalize(c *Config) error {
	if c.Policy == "" {
		c.Policy = "accept"
	}
	if c.Policy != "accept" && c.Policy != "drop" {
		return invalid("policy", "must be accept or drop")
	}
	if c.SSHRate < 0 || c.SSHRate > 1000 {
		return invalid("ssh_rate", "must be between 0 and 1000")
	}
	if len(c.Rules) > maxRules {
		return invalid("rules", "at most %d rules", maxRules)
	}
	if c.Rules == nil {
		c.Rules = []Rule{}
	}
	seen := map[string]bool{}
	for i := range c.Rules {
		r := &c.Rules[i]
		f := fmt.Sprintf("rules[%d]", i)
		if err := normalizeEntry(f, seen, &r.ID, &r.Comment, r.Interface); err != nil {
			return err
		}
		if r.Family == "" {
			r.Family = FamilyAny
		}
		if !slices.Contains([]string{FamilyAny, FamilyIPv4, FamilyIPv6}, r.Family) {
			return invalid(f+".family", "must be any, ipv4 or ipv6")
		}
		if r.Protocol == "" {
			r.Protocol = "tcp"
		}
		if !slices.Contains([]string{"tcp", "udp", "any"}, r.Protocol) {
			return invalid(f+".protocol", "must be tcp, udp or any")
		}
		if !slices.Contains([]string{"accept", "drop", "reject", "only"}, r.Action) {
			return invalid(f+".action", "must be accept, drop, reject or only")
		}
		ports, err := parsePorts(r.Ports)
		if err != nil {
			return invalid(f+".ports", "%v", err)
		}
		r.Ports = joinPorts(ports)
		if len(r.Sources) > maxSources {
			return invalid(f+".sources", "at most %d sources", maxSources)
		}
		var srcs []string
		for j, s := range r.Sources {
			n, err := normalizeSource(s)
			if err != nil {
				return invalid(fmt.Sprintf("%s.sources[%d]", f, j), "%v", err)
			}
			if !strings.HasPrefix(n, "@") && !r.matchesFamily(isV6(n)) {
				return invalid(fmt.Sprintf("%s.sources[%d]", f, j), "%s is outside the %s family of the rule", n, familyName(r.Family))
			}
			if !slices.Contains(srcs, n) {
				srcs = append(srcs, n)
			}
		}
		r.Sources = srcs
		if r.Action == "only" && (r.Ports == "" || len(r.Sources) == 0) {
			return invalid(f, "an only rule needs ports and sources")
		}
		if r.Ports == "" && len(r.Sources) == 0 && r.Action != "accept" {
			return invalid(f, "a drop rule needs ports or sources; use the default policy to drop everything")
		}
	}
	if err := normalizeForwards(c); err != nil {
		return err
	}
	if err := normalizeIntel(c); err != nil {
		return err
	}
	if err := checkRuleLists(c); err != nil {
		return err
	}
	if err := normalizeExceptions(c); err != nil {
		return err
	}
	if err := normalizeAccess(c); err != nil {
		return err
	}
	if err := normalizeOutbound(c); err != nil {
		return err
	}
	return checkASNs(c)
}

func checkASNs(c *Config) error {
	if len(c.ASNs()) > maxASNs {
		return invalid("rules", "at most %d AS numbers", maxASNs)
	}
	return nil
}

func checkRuleLists(c *Config) error {
	for i, r := range c.Rules {
		if r.Disabled {
			continue
		}
		for j, src := range r.Sources {
			if err := checkSourceList(c, src, fmt.Sprintf("rules[%d].sources[%d]", i, j)); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkSourceList(c *Config, src, field string) error {
	id, ok := strings.CutPrefix(src, listPrefix)
	if !ok {
		return nil
	}
	k := slices.IndexFunc(c.Lists, func(l IPList) bool { return l.ID == id })
	switch {
	case k < 0:
		return invalid(field, "%q is not a subscribed list", id)
	case c.Lists[k].Disabled:
		return invalid(field, "list %q is turned off", c.Lists[k].Name)
	case !c.Lists[k].source():
		return invalid(field, "list %q drops its addresses; switch it to rule sources first", c.Lists[k].Name)
	}
	return nil
}

func normalizeExceptions(c *Config) error {
	if len(c.Exceptions) > maxSources {
		return invalid("exceptions", "at most %d exceptions", maxSources)
	}
	var out []string
	for i, s := range c.Exceptions {
		f := fmt.Sprintf("exceptions[%d]", i)
		n, err := normalizeSource(s)
		if err != nil {
			return invalid(f, "%v", err)
		}
		if n == "@"+SetAllow || n == "@"+SetBlock {
			return invalid(f, "the allowlist and the blocklist cannot be exceptions")
		}
		if err := checkSourceList(c, n, f); err != nil {
			return err
		}
		if trustedListRef(c, n) {
			return invalid(f, "trusted bots are a switch on this tab, not an exception")
		}
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	c.Exceptions = out
	return nil
}

var accessServiceRe = regexp.MustCompile(`^(panel|public|nodes|ssh|web|site:[a-z0-9][a-z0-9-]{0,39})$`)

func normalizeAccess(c *Config) error {
	var out []PortAccess
	for i, a := range c.Access {
		f := fmt.Sprintf("access[%d]", i)
		if !accessServiceRe.MatchString(a.Service) {
			return invalid(f+".service", "must be panel, public, nodes, ssh, web or site:<name>")
		}
		if slices.ContainsFunc(out, func(o PortAccess) bool { return o.Service == a.Service }) {
			return invalid(f+".service", "%s is listed twice", a.Service)
		}
		if len(a.Sources) > maxAccessSources {
			return invalid(f+".sources", "at most %d sources", maxAccessSources)
		}
		var srcs []string
		for j, src := range a.Sources {
			sf := fmt.Sprintf("%s.sources[%d]", f, j)
			n, err := normalizeSource(src)
			if err != nil {
				return invalid(sf, "%v", err)
			}
			if n == "@"+SetAllow || n == "@"+SetBlock {
				return invalid(sf, "the allowlist and the blocklist cannot be sources here")
			}
			if err := checkSourceList(c, n, sf); err != nil {
				return err
			}
			if !slices.Contains(srcs, n) {
				srcs = append(srcs, n)
			}
		}
		if len(srcs) > 0 {
			out = append(out, PortAccess{Service: a.Service, Sources: srcs})
		}
	}
	c.Access = out
	return nil
}

func (c Config) accessOf(service string) []string {
	if i := slices.IndexFunc(c.Access, func(a PortAccess) bool { return a.Service == service }); i >= 0 {
		return c.Access[i].Sources
	}
	return nil
}

func normalizeIntel(c *Config) error {
	if len(c.GeoBlock) > maxGeo {
		return invalid("geo_block", "at most %d countries", maxGeo)
	}
	geo := make([]string, 0, len(c.GeoBlock))
	for i, code := range c.GeoBlock {
		code = strings.ToUpper(strings.TrimSpace(code))
		if !countryRe.MatchString(code) {
			return invalid(fmt.Sprintf("geo_block[%d]", i), "two-letter ISO country code expected")
		}
		geo = append(geo, code)
	}
	slices.Sort(geo)
	c.GeoBlock = slices.Compact(geo)
	if len(c.GeoBlock) == 0 {
		c.GeoBlock = nil
	}
	if len(c.Lists) > maxLists {
		return invalid("lists", "at most %d lists", maxLists)
	}
	seen := map[string]bool{}
	urls := map[string]bool{}
	for i := range c.Lists {
		l := &c.Lists[i]
		f := fmt.Sprintf("lists[%d]", i)
		if l.ID == "" || seen[l.ID] {
			l.ID = uuid.Must(uuid.NewV7()).String()
		} else if _, err := uuid.Parse(l.ID); err != nil {
			return invalid(f+".id", "must be a UUID")
		}
		seen[l.ID] = true
		l.Name = strings.TrimSpace(l.Name)
		if l.Name == "" || utf8.RuneCountInString(l.Name) > 64 || strings.ContainsAny(l.Name, "\r\n") {
			return invalid(f+".name", "one line of 1-64 characters")
		}
		l.URL = strings.TrimSpace(l.URL)
		u, err := url.Parse(l.URL)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || len(l.URL) > 512 {
			return invalid(f+".url", "an https URL without credentials")
		}
		if urls[l.URL] {
			return invalid(f+".url", "the list is already subscribed")
		}
		urls[l.URL] = true
		if l.Use == "block" {
			l.Use = ""
		}
		if l.Use != "" && l.Use != listSource {
			return invalid(f+".use", "must be block or source")
		}
	}
	if len(c.Lists) == 0 {
		c.Lists = nil
	}
	return nil
}

func joinPorts(ports []portRange) string {
	parts := make([]string, len(ports))
	for i, p := range ports {
		parts[i] = p.String()
	}
	return strings.Join(parts, ",")
}

func (c Config) eachSource(fn func(string)) {
	for _, src := range c.Exceptions {
		fn(src)
	}
	for _, r := range c.Rules {
		if !r.Disabled {
			for _, src := range r.Sources {
				fn(src)
			}
		}
	}
	for _, r := range c.Outbound {
		if !r.Disabled {
			for _, src := range r.Destinations {
				fn(src)
			}
		}
	}
	for _, a := range c.Access {
		for _, src := range a.Sources {
			fn(src)
		}
	}
}

func (c Config) ASNs() []uint32 {
	var out []uint32
	c.eachSource(func(src string) {
		if num, ok := strings.CutPrefix(src, asnPrefix); ok {
			if n, err := strconv.ParseUint(num, 10, 32); err == nil {
				out = append(out, uint32(n))
			}
		}
	})
	slices.Sort(out)
	return slices.Compact(out)
}

func (c Config) referenced(prefix string) []string {
	var out []string
	c.eachSource(func(src string) {
		if v, ok := strings.CutPrefix(src, prefix); ok && !slices.Contains(out, v) {
			out = append(out, v)
		}
	})
	slices.Sort(out)
	return out
}

func (c Config) Countries() []string {
	out := slices.Clone(c.GeoBlock)
	for _, code := range c.referenced(countryPrefix) {
		if !slices.Contains(out, code) {
			out = append(out, code)
		}
	}
	slices.Sort(out)
	return out
}
