package sites

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/nginxconf"
)

type node = nginxconf.Node

func cloneSite(s Site) Site {
	out := s
	raw, err := json.Marshal(s.Spec)
	if err == nil {
		out.Spec = Spec{}
		err = json.Unmarshal(raw, &out.Spec)
	}
	if err != nil {
		return s
	}
	return out
}

func find(list []*node, name string, args ...string) *node {
	return nginxconf.Find(list, name, args...)
}

func mainServer(f *nginxconf.File) *node {
	for _, n := range nginxconf.FindAll(f.Nodes, "server") {
		if find(n.Block, "set", "$ingrest_site") != nil {
			return n
		}
	}
	return nginxconf.Locate(f, []string{"server"})
}

func serverBlock(f *nginxconf.File) []*node {
	if n := mainServer(f); n != nil {
		return n.Block
	}
	return nil
}

func arg(n *node) string {
	if n == nil || len(n.Args) != 1 {
		return ""
	}
	return n.Args[0].Value
}

func isOn(n *node, name string) bool {
	return n != nil && n.Name == name && len(n.Args) == 1 && n.Args[0].Value == "on"
}

func isOff(n *node) bool { return n != nil && len(n.Args) == 1 && n.Args[0].Value == "off" }

func secs(n *node) (int, bool) {
	if n == nil {
		return 0, true
	}
	v, err := strconv.Atoi(strings.TrimSuffix(arg(n), "s"))
	return v, err == nil
}

func readTuning(block []*node, kind string, t *ProxyTuning) bool {
	conn, ok1 := secs(find(block, kind+"_connect_timeout"))
	read, ok2 := secs(find(block, kind+"_read_timeout"))
	send, ok3 := secs(find(block, kind+"_send_timeout"))
	if !ok1 || !ok2 || !ok3 {
		return false
	}
	if send == read {
		send = 0
	}
	t.ConnectTimeout, t.ReadTimeout, t.SendTimeout = conn, read, send
	t.NoBuffering = isOff(find(block, kind+"_buffering"))
	t.NoReqBuffering = isOff(find(block, kind+"_request_buffering"))
	t.BufferSize = arg(find(block, kind+"_buffer_size"))
	t.Retry = find(block, kind+"_next_upstream") != nil
	return true
}

type passTarget struct {
	upstream string
	https    bool
	strip    bool
}

func passOf(s *Site, n *node) (passTarget, bool) {
	var t passTarget
	v := arg(n)
	if rest, ok := strings.CutPrefix(v, "https://"); ok {
		t.https, v = true, rest
	} else {
		v = strings.TrimPrefix(v, "http://")
	}
	v, t.strip = strings.CutSuffix(v, "/")
	name, ok := strings.CutPrefix(v, s.Name+"_")
	t.upstream = name
	return t, ok && !strings.Contains(name, "/")
}

func hostHeader(block []*node) string {
	if h := find(block, "proxy_set_header", "Host"); h != nil && len(h.Args) == 2 && h.Args[1].Value != "$host" {
		return h.Args[1].Value
	}
	return ""
}

func upstreamOf(s *Site, n *node) (string, bool) {
	t, ok := passOf(s, n)
	return t.upstream, ok && !t.https && !t.strip
}

type parsedHeader struct{ name, value string }

func headersIn(block []*node) []parsedHeader {
	var out []parsedHeader
	for _, n := range nginxconf.FindAll(block, "add_header") {
		if v := n.Values(); len(v) >= 2 {
			out = append(out, parsedHeader{v[0], v[1]})
		}
	}
	return out
}

func generatedHeader(s *Site, h parsedHeader) bool {
	if strings.EqualFold(h.name, "Cache-Control") && h.value == immutableVar(s.Name) {
		return true
	}
	return slices.ContainsFunc(pageHeaderOrder, func(p Header) bool { return strings.EqualFold(p.Name, h.name) && p.Value == h.value })
}

