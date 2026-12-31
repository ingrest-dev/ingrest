package shield

import (
	"cmp"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/lazyre"
	"github.com/ingrest-dev/ingrest/internal/nginxconf"
)

const (
	ModeOff       = "off"
	ModeLog       = "log"
	ModeOn        = "on"
	ModeChallenge = "challenge"

	WAFDetect = "detect"
	WAFBlock  = "block"

	ActionAllow     = "allow"
	ActionBlock     = "block"
	ActionLimit     = "limit"
	ActionChallenge = "challenge"

	maxRules      = 200
	maxConditions = 8
	maxValues     = 256
	maxIPValues   = 4096
	maxValueLen   = 256
	maxRegexLen   = 512
	maxLimit      = 100000
	maxExclusions = 200
)

var (
	ErrInvalid  = errors.New("invalid shield configuration")
	ErrNotFound = errors.New("not found")
	ErrManaged  = errors.New("managed rule")
	ErrBanSudo  = errors.New("banning visitors needs sudo")

	headerRe  = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
	countryRe = regexp.MustCompile(`^[A-Z]{2}$`)
	methodRe  = regexp.MustCompile(`^[A-Z]{1,16}$`)
	hostRe    = regexp.MustCompile(`^(\*\.)?[a-z0-9]([a-z0-9-]{0,62}\.)*[a-z0-9-]{1,63}$`)
	targetRe  = regexp.MustCompile(`^(ARGS|ARGS_GET|ARGS_POST|ARGS_NAMES|REQUEST_COOKIES|REQUEST_COOKIES_NAMES|REQUEST_HEADERS|REQUEST_BODY|XML|FILES|FILES_NAMES)(:[A-Za-z0-9_.\-\[\]]{1,64})?$`)
	wafPathRe = lazyre.New(`^/[^\s"'\\;]{0,255}$`)
)

func invalid(field, format string, args ...any) error {
	return fielderr.New(ErrInvalid, field, format, args...)
}

type Config struct {
	Rules        []ShieldRule      `json:"rules"`
	Sites        map[string]string `json:"sites"`
	Presets      []string          `json:"presets"`
	WAF          WAFConfig         `json:"waf"`
	Challenge    Challenge         `json:"challenge"`
	Attack       *time.Time        `json:"attack_until,omitempty"`
	Fingerprints bool              `json:"fingerprints,omitempty"`
}

type Challenge struct {
	Bits int `json:"bits" minimum:"10" maximum:"24" doc:"Proof-of-work difficulty in leading zero bits; each extra bit doubles the work, 17 takes about 0.3 s on a laptop"`
	TTL  int `json:"ttl" minimum:"300" maximum:"2592000" doc:"Seconds a solved challenge stays valid for the address; with TLS fingerprints on, a pass solved in a browser does not work for a script library's TLS stack"`
}

func DefaultChallenge() Challenge { return Challenge{Bits: 17, TTL: 86400} }

func (c Challenge) validate() error {
	switch {
	case c.Bits < 10 || c.Bits > 24:
		return invalid("bits", "between 10 and 24")
	case c.TTL < 300 || c.TTL > 2592000:
		return invalid("ttl", "between 5 minutes and 30 days")
	}
	return nil
}

type WAFConfig struct {
	Sites      map[string]WAFSite `json:"sites" doc:"Site id to WAF profile; sites without a profile are not inspected"`
	Exclusions []WAFExclusion     `json:"exclusions" maxItems:"200"`
}

type SiteWAF struct {
	Profile    *WAFSite       `json:"profile,omitempty" doc:"WAF profile of the site; empty turns inspection off"`
	Exclusions []WAFExclusion `json:"exclusions" maxItems:"200" doc:"Exclusions that apply to this site only; they replace the site's current ones. Exclusions shared with other sites are kept"`
}

type WAFSite struct {
	Mode     string `json:"mode" enum:"detect,block" doc:"detect only logs matches above the threshold"`
	Paranoia int    `json:"paranoia" minimum:"1" maximum:"4" doc:"CRS paranoia level: higher catches more and raises false positives"`
	Inbound  int    `json:"inbound" minimum:"1" maximum:"10000" doc:"Inbound anomaly score that blocks a request; CRS default 5"`
	Outbound int    `json:"outbound" minimum:"1" maximum:"10000" doc:"Outbound anomaly score that blocks a response; CRS default 4"`
}

