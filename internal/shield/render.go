package shield

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/sites"
)

const zoneSize = "5m"

type Env struct {
	Trusted     []string
	Country     string
	ASN         string
	WAFModule   bool
	CRS         string
	CRSVersion  int
	WAFRules    string
	WAFLog      string
	PowKey      string
	Bots        BotRanges
	TrustedBots bool
	Now         time.Time
}

const WAFFile = "waf/modsecurity.conf"

type Guard struct {
	cfg Config
	env Env
}

func NewGuard(cfg Config, env Env) *Guard {
	cfg.normalize()
	return &Guard{cfg: cfg, env: env}
}

func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

func siteVar(name string) string { return "$sh_s_" + strings.ReplaceAll(name, "-", "_") }

func ruleKey(id string) string {
	id = strings.ReplaceAll(id, "-", "")
	return id[max(0, len(id)-12):]
}

func (g *Guard) key(i int) string { return ruleKey(g.cfg.Rules[i].ID) }

func ruleVar(key string) string { return "$sh_r" + key }

func condVar(key string, j int) string { return fmt.Sprintf("$sh_r%sc%d", key, j) }

func zoneName(key string) string { return "sh_" + key }

func guardable(s sites.Site) bool {
	return s.Enabled && s.Type != sites.TypeStream && s.Spec.Custom == ""
}

func (g *Guard) active(s sites.Site) bool {
	if !guardable(s) {
		return false
	}
	m := g.mode(s)
	return m == ModeOn || m == ModeLog || m == ModeChallenge
}

func (g *Guard) available(r ShieldRule) bool {
	for _, c := range r.Conditions {
		if c.Field == "country" && g.env.Country == "" || c.Field == "asn" && g.env.ASN == "" {
			return false
		}
	}
	return true
}

func (g *Guard) Inactive(r ShieldRule) string {
	switch {
	case r.Orphaned:
		return "orphaned"
	case !g.available(r):
		return "geoip"
	case !g.cfg.Fingerprints && usesFingerprints(r):
		return "fingerprints"
	}
	return ""
}

func (g *Guard) rulesFor(s sites.Site) []int {
	var out []int
	for i, r := range g.cfg.Rules {
		if r.Disabled || !g.available(r) || !g.cfg.Fingerprints && usesFingerprints(r) {
			continue
		}
		if len(r.Sites) > 0 && !slices.Contains(r.Sites, s.ID) {
			continue
		}
		out = append(out, i)
	}
	return out
}

const banVar = "$sh_ban"

func (g *Guard) bans(list []sites.Site) bool {
	return slices.ContainsFunc(list, func(s sites.Site) bool {
		return g.mode(s) != ModeLog && slices.ContainsFunc(g.rulesFor(s), func(i int) bool {
			r := g.cfg.Rules[i]
			return r.Action == ActionBlock && r.Ban && !r.LogOnly
		})
	})
}

func (g *Guard) decision(r ShieldRule, siteMode string) string {
	action := r.Action
	logged := r.LogOnly || siteMode == ModeLog
	if r.Action == ActionBlock && r.Ban {
		action = "ban"
		if !logged {
			action = banVar
		}
	}
	v := r.ID + ":" + action
	switch {
	case logged:
		v += ":log"
	case siteMode == ModeChallenge && r.Action == ActionLimit:
		v += ":pow"
	}
	return v
}