func (r Renderer) readHeaders(f *nginxconf.File, s *Site) bool {
	if s.Spec.Maintenance {
		return false
	}
	bare := *s
	bare.Spec.Headers, bare.Spec.Security = nil, nil
	derived := r.serverHeaders(bare)
	var hs []Header
	var sec []string
	for _, k := range securityOrder {
		if k == "csp" && slices.Contains(s.Spec.Security, k) {
			sec = append(sec, k)
		}
	}
	for _, h := range s.Spec.Headers {
		if slices.ContainsFunc(pageHeaderOrder, func(p Header) bool { return strings.EqualFold(p.Name, h.Name) }) {
			hs = append(hs, h)
		}
	}
	for _, h := range headersIn(serverBlock(f)) {
		if generatedHeader(s, h) || slices.ContainsFunc(derived, func(d Header) bool { return strings.EqualFold(d.Name, h.name) && d.Value == h.value }) {
			continue
		}
		preset := ""
		for k, p := range securityPresets {
			if strings.EqualFold(p.Name, h.name) && (securityValue(k) == h.value || (p.Value == h.value && slices.Contains(s.Spec.Security, k))) {
				preset = k
			}
		}
		if preset != "" {
			sec = append(sec, preset)
			continue
		}
		hs = append(hs, Header{Name: h.name, Value: h.value})
	}
	s.Spec.Headers = hs
	s.Spec.Security = slices.DeleteFunc(slices.Clone(securityOrder), func(k string) bool { return !slices.Contains(sec, k) })
	if len(s.Spec.Security) == 0 {
		s.Spec.Security = nil
	}
	return true
}

func readCompression(f *nginxconf.File, s *Site, modules []string, defaults edge.EdgeCompression) bool {
	block := serverBlock(f)
	var algos []string
	for _, a := range []string{"gzip", "brotli", "zstd"} {
		if isOn(find(block, a), a) {
			algos = append(algos, a)
		}
	}
	s.Spec.Compression = len(algos) > 0
	all := []string{"gzip"}
	for _, a := range []string{"brotli", "zstd"} {
		if slices.Contains(modules, a) {
			all = append(all, a)
		}
	}
	if slices.Equal(algos, all) || len(algos) == 0 {
		s.Spec.Algorithms = nil
	} else {
		s.Spec.Algorithms = algos
	}
	if len(algos) == 0 {
		return true
	}
	own, ok := readCompressValues(block, algos, defaults, s.Spec.Compress)
	s.Spec.Compress = own
	return ok
}

func readCompressValues(block []*node, algos []string, defaults edge.EdgeCompression, cur *edge.EdgeCompression) (*edge.EdgeCompression, bool) {
	var own edge.EdgeCompression
	if cur != nil {
		own = *cur
		own.Types = slices.Clone(cur.Types)
	}
	eff := own.Over(defaults)
	pick := func(field *int, file, effective, base int) {
		if file == effective {
			return
		}
		*field = file
		if file == base {
			*field = 0
		}
	}
	level := map[string]struct {
		own       *int
		eff, base int
	}{
		"gzip":   {&own.GzipLevel, eff.GzipLevel, defaults.GzipLevel},
		"brotli": {&own.BrotliLevel, eff.BrotliLevel, defaults.BrotliLevel},
		"zstd":   {&own.ZstdLevel, eff.ZstdLevel, defaults.ZstdLevel},
	}
	length, types := false, false
	for _, a := range algos {
		if n, err := strconv.Atoi(arg(find(block, a+"_comp_level"))); err == nil {
			l := level[a]
			pick(l.own, n, l.eff, l.base)
		}
		if n, err := strconv.Atoi(arg(find(block, a+"_min_length"))); err == nil && !length {
			pick(&own.MinLength, n, eff.MinLength, defaults.MinLength)
			length = true
		}
		if n := find(block, a+"_types"); n != nil && !types {
			types = true
			var list []string
			for _, v := range n.Args {
				list = append(list, v.Value)
			}
			if !edge.SameTypes(list, eff.Types) {
				own.Types = list
				if edge.SameTypes(list, defaults.Types) {
					own.Types = nil
				}
			}
		}
	}
	if own.Validate() != nil {
		return nil, false
	}
	if own.Zero() {
		return nil, true
	}
	return &own, true
}

