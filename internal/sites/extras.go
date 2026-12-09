package sites

import (
	"cmp"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net/netip"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/nginxconf"

	"golang.org/x/crypto/bcrypt"

	"github.com/ingrest-dev/ingrest/internal/hostname"
)

var CloudflareRanges = []string{
	"173.245.48.0/20", "103.21.244.0/22", "103.22.200.0/22", "103.31.4.0/22", "141.101.64.0/18",
	"108.162.192.0/18", "190.93.240.0/20", "188.114.96.0/20", "197.234.240.0/22", "198.41.128.0/17",
	"162.158.0.0/15", "104.16.0.0/13", "104.24.0.0/14", "172.64.0.0/13", "131.0.72.0/22",
	"2400:cb00::/32", "2606:4700::/32", "2803:f800::/32", "2405:b500::/32", "2405:8100::/32",
	"2a06:98c0::/29", "2c0f:f248::/32",
}

var securityPresets = map[string]Header{
	"nosniff":     {Name: "X-Content-Type-Options", Value: "nosniff"},
	"frame":       {Name: "X-Frame-Options", Value: "SAMEORIGIN"},
	"referrer":    {Name: "Referrer-Policy", Value: "strict-origin-when-cross-origin"},
	"permissions": {Name: "Permissions-Policy", Value: "camera=(), microphone=(), geolocation=()"},
	"csp":         {Name: "Content-Security-Policy", Value: "default-src 'self'"},
}

var requestDefaults = map[string]string{
	"request_id": "X-Request-Id",
	"country":    "X-Country-Code",
	"asn":        "X-ASN",
	"asn_org":    "X-ASN-Org",
}

var requestOrder = []string{"request_id", "country", "asn", "asn_org"}

var reservedRequest = []string{"host", "x-real-ip", "x-forwarded-for", "x-forwarded-proto", "x-forwarded-host", "upgrade", "connection", "proxy", "content-length", "content-type"}

func validRequest(sp *Spec) error {
	kinds := map[string]bool{}
	names := map[string]bool{}
	for i := range sp.Request {
		h := &sp.Request[i]
		f := fmt.Sprintf("spec.request_headers[%d]", i)
		def, ok := requestDefaults[h.Kind]
		if !ok {
			return invalid(f+".kind", "must be request_id, country, asn or asn_org")
		}
		if kinds[h.Kind] {
			return invalid(f+".kind", "duplicate")
		}
		kinds[h.Kind] = true
		if strings.EqualFold(h.Name, def) {
			h.Name = ""
		}
		name := strings.ToLower(cmp.Or(h.Name, def))
		if !headerRe.MatchString(name) {
			return invalid(f+".name", "invalid header name")
		}
		if slices.Contains(reservedRequest, name) {
			return invalid(f+".name", "the web server sets this header itself")
		}
		if names[name] {
			return invalid(f+".name", "duplicate header")
		}
		names[name] = true
	}
	slices.SortStableFunc(sp.Request, func(a, b RequestHeader) int {
		return slices.Index(requestOrder, a.Kind) - slices.Index(requestOrder, b.Kind)
	})
	return nil
}

func (h RequestHeader) header() string { return cmp.Or(h.Name, requestDefaults[h.Kind]) }

var securityOrder = []string{"nosniff", "frame", "referrer", "permissions", "csp"}

var defaultSecurity = []string{"nosniff", "frame", "referrer"}

func securityVar(key string) string { return "$ingrest_sec_" + key }

func securityValue(key string) string {
	if key == "csp" {
		return securityPresets[key].Value
	}
	return securityVar(key)
}

func defaultHeaders(s *Site) {
	sp := &s.Spec
	if sp.Security != nil || sp.Custom != "" || (s.Type != TypeStatic && s.Type != TypeProxy) {
		return
	}
	for _, k := range defaultSecurity {
		name := securityPresets[k].Name
		if !slices.ContainsFunc(sp.Headers, func(h Header) bool { return strings.EqualFold(h.Name, name) }) {
			sp.Security = append(sp.Security, k)
		}
	}
}

const minPassword = 8

func validTuning(field string, t *ProxyTuning) error {
	if t.ConnectTimeout < 0 || t.ConnectTimeout > 75 {
		return invalid(field+".connect_timeout", "must be 0-75")
	}
	if t.ReadTimeout < 0 || t.ReadTimeout > 86400 {
		return invalid(field+".read_timeout", "must be 0-86400")
	}
	if t.SendTimeout < 0 || t.SendTimeout > 86400 {
		return invalid(field+".send_timeout", "must be 0-86400")
	}
	return validSize(field+".buffer_size", t.BufferSize)
}

func validSource(src string) bool {
	if src == "all" {
		return true
	}
	if p, err := netip.ParsePrefix(src); err == nil {
		return p == p.Masked()
	}
	_, ok := plainAddr(src)
	return ok
}

