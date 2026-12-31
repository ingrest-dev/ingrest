package sites

import (
	"cmp"
	"fmt"
	"net"
	"net/netip"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/nginxconf"
)

const commonFile = "http.d/00-ingrest.conf"

type Guard interface {
	HTTP(sites []Site) string
	Server(site Site) []string
	Files(site Site) []string
	Extra(sites []Site) map[string][]byte
	Fingerprints() bool
}

const GuardFile = "http.d/_shield.conf"

type Renderer struct {
	Paths    edge.Paths
	IPv6     bool
	Modules  []string
	Certs    func(id string) (chain, key string, ok bool)
	SNI      bool
	Guard    Guard
	Mesh     func(name string) []netip.Addr
	Zones    map[string]edge.EdgeCacheZone
	Compress edge.EdgeCompression
	QUIC     bool
	LogBuf   string
	Sync     *fileSync
	Geo      GeoFiles
	Hidden   edge.EdgeHidden
	Symlinks string
}

type GeoFiles struct {
	Country string
	ASN     string
}

func (r Renderer) http3(s Site) bool {
	_, _, ok := r.tls(s)
	return ok && r.QUIC && s.Spec.TLS.HTTP3
}

const MeshFile = "http.d/_mesh.conf"

func (r Renderer) boundAddrs(s Site) []netip.Addr {
	var list []netip.Addr
	switch {
	case s.Spec.Private != "" && r.Mesh != nil:
		list = r.Mesh(s.Spec.Private)
	case len(s.Spec.Listen) > 0:
		for _, a := range s.Spec.Listen {
			if addr, err := netip.ParseAddr(a); err == nil {
				list = append(list, addr)
			}
		}
	}
	var out []netip.Addr
	for _, a := range list {
		if a.Is4() || r.IPv6 {
			out = append(out, a)
		}
	}
	return out
}

func bound(s Site) bool { return s.Spec.Private != "" || len(s.Spec.Listen) > 0 }

func listenAddr(a netip.Addr, port string) string {
	if a.Is6() {
		return "[" + a.String() + "]:" + port
	}
	return a.String() + ":" + port
}

func (r Renderer) tls(s Site) (chain, key string, ok bool) {
	t := s.Spec.TLS
	if t == nil || r.Certs == nil || s.Type == TypeStream {
		return "", "", false
	}
	return r.Certs(t.Certificate)
}

type writer struct {
	b     strings.Builder
	depth int
}

func (w *writer) line(format string, args ...any) {
	w.b.WriteString(strings.Repeat("    ", w.depth))
	fmt.Fprintf(&w.b, format, args...)
	w.b.WriteByte('\n')
}

func (w *writer) field(name string) { w.line("# field: %s", name) }

func (w *writer) open(format string, args ...any) {
	w.line(format+" {", args...)
	w.depth++
}

func (w *writer) close() {
	w.depth--
	w.line("}")
}

func (w *writer) raw(field, text string) {
	if text == "" {
		return
	}
	w.field(field)
	w.b.WriteString(nginxconf.IndentLines(strings.TrimRight(text, "\n"), strings.Repeat("    ", w.depth)))
	w.b.WriteByte('\n')
}

func luaQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c >= 0x7f || c == '"' || c == '\\' {
			fmt.Fprintf(&b, "\\%03d", c)
			continue
		}
		b.WriteByte(c)
	}
	b.WriteByte('"')
	return b.String()
}

func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

var plainPathRe = regexp.MustCompile(`^/[A-Za-z0-9/._~%@:+=,!-]*$`)

func locPath(p string) string {
	if plainPathRe.MatchString(p) {
		return p
	}
	return quote(p)
}

func UpstreamName(site, name string) string { return site + "_" + name }

const defaultKeepalive = 32

func (u Upstream) keepalive() int {
	switch {
	case u.NoKeepalive:
		return 0
	case u.Keepalive > 0:
		return u.Keepalive
	}
	return defaultKeepalive
}

func (u Upstream) fastcgiKeepalive() bool { return !u.NoKeepalive && u.Keepalive > 0 }

func passthrough(s Site) bool {
	return s.Enabled && s.Type == TypeStream && s.Spec.Stream != nil && s.Spec.Stream.Passthrough
}

func (r Renderer) Bundle(list []Site) edge.Bundle {
	r.SNI = slices.ContainsFunc(list, passthrough)
	b := edge.Bundle{Files: map[string][]byte{}}
	var sni, rids []string
	for _, s := range list {
		if usesHTTP3(s) {
			b.HTTP3 = append(b.HTTP3, s.Name)
		}
		if !s.Enabled {
			r.Sync.idle(r, s)
			continue
		}
		if s.Type == TypeStream {
			conf, entries := r.stream(s)
			b.Files["stream.d/"+s.Name+".conf"] = []byte(r.Sync.content(s, conf))
			sni = append(sni, entries...)
			continue
		}
		conf := r.Sync.content(s, r.http(s))
		if strings.Contains(conf, " "+ridVar(s.Name)+" {") {
			rids = append(rids, s.Name)
		}
		b.Files["http.d/"+s.Name+".conf"] = []byte(conf)
		b.Reads = append(b.Reads, siteRead(r.Paths.Sites, s, conf))
		if len(s.Spec.AuthUsers) > 0 {
			b.Files[AuthFile(s.Name)] = s.htpasswd()
		}
		if _, _, ok := r.tls(s); ok && s.Spec.TLS.HTTP3 {
			b.QUIC = append(b.QUIC, s.Name)
		}
	}
	if conf := r.meshDefaults(list); conf != "" {
		b.Files[MeshFile] = []byte(conf)
	}
	if r.Guard != nil {
		b.JA4 = r.Guard.Fingerprints()
		if conf := r.Guard.HTTP(list); conf != "" {
			b.Files[GuardFile] = []byte(conf)
		}
		for name, data := range r.Guard.Extra(list) {
			b.Files[name] = data
		}
	}
	b.Files[commonFile] = []byte(r.common(list, rids))
	b.Files[edge.KnownLua] = knownUpstreams(list)
	if conf, discovery := luaUpstreams(list); conf != nil {
		b.Files[edge.UpstreamsLua] = conf
		b.Balancer, b.Discovery = true, discovery
	}
	if len(sni) > 0 {
		slices.Sort(sni)
		b.SNI = true
		b.Files["sni.map"] = []byte(strings.Join(sni, ""))
	}
	return b
}