func readAccess(block []*node, cur, parent *Access) *Access {
	a := &Access{}
	if cur != nil {
		a.Auth = cur.Auth
	}
	if n := find(block, "satisfy"); n != nil && arg(n) == "any" {
		a.Satisfy = "any"
	}
	for _, n := range block {
		if n.Name != "allow" && n.Name != "deny" {
			continue
		}
		rule := AccessRule{Action: n.Name, Source: arg(n)}
		if cur != nil {
			if i := slices.IndexFunc(cur.Rules, func(x AccessRule) bool { return x.Action == rule.Action && x.Source == rule.Source }); i >= 0 {
				rule.Note = cur.Rules[i].Note
			}
		}
		a.Rules = append(a.Rules, rule)
	}
	if len(a.Rules) == 1 && a.Rules[0] == (AccessRule{Action: "allow", Source: "all"}) && parent != nil && len(parent.Rules) > 0 {
		a.Rules = nil
	}
	if n := find(block, "auth_basic"); n != nil {
		a.Auth = !isOff(n)
	} else {
		a.Auth = false
	}
	if cur == nil && len(a.Rules) == 0 && !a.Auth && a.Satisfy == "" {
		return nil
	}
	return a
}

func readRealIP(f *nginxconf.File, s *Site) bool {
	block := serverBlock(f)
	var ranges []string
	for _, n := range nginxconf.FindAll(block, "set_real_ip_from") {
		ranges = append(ranges, arg(n))
	}
	header := arg(find(block, "real_ip_header"))
	if len(ranges) == 0 && header == "" {
		s.Spec.RealIP = nil
		return true
	}
	if slices.Equal(ranges, CloudflareRanges) {
		s.Spec.RealIP = &RealIP{Source: "cloudflare"}
		if !strings.EqualFold(header, "CF-Connecting-IP") {
			s.Spec.RealIP.Header = header
		}
		return true
	}
	s.Spec.RealIP = &RealIP{Source: "custom", Ranges: ranges}
	if !strings.EqualFold(header, "X-Forwarded-For") {
		s.Spec.RealIP.Header = header
	}
	return true
}

func (r Renderer) readRequest(f *nginxconf.File, s *Site) bool {
	byVar := map[string]string{"$request_id": "request_id", ridVar(s.Name): "request_id", "$ingrest_country": "country", "$ingrest_asn": "asn", "$ingrest_asn_org": "asn_org"}
	found := map[string]string{}
	handlers := false
	var walk func([]*node)
	walk = func(list []*node) {
		for _, n := range list {
			if n.HasBlock {
				walk(n.Block)
				continue
			}
			if n.Name == "proxy_pass" || n.Name == "fastcgi_pass" {
				handlers = true
			}
			v := n.Values()
			var name string
			switch {
			case n.Name == "proxy_set_header" && len(v) == 2:
				name = v[0]
			case n.Name == "fastcgi_param" && len(v) == 3 && v[2] == "if_not_empty" && strings.HasPrefix(v[0], "HTTP_"):
				name = strings.ReplaceAll(strings.TrimPrefix(v[0], "HTTP_"), "_", "-")
			default:
				continue
			}
			if kind, ok := byVar[v[1]]; ok {
				if _, seen := found[kind]; !seen {
					found[kind] = name
				}
			}
		}
	}
	walk(serverBlock(f))
	if !handlers {
		return false
	}
	var out []RequestHeader
	for _, kind := range requestOrder {
		prev, had := s.request(kind)
		name, ok := found[kind]
		switch {
		case ok:
			h := RequestHeader{Kind: kind}
			if had && strings.EqualFold(prev.header(), name) {
				h.Name = prev.Name
			} else if !strings.EqualFold(name, requestDefaults[kind]) {
				h.Name = name
			}
			out = append(out, h)
		case had && r.requestValue(*s, kind) == "":
			out = append(out, prev)
		}
	}
	s.Spec.Request = out
	return true
}

func (r Renderer) readLogs(f *nginxconf.File, s *Site) bool {
	block := serverBlock(f)
	l := SiteLogs{}
	own := filepath.Join(r.Paths.Logs, "sites", s.Name+".access.log")
	for _, n := range nginxconf.FindAll(block, "access_log") {
		v := n.Values()
		if len(v) >= 2 && slices.Contains(v[2:], "if="+staticLogVar) {
			l.SkipStatic = true
		}
		switch {
		case len(v) == 1 && v[0] == "off":
			l.Off = true
		case len(v) >= 2 && v[0] == own:
			l.File = map[string]string{"ingrest": "json", "combined": "combined"}[v[1]]
			switch {
			case r.LogBuf == "":
				l.Unbuffered = s.Spec.Logs != nil && s.Spec.Logs.Unbuffered
			case !slices.ContainsFunc(v, func(a string) bool { return strings.HasPrefix(a, "buffer=") }):
				l.Unbuffered = true
			}
		}
	}
	if n := find(block, "error_log"); n != nil {
		if v := n.Values(); len(v) == 2 {
			l.ErrorLevel = v[1]
		}
	}
	if l == (SiteLogs{}) {
		s.Spec.Logs = nil
		return true
	}
	s.Spec.Logs = &l
	return true
}