type WAFExclusion struct {
	ID     string   `json:"id,omitempty" doc:"Assigned by the server"`
	Rule   int      `json:"rule" minimum:"1" maximum:"999999" doc:"CRS rule id, e.g. 942100"`
	Target string   `json:"target,omitempty" maxLength:"80" doc:"Skip only this variable, e.g. ARGS:comment or REQUEST_COOKIES:session; empty removes the whole rule"`
	Path   string   `json:"path,omitempty" maxLength:"256" doc:"Only requests whose path starts with this prefix"`
	Sites  []string `json:"sites,omitempty" doc:"Site ids; empty applies to every site with a WAF profile"`
	Note   string   `json:"note,omitempty" maxLength:"200"`
}

type ShieldRule struct {
	ID         string            `json:"id"`
	Name       string            `json:"name" maxLength:"80"`
	Disabled   bool              `json:"disabled,omitempty"`
	LogOnly    bool              `json:"log_only,omitempty" doc:"Record matches without acting on them"`
	Managed    string            `json:"managed,omitempty" doc:"Preset that owns the rule; conditions and action are fixed"`
	Sites      []string          `json:"sites,omitempty" doc:"Site ids the rule applies to; empty means every site with Shield enabled"`
	Conditions []ShieldCondition `json:"conditions" minItems:"1" maxItems:"8" doc:"All conditions must match"`
	Action     string            `json:"action" enum:"allow,block,limit,challenge"`
	Ban        bool              `json:"ban,omitempty" doc:"Also ban the source address when the rule blocks: in the firewall, or in the web server when the address came through a trusted proxy. A browser request that comes from another site's page is blocked without the ban and counts toward the autoban threshold"`
	Limit      *ShieldLimit      `json:"limit,omitempty" doc:"Required for the limit action"`
	Orphaned   bool              `json:"orphaned,omitempty" doc:"Every site of this rule was deleted, so it stays off until it gets sites again"`
}

type ShieldLimit struct {
	Requests int    `json:"requests" minimum:"1" maximum:"100000"`
	Per      string `json:"per" enum:"second,minute"`
	Key      string `json:"key,omitempty" enum:"ip,ip_path,header,ja4" doc:"What is counted: ip (default; IPv6 clients are grouped by /64), ip_path (each client per path), header (the value of a request header such as an API key; clients without it are counted by ip) or ja4 (the TLS fingerprint, so every client with the same TLS stack shares one counter; clients without a fingerprint are counted by ip)"`
	Header   string `json:"header,omitempty" maxLength:"64" doc:"Header name for the header key"`
}

type ShieldCondition struct {
	Field  string   `json:"field" enum:"ip,country,asn,host,path,method,user_agent,header,bot,ja4,tls,file"`
	Header string   `json:"header,omitempty" maxLength:"64" doc:"Header name for the header field"`
	Op     string   `json:"op" enum:"in,not_in,eq,ne,starts,contains,matches,not_matches"`
	Values []string `json:"values" minItems:"1" doc:"Any value matches; matches takes one regular expression; bot takes search, ai, seo, social, monitor, tool, verified, fake, spoofed or human; ja4 takes JA4 TLS fingerprints (in and not_in need whole ones); tls takes TLS stack families: chromium, firefox, safari, openssl, python, gnutls, go, java, node, php, unknown or none (no fingerprint); file takes hidden: the path is on the web server hidden files list and the site has no exception for it"`
}

var fieldOps = map[string][]string{
	"ip":         {"in", "not_in"},
	"country":    {"in", "not_in"},
	"asn":        {"in", "not_in"},
	"method":     {"in", "not_in"},
	"host":       {"eq", "ne", "starts", "contains", "matches", "not_matches"},
	"path":       {"eq", "ne", "starts", "contains", "matches", "not_matches"},
	"user_agent": {"eq", "ne", "contains", "matches", "not_matches"},
	"header":     {"eq", "ne", "starts", "contains", "matches", "not_matches"},
	"bot":        {"in", "not_in"},
	"ja4":        {"in", "not_in", "starts", "contains", "matches", "not_matches"},
	"tls":        {"in", "not_in"},
	"file":       {"in", "not_in"},
}

func (c ShieldCondition) negated() bool {
	return c.Op == "not_in" || c.Op == "ne" || c.Op == "not_matches"
}

func NewID() string { return uuid.Must(uuid.NewV7()).String() }