func siteRead(sites string, s Site, conf string) edge.SiteRead {
	out := edge.SiteRead{Site: s.Name}
	if s.Type != TypeRedirect {
		out.Whole = s.Spec.ReadAll
		for _, dir := range s.Spec.Read {
			out.Dirs = append(out.Dirs, filepath.Join(sites, s.Name, dir))
		}
	}
	if h := s.Spec.Hidden; h != nil {
		out.Hidden = edge.HiddenSite{Name: s.Name, Off: h.Off, Allow: h.Allow}
	}
	f, err := nginxconf.ParseString(conf)
	if err != nil {
		out.Guess = true
		return out
	}
	for _, p := range nginxconf.ReadPaths(f, sites) {
		switch {
		case p.Dynamic:
			out.Guess = true
			if p.Dir && p.Path != "" {
				out.Dirs = append(out.Dirs, filepath.Dir(p.Path+"x"))
			}
		case p.Directive == "include":
			out.Guess = true
		case p.Dir:
			out.Dirs = append(out.Dirs, filepath.Clean(p.Path))
		default:
			out.Files = append(out.Files, filepath.Clean(p.Path))
		}
	}
	return out
}

func hiddenSites(list []Site) []edge.HiddenSite {
	var out []edge.HiddenSite
	for _, s := range list {
		if h := s.Spec.Hidden; h != nil && s.Enabled && s.Type != TypeStream && (h.Off || len(h.Allow) > 0) {
			out = append(out, edge.HiddenSite{Name: s.Name, Off: h.Off, Allow: h.Allow})
		}
	}
	return out
}

func (r Renderer) common(list []Site, rids []string) string {
	var w writer
	w.b.WriteString(r.Hidden.Map(hiddenSites(list)))
	if line := edge.SymlinksLine(r.Symlinks); line != "" {
		w.line("%s", line)
	}
	w.open("map $http_upgrade $ingrest_connection")
	w.line(`default "";`)
	w.line("~*^websocket$ upgrade;")
	w.close()
	if r.Geo.Country != "" {
		w.open("geoip2 %s", r.Geo.Country)
		w.line("auto_reload 1h;")
		w.line("$ingrest_country country iso_code;")
		w.close()
	}
	if r.Geo.ASN != "" {
		w.open("geoip2 %s", r.Geo.ASN)
		w.line("auto_reload 1h;")
		w.line("$ingrest_asn autonomous_system_number;")
		w.line("$ingrest_asn_org autonomous_system_organization;")
		w.close()
	}
	for _, k := range securityOrder {
		if k == "csp" {
			continue
		}
		p := securityPresets[k]
		w.open(`map "$upstream_http_x_accel_redirect|$upstream_http_%s" %s`, strings.ReplaceAll(strings.ToLower(p.Name), "-", "_"), securityVar(k))
		w.line("volatile;")
		w.line(`"|" %s;`, quote(p.Value))
		w.line(`"~^[^|]" %s;`, quote(p.Value))
		w.line(`default "";`)
		w.close()
	}
	w.open("map $ingrest_site %s", edge.BanScopeVar)
	w.line(`default "";`)
	for _, s := range list {
		if scope := BanScope(s.Spec.RealIP); scope != "" && s.Type != TypeStream {
			w.line("%s %s;", quote(s.Name), scope)
		}
	}
	w.close()
	if slices.ContainsFunc(list, func(s Site) bool { return s.Spec.Logs != nil && s.Spec.Logs.SkipStatic }) {
		w.open(`map "$request_method $status $shield|$ingrest_hidden|$uri" %s`, staticLogVar)
		w.line("default 1;")
		w.line(`"~*^(?:GET|HEAD) (?:200|206|304) (?:on|[^|:]+:(?:allow|limit|challenge)(?::pow)?)?\|0?\|.*\.(?:%s)\z" 0;`, strings.Join(staticExts, "|"))
		w.close()
	}
	w.open("map $ingrest_site $ingrest_request_id")
	w.line("default $request_id;")
	for _, name := range rids {
		w.line("%s %s;", quote(name), ridVar(name))
	}
	w.close()
	return w.b.String()
}

const staticLogVar = "$ingrest_log_static"

var staticExts = []string{"css", "js", "mjs", "map", "png", "jpe?g", "gif", "webp", "avif", "svg", "ico", "woff2?", "ttf", "otf", "eot", "mp4", "webm", "mp3", "wasm"}

func ridVar(site string) string { return "$ingrest_rid_" + strings.ReplaceAll(site, "-", "_") }

func ridTrustVar(site string) string { return "$ingrest_ridt_" + strings.ReplaceAll(site, "-", "_") }

func (s Site) request(kind string) (RequestHeader, bool) {
	i := slices.IndexFunc(s.Spec.Request, func(h RequestHeader) bool { return h.Kind == kind })
	if i < 0 {
		return RequestHeader{}, false
	}
	return s.Spec.Request[i], true
}

func trustedRID(s Site) bool {
	_, ok := s.request("request_id")
	return ok && s.Spec.RealIP != nil
}

func headerVar(name string) string {
	return "$http_" + strings.ReplaceAll(strings.ToLower(name), "-", "_")
}

func (r Renderer) requestMaps(w *writer, s Site) {
	if !trustedRID(s) {
		return
	}
	h, _ := s.request("request_id")
	w.field("spec.request_headers")
	w.open("geo $realip_remote_addr %s", ridTrustVar(s.Name))
	w.line("default 0;")
	for _, c := range RealIPRanges(s.Spec.RealIP) {
		w.line("%s 1;", c)
	}
	w.close()
	w.open(`map "%s:%s" %s`, ridTrustVar(s.Name), headerVar(h.header()), ridVar(s.Name))
	w.line("default $request_id;")
	w.line(`"~^1:([0-9A-Za-z._:-]{1,128})$" $1;`)
	w.close()
}

func (r Renderer) requestValue(s Site, kind string) string {
	switch kind {
	case "request_id":
		if trustedRID(s) {
			return ridVar(s.Name)
		}
		return "$request_id"
	case "country":
		if r.Geo.Country != "" {
			return "$ingrest_country"
		}
	case "asn":
		if r.Geo.ASN != "" {
			return "$ingrest_asn"
		}
	case "asn_org":
		if r.Geo.ASN != "" {
			return "$ingrest_asn_org"
		}
	}
	return ""
}

func (r Renderer) requestHeaders(w *writer, s Site, kind string) {
	marked := false
	for _, h := range s.Spec.Request {
		v := r.requestValue(s, h.Kind)
		if v == "" {
			continue
		}
		if !marked {
			w.field("spec.request_headers")
			marked = true
		}
		if kind == "fastcgi" {
			w.line("fastcgi_param HTTP_%s %s if_not_empty;", strings.ReplaceAll(strings.ToUpper(h.header()), "-", "_"), v)
			continue
		}
		w.line("proxy_set_header %s %s;", h.header(), v)
	}
}

const statsLog = `log_by_lua_block { require("ingrest.stats").log() }`

const statsLogStatic = `log_by_lua_block { require("ingrest.stats").log(nil, true) }`

func luaUpstream(u Upstream, stream bool) bool {
	return u.Discovery || u.Health != nil || u.Balance == "ewma" || (u.Sticky && !stream)
}