func readTLS(f *nginxconf.File, s *Site) bool {
	t := s.Spec.TLS
	if t == nil {
		return false
	}
	block := serverBlock(f)
	t.HTTP3 = isOn(find(block, "http3"), "http3")
	t.HSTS = slices.ContainsFunc(headersIn(block), func(h parsedHeader) bool { return strings.EqualFold(h.name, "Strict-Transport-Security") })
	switch {
	case arg(find(block, "ssl_protocols")) == "TLSv1.3":
		t.Profile = "modern"
	case t.Profile == "modern":
		t.Profile = ""
	}
	return true
}

func readKeepHTTP(f *nginxconf.File, s *Site) bool {
	t := s.Spec.TLS
	if t == nil {
		return false
	}
	main := mainServer(f)
	t.KeepHTTP = !slices.ContainsFunc(nginxconf.FindAll(f.Nodes, "server"), func(n *node) bool {
		return n != main && strings.HasPrefix(f.Path(n)[0], "server redirect")
	})
	return true
}

func readListen(f *nginxconf.File, s *Site) bool {
	if s.Spec.Private != "" {
		return false
	}
	var addrs []string
	for _, n := range nginxconf.FindAll(serverBlock(f), "listen") {
		v := n.Values()
		if len(v) == 0 || strings.HasPrefix(v[0], "unix:") {
			return false
		}
		if len(v) > 1 && v[1] == "quic" {
			continue
		}
		ap, err := netip.ParseAddrPort(v[0])
		if err != nil {
			continue
		}
		if a := ap.Addr().String(); !ap.Addr().IsUnspecified() && !slices.Contains(addrs, a) {
			addrs = append(addrs, a)
		}
	}
	s.Spec.Listen = addrs
	return true
}

func rootLocation(f *nginxconf.File) []*node {
	if n := find(serverBlock(f), "location", "/"); n != nil && len(n.Args) == 1 {
		return n.Block
	}
	return nil
}

func hasRootLocation(s *Site) bool {
	return rawRoot(s.Spec) || slices.ContainsFunc(s.Spec.Locations, func(l Location) bool {
		return cmp.Or(l.Match, "prefix") == "prefix" && l.Path == "/"
	})
}

func readProxy(f *nginxconf.File, s *Site) bool {
	block := rootLocation(f)
	if s.Spec.Proxy == nil || block == nil || hasRootLocation(s) || s.Spec.Maintenance {
		return false
	}
	if find(block, "proxy_pass") == nil {
		s.Spec.Proxy.Upstream, s.Spec.Proxy.HTTPS, s.Spec.Proxy.Host = "", false, ""
		return find(block, "return") != nil
	}
	t, ok := passOf(s, find(block, "proxy_pass"))
	if !ok || t.strip {
		return false
	}
	s.Spec.Proxy.Upstream, s.Spec.Proxy.HTTPS, s.Spec.Proxy.Host = t.upstream, t.https, hostHeader(block)
	return readTuning(block, "proxy", &s.Spec.Proxy.ProxyTuning)
}

func fallbackOf(block []*node) (fallback, bool) {
	n := find(block, "try_files")
	if n == nil {
		return fallbackNone, false
	}
	v := n.Values()
	if len(v) == 0 {
		return fallbackNone, false
	}
	switch v[len(v)-1] {
	case "/index.html":
		return fallbackSPA, true
	case phpFrontTry:
		return fallbackPHP, true
	}
	return fallbackNone, true
}

func readStatic(f *nginxconf.File, s *Site) bool {
	block := rootLocation(f)
	if s.Spec.Static == nil || block == nil || hasRootLocation(s) || s.Spec.Maintenance {
		return false
	}
	fb, ok := fallbackOf(block)
	if !ok {
		return false
	}
	s.Spec.Static.SPA = fb == fallbackSPA
	s.Spec.Static.FrontController = fb == fallbackPHP
	s.Spec.Static.Listing = isOn(find(block, "autoindex"), "autoindex")
	return true
}