func (c *Config) normalize() {
	if c.Rules == nil {
		c.Rules = []ShieldRule{}
	}
	if c.Sites == nil {
		c.Sites = map[string]string{}
	}
	if c.Presets == nil {
		c.Presets = []string{}
	}
	c.Presets = slices.DeleteFunc(c.Presets, func(k string) bool { return findPreset(k) == nil })
	c.Rules = slices.DeleteFunc(c.Rules, func(r ShieldRule) bool { return r.Managed != "" && findPreset(PresetOf(r.Managed)) == nil })
	for i := range c.Rules {
		upgradeSecrets(&c.Rules[i])
	}
	catchAll := func(r ShieldRule) bool { return r.Managed != "" && r.Action == ActionLimit }
	limits := slices.DeleteFunc(slices.Clone(c.Rules), func(r ShieldRule) bool { return !catchAll(r) })
	if len(limits) > 0 {
		c.Rules = append(slices.DeleteFunc(slices.Clone(c.Rules), catchAll), limits...)
	}
	if c.WAF.Sites == nil {
		c.WAF.Sites = map[string]WAFSite{}
	}
	if c.WAF.Exclusions == nil {
		c.WAF.Exclusions = []WAFExclusion{}
	}
	if c.Challenge.Bits == 0 && c.Challenge.TTL == 0 {
		c.Challenge = DefaultChallenge()
	}
}

func validateWAF(w *WAFConfig, known map[string]bool) error {
	for id, site := range w.Sites {
		if !known[id] {
			delete(w.Sites, id)
			continue
		}
		f := "waf.sites." + id
		switch {
		case site.Mode != WAFDetect && site.Mode != WAFBlock:
			return invalid(f+".mode", "detect or block")
		case site.Paranoia < 1 || site.Paranoia > 4:
			return invalid(f+".paranoia", "between 1 and 4")
		case site.Inbound < 1 || site.Inbound > 10000:
			return invalid(f+".inbound", "between 1 and 10000")
		case site.Outbound < 1 || site.Outbound > 10000:
			return invalid(f+".outbound", "between 1 and 10000")
		}
	}
	if len(w.Exclusions) > maxExclusions {
		return invalid("waf.exclusions", "at most %d exclusions", maxExclusions)
	}
	ids := map[string]bool{}
	for i := range w.Exclusions {
		e := &w.Exclusions[i]
		f := fmt.Sprintf("waf.exclusions[%d]", i)
		if e.ID == "" {
			e.ID = NewID()
		}
		if ids[e.ID] {
			return invalid(f+".id", "duplicate id")
		}
		ids[e.ID] = true
		if e.Rule < 1 || e.Rule > 999999 {
			return invalid(f+".rule", "rule id between 1 and 999999")
		}
		e.Target = strings.TrimSpace(e.Target)
		if e.Target != "" && !targetRe.MatchString(e.Target) {
			return invalid(f+".target", "a variable such as ARGS:comment, REQUEST_COOKIES:session or REQUEST_HEADERS:User-Agent")
		}
		e.Path = strings.TrimSpace(e.Path)
		if e.Path != "" && !wafPathRe().MatchString(e.Path) {
			return invalid(f+".path", "a path starting with / without spaces, quotes or backslashes")
		}
		e.Note = strings.TrimSpace(e.Note)
		if utf8.RuneCountInString(e.Note) > 200 || strings.ContainsAny(e.Note, "\x00\r\n") {
			return invalid(f+".note", "one line, at most 200 characters")
		}
	}
	w.Exclusions = slices.DeleteFunc(w.Exclusions, func(e WAFExclusion) bool {
		return len(e.Sites) > 0 && !slices.ContainsFunc(e.Sites, func(id string) bool { return known[id] })
	})
	for i := range w.Exclusions {
		e := &w.Exclusions[i]
		e.Sites = slices.DeleteFunc(e.Sites, func(id string) bool { return !known[id] })
		slices.Sort(e.Sites)
		e.Sites = slices.Compact(e.Sites)
	}
	return nil
}

func checkWAFPaths(ex []WAFExclusion) error {
	for i, e := range ex {
		if strings.ContainsFunc(e.Path, func(c rune) bool { return c < 0x20 || c == 0x7f }) || strings.Contains(e.Path, "%{") {
			return invalid(fmt.Sprintf("exclusions[%d].path", i), "control characters and %%{ are not allowed")
		}
	}
	return nil
}

func (c Config) Mode(site string) string {
	if m, ok := c.Sites[site]; ok {
		return m
	}
	return ModeOff
}

func (c Config) attack(now time.Time) bool {
	return c.Attack != nil && now.Before(*c.Attack)
}

func (c Config) modeAt(site string, now time.Time) string {
	if c.attack(now) {
		return ModeChallenge
	}
	return c.Mode(site)
}