func stickyCookie(name string) string { return "ingrest_" + strings.ReplaceAll(name, "-", "__") }

func (r Renderer) upstreams(w *writer, s Site, stream bool) {
	for i, u := range s.Spec.Upstreams {
		name := UpstreamName(s.Name, u.Name)
		w.field(fmt.Sprintf("spec.upstreams[%d]", i))
		w.open("upstream %s", name)
		if luaUpstream(u, stream) {
			w.line("server 0.0.0.1:1;")
			w.open("balancer_by_lua_block")
			w.line("require(\"ingrest.balancer\").run(%s)", quote(name))
			w.close()
		} else {
			w.line("zone %s 256k;", name)
			if u.Balance != "" && u.Balance != "round_robin" {
				w.line("%s;", u.Balance)
			}
			for j, srv := range u.Servers {
				w.field(fmt.Sprintf("spec.upstreams[%d].servers[%d]", i, j))
				params := srv.Address
				if srv.Weight > 0 {
					params += fmt.Sprintf(" weight=%d", srv.Weight)
				}
				if srv.Backup {
					params += " backup"
				}
				if Dynamic(srv.Address) {
					params += " resolve"
				}
				w.line("server %s;", params)
			}
		}
		if n := u.keepalive(); n > 0 && !stream {
			w.line("keepalive %d;", n)
		}
		w.close()
	}
}

func luaAddr(addr string) string {
	if host, port, err := net.SplitHostPort(addr); err == nil && strings.EqualFold(host, "localhost") {
		return net.JoinHostPort("127.0.0.1", port)
	}
	return addr
}

func knownUpstreams(list []Site) []byte {
	sub := map[bool]*strings.Builder{false: {}, true: {}}
	var sites strings.Builder
	for _, s := range list {
		if !s.Enabled {
			continue
		}
		fmt.Fprintf(&sites, "    [%s] = true,\n", luaQuote(s.Name))
		stream := s.Type == TypeStream
		for _, u := range s.Spec.Upstreams {
			w := sub[stream]
			fmt.Fprintf(w, "    [%s] = ", luaQuote(UpstreamName(s.Name, u.Name)))
			if u.Discovery || slices.ContainsFunc(u.Servers, func(srv Server) bool { return Dynamic(srv.Address) }) {
				w.WriteString("true,\n")
				continue
			}
			w.WriteString("{")
			for _, srv := range u.Servers {
				fmt.Fprintf(w, " [%s] = true,", luaQuote(luaAddr(srv.Address)))
			}
			w.WriteString(" },\n")
		}
	}
	return []byte("return {\n  http = {\n" + sub[false].String() + "  },\n  stream = {\n" + sub[true].String() + "  },\n  sites = {\n" + sites.String() + "  },\n}\n")
}

func luaUpstreams(list []Site) (conf []byte, discovery bool) {
	var b strings.Builder
	b.WriteString("return {\n")
	n := 0
	for _, s := range list {
		if !s.Enabled {
			continue
		}
		stream := s.Type == TypeStream
		for _, u := range s.Spec.Upstreams {
			if !luaUpstream(u, stream) {
				continue
			}
			n++
			name := UpstreamName(s.Name, u.Name)
			balance := u.Balance
			if balance == "" {
				balance = "round_robin"
			}
			fmt.Fprintf(&b, "  [%s] = {\n    balance = %s,\n", luaQuote(name), luaQuote(balance))
			if stream {
				b.WriteString("    stream = true,\n")
			}
			if u.Sticky && !stream {
				fmt.Fprintf(&b, "    sticky = %s,\n", luaQuote(stickyCookie(name)))
			}
			if u.Discovery {
				discovery = true
				b.WriteString("    discovery = true,\n")
			}
			if u.Health != nil {
				h := u.Health.Defaults()
				fmt.Fprintf(&b, "    health = { interval = %d, timeout = %d, fails = %d, passes = %d", h.Interval, h.Timeout, h.Fails, h.Passes)
				if !stream {
					host := h.Host
					if host == "" {
						if i := slices.IndexFunc(s.Spec.Domains, func(d string) bool { return !strings.HasPrefix(d, "*.") }); i >= 0 {
							host = s.Spec.Domains[i]
						}
					}
					fmt.Fprintf(&b, ", path = %s, host = %s", luaQuote(cmp.Or(h.Path, "/")), luaQuote(cmp.Or(host, "localhost")))
				}
				b.WriteString(" },\n")
			}
			b.WriteString("    servers = {\n")
			for _, srv := range u.Servers {
				fmt.Fprintf(&b, "      { %s, %d, %t },\n", luaQuote(luaAddr(srv.Address)), max(srv.Weight, 1), srv.Backup)
			}
			b.WriteString("    },\n  },\n")
		}
	}
	if n == 0 {
		return nil, false
	}
	b.WriteString("}\n")
	return []byte(b.String()), discovery
}

func (r Renderer) listen(w *writer, port string) {
	w.line("listen %s;", port)
	if r.IPv6 {
		w.line("listen [::]:%s;", port)
	}
}

func (r Renderer) listenSite(w *writer, s Site, port string) {
	if !bound(s) {
		r.listen(w, port)
		return
	}
	for _, a := range r.boundAddrs(s) {
		w.line("listen %s;", listenAddr(a, port))
	}
}

func (r Renderer) meshDefaults(list []Site) string {
	type key struct {
		addr netip.Addr
		tls  bool
	}
	seen := map[key]bool{}
	var keys []key
	for _, s := range list {
		if !s.Enabled || s.Type == TypeStream || !bound(s) {
			continue
		}
		_, _, secure := r.tls(s)
		for _, a := range r.boundAddrs(s) {
			for _, k := range []key{{a, false}, {a, true}} {
				if k.tls && (!secure || r.SNI) || seen[k] {
					continue
				}
				seen[k] = true
				keys = append(keys, k)
			}
		}
	}
	if len(keys) == 0 {
		return ""
	}
	var w writer
	for _, k := range keys {
		w.open("server")
		if k.tls {
			w.line("listen %s ssl default_server;", listenAddr(k.addr, "443"))
			w.line("ssl_reject_handshake on;")
		} else {
			w.line("listen %s default_server;", listenAddr(k.addr, "80"))
		}
		w.line(`set $ingrest_site "";`)
		w.line(`set $shield "";`)
		if !k.tls {
			w.line("return 444;")
		}
		w.close()
	}
	return w.b.String()
}