func readRedirect(f *nginxconf.File, s *Site) bool {
	block := rootLocation(f)
	if s.Spec.Redirect == nil || block == nil || hasRootLocation(s) {
		return false
	}
	n := find(block, "return")
	if n == nil || len(n.Args) != 2 {
		return false
	}
	st, err := strconv.Atoi(n.Args[0].Value)
	if err != nil {
		return false
	}
	url, keep := strings.CutSuffix(n.Args[1].Value, "$request_uri")
	s.Spec.Redirect.URL, s.Spec.Redirect.Status, s.Spec.Redirect.PreservePath = url, st, keep
	return true
}

func readCache(f *nginxconf.File, s *Site) bool {
	c := s.Spec.Cache
	block := rootLocation(f)
	if c == nil || block == nil || hasRootLocation(s) || s.Spec.Proxy == nil || s.Spec.Proxy.Upstream == "" {
		return false
	}
	if find(block, "proxy_cache") == nil {
		s.Spec.Cache = nil
		return true
	}
	if v := find(block, "proxy_cache_valid"); v != nil && !c.Micro {
		vals := v.Values()
		if len(vals) == 0 {
			return false
		}
		ttl, err := strconv.Atoi(strings.TrimSuffix(vals[len(vals)-1], "s"))
		if err != nil {
			return false
		}
		if ttl != cmp.Or(c.TTL, 600) {
			c.TTL = ttl
		}
	}
	if n := find(block, "proxy_cache_use_stale"); n != nil {
		c.Stale = slices.Contains(n.Values(), "error")
	} else {
		c.Stale = false
	}
	prev := c.BypassHeaders
	c.BypassCookies, c.BypassHeaders = nil, nil
	if n := find(block, "proxy_cache_bypass"); n != nil {
		for _, v := range n.Values() {
			if name, ok := strings.CutPrefix(v, "$cookie_"); ok {
				c.BypassCookies = append(c.BypassCookies, name)
			} else if name, ok := strings.CutPrefix(v, "$http_"); ok && name != "authorization" {
				name = strings.ReplaceAll(name, "_", "-")
				if i := slices.IndexFunc(prev, func(h string) bool { return strings.EqualFold(h, name) }); i >= 0 {
					name = prev[i]
				}
				c.BypassHeaders = append(c.BypassHeaders, name)
			}
		}
	}
	if p := find(f.Nodes, "proxy_cache_path"); p != nil && c.Zone == "" {
		for _, v := range p.Values() {
			if size, ok := strings.CutPrefix(v, "max_size="); ok {
				c.Size = size
			}
		}
	}
	return true
}

func readUpstream(f *nginxconf.File, s *Site, i int, stream bool) bool {
	if i >= len(s.Spec.Upstreams) {
		return false
	}
	u := &s.Spec.Upstreams[i]
	if luaUpstream(*u, stream) {
		return false
	}
	n := find(f.Nodes, "upstream", UpstreamName(s.Name, u.Name))
	if n == nil {
		return false
	}
	var servers []Server
	for _, line := range nginxconf.FindAll(n.Block, "server") {
		v := line.Values()
		if len(v) == 0 {
			return false
		}
		srv := Server{Address: v[0]}
		for _, p := range v[1:] {
			switch {
			case strings.HasPrefix(p, "weight="):
				w, err := strconv.Atoi(strings.TrimPrefix(p, "weight="))
				if err != nil {
					return false
				}
				srv.Weight = w
			case p == "backup":
				srv.Backup = true
			case p == "resolve":
			default:
				return false
			}
		}
		servers = append(servers, srv)
	}
	u.Servers = servers
	u.Balance = ""
	for _, b := range []string{"least_conn", "ip_hash"} {
		if find(n.Block, b) != nil {
			u.Balance = b
		}
	}
	if !stream {
		k := find(n.Block, "keepalive")
		if k == nil {
			u.NoKeepalive, u.Keepalive = true, 0
			return true
		}
		v, err := strconv.Atoi(arg(k))
		if err != nil {
			return false
		}
		if v != u.keepalive() || u.NoKeepalive {
			u.NoKeepalive, u.Keepalive = false, v
		}
	}
	return true
}