func (g *Guard) HTTP(list []sites.Site) string {
	var w strings.Builder
	line := func(depth int, format string, args ...any) {
		w.WriteString(strings.Repeat("    ", depth))
		fmt.Fprintf(&w, format, args...)
		w.WriteByte('\n')
	}
	line(0, "# shield")
	line(0, "geo $sh_trust_ip {")
	line(1, "default 0;")
	for _, t := range append([]string{"127.0.0.0/8", "::1/128"}, g.env.Trusted...) {
		line(1, "%s 1;", t)
	}
	line(0, "}")
	line(0, "map \"$sh_trust_ip:$http_x_ingrest_scan\" $sh_trust {")
	line(1, "default 0;")
	line(1, "\"1:\" 1;")
	line(0, "}")

	if g.wafUsed(list) {
		line(0, "modsecurity_rules_file %s;", g.env.WAFRules)
	}

	used, limiting := map[int]bool{}, map[int]bool{}
	var active []sites.Site
	for _, s := range list {
		if !g.active(s) {
			continue
		}
		active = append(active, s)
		for _, i := range g.rulesFor(s) {
			used[i] = true
			limiting[i] = limiting[i] || g.mode(s) != ModeLog
		}
	}
	usedIdx := make([]int, 0, len(used))
	for i := range g.cfg.Rules {
		if used[i] {
			usedIdx = append(usedIdx, i)
		}
	}
	bots, challenge := g.fieldUsed(usedIdx, "bot"), g.challengeUsed(list)
	if g.trustedBots() && (challenge || g.fieldUsed(usedIdx, "country") || g.fieldUsed(usedIdx, "asn")) {
		g.trustedHTTP(line)
	}
	if g.cfg.Fingerprints && (bots || challenge || g.fieldUsed(usedIdx, "tls")) {
		g.tlsHTTP(line)
	}
	if challenge {
		g.challengeHTTP(line)
	}
	if bots {
		g.botsHTTP(line)
	}
	for i, r := range g.cfg.Rules {
		if !used[i] {
			continue
		}
		line(0, "# field: rules[%d]", i)
		k := g.key(i)
		for j, c := range r.Conditions {
			g.condition(line, condVar(k, j), c)
		}
		if len(r.Conditions) > 1 {
			keys := make([]string, len(r.Conditions))
			for j := range r.Conditions {
				keys[j] = condVar(k, j)
			}
			line(0, "map %s %s {", quote(strings.Join(keys, "")), ruleVar(k))
			line(1, "default 0;")
			line(1, "%s 1;", quote(strings.Repeat("1", len(r.Conditions))))
			line(0, "}")
		}
		if r.Action == ActionLimit && !r.LogOnly && limiting[i] {
			key := limitKey(line, k, r.Limit)
			line(0, "map $shield $sh_k%s {", k)
			line(1, "default \"\";")
			line(1, "%s %s;", quote(r.ID+":limit"), key)
			line(1, "%s %s;", quote(r.ID+":limit:pow"), key)
			line(0, "}")
			unit := "s"
			if r.Limit.Per == "minute" {
				unit = "m"
			}
			line(0, "limit_req_zone $sh_k%s zone=%s:%s rate=%dr/%s;", k, zoneName(k), zoneSize, r.Limit.Requests, unit)
		}
	}
	if g.bans(active) {
		line(0, "map $http_sec_fetch_site %s {", banVar)
		line(1, "default ban;")
		line(1, "cross-site block;")
		line(0, "}")
	}
	for _, s := range active {
		idx := g.rulesFor(s)
		mode := g.mode(s)
		if len(idx) == 0 && mode != ModeChallenge {
			continue
		}
		fallback := `""`
		if mode == ModeChallenge {
			fallback = quote(challengeID + ":" + ActionChallenge)
		}
		keys, skip := []string{"$sh_trust"}, ""
		if mode == ModeChallenge && g.trustedBots() {
			keys, skip = append(keys, "$sh_tbot"), "[01]"
		}
		for _, i := range idx {
			keys = append(keys, g.rule(i))
		}
		line(0, "# site: %s", s.Name)
		line(0, "map %s %s {", quote(strings.Join(keys, "")), siteVar(s.Name))
		line(1, "default %s;", fallback)
		line(1, "~^1 \"\";")
		for n, i := range idx {
			pattern := fmt.Sprintf("~^0{%d}1", n+1)
			if skip != "" {
				pattern = fmt.Sprintf("~^0%s0{%d}1", skip, n)
			}
			line(1, "%s %s;", quote(pattern), quote(g.decision(g.cfg.Rules[i], mode)))
		}
		if skip != "" {
			line(1, "~^01 \"\";")
		}
		line(0, "}")
	}
	return w.String()
}