func (c Config) actsOn(site string, now time.Time) bool {
	m := c.modeAt(site, now)
	return m == ModeOn || m == ModeChallenge
}

func (c Config) rule(id string) (int, *ShieldRule) {
	for i := range c.Rules {
		if c.Rules[i].ID == id {
			return i, &c.Rules[i]
		}
	}
	return -1, nil
}

func cleanName(name string) string {
	return strings.TrimSpace(strings.Map(func(c rune) rune {
		if c == 0 || c == '\r' || c == '\n' {
			return ' '
		}
		return c
	}, name))
}

func validateRule(field string, r *ShieldRule, sites map[string]bool) error {
	r.Name = cleanName(r.Name)
	if r.Name == "" || utf8.RuneCountInString(r.Name) > 80 {
		return invalid(field+".name", "name is required, at most 80 characters")
	}
	if len(r.Conditions) == 0 || len(r.Conditions) > maxConditions {
		return invalid(field+".conditions", "between 1 and %d conditions", maxConditions)
	}
	for i := range r.Conditions {
		if err := validateCondition(fmt.Sprintf("%s.conditions[%d]", field, i), &r.Conditions[i]); err != nil {
			return err
		}
	}
	switch r.Action {
	case ActionAllow, ActionBlock:
		r.Limit = nil
	case ActionChallenge:
		r.Limit, r.Ban = nil, false
	case ActionLimit:
		r.Ban = false
		if r.Limit == nil || r.Limit.Requests < 1 || r.Limit.Requests > maxLimit {
			return invalid(field+".limit.requests", "between 1 and %d", maxLimit)
		}
		if r.Limit.Per != "second" && r.Limit.Per != "minute" {
			return invalid(field+".limit.per", "second or minute")
		}
		switch r.Limit.Key {
		case "", "ip", "ip_path":
			r.Limit.Key, r.Limit.Header = cmp.Or(r.Limit.Key, "ip"), ""
		case "ja4":
			r.Limit.Header = ""
		case "header":
			if !headerRe.MatchString(r.Limit.Header) {
				return invalid(field+".limit.header", "letters, digits and dashes, up to 64")
			}
			r.Limit.Header = strings.ToLower(r.Limit.Header)
		default:
			return invalid(field+".limit.key", "ip, ip_path, header or ja4")
		}
	default:
		return invalid(field+".action", "allow, block, limit or challenge")
	}
	if r.Ban && r.Action == ActionAllow {
		r.Ban = false
	}
	slices.Sort(r.Sites)
	r.Sites = slices.Compact(r.Sites)
	for i, id := range r.Sites {
		if !sites[id] {
			return invalid(fmt.Sprintf("%s.sites[%d]", field, i), "unknown site")
		}
	}
	return nil
}

func validateCondition(field string, c *ShieldCondition) error {
	ops, ok := fieldOps[c.Field]
	if !ok {
		return invalid(field+".field", "unknown field")
	}
	if !slices.Contains(ops, c.Op) {
		return invalid(field+".op", "%s does not support %s", c.Field, c.Op)
	}
	if c.Field == "header" {
		if !headerRe.MatchString(c.Header) {
			return invalid(field+".header", "header name: letters, digits and dashes")
		}
		c.Header = strings.ToLower(c.Header)
	} else {
		c.Header = ""
	}
	limit := maxValues
	if c.Field == "ip" {
		limit = maxIPValues
	}
	if c.Op == "matches" || c.Op == "not_matches" {
		limit = 1
	}
	if len(c.Values) == 0 || len(c.Values) > limit {
		return invalid(field+".values", "between 1 and %d values", limit)
	}
	for i, v := range c.Values {
		vf := fmt.Sprintf("%s.values[%d]", field, i)
		v = strings.TrimSpace(v)
		if c.Field == "user_agent" && (c.Op == "eq" || c.Op == "ne") {
			if len(v) > maxValueLen {
				return invalid(vf, "at most %d characters", maxValueLen)
			}
			if strings.ContainsAny(v, "\x00\r\n") {
				return invalid(vf, "control characters are not allowed")
			}
			c.Values[i] = v
			continue
		}
		if v == "" {
			return invalid(vf, "empty value")
		}
		norm, err := normalizeValue(c, v)
		if err != nil {
			return invalid(vf, "%v", err)
		}
		c.Values[i] = norm
	}
	if c.Field == "ip" {
		if err := checkOverlaps(field, c.Values); err != nil {
			return err
		}
	}
	slices.Sort(c.Values)
	c.Values = slices.Compact(c.Values)
	return nil
}