func plainAddr(s string) (netip.Addr, bool) {
	a, err := netip.ParseAddr(s)
	return a, err == nil && a.Zone() == ""
}

func validAccess(field string, a *Access, users bool) error {
	if a == nil {
		return nil
	}
	for i, r := range a.Rules {
		f := fmt.Sprintf("%s.rules[%d]", field, i)
		if r.Action != "allow" && r.Action != "deny" {
			return invalid(f+".action", "must be allow or deny")
		}
		if !validSource(r.Source) {
			return invalid(f+".source", "must be an IP address, a CIDR without host bits or all")
		}
		if !noteRe.MatchString(r.Note) {
			return invalid(f+".note", "must be a single line without quotes or backslashes")
		}
	}
	switch a.Satisfy {
	case "", "all", "any":
	default:
		return invalid(field+".satisfy", "must be all or any")
	}
	if a.Auth && !users {
		return invalid(field+".auth", "add a user to spec.auth_users first")
	}
	return nil
}

func validExtras(sp *Spec) error {
	if sp.Custom != "" {
		if err := validRaw("spec.custom", sp.Custom, nginxconf.CtxHTTP); err != nil {
			return err
		}
	}
	if err := validRequest(sp); err != nil {
		return err
	}
	seen := map[string]bool{}
	for i, a := range sp.Listen {
		f := fmt.Sprintf("spec.listen[%d]", i)
		addr, err := netip.ParseAddr(a)
		if err != nil || addr.Zone() != "" || addr.IsUnspecified() || addr.IsMulticast() {
			return invalid(f, "must be a unicast IP address")
		}
		addr = addr.Unmap()
		sp.Listen[i] = addr.String()
		if seen[sp.Listen[i]] {
			return invalid(f, "duplicate address")
		}
		seen[sp.Listen[i]] = true
	}
	if len(sp.Listen) > 0 {
		if sp.Private != "" {
			return invalid("spec.listen", "private sites listen on the private network interface")
		}
		if sp.TLS != nil && sp.TLS.HTTP3 {
			return invalid("spec.tls.http3", "sites with listen addresses do not support HTTP/3")
		}
	}
	if sp.Canonical != "" {
		sp.Canonical = hostname.Normalize(sp.Canonical)
		if hostname.Wildcard(sp.Canonical) || !slices.Contains(sp.Domains, sp.Canonical) {
			return invalid("spec.canonical", "must be one of the site domains without a wildcard")
		}
	}
	if ri := sp.RealIP; ri != nil {
		switch ri.Source {
		case "cloudflare":
			if len(ri.Ranges) > 0 {
				return invalid("spec.real_ip.ranges", "only for custom")
			}
		case "custom":
			if len(ri.Ranges) == 0 {
				return invalid("spec.real_ip.ranges", "add the addresses of your proxies")
			}
			for i, r := range ri.Ranges {
				p, err := netip.ParsePrefix(r)
				if err != nil {
					a, ok := plainAddr(r)
					if !ok {
						return invalid(fmt.Sprintf("spec.real_ip.ranges[%d]", i), "must be an IP address or CIDR")
					}
					p = netip.PrefixFrom(a, a.BitLen())
				}
				if p.Bits() < 8 || p != p.Masked() {
					return invalid(fmt.Sprintf("spec.real_ip.ranges[%d]", i), "must be a CIDR of at least /8 without host bits")
				}
			}
		default:
			return invalid("spec.real_ip.source", "must be cloudflare or custom")
		}
		if ri.Header != "" && !headerRe.MatchString(ri.Header) {
			return invalid("spec.real_ip.header", "invalid header name")
		}
	}
	names := map[string]bool{}
	for i, u := range sp.AuthUsers {
		f := fmt.Sprintf("spec.auth_users[%d]", i)
		if !userRe.MatchString(u.Name) {
			return invalid(f+".name", "must be 1-32 letters, digits, dots, dashes or underscores")
		}
		if names[u.Name] {
			return invalid(f+".name", "duplicate user")
		}
		names[u.Name] = true
		if !isHash(u.Password) {
			return invalid(f+".password", "required for a new user")
		}
	}
	if err := validAccess("spec.access", sp.Access, len(sp.AuthUsers) > 0); err != nil {
		return err
	}
	presets := map[string]bool{}
	for i, k := range sp.Security {
		h, ok := securityPresets[k]
		if !ok {
			return invalid(fmt.Sprintf("spec.security_headers[%d]", i), "unknown preset")
		}
		if presets[k] {
			return invalid(fmt.Sprintf("spec.security_headers[%d]", i), "duplicate preset")
		}
		presets[k] = true
		for _, own := range sp.Headers {
			if strings.EqualFold(own.Name, h.Name) {
				return invalid(fmt.Sprintf("spec.security_headers[%d]", i), "%s is already set in spec.headers", h.Name)
			}
		}
	}
	algos := map[string]bool{}
	for i, a := range sp.Algorithms {
		if (a != "gzip" && a != "brotli" && a != "zstd") || algos[a] {
			return invalid(fmt.Sprintf("spec.compression_algorithms[%d]", i), "must be gzip, brotli or zstd, once each")
		}
		algos[a] = true
	}
	if sp.Compress != nil {
		if err := sp.Compress.Validate(); err != nil {
			return invalid("spec.compression_settings", "%s", strings.TrimPrefix(err.Error(), edge.ErrInvalid.Error()+": "))
		}
		if sp.Compress.Zero() {
			sp.Compress = nil
		}
	}
	if l := sp.Logs; l != nil {
		if l.File == "" || l.Off {
			l.Unbuffered = false
		}
		if *l == (SiteLogs{}) {
			sp.Logs = nil
			return nil
		}
		switch l.File {
		case "", "combined", "json":
		default:
			return invalid("spec.logs.file", "must be combined or json")
		}
		switch l.ErrorLevel {
		case "", "info", "notice", "warn", "error", "crit":
		default:
			return invalid("spec.logs.error_level", "must be info, notice, warn, error or crit")
		}
	}
	return nil
}