func (r Renderer) serverHeaders(s Site) []Header {
	hs := append(slices.Clone(s.Spec.Headers), s.Spec.securityHeaders()...)
	if _, _, ok := r.tls(s); ok {
		t := s.Spec.TLS
		if t.HSTS {
			v := "max-age=63072000"
			hs = append(hs, Header{Name: "Strict-Transport-Security", Value: v})
		}
		if r.QUIC && t.HTTP3 {
			hs = append(hs, Header{Name: "Alt-Svc", Value: `h3=":443"; ma=86400`})
		}
	}
	if c := s.Spec.Cache; c != nil && c.StatusHeader {
		hs = append(hs, Header{Name: "X-Cache-Status", Value: "$upstream_cache_status"})
	}
	if b := s.Spec.Browser; b != nil && b.Immutable {
		hs = append(hs, Header{Name: "Cache-Control", Value: immutableVar(s.Name)})
	}
	hs = slices.DeleteFunc(hs, func(h Header) bool {
		return slices.ContainsFunc(pageHeaderOrder, func(p Header) bool { return strings.EqualFold(p.Name, h.Name) })
	})
	for _, h := range pageHeaderOrder {
		if pageHeaderValue(s, h.Name) != "" {
			hs = append(hs, Header{Name: h.Name, Value: h.Value})
		}
	}
	return hs
}

func (r Renderer) redirectServer(w *writer, s Site) {
	w.field("spec.tls.keep_http")
	w.open("server")
	r.listenSite(w, s, "80")
	w.line("server_name %s;", strings.Join(s.Spec.Domains, " "))
	w.open("location ^~ /.well-known/acme-challenge/")
	w.line("root %s;", r.Paths.ACME)
	w.close()
	w.open("location /")
	host := "$host"
	if s.Spec.Canonical != "" {
		host = s.Spec.Canonical
	}
	w.line("return 301 https://%s$request_uri;", host)
	w.close()
	w.close()
}

func (r Renderer) tlsListen(w *writer, s Site, chain, key string) {
	t := s.Spec.TLS
	w.field("spec.tls")
	if r.SNI {
		w.line("listen unix:%s/https.sock ssl proxy_protocol;", r.Paths.Listen)
	} else {
		r.listenSite(w, s, "443 ssl")
	}
	if r.QUIC && t.HTTP3 {
		r.listen(w, "443 quic")
		w.line("http3 on;")
	}
	w.line("http2 on;")
	w.line("ssl_certificate %s;", chain)
	w.line("ssl_certificate_key %s;", key)
	w.line(`ssl_certificate_by_lua_block { require("ingrest.certs").set(%q) }`, t.Certificate)
	if t.Profile == "modern" {
		w.line("ssl_protocols TLSv1.3;")
	}
}

func (r Renderer) http(s Site) string {
	var w writer
	sp := s.Spec
	w.line("# site: %s", s.Name)
	addrs := r.boundAddrs(s)
	if bound(s) && len(addrs) == 0 {
		if sp.Private != "" {
			w.field("spec.private")
			w.line("# not served: the mesh interface %s has no addresses", sp.Private)
		} else {
			w.field("spec.listen")
			w.line("# not served: none of the listen addresses can be used here")
		}
		return w.b.String()
	}
	r.upstreams(&w, s, false)
	if ownZone(s) {
		w.field("spec.cache")
		size := "1g"
		if sp.Cache != nil {
			size = cmp.Or(sp.Cache.Size, size)
		}
		w.line("proxy_cache_path %s levels=1:2 keys_zone=%s:10m max_size=%s inactive=1d use_temp_path=off;", r.CacheDir(s.Name), CacheZone(s.Name), size)
	}
	r.browserMap(&w, s)
	if sp.Custom != "" {
		w.raw("spec.custom", sp.Custom)
		return w.b.String()
	}
	r.requestMaps(&w, s)
	chain, key, secure := r.tls(s)
	if secure && !sp.TLS.KeepHTTP {
		r.redirectServer(&w, s)
	}
	w.field("conf")
	w.open("server")
	w.field("spec.listen")
	if !secure || sp.TLS.KeepHTTP {
		r.listenSite(&w, s, "80")
	}
	if secure {
		r.tlsListen(&w, s, chain, key)
	}
	w.field("spec.domains")
	w.line("server_name %s;", strings.Join(sp.Domains, " "))
	w.field("conf")
	if secure && r.SNI && bound(s) {
		alts := make([]string, len(addrs))
		for i, a := range addrs {
			alts[i] = regexp.QuoteMeta(a.String())
		}
		if sp.Private != "" {
			w.field("spec.private")
		} else {
			w.field("spec.listen")
		}
		w.open(`if ($proxy_protocol_server_addr$server_addr !~ "^(%s)(unix:)?$")`, strings.Join(alts, "|"))
		w.line("return 444;")
		w.close()
	}
	w.line("set $ingrest_site %s;", s.Name)
	pageHeaderVars(&w, s)
	r.browserServer(&w, s)
	w.field("conf")
	switch {
	case sp.Logs != nil && sp.Logs.SkipStatic:
		w.line(statsLogStatic)
	case len(sp.Upstreams) > 0:
		w.line(statsLog)
	}
	var guard []string
	if r.Guard != nil {
		guard = r.Guard.Server(s)
	}
	if len(guard) == 0 {
		guard = []string{`set $shield "";`}
	}
	for _, l := range guard {
		w.line("%s", l)
		if strings.HasPrefix(l, "set $shield ") {
			for _, b := range edge.BanLines {
				w.line("%s", b)
			}
		}
	}
	r.realIP(&w, sp.RealIP)
	r.logs(&w, s)
	if sp.MaxBodySize != "" {
		w.field("spec.max_body_size")
		w.line("client_max_body_size %s;", sp.MaxBodySize)
	}
	if sp.Canonical != "" {
		w.field("spec.canonical")
		w.line(`set $ingrest_canonical "";`)
		w.open("if ($host != %s)", quote(sp.Canonical))
		w.line("set $ingrest_canonical 1;")
		w.close()
		w.open(`if ($uri ~ "^/\.well-known/acme-challenge/")`)
		w.line(`set $ingrest_canonical "";`)
		w.close()
		w.open("if ($ingrest_canonical)")
		w.line("return 301 $scheme://%s$request_uri;", sp.Canonical)
		w.close()
	}
	r.access(&w, s, "spec.access", sp.Access, nil)
	if !sp.OwnErrors {
		w.field("spec.own_error_pages")
		w.line("include %s;", filepath.Join(r.Paths.VersionDir(), edge.StubsServerFile))
	}
	w.field("conf")
	if !IsPanelSite(s.Name) {
		w.open("if (%s)", edge.HiddenVar)
		w.line("return 404;")
		w.close()
	}
	w.open("location ^~ /.well-known/acme-challenge/")
	w.line("root %s;", r.Paths.ACME)
	if sp.Access != nil {
		w.line("allow all;")
		w.line("auth_basic off;")
	}
	w.close()
	if sp.Maintenance {
		w.field("spec.maintenance")
		w.open("location /")
		w.line("default_type text/html;")
		w.line("add_header Retry-After 300 always;")
		w.line("%s", edge.StubServe(503))
		w.close()
		w.close()
		return w.b.String()
	}
	r.headers(&w, "spec.headers", r.serverHeaders(s))
	if sp.Compression {
		r.compression(&w, sp.Algorithms, sp.Compress)
	}
	utf8 := s.Type == TypeStatic && rawLeavesCharset(rawNodes(sp.Raw))
	if s.Type == TypeStatic {
		w.field("spec.root")
		w.line("root %s;", r.root(s, ""))
		if utf8 {
			w.field("conf")
			w.line("charset utf-8;")
		}
	}
	hasRoot := rawRoot(sp)
	for i, l := range sp.Locations {
		if l.Match == "prefix" && l.Path == "/" {
			hasRoot = true
		}
		field := fmt.Sprintf("spec.locations[%d]", i)
		r.location(&w, s, field, l, utf8)
		r.frontLocations(&w, s, field, l, utf8)
	}
	if !hasRoot {
		r.defaultLocation(&w, s)
	}
	w.raw("spec.raw", sp.Raw)
	w.close()
	return w.b.String()
}