func checkOverlaps(field string, values []string) error {
	type entry struct {
		p netip.Prefix
		i int
	}
	list := make([]entry, len(values))
	for i, v := range values {
		list[i] = entry{netip.MustParsePrefix(v), i}
	}
	slices.SortFunc(list, func(a, b entry) int {
		return cmp.Or(a.p.Addr().Compare(b.p.Addr()), a.p.Bits()-b.p.Bits())
	})
	for k := 1; k < len(list); k++ {
		prev, cur := list[k-1], list[k]
		if cur.p == prev.p {
			list[k] = prev
			continue
		}
		if prev.p.Overlaps(cur.p) {
			return invalid(fmt.Sprintf("%s.values[%d]", field, cur.i), "overlaps %s", prev.p)
		}
	}
	return nil
}

func normalizeIP(v string) (string, error) {
	if p, err := netip.ParsePrefix(v); err == nil {
		if p.Masked() != p {
			return "", fmt.Errorf("host bits set, use %s", p.Masked())
		}
		if p.Addr().Is4In6() && p.Bits() >= 96 {
			p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
		}
		return p.String(), nil
	}
	a, err := netip.ParseAddr(v)
	if err != nil || a.Zone() != "" {
		return "", errors.New("IP address or CIDR expected")
	}
	a = a.Unmap()
	return netip.PrefixFrom(a, a.BitLen()).String(), nil
}

func normalizeValue(c *ShieldCondition, v string) (string, error) {
	if c.Op == "matches" || c.Op == "not_matches" {
		return v, validRegex(v)
	}
	if len(v) > maxValueLen {
		return "", fmt.Errorf("at most %d characters", maxValueLen)
	}
	if strings.ContainsAny(v, "\x00\r\n") {
		return "", errors.New("control characters are not allowed")
	}
	switch c.Field {
	case "ip":
		return normalizeIP(v)
	case "country":
		v = strings.ToUpper(v)
		if !countryRe.MatchString(v) {
			return "", errors.New("two-letter ISO country code expected")
		}
	case "asn":
		v = strings.TrimPrefix(strings.ToUpper(v), "AS")
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil || n == 0 {
			return "", errors.New("autonomous system number expected")
		}
		return strconv.FormatUint(n, 10), nil
	case "file":
		v = strings.ToLower(v)
		if v != FileHidden {
			return "", errors.New("hidden expected")
		}
	case "bot":
		v = strings.ToLower(v)
		if !slices.Contains(BotValues, v) {
			return "", fmt.Errorf("one of %s", strings.Join(BotValues, ", "))
		}
	case "ja4":
		v = strings.ToLower(v)
		if c.Op == "in" || c.Op == "not_in" {
			if !ja4Re.MatchString(v) {
				return "", errors.New("JA4 fingerprint expected, such as t13d1516h2_8daaf6152771_02713d6af862")
			}
		} else if !ja4PartRe.MatchString(v) {
			return "", errors.New("part of a JA4 fingerprint expected: letters, digits and underscores")
		}
	case "tls":
		v = strings.ToLower(v)
		if !slices.Contains(tlsValues, v) {
			return "", fmt.Errorf("one of %s", strings.Join(tlsValues, ", "))
		}
	case "method":
		v = strings.ToUpper(v)
		if !methodRe.MatchString(v) {
			return "", errors.New("HTTP method expected")
		}
	case "host":
		v = strings.ToLower(v)
		if c.Op == "eq" || c.Op == "ne" {
			if !hostRe.MatchString(v) {
				return "", errors.New("host name expected")
			}
		}
	case "path":
		if (c.Op == "eq" || c.Op == "ne" || c.Op == "starts") && !strings.HasPrefix(v, "/") {
			return "", errors.New("path must start with /")
		}
	}
	return v, nil
}

func validRegex(v string) error {
	if len(v) > maxRegexLen {
		return fmt.Errorf("at most %d characters", maxRegexLen)
	}
	if strings.ContainsAny(v, "\x00\r\n") {
		return errors.New("control characters are not allowed")
	}
	if _, err := syntax.Parse(v, syntax.Perl); err != nil {
		return fmt.Errorf("invalid regular expression: %w", err)
	}
	if bare := strings.ReplaceAll(v, `\\`, ""); strings.Contains(bare, `\C`) || strings.Contains(bare, `\p`) || strings.Contains(bare, `\P`) {
		return errors.New(`\C, \p and \P are not supported`)
	}
	if nginxconf.SetsVariables(v) {
		return errors.New("named groups are not allowed: nginx turns them into variables")
	}
	return nil
}