func (sp Spec) securityHeaders() []Header {
	var out []Header
	for _, k := range securityOrder {
		if slices.Contains(sp.Security, k) {
			out = append(out, Header{Name: securityPresets[k].Name, Value: securityValue(k)})
		}
	}
	return out
}

func hashUsers(users, prev []AuthUser) error {
	for i := range users {
		u := &users[i]
		switch {
		case u.Password == "":
			if j := slices.IndexFunc(prev, func(p AuthUser) bool { return p.Name == u.Name }); j >= 0 {
				u.Password = prev[j].Password
			}
		case isHash(u.Password):
		case len(u.Password) < minPassword:
			return invalid(fmt.Sprintf("spec.auth_users[%d].password", i), "must be at least %d characters", minPassword)
		default:
			u.Password = sha512Crypt(u.Password)
		}
	}
	return nil
}

var cookieRe = regexp.MustCompile(`^[A-Za-z0-9_]{1,64}$`)

var hashRe = regexp.MustCompile(`^\$2[aby]\$[0-9]{2}\$[./A-Za-z0-9]{53}$`)

const (
	maxShaRounds  = 10000
	maxBcryptCost = 10
)

func isHash(s string) bool {
	if m := sha512CryptRe.FindStringSubmatch(s); m != nil {
		if m[1] == "" {
			return true
		}
		n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(m[1], "rounds="), "$"))
		return err == nil && n <= maxShaRounds
	}
	if !hashRe.MatchString(s) {
		return false
	}
	cost, err := bcrypt.Cost([]byte(s))
	return err == nil && cost <= maxBcryptCost
}

func (s Site) Public(root string) Site {
	if s.Type != TypeStream && root != "" {
		s.Dir = filepath.Join(root, s.Name)
	}
	if len(s.Spec.AuthUsers) == 0 {
		return s
	}
	users := make([]AuthUser, len(s.Spec.AuthUsers))
	for i, u := range s.Spec.AuthUsers {
		users[i] = AuthUser{Name: u.Name}
	}
	s.Spec.AuthUsers = users
	return s
}

func (s Site) htpasswd() []byte {
	var b strings.Builder
	for _, u := range s.Spec.AuthUsers {
		b.WriteString(u.Name + ":" + u.Password + "\n")
	}
	return []byte(b.String())
}

func PasswordMatches(hash, password string) bool {
	if rest, ok := strings.CutPrefix(hash, "$6$"); ok && !strings.HasPrefix(rest, "rounds=") {
		salt, _, ok := strings.Cut(rest, "$")
		return ok && subtle.ConstantTimeCompare([]byte(sha512CryptSalt([]byte(password), []byte(salt))), []byte(hash)) == 1
	}
	return hashRe.MatchString(hash) && bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

func BanScope(ri *RealIP) string {
	if ri == nil {
		return ""
	}
	source, header := "cloudflare", strings.ToLower(cmp.Or(ri.Header, "X-Forwarded-For"))
	if ri.Source == "cloudflare" {
		if ri.Header != "" && !strings.EqualFold(ri.Header, "CF-Connecting-IP") {
			return ""
		}
		header = "cf-connecting-ip"
	} else {
		ranges := make([]string, 0, len(ri.Ranges))
		for _, r := range ri.Ranges {
			p, err := netip.ParsePrefix(r)
			if err != nil {
				a, ok := plainAddr(r)
				if !ok {
					return ""
				}
				p = netip.PrefixFrom(a, a.BitLen())
			}
			ranges = append(ranges, p.Masked().String())
		}
		slices.Sort(ranges)
		source = strings.Join(slices.Compact(ranges), ",")
	}
	sum := sha256.Sum256([]byte(source + "|" + header))
	return hex.EncodeToString(sum[:16])
}