func (r Renderer) root(s Site, rel string) string {
	rel = cmp.Or(rel, s.Spec.Root, "public")
	return filepath.Join(r.Paths.Sites, s.Name, rel)
}

var pageHeaderOrder = []Header{
	{Name: "Content-Security-Policy", Value: "$ingrest_csp"},
	{Name: "Content-Security-Policy-Report-Only", Value: "$ingrest_csp_ro"},
}

func pageHeaderValue(s Site, name string) string {
	var vs []string
	for _, h := range append(slices.Clone(s.Spec.Headers), s.Spec.securityHeaders()...) {
		if strings.EqualFold(h.Name, name) && !slices.Contains(vs, h.Value) {
			vs = append(vs, h.Value)
		}
	}
	return strings.Join(vs, ", ")
}

func pageHeaderVars(w *writer, s Site) {
	for _, h := range pageHeaderOrder {
		if v := pageHeaderValue(s, h.Name); v != "" {
			w.line("set %s %s;", h.Value, quote(v))
		}
	}
}

func (r Renderer) headers(w *writer, field string, hs []Header) {
	if len(hs) == 0 {
		return
	}
	w.field(field)
	for _, h := range hs {
		w.line("add_header %s %s always;", h.Name, quote(h.Value))
	}
}

func (r Renderer) compressDefaults() edge.EdgeCompression {
	return r.Compress.Over(edge.DefaultCompression())
}

func (r Renderer) compression(w *writer, algos []string, own *edge.EdgeCompression) {
	use := func(a string) bool { return len(algos) == 0 || slices.Contains(algos, a) }
	c := r.compressDefaults()
	if own != nil {
		c = own.Over(c)
	}
	types := strings.Join(c.Types, " ")
	w.field("spec.compression")
	if use("gzip") {
		w.line("gzip on;")
		w.line("gzip_static on;")
		w.line("gzip_proxied any;")
		w.line("gzip_vary on;")
		w.line("gzip_comp_level %d;", c.GzipLevel)
		w.line("gzip_min_length %d;", c.MinLength)
		w.line("gzip_types %s;", types)
	}
	if use("brotli") && slices.Contains(r.Modules, "brotli") {
		w.line("brotli on;")
		w.line("brotli_static on;")
		w.line("brotli_comp_level %d;", c.BrotliLevel)
		w.line("brotli_min_length %d;", c.MinLength)
		w.line("brotli_types %s;", types)
	}
	if use("zstd") && slices.Contains(r.Modules, "zstd") {
		w.line("zstd on;")
		w.line("zstd_static on;")
		w.line("zstd_comp_level %d;", c.ZstdLevel)
		w.line("zstd_min_length %d;", c.MinLength)
		w.line("zstd_types %s;", types)
	}
}

type proxyPass struct {
	upstream string
	https    bool
	host     string
	strip    bool
}

func (p proxyPass) serverName(s Site) string {
	if p.host != "" {
		if h, _, err := net.SplitHostPort(p.host); err == nil {
			return h
		}
		return p.host
	}
	i := slices.IndexFunc(s.Spec.Upstreams, func(u Upstream) bool { return u.Name == p.upstream })
	if i < 0 || len(s.Spec.Upstreams[i].Servers) != 1 {
		return ""
	}
	host, _, err := net.SplitHostPort(s.Spec.Upstreams[i].Servers[0].Address)
	if err != nil {
		return ""
	}
	if _, err := netip.ParseAddr(host); err == nil || strings.EqualFold(host, "localhost") {
		return ""
	}
	return host
}

func (r Renderer) proxy(w *writer, s Site, p proxyPass, t ProxyTuning, c *Cache, access *Access) {
	name := UpstreamName(s.Name, p.upstream)
	scheme, uri := "http", ""
	if p.https {
		scheme = "https"
	}
	if p.strip {
		uri = "/"
	}
	w.line("set $ingrest_upstream %s;", name)
	w.line("proxy_pass %s://%s%s;", scheme, name, uri)
	w.line("proxy_http_version 1.1;")
	if p.host != "" {
		w.line("proxy_set_header Host %s;", quote(p.host))
	} else {
		w.line("proxy_set_header Host $host;")
	}
	w.line("proxy_set_header X-Real-IP $remote_addr;")
	w.line("proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;")
	w.line("proxy_set_header X-Forwarded-Proto $scheme;")
	w.line("proxy_set_header X-Forwarded-Host $host;")
	w.line("proxy_set_header Upgrade $http_upgrade;")
	w.line("proxy_set_header Connection $ingrest_connection;")
	if p.https {
		if sn := p.serverName(s); sn != "" {
			w.line("proxy_ssl_server_name on;")
			w.line("proxy_ssl_name %s;", sn)
		}
	}
	tuning(w, "proxy", t)
	if c != nil {
		r.cache(w, s, *c, access != nil && access.Auth)
	}
	r.requestHeaders(w, s, "proxy")
}

func tuning(w *writer, kind string, t ProxyTuning) {
	if t.ConnectTimeout > 0 {
		w.line("%s_connect_timeout %ds;", kind, t.ConnectTimeout)
	}
	if t.ReadTimeout > 0 {
		w.line("%s_read_timeout %ds;", kind, t.ReadTimeout)
	}
	if send := cmp.Or(t.SendTimeout, t.ReadTimeout); send > 0 {
		w.line("%s_send_timeout %ds;", kind, send)
	}
	if t.NoBuffering {
		w.line("%s_buffering off;", kind)
	}
	if t.NoReqBuffering && kind != "grpc" {
		w.line("%s_request_buffering off;", kind)
	}
	if t.BufferSize != "" {
		w.line("%s_buffer_size %s;", kind, t.BufferSize)
		w.line("%s_buffers 8 %s;", kind, t.BufferSize)
	}
	if t.Retry {
		w.line("%s_next_upstream error timeout http_502 http_503 http_504;", kind)
	}
}