func parseLocation(n *node) (match, path string, ok bool) {
	v := n.Values()
	switch {
	case len(v) == 1:
		return "prefix", v[0], true
	case len(v) == 2 && v[0] == "^~" && shellInner(n) != nil:
		return "prefix", v[1], true
	case len(v) == 2 && v[0] == "=":
		return "exact", v[1], true
	case len(v) == 2 && v[0] == "~":
		return "regex", v[1], true
	}
	return "", "", false
}

func fileLocations(f *nginxconf.File) []*node {
	return slices.DeleteFunc(nginxconf.FindAll(serverBlock(f), "location"), func(n *node) bool {
		return slices.ContainsFunc(n.Values(), func(v string) bool { return strings.HasPrefix(v, "/.ingrest/") })
	})
}

func locationNode(f *nginxconf.File, l Location) *node {
	for _, n := range fileLocations(f) {
		if m, p, ok := parseLocation(n); ok && m == cmp.Or(l.Match, "prefix") && p == l.Path {
			return n
		}
	}
	return nil
}

func readLocationList(f *nginxconf.File, s *Site) bool {
	if s.Spec.Maintenance {
		return false
	}
	s.Spec.Locations = slices.DeleteFunc(s.Spec.Locations, func(l Location) bool { return locationNode(f, l) == nil })
	var slots []int
	var regex []Location
	for i, l := range s.Spec.Locations {
		if l.Match == "regex" {
			slots, regex = append(slots, i), append(regex, l)
		}
	}
	slices.SortStableFunc(regex, func(a, b Location) int { return locationNode(f, a).Start - locationNode(f, b).Start })
	for i, l := range regex {
		s.Spec.Locations[slots[i]] = l
	}
	return true
}

func (r Renderer) readLocation(f *nginxconf.File, s *Site, i int) bool {
	if i >= len(s.Spec.Locations) {
		return false
	}
	l := &s.Spec.Locations[i]
	n := locationNode(f, *l)
	if n == nil {
		return false
	}
	outer, block := n.Block, n.Block
	if inner := shellInner(n); inner != nil {
		block = inner.Block
	}
	l.MaxBodySize = arg(find(block, "client_max_body_size"))
	switch l.Action {
	case "inherit":
		if a := readAccess(outer, l.Access, s.Spec.Access); a != nil && (l.Access != nil || len(a.Rules) > 0 || a.Auth) {
			l.Access = a
		}
	case "proxy":
		t, ok := passOf(s, find(block, "proxy_pass"))
		if !ok {
			return false
		}
		l.Upstream, l.HTTPS, l.StripPrefix, l.Host = t.upstream, t.https, t.strip, hostHeader(block)
		return readTuning(block, "proxy", &l.ProxyTuning)
	case "fastcgi":
		up, ok := upstreamOf(s, find(block, "fastcgi_pass"))
		if !ok {
			return false
		}
		l.Upstream = up
		return readTuning(block, "fastcgi", &l.ProxyTuning)
	}
	return true
}

func routeLocation(s *Site, n *node) bool {
	vals := n.Values()
	if slices.Equal(vals, []string{"/"}) || slices.ContainsFunc(vals, reservedRe.MatchString) || frontLocation(s, n) {
		return true
	}
	m, p, ok := parseLocation(n)
	return ok && slices.ContainsFunc(s.Spec.Locations, func(l Location) bool { return cmp.Or(l.Match, "prefix") == m && l.Path == p })
}

func lineEnd(src []byte, pos int) int {
	if nl := strings.IndexByte(string(src[pos:]), '\n'); nl >= 0 {
		return pos + nl
	}
	return len(src)
}

func rawSpan(f *nginxconf.File, server *node, first, last int, quoted map[int]bool) string {
	start := server.Open + 1
	if first > 0 {
		start = lineEnd(f.Src, server.Block[first-1].End)
	}
	start = lineEnd(f.Src, start-1) + 1
	end := lineEnd(f.Src, server.Block[last].End)
	if last == len(server.Block)-1 && server.Close > end {
		end = server.Close
	}
	indent := f.Indent(server.Block[first])
	var out []string
	pos := min(start, end)
	for l := range strings.SplitSeq(string(f.Src[pos:end]), "\n") {
		at := pos
		pos += len(l) + 1
		switch {
		case quoted[at]:
		case strings.HasPrefix(strings.TrimSpace(l), nginxconf.Marker):
			continue
		default:
			l = strings.TrimPrefix(l, indent)
		}
		if !quoted[pos] {
			l = strings.TrimRight(l, " \t\r")
		}
		out = append(out, l)
	}
	return strings.Trim(strings.Join(out, "\n"), "\n")
}