const clientVar = "$sh_client"

func limitKey(line func(int, string, ...any), k string, l *ShieldLimit) string {
	switch l.Key {
	case "ip_path":
		return quote(clientVar + "$uri")
	case "header":
		v := "$sh_kh" + k
		h := "$http_" + strings.ReplaceAll(l.Header, "-", "_")
		line(0, "map %s %s {", h, v)
		line(1, "\"\" %s;", quote("c"+clientVar))
		line(1, "default %s;", quote("h"+h))
		line(0, "}")
		return v
	case "ja4":
		v := "$sh_kj" + k
		line(0, "map $sh_ja4 %s {", v)
		line(1, "\"\" %s;", quote("c"+clientVar))
		line(1, "default \"j$sh_ja4\";")
		line(0, "}")
		return v
	}
	return clientVar
}

func (g *Guard) limited(s sites.Site) bool {
	for _, i := range g.rulesFor(s) {
		if r := g.cfg.Rules[i]; r.Action == ActionLimit && !r.LogOnly {
			return true
		}
	}
	return false
}

func (g *Guard) rule(i int) string {
	if len(g.cfg.Rules[i].Conditions) == 1 {
		return condVar(g.key(i), 0)
	}
	return ruleVar(g.key(i))
}

func (g *Guard) condition(line func(int, string, ...any), name string, c ShieldCondition) {
	hit, miss := "1", "0"
	if c.negated() {
		hit, miss = "0", "1"
	}
	switch c.Field {
	case "ip":
		line(0, "geo %s {", name)
		line(1, "default %s;", miss)
		for _, v := range c.Values {
			line(1, "%s %s;", v, hit)
		}
		line(0, "}")
		return
	case "bot":
		pat, human := botPattern(c.Values)
		line(0, "map $sh_bot %s {", name)
		line(1, "default %s;", miss)
		if human {
			line(1, "\"\" %s;", hit)
		}
		if pat != "" {
			line(1, "%s %s;", quote(pat), hit)
		}
		line(0, "}")
		return
	case "tls":
		line(0, "map $sh_tls %s {", name)
		line(1, "default %s;", miss)
		var named []string
		for _, v := range c.Values {
			if v == TLSNone {
				line(1, "\"\" %s;", hit)
				continue
			}
			named = append(named, v)
		}
		if len(named) > 0 {
			line(1, "%s %s;", quote("~^("+strings.Join(named, "|")+")$"), hit)
		}
		line(0, "}")
		return
	case "file":
		line(0, "map $ingrest_hidden %s {", name)
		line(1, "default %s;", miss)
		line(1, "1 %s;", hit)
		line(0, "}")
		return
	case "country", "asn":
		src := "$ingrest_" + c.Field
		if g.trustedBots() {
			src = "$sh_" + c.Field
		}
		line(0, "map %s %s {", src, name)
		line(1, "default %s;", miss)
		line(1, "\"\" 0;")
		line(1, "%s %s;", quote("~^("+strings.Join(c.Values, "|")+")$"), hit)
		line(0, "}")
		return
	}
	line(0, "map %s %s {", source(c), name)
	line(1, "default %s;", miss)
	for _, p := range patterns(c) {
		line(1, "%s %s;", quote(p), hit)
	}
	line(0, "}")
}

func source(c ShieldCondition) string {
	switch c.Field {
	case "method":
		return "$request_method"
	case "host":
		return "$host"
	case "path":
		return "$uri"
	case "user_agent":
		return "$http_user_agent"
	case "ja4":
		return "$sh_ja4"
	}
	return "$http_" + strings.ReplaceAll(c.Header, "-", "_")
}