const phpSourceGuard = `if ($uri ~* "\.(?:php[0-9]?|phtml|phar|phps)$")`

const phpUploadGuard = `if ($uri ~* "(?:^/(?:pub/)?media|/(?:uploads?|images?|img|tmp|temp|logs|storage|vendor|fileadmin|typo3temp|wp-content/(?:cache|upgrade|blogs\.dir)|sites/[^/]+/files))/.*\.(?:php[0-9]?|phtml|phar|phps)(?:/|$)")`

type fallback int

const (
	fallbackNone fallback = iota
	fallbackSPA
	fallbackPHP
)

const phpFrontTry = "/index.php$is_args$args"

func spaFallback(spa bool) fallback {
	if spa {
		return fallbackSPA
	}
	return fallbackNone
}

func (st *Static) fallback() fallback {
	switch {
	case st == nil:
		return fallbackNone
	case st.FrontController:
		return fallbackPHP
	}
	return spaFallback(st.SPA)
}

func phpGuardAction(f fallback) string {
	if f == fallbackSPA {
		return "rewrite ^ /index.html last;"
	}
	return "return 404;"
}

func serveFiles(w *writer, f fallback) {
	if f == fallbackPHP {
		w.line("index index.php index.html;")
	}
	w.open("%s", phpSourceGuard)
	w.line("%s", phpGuardAction(f))
	w.close()
	w.line("%s", tryFiles(f))
}

func tryFiles(f fallback) string {
	switch f {
	case fallbackSPA:
		return "try_files $uri $uri/ /index.html;"
	case fallbackPHP:
		return "try_files $uri $uri/ " + phpFrontTry + ";"
	}
	return "try_files $uri $uri/ =404;"
}

func redirectTarget(url string, preserve bool) string {
	if preserve {
		return quote(strings.TrimRight(url, "/") + "$request_uri")
	}
	return quote(url)
}

func (r Renderer) defaultLocation(w *writer, s Site) {
	w.field("spec." + string(s.Type))
	w.open("location /")
	if s.Type == TypeProxy && s.Spec.Proxy.Upstream == "" {
		w.line("return 404;")
		w.close()
		return
	}
	r.mainHandler(w, s, s.Spec.Access, s.Spec.Cache, true)
	w.close()
}

func (r Renderer) mainHandler(w *writer, s Site, access *Access, c *Cache, mark bool) {
	sp := s.Spec
	switch s.Type {
	case TypeProxy:
		r.proxy(w, s, proxyPass{upstream: sp.Proxy.Upstream, https: sp.Proxy.HTTPS, host: sp.Proxy.Host}, sp.Proxy.ProxyTuning, c, access)
	case TypeStatic:
		if mark {
			staticMark(w, s)
		}
		if r.Guard != nil && r.filesSkipWAF(s) {
			for _, l := range r.Guard.Files(s) {
				w.line("%s", l)
			}
		}
		serveFiles(w, sp.Static.fallback())
		if sp.Static.Listing {
			w.line("autoindex on;")
		}
	case TypeRedirect:
		status := sp.Redirect.Status
		if status == 0 {
			status = 301
		}
		w.line("return %d %s;", status, redirectTarget(sp.Redirect.URL, sp.Redirect.PreservePath))
	}
}

func (r Renderer) location(w *writer, s Site, field string, l Location, utf8 bool) {
	if cmp.Or(l.Match, "prefix") == "prefix" && l.Action == "inherit" {
		r.protected(w, s, field, l, utf8)
		return
	}
	w.field(field + ".path")
	switch l.Match {
	case "exact":
		w.open("location = %s", locPath(l.Path))
	case "regex":
		w.open("location ~ %s", quote(l.Path))
	default:
		w.open("location %s", locPath(l.Path))
	}
	r.locationBody(w, s, field, l, utf8, true)
	w.close()
}

func (r Renderer) protected(w *writer, s Site, field string, l Location, utf8 bool) {
	w.field(field + ".path")
	w.open("location ^~ %s", locPath(l.Path))
	if l.Access != nil {
		r.access(w, s, field+".access", l.Access, s.Spec.Access)
	}
	for _, c := range r.regexCopies(s, utf8) {
		w.field(c.field)
		indent := strings.Repeat("    ", w.depth)
		w.b.WriteString(indent + nginxconf.Reindent(c.text, indent) + "\n")
	}
	w.field(field)
	w.open("location %s", locPath(l.Path))
	r.locationBody(w, s, field, l, utf8, false)
	w.close()
	w.close()
}

type regexCopy struct{ field, text string }

func (r Renderer) regexCopies(s Site, utf8 bool) []regexCopy {
	var aw writer
	r.access(&aw, s, "", s.Spec.Access, nil)
	fill := accessFill{}
	if af, err := nginxconf.ParseString(aw.b.String() + s.Spec.Raw); err == nil {
		fill = fillOf(af, af.Nodes)
	}
	var out []regexCopy
	for i, l := range s.Spec.Locations {
		if l.Match != "regex" {
			continue
		}
		field := fmt.Sprintf("spec.locations[%d]", i)
		var sw writer
		sw.open("location ~ %s", quote(l.Path))
		r.locationBody(&sw, s, field, l, utf8, true)
		sw.close()
		out = append(out, regexCopy{field + ".path", nestedCopy(strings.TrimSuffix(sw.b.String(), "\n"), fill)})
	}
	rw := writer{depth: 1}
	rw.raw("spec.raw", s.Spec.Raw)
	f, err := nginxconf.ParseString(rw.b.String())
	if err != nil {
		return out
	}
	for _, n := range nginxconf.FindAll(f.Nodes, "location") {
		if regexLocation(n) {
			out = append(out, regexCopy{"spec.raw", nestedCopy(f.NodeText(n), fill)})
		}
	}
	return out
}

func (r Renderer) locationBody(w *writer, s Site, field string, l Location, utf8, own bool) {
	if l.MaxBodySize != "" {
		w.field(field + ".max_body_size")
		w.line("client_max_body_size %s;", l.MaxBodySize)
	}
	if c := l.Cache; c != nil && c.StatusHeader && (s.Spec.Cache == nil || !s.Spec.Cache.StatusHeader) {
		r.headers(w, "spec.headers", r.serverHeaders(s))
		r.headers(w, field+".cache", []Header{{Name: "X-Cache-Status", Value: "$upstream_cache_status"}})
	}
	if own && l.Access != nil {
		r.access(w, s, field+".access", l.Access, s.Spec.Access)
	}
	access := cmp.Or(l.Access, s.Spec.Access)
	w.field(field)
	switch l.Action {
	case "proxy":
		r.proxy(w, s, proxyPass{upstream: l.Upstream, https: l.HTTPS, host: l.Host, strip: l.StripPrefix}, l.ProxyTuning, locationCache(s, l), access)
		if utf8 {
			w.line("charset off;")
		}
	case "fastcgi":
		r.fastcgi(w, s, l)
		if utf8 {
			w.line("charset off;")
		}
	case "inherit":
		r.mainHandler(w, s, access, locationCache(s, l), true)
	}
}