func (r Renderer) readRaw(f *nginxconf.File, s *Site) bool {
	server := mainServer(f)
	if server == nil || s.Spec.Maintenance {
		return false
	}
	raw, gen := map[string]bool{}, map[string]bool{}
	known := false
	if bf, err := nginxconf.ParseString(r.http(*s)); err == nil {
		if bs := mainServer(bf); bs != nil {
			known = true
			for _, n := range bs.Block {
				p := bf.Path(n)
				gen[p[len(p)-1]] = true
				if bf.Tag(n) == "spec.raw" {
					raw[p[len(p)-1]] = true
				}
			}
		}
	}
	in := make([]bool, len(server.Block))
	loose := make([]bool, len(server.Block))
	for i, n := range server.Block {
		p := f.Path(n)
		key := p[len(p)-1]
		in[i] = raw[key] || n.Name == "location" && !routeLocation(s, n) &&
			!slices.ContainsFunc(n.Values(), func(v string) bool { return strings.HasPrefix(v, "/.ingrest/") })
		loose[i] = known && !gen[key] && n.Name != "location"
	}
	for i := 1; i < len(in); i++ {
		in[i] = in[i] || in[i-1] && loose[i]
	}
	for i := len(in) - 2; i >= 0; i-- {
		in[i] = in[i] || in[i+1] && loose[i]
	}
	quoted := f.QuotedLines()
	var parts, legacy []string
	add := func(first, last int) {
		parts = append(parts, rawSpan(f, server, first, last, quoted))
		legacy = append(legacy, rawSpan(f, server, first, last, nil))
	}
	first := -1
	for i := range server.Block {
		switch {
		case in[i]:
			if first < 0 {
				first = i
			}
		case first >= 0:
			add(first, i-1)
			first = -1
		}
	}
	if first >= 0 {
		add(first, len(server.Block)-1)
	}
	if len(parts) == 0 && len(rawNodes(s.Spec.Raw)) == 0 {
		return false
	}
	if !r.oldRawLayout(s) || strings.Join(legacy, "\n") != trimLines(s.Spec.Raw) {
		s.Spec.Raw = strings.Join(parts, "\n")
	}
	return true
}

func (r Renderer) oldRawLayout(s *Site) bool {
	if r.Sync == nil || s.Spec.Raw == "" {
		return false
	}
	f, ok := r.Sync.files[s.ID]
	if !ok {
		return false
	}
	text := strings.TrimRight(s.Spec.Raw, "\n")
	var old []string
	for l := range strings.SplitSeq(text, "\n") {
		old = append(old, "    "+strings.TrimRight(l, " \t\r"))
	}
	legacy := strings.Join(old, "\n")
	return legacy != nginxconf.IndentLines(text, "    ") && strings.Contains(f.Base, nginxconf.Marker+"spec.raw\n"+legacy+"\n")
}

func trimLines(text string) string {
	var out []string
	for l := range strings.SplitSeq(text, "\n") {
		out = append(out, strings.TrimRight(l, " \t\r"))
	}
	return strings.Trim(strings.Join(out, "\n"), "\n")
}

func readStream(f *nginxconf.File, s *Site) bool {
	st := s.Spec.Stream
	if st == nil || st.Passthrough {
		return false
	}
	block := serverBlock(f)
	n := find(block, "listen")
	if n == nil {
		return false
	}
	v := n.Values()
	if len(v) == 0 {
		return false
	}
	port, err := strconv.Atoi(v[0])
	if err != nil {
		return false
	}
	st.Port = port
	if slices.Contains(v[1:], "udp") {
		st.Protocol = "udp"
	} else if st.Protocol == "udp" {
		st.Protocol = "tcp"
	}
	st.ProxyProtocol = isOn(find(block, "proxy_protocol"), "proxy_protocol")
	return true
}