func literal(field, v string) string {
	if rest, ok := strings.CutPrefix(v, "*."); ok && field == "host" {
		return `([a-z0-9_-]+\.)+` + regexp.QuoteMeta(rest)
	}
	return regexp.QuoteMeta(v)
}

func patterns(c ShieldCondition) []string {
	if c.Op == "matches" || c.Op == "not_matches" {
		return []string{"~" + c.Values[0]}
	}
	op := "~"
	if c.Field != "path" && c.Field != "method" {
		op = "~*"
	}
	out := make([]string, len(c.Values))
	for i, v := range c.Values {
		alt := "(" + literal(c.Field, v) + ")"
		switch c.Op {
		case "starts":
			out[i] = op + "^" + alt
		case "contains":
			out[i] = op + alt
		default:
			out[i] = op + "^" + alt + "$"
		}
	}
	return out
}

const ja4Line = `set_by_lua_block $sh_ja4 { return require("ingrest.ja4").request() }`

func (g *Guard) Fingerprints() bool { return g.cfg.Fingerprints }

func (g *Guard) Files(s sites.Site) []string {
	if g.wafActive(s) {
		return []string{"modsecurity off;"}
	}
	return nil
}

func (g *Guard) Server(s sites.Site) []string {
	out := g.shieldServer(s)
	if g.wafActive(s) {
		if len(out) == 0 {
			out = []string{`set $shield "";`}
		}
		out = append(out, "modsecurity on;", fmt.Sprintf(`modsecurity_transaction_id "%s:$request_id:$realip_remote_addr";`, s.Name))
	}
	if g.cfg.Fingerprints && guardable(s) {
		if len(out) == 0 {
			out = []string{`set $shield "";`}
		}
		out = append([]string{ja4Line}, out...)
	}
	return out
}

func (g *Guard) shieldServer(s sites.Site) []string {
	if !g.active(s) {
		return nil
	}
	idx := g.rulesFor(s)
	if len(idx) == 0 && g.mode(s) != ModeChallenge {
		return []string{`set $shield "";`}
	}
	out := []string{"set $shield " + siteVar(s.Name) + ";"}
	if g.mode(s) == ModeLog {
		return out
	}
	out = append(out,
		`if ($shield ~ ":block$") { return 403; }`,
		`if ($shield ~ ":ban$") { return 444; }`,
	)
	limited := false
	if g.limited(s) {
		out = append(out, `set_by_lua_block $sh_client { local b = ngx.var.binary_remote_addr if #b == 16 then return b:sub(1, 8) end return b }`)
	}
	for _, i := range idx {
		r := g.cfg.Rules[i]
		if r.Action != ActionLimit || r.LogOnly {
			continue
		}
		out = append(out, fmt.Sprintf("limit_req zone=%s burst=%d nodelay;", zoneName(g.key(i)), r.Limit.Requests))
		limited = true
	}
	if limited {
		out = append(out, "limit_req_status 429;")
	}
	if g.challengeSite(s) {
		out = append(out, g.challengeServer()...)
	}
	return out
}

func (g *Guard) trustedBots() bool {
	return g.env.TrustedBots && len(g.env.Bots.Trusted) > 0
}

func (g *Guard) trustedHTTP(line func(int, string, ...any)) {
	line(0, "geo $sh_tbot {")
	line(1, "default 0;")
	for _, p := range g.env.Bots.Trusted {
		line(1, "%s 1;", p)
	}
	line(0, "}")
	for _, f := range [...]struct{ field, db string }{{"country", g.env.Country}, {"asn", g.env.ASN}} {
		if f.db == "" {
			continue
		}
		line(0, "map $sh_tbot $sh_%s {", f.field)
		line(1, "1 \"\";")
		line(1, "default $ingrest_%s;", f.field)
		line(0, "}")
	}
}