func (r Renderer) sniSocket(s Site) string {
	return filepath.Join(r.Paths.Listen, "sni-"+s.Name+".sock")
}

func (r Renderer) stream(s Site) (string, []string) {
	var w writer
	st := s.Spec.Stream
	up := UpstreamName(s.Name, st.Upstream)
	w.line("# site: %s", s.Name)
	r.upstreams(&w, s, true)
	if st.Passthrough {
		target := up
		if !st.ProxyProtocol {
			target = "unix:" + r.sniSocket(s)
			w.field("spec.stream")
			w.open("server")
			w.line("listen unix:%s proxy_protocol;", r.sniSocket(s))
			w.line("set_real_ip_from unix:;")
			w.line("set $ingrest_upstream %s;", up)
			w.line(statsLog)
			w.line("proxy_pass %s;", up)
			w.close()
		}
		entries := make([]string, 0, len(s.Spec.Domains))
		for _, d := range s.Spec.Domains {
			entries = append(entries, fmt.Sprintf("%s %s;\n", d, target))
		}
		return w.b.String(), entries
	}
	w.field("spec.stream")
	w.open("server")
	port := fmt.Sprint(st.Port)
	if st.Protocol == "udp" {
		port += " udp"
	}
	r.listen(&w, port)
	w.line("set $ingrest_upstream %s;", up)
	w.line(statsLog)
	w.line("proxy_pass %s;", up)
	if st.ProxyProtocol {
		w.line("proxy_protocol on;")
	}
	w.close()
	return w.b.String(), nil
}

func AuthFile(site string) string { return edge.AuthDir + "/" + site + ".htpasswd" }

func (r Renderer) realIP(w *writer, ri *RealIP) {
	if ri == nil {
		return
	}
	w.field("spec.real_ip")
	header := ri.Header
	if ri.Source == "cloudflare" {
		header = cmp.Or(header, "CF-Connecting-IP")
	}
	for _, c := range RealIPRanges(ri) {
		w.line("set_real_ip_from %s;", c)
	}
	header = cmp.Or(header, "X-Forwarded-For")
	w.line("real_ip_header %s;", header)
	if strings.EqualFold(header, "X-Forwarded-For") {
		w.line("real_ip_recursive on;")
	}
}

func RealIPRanges(ri *RealIP) []string {
	if ri.Source == "cloudflare" {
		return CloudflareRanges
	}
	return ri.Ranges
}

func (r Renderer) logs(w *writer, s Site) {
	l := s.Spec.Logs
	if l == nil {
		return
	}
	w.field("spec.logs")
	buffer := r.LogBuf
	if l.Unbuffered {
		buffer = ""
	}
	cond := ""
	if l.SkipStatic {
		cond = " if=" + staticLogVar
	}
	switch {
	case l.Off:
		w.line("access_log off;")
	case l.File != "" || l.SkipStatic:
		w.line("access_log %s ingrest%s;", filepath.Join(r.Paths.Logs, "access.log"), cond)
		if l.File != "" {
			format := "combined"
			if l.File == "json" {
				format = "ingrest"
			}
			w.line("access_log %s %s%s%s;", filepath.Join(r.Paths.Logs, "sites", s.Name+".access.log"), format, buffer, cond)
		}
	}
	if l.ErrorLevel != "" {
		w.line("error_log %s %s;", filepath.Join(r.Paths.Logs, "sites", s.Name+".error.log"), l.ErrorLevel)
	}
}

func (r Renderer) access(w *writer, s Site, field string, a, parent *Access) {
	if a == nil {
		return
	}
	w.field(field)
	if a.Satisfy == "any" {
		w.line("satisfy any;")
	} else if parent != nil && parent.Satisfy == "any" {
		w.line("satisfy all;")
	}
	for _, rule := range a.Rules {
		if rule.Note != "" {
			w.line("%s %s; # %s", rule.Action, rule.Source, rule.Note)
		} else {
			w.line("%s %s;", rule.Action, rule.Source)
		}
	}
	if len(a.Rules) == 0 && parent != nil && len(parent.Rules) > 0 {
		w.line("allow all;")
	}
	switch {
	case a.Auth:
		w.line("auth_basic %s;", quote(s.Name))
		w.line("auth_basic_user_file %s;", filepath.Join(r.Paths.VersionDir(), AuthFile(s.Name)))
	case parent != nil && parent.Auth:
		w.line("auth_basic off;")
	}
}

func (r Renderer) fastcgi(w *writer, s Site, l Location) {
	w.open("%s", phpUploadGuard)
	w.line("return 404;")
	w.close()
	w.line("fastcgi_pass %s;", UpstreamName(s.Name, l.Upstream))
	if up := slices.IndexFunc(s.Spec.Upstreams, func(u Upstream) bool { return u.Name == l.Upstream }); up >= 0 && s.Spec.Upstreams[up].fastcgiKeepalive() {
		w.line("fastcgi_keep_conn on;")
	}
	w.line(`fastcgi_split_path_info ^(.+?\.php)(/.*)$;`)
	w.line("fastcgi_index index.php;")
	for _, p := range fastcgiParams {
		w.line("fastcgi_param %s;", p)
	}
	w.line("fastcgi_param DOCUMENT_ROOT %s;", l.ScriptRoot)
	w.line("fastcgi_param SCRIPT_FILENAME %s$fastcgi_script_name;", l.ScriptRoot)
	w.line("fastcgi_param PATH_INFO $fastcgi_path_info;")
	w.line("fastcgi_param HTTP_PROXY \"\";")
	tuning(w, "fastcgi", l.ProxyTuning)
	r.requestHeaders(w, s, "fastcgi")
}

var fastcgiParams = []string{
	"QUERY_STRING $query_string", "REQUEST_METHOD $request_method", "CONTENT_TYPE $content_type",
	"CONTENT_LENGTH $content_length", "SCRIPT_NAME $fastcgi_script_name", "REQUEST_URI $request_uri",
	"DOCUMENT_URI $document_uri", "SERVER_PROTOCOL $server_protocol", "REQUEST_SCHEME $scheme",
	"HTTPS $https if_not_empty", "GATEWAY_INTERFACE CGI/1.1", "SERVER_SOFTWARE nginx",
	"REMOTE_ADDR $remote_addr", "REMOTE_PORT $remote_port", "SERVER_ADDR $server_addr",
	"SERVER_PORT $server_port", "SERVER_NAME $server_name", "REDIRECT_STATUS 200",
}