func (r Renderer) readers(s Site) []nginxconf.Reader[Site] {
	type reader = nginxconf.Reader[Site]
	type file = nginxconf.File
	var out []reader
	upstream := func(i int, stream bool) reader {
		return reader{Tag: fmt.Sprintf("spec.upstreams[%d]", i), Read: func(f *file, v *Site) bool { return readUpstream(f, v, i, stream) }}
	}
	if s.Type == TypeStream {
		for i := range s.Spec.Upstreams {
			out = append(out, upstream(i, true))
		}
		return append(out, reader{Tag: "spec.stream", Read: readStream})
	}
	if s.Spec.Custom != "" {
		return nil
	}
	for i := range s.Spec.Upstreams {
		out = append(out, upstream(i, false))
	}
	_, _, secure := r.tls(s)
	pages := !s.Spec.Maintenance
	page := []reader{
		{Tag: "spec.domains", Read: func(f *file, v *Site) bool {
			n := find(serverBlock(f), "server_name")
			if n == nil {
				return false
			}
			v.Spec.Domains = n.Values()
			return true
		}},
		{Tag: "spec.max_body_size", Read: func(f *file, v *Site) bool {
			v.Spec.MaxBodySize = arg(find(serverBlock(f), "client_max_body_size"))
			return true
		}},
		{Tag: "spec.own_error_pages", Read: func(f *file, v *Site) bool {
			v.Spec.OwnErrors = !slices.ContainsFunc(nginxconf.FindAll(serverBlock(f), "include"), func(n *node) bool { return strings.HasSuffix(arg(n), "/stubs/server.conf") })
			return true
		}},
		{Tag: "spec.access", Read: func(f *file, v *Site) bool {
			v.Spec.Access = readAccess(serverBlock(f), v.Spec.Access, nil)
			return true
		}},
		{Tag: "spec.real_ip", Read: readRealIP},
		{Tag: "spec.request_headers", Read: r.readRequest},
		{Tag: "spec.logs", Read: r.readLogs},
		{Tag: "spec.listen", Read: readListen},
	}
	if secure {
		page = append(page, reader{Tag: "spec.tls.keep_http", Read: readKeepHTTP})
	}
	if pages {
		page = append(page,
			reader{Tag: "spec.compression", Read: func(f *file, v *Site) bool { return readCompression(f, v, r.Modules, r.compressDefaults()) }},
			reader{Tag: "spec.headers", Read: r.readHeaders},
			reader{Tag: "spec.cache", Read: readCache},
			reader{Tag: "spec.proxy", Read: readProxy},
			reader{Tag: "spec.static", Read: readStatic},
			reader{Tag: "spec.redirect", Read: readRedirect},
			reader{Tag: "spec.locations.list", Read: readLocationList},
			reader{Tag: "spec.raw", Read: r.readRaw},
		)
		if secure {
			page = append(page, reader{Tag: "spec.tls", Read: readTLS})
		}
		if s.Type == TypeStatic {
			page = append(page, reader{Tag: "spec.root", Read: func(f *file, v *Site) bool {
				rel, ok := strings.CutPrefix(arg(find(serverBlock(f), "root")), filepath.Join(r.Paths.Sites, v.Name)+"/")
				if !ok {
					return false
				}
				v.Spec.Root = rel
				return true
			}})
		}
		for i := range maxLocations {
			page = append(page, reader{Tag: fmt.Sprintf("spec.locations[%d]", i), Read: func(f *file, v *Site) bool { return r.readLocation(f, v, i) }})
		}
	}
	for _, p := range page {
		read := p.Read
		p.Read = func(f *file, v *Site) bool { return mainServer(f) != nil && read(f, v) }
		out = append(out, p)
	}
	return out
}

const maxLocations = 50

func (s *Service) adoptSite(ctx context.Context, r Renderer, list []Site, site Site, conf string) Site {
	all := slices.Clone(list)
	i := slices.IndexFunc(all, func(x Site) bool { return x.ID == site.ID })
	if i < 0 {
		return site
	}
	v := s.validator(ctx)
	v.known = site.Spec.Upstreams
	r.SNI = slices.ContainsFunc(all, passthrough)
	render := func(c Site) (string, error) {
		if err := v.site(&c); err != nil {
			return "", err
		}
		all[i] = c
		if err := conflicts(all); err != nil {
			return "", err
		}
		if c.Type == TypeStream {
			text, _ := r.stream(c)
			return text, nil
		}
		return r.http(c), nil
	}
	out, _ := nginxconf.Adopt(conf, cloneSite(site), withinLimits(r.readers(site)), cloneSite, render)
	if reflect.DeepEqual(out.Spec, cloneSite(site).Spec) {
		return site
	}
	return out
}