func CacheZone(site string) string { return "ingrest_cache_" + site }

func (r Renderer) CacheDir(site string) string { return filepath.Join(r.Paths.Cache, "sites", site) }

func (r Renderer) siteCacheDir(s Site) string {
	if c := s.Spec.Cache; c != nil && c.Zone != "" {
		return r.Paths.CacheZoneDir(c.Zone)
	}
	return r.CacheDir(s.Name)
}

func locationCache(s Site, l Location) *Cache {
	switch {
	case l.NoCache:
		return nil
	case l.Cache != nil:
		return l.Cache
	}
	return s.Spec.Cache
}

func ownZone(s Site) bool {
	if c := s.Spec.Cache; c != nil && c.Zone == "" {
		return true
	}
	if strings.Contains(s.Spec.Raw, CacheZone(s.Name)+";") {
		return true
	}
	for _, l := range s.Spec.Locations {
		if c := l.Cache; c != nil && c.Zone == "" && (l.Action == "proxy" || (l.Action == "inherit" && s.Type == TypeProxy)) {
			return true
		}
	}
	return false
}

func (r Renderer) cacheDirs(s Site) []string {
	var dirs []string
	add := func(c *Cache) {
		if c == nil {
			return
		}
		d := r.CacheDir(s.Name)
		if c.Zone != "" {
			d = r.Paths.CacheZoneDir(c.Zone)
		}
		if !slices.Contains(dirs, d) {
			dirs = append(dirs, d)
		}
	}
	add(s.Spec.Cache)
	for _, l := range s.Spec.Locations {
		if l.Action == "proxy" || (l.Action == "inherit" && s.Type == TypeProxy) {
			add(l.Cache)
		}
	}
	return dirs
}

func sharedZones(s Site) []string {
	var out []string
	add := func(c *Cache) {
		if c != nil && c.Zone != "" && !slices.Contains(out, c.Zone) {
			out = append(out, c.Zone)
		}
	}
	add(s.Spec.Cache)
	for _, l := range s.Spec.Locations {
		add(l.Cache)
	}
	return out
}

func browserVar(site string) string { return "$ingrest_exp_" + strings.ReplaceAll(site, "-", "_") }

func immutableVar(site string) string { return "$ingrest_imm_" + strings.ReplaceAll(site, "-", "_") }

func browserValue(v string) string {
	switch v {
	case "", "no-cache":
		return map[string]string{"": "off", "no-cache": "epoch"}[v]
	}
	term, _ := browserTerm(v)
	return cmp.Or(term, "off")
}

const (
	assetTypes = `~^1:(text/css|text/javascript|application/javascript|application/x-javascript|font/|application/font|application/x-font|application/vnd\.ms-fontobject)`
	mediaTypes = `~^1:(image/|video/|audio/)`
)

func (r Renderer) browserMap(w *writer, s Site) {
	b := s.Spec.Browser
	if b == nil || s.Type == TypeRedirect {
		return
	}
	w.field("spec.browser_cache")
	w.open("map \"$ingrest_static:$sent_http_content_type\" %s", browserVar(s.Name))
	w.line("default off;")
	w.line("\"~^1:text/html\" %s;", browserValue(b.HTML))
	w.line("\"%s\" %s;", assetTypes, browserValue(b.Assets))
	w.line("\"%s\" %s;", mediaTypes, browserValue(b.Media))
	w.close()
	if b.Immutable {
		w.open("map \"$ingrest_static:$sent_http_content_type\" %s", immutableVar(s.Name))
		w.line("default \"\";")
		w.line("\"%s\" \"public, immutable\";", assetTypes)
		w.line("\"%s\" \"public, immutable\";", mediaTypes)
		w.close()
	}
}

func (r Renderer) browserServer(w *writer, s Site) {
	if s.Spec.Browser == nil {
		return
	}
	w.field("spec.browser_cache")
	w.line("set $ingrest_static \"\";")
	w.line("expires %s;", browserVar(s.Name))
}

func (r Renderer) filesSkipWAF(s Site) bool {
	h := s.Spec.Hidden
	return s.Spec.Static.fallback() == fallbackNone && r.Hidden.Full() && (h == nil || !h.Off && len(h.Allow) == 0)
}

func staticMark(w *writer, s Site) {
	if s.Spec.Browser != nil {
		w.line("set $ingrest_static 1;")
	}
}

func (r Renderer) cache(w *writer, s Site, c Cache, edgeAuth bool) {
	w.field("spec.cache")
	zone := CacheZone(s.Name)
	if c.Zone != "" {
		zone = edge.CacheZoneName(c.Zone)
	}
	w.line("proxy_cache %s;", zone)
	w.line("proxy_cache_key $scheme$host$request_uri;")
	ttl := cmp.Or(c.TTL, 600)
	if c.Micro {
		ttl = 1
	}
	w.line("proxy_cache_valid 200 301 302 %ds;", ttl)
	var bypass []string
	if !edgeAuth {
		bypass = append(bypass, "$http_authorization")
	}
	for _, h := range c.BypassHeaders {
		v := "$http_" + strings.ReplaceAll(strings.ToLower(h), "-", "_")
		if !slices.Contains(bypass, v) {
			bypass = append(bypass, v)
		}
	}
	for _, n := range c.BypassCookies {
		bypass = append(bypass, "$cookie_"+n)
	}
	if len(bypass) > 0 {
		w.line("proxy_cache_bypass %s;", strings.Join(bypass, " "))
		w.line("proxy_no_cache %s;", strings.Join(bypass, " "))
	}
	var stale []string
	if c.Micro {
		w.line("proxy_cache_lock on;")
		w.line("proxy_cache_background_update on;")
		stale = append(stale, "updating")
	}
	if c.Stale {
		stale = append(stale, "error", "timeout", "http_500", "http_502", "http_503", "http_504")
	}
	if len(stale) > 0 {
		w.line("proxy_cache_use_stale %s;", strings.Join(stale, " "))
	}
}

var upstreamPasses = []string{"proxy_pass", "fastcgi_pass", "uwsgi_pass", "scgi_pass", "grpc_pass"}

func rawLeavesCharset(nodes []*nginxconf.Node) bool {
	if nginxconf.Find(nodes, "charset") != nil {
		return false
	}
	free := true
	nginxconf.Walk(nodes, func(n *nginxconf.Node) bool {
		if slices.Contains(upstreamPasses, n.Name) && !charsetAbove(n) {
			free = false
		}
		return free
	})
	return free
}

func charsetAbove(n *nginxconf.Node) bool {
	for p := n.Parent; p != nil; p = p.Parent {
		if nginxconf.Find(p.Block, "charset") != nil {
			return true
		}
	}
	return false
}
