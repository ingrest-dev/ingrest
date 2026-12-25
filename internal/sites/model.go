package sites

import (
	"cmp"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/fielderr"

	"github.com/ingrest-dev/ingrest/internal/lazyre"
	"github.com/ingrest-dev/ingrest/internal/nginxconf"

	"github.com/ingrest-dev/ingrest/internal/hostname"
	"github.com/ingrest-dev/ingrest/internal/netifs"
)

type Type string

const (
	TypeProxy    Type = "proxy"
	TypeStatic   Type = "static"
	TypeRedirect Type = "redirect"
	TypeStream   Type = "stream"
)

var (
	ErrInvalid   = errors.New("invalid site")
	ErrNotFound  = errors.New("site not found")
	ErrNameTaken = errors.New("site name is already used")
	ErrStale     = errors.New("the site was changed after it was loaded")

	nameRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	upNameRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,29}$`)
	headerRe   = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
	sizeRe     = regexp.MustCompile(`^[0-9]{1,6}[kmg]?$`)
	browserRe  = regexp.MustCompile(`^(no-cache|[1-9][0-9]{0,4}[smhdwMy])$`)
	locPathRe  = lazyre.New(`^/[A-Za-z0-9._~!$&'()*+,;=:@%/-]{0,255}$`)
	rootRe     = lazyre.New(`^/[A-Za-z0-9._~@%+=,:/-]{0,255}$`)
	reservedRe = regexp.MustCompile(`^/\.well-known/acme-challenge(/|$)`)
	userRe     = regexp.MustCompile(`^[A-Za-z0-9._-]{1,32}$`)
	noteRe     = regexp.MustCompile(`^[^\x00-\x1f"\\]*$`)
)

type Site struct {
	ID        string    `json:"id"`
	NodeID    string    `json:"node_id"`
	Name      string    `json:"name"`
	Type      Type      `json:"type" enum:"proxy,static,redirect,stream"`
	Enabled   bool      `json:"enabled"`
	Spec      Spec      `json:"spec"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	Dir       string    `json:"dir,omitempty" readOnly:"true" doc:"Site directory on the host"`
}

type Spec struct {
	Domains     []string              `json:"domains,omitempty" maxItems:"50" doc:"Host names served by the site; *.example.com wildcards are allowed"`
	Upstreams   []Upstream            `json:"upstreams,omitempty" maxItems:"20"`
	Proxy       *Proxy                `json:"proxy,omitempty"`
	Static      *Static               `json:"static,omitempty"`
	Root        string                `json:"root,omitempty" maxLength:"255" doc:"Public folder relative to the site directory: the root of static sites, and on proxy sites a folder the web server may read for root in spec.raw; default public"`
	Redirect    *Redirect             `json:"redirect,omitempty"`
	Stream      *Stream               `json:"stream,omitempty"`
	Locations   []Location            `json:"locations,omitempty" maxItems:"50"`
	Headers     []Header              `json:"headers,omitempty" maxItems:"30" doc:"Response headers added to every reply"`
	MaxBodySize string                `json:"max_body_size,omitempty" maxLength:"8" example:"10m" doc:"client_max_body_size; empty keeps the default 1m"`
	Compression bool                  `json:"compression,omitempty" doc:"Enable gzip and the enabled brotli/zstd modules; files served from disk use ready .gz, .br and .zst copies next to them when present"`
	Maintenance bool                  `json:"maintenance,omitempty" doc:"Answer 503 with the maintenance stub page for every request except ACME challenges"`
	OwnErrors   bool                  `json:"own_error_pages,omitempty" doc:"Keep the web server and application error responses instead of the panel stub pages for 403, 404, 502, 503 and 504"`
	Raw         string                `json:"raw,omitempty" maxLength:"196608" doc:"Own directives and location blocks appended to the server block; a location / here replaces the generated one; adding or changing them needs sudo"`
	TLS         *TLS                  `json:"tls,omitempty"`
	Private     string                `json:"private,omitempty" maxLength:"15" example:"tailscale0" doc:"Private network interface (tailscale*, wt*, wg*): the site listens only on its addresses and is not served while the interface has none"`
	Listen      []string              `json:"listen,omitempty" maxItems:"10" doc:"IP addresses to listen on instead of all; not with private"`
	Canonical   string                `json:"canonical,omitempty" maxLength:"253" doc:"One of the domains: requests for the other names get a 301 to it"`
	RealIP      *RealIP               `json:"real_ip,omitempty"`
	Browser     *BrowserCache         `json:"browser_cache,omitempty" doc:"Cache-Control for files the site serves from disk (static sites and Files routes)"`
	Access      *Access               `json:"access,omitempty"`
	AuthUsers   []AuthUser            `json:"auth_users,omitempty" maxItems:"50" doc:"Basic auth users for access.auth on the site and its locations"`
	Request     []RequestHeader       `json:"request_headers,omitempty" maxItems:"4" doc:"Facts the web server adds to proxied and FastCGI requests; incoming headers with the same names are replaced"`
	Security    []string              `json:"security_headers,omitempty" maxItems:"5" enum:"nosniff,frame,referrer,permissions,csp" doc:"Header presets: X-Content-Type-Options, X-Frame-Options SAMEORIGIN, Referrer-Policy, Permissions-Policy, Content-Security-Policy default-src 'self'. Each one but csp is sent only when the backend does not send that header itself. Omitted when creating a static or proxy site: nosniff, frame and referrer; send an empty list for none"`
	Hidden      *SiteHidden           `json:"hidden,omitempty" doc:"Exceptions from the web server hidden files list (secrets, dotfiles, lock files, backups) for this site"`
	Read        []string              `json:"read,omitempty" maxItems:"20" doc:"Extra folders, relative to the site directory, the web server process may read besides those its configuration names (kernel rules)"`
	ReadAll     bool                  `json:"read_all,omitempty" doc:"The web server process may read the whole site directory except hidden files (kernel rules)"`
	Algorithms  []string              `json:"compression_algorithms,omitempty" maxItems:"3" enum:"gzip,brotli,zstd" doc:"Algorithms used when compression is on; empty enables gzip and every enabled module"`
	Compress    *edge.EdgeCompression `json:"compression_settings,omitempty" doc:"Levels, minimum length and types for this site; empty values use the web server defaults"`
	Logs        *SiteLogs             `json:"logs,omitempty"`
	Cache       *Cache                `json:"cache,omitempty" doc:"Proxy cache for the proxy locations of the site"`
	Custom      string                `json:"custom,omitempty" maxLength:"65536" doc:"Complete server configuration used instead of the generated one; upstreams are still generated and @version@ expands to the configuration version directory name; adding or changing it needs sudo"`
}

type SiteHidden struct {
	Off   bool     `json:"off,omitempty" doc:"Serve the hidden files of this site too"`
	Allow []string `json:"allow,omitempty" maxItems:"50" doc:"Patterns served even though the web server hides them, case-insensitive: name, name/, prefix*, *suffix, *suffix/, /path, /prefix*"`
}

type BrowserCache struct {
	HTML      string `json:"html,omitempty" maxLength:"8" example:"no-cache" doc:"HTML pages: no-cache or a duration up to a year such as 1h, 7d, 1y; empty sends no cache headers"`
	Assets    string `json:"assets,omitempty" maxLength:"8" example:"30d" doc:"CSS, JavaScript and fonts"`
	Media     string `json:"media,omitempty" maxLength:"8" example:"7d" doc:"Images, video and audio"`
	Immutable bool   `json:"immutable,omitempty" doc:"Mark assets and media immutable; only for file names that change with their content (hashed builds)"`
}

type Cache struct {
	Zone          string   `json:"zone,omitempty" maxLength:"31" doc:"Shared cache zone from the web server settings; empty uses the site's own zone"`
	TTL           int      `json:"ttl,omitempty" minimum:"0" maximum:"2592000" doc:"Seconds a 200, 301 or 302 response stays fresh; default 600"`
	Micro         bool     `json:"micro,omitempty" doc:"Microcache: responses stay fresh for 1 second unless the backend sends Cache-Control or Expires, one request refreshes an entry while the others get the stale copy"`
	Size          string   `json:"size,omitempty" maxLength:"8" example:"1g" doc:"Disk limit; default 1g"`
	BypassCookies []string `json:"bypass_cookies,omitempty" maxItems:"20" doc:"Requests with any of these cookies skip the cache, e.g. a session cookie"`
	BypassHeaders []string `json:"bypass_headers,omitempty" maxItems:"20" doc:"Requests with any of these headers skip the cache; Authorization always does"`
	Stale         bool     `json:"stale,omitempty" doc:"Serve a stale entry while the backend fails"`
	StatusHeader  bool     `json:"status_header,omitempty" doc:"Add X-Cache-Status to responses"`
}

type RequestHeader struct {
	Kind string `json:"kind" enum:"request_id,country,asn,asn_org" doc:"request_id is the request id, kept from a trusted real_ip proxy; country, asn and asn_org come from the GeoIP databases and are empty without them"`
	Name string `json:"name,omitempty" maxLength:"64" doc:"Header name; default X-Request-Id, X-Country-Code, X-ASN or X-ASN-Org"`
}

type RealIP struct {
	Source string   `json:"source" enum:"cloudflare,custom" doc:"cloudflare trusts the published Cloudflare ranges"`
	Ranges []string `json:"ranges,omitempty" maxItems:"50" doc:"Trusted proxy addresses or CIDRs for custom"`
	Header string   `json:"header,omitempty" maxLength:"64" doc:"Default CF-Connecting-IP for cloudflare and X-Forwarded-For for custom"`
}

type Access struct {
	Rules   []AccessRule `json:"rules,omitempty" maxItems:"100" doc:"Checked in order; an address that matches no rule is allowed"`
	Auth    bool         `json:"auth,omitempty" doc:"Require a user from spec.auth_users"`
	Satisfy string       `json:"satisfy,omitempty" enum:"all,any" doc:"all (default) needs both an allowed address and a password; any needs one of them"`
}

type AccessRule struct {
	Action string `json:"action" enum:"allow,deny"`
	Source string `json:"source" maxLength:"64" doc:"IP address, CIDR or all"`
	Note   string `json:"note,omitempty" maxLength:"64"`
}

type AuthUser struct {
	Name     string `json:"name" maxLength:"32"`
	Password string `json:"password,omitempty" maxLength:"128" doc:"New password, a SHA-512 crypt ($6$) or a bcrypt hash; omit to keep the current one. Never returned"`
}

type SiteLogs struct {
	Off        bool   `json:"off,omitempty" doc:"No access log: the site drops out of analytics, Shield autoban and the logs page"`
	File       string `json:"file,omitempty" enum:"combined,json" doc:"Also write sites/<name>.access.log in the web server log directory"`
	ErrorLevel string `json:"error_level,omitempty" enum:"info,notice,warn,error,crit" doc:"Write sites/<name>.error.log at this level"`
	Unbuffered bool   `json:"unbuffered,omitempty" doc:"Write each line of the site's own file (file) at once instead of using the web server log buffer. The shared access log always follows the web server setting log_buffer"`
	SkipStatic bool   `json:"skip_static,omitempty" doc:"Leave out successful static file requests (GET or HEAD of css, js, images, fonts, media answered 200, 206 or 304). Errors, Shield blocks, limits that hit, log-only rules and hidden files stay in the log. Analytics still counts their requests and traffic; the 5xx share, slow response alerts, cache hit ratio, Shield statistics, rule previews and asset hints see only logged requests"`
}

type TLS struct {
	Certificate string `json:"certificate" format:"uuid" doc:"Certificate id; the site stays on plain HTTP until the certificate is issued"`
	KeepHTTP    bool   `json:"keep_http,omitempty" doc:"Serve plain HTTP as well instead of redirecting to HTTPS"`
	HSTS        bool   `json:"hsts,omitempty"`
	HTTP3       bool   `json:"http3,omitempty" doc:"Enable QUIC on UDP 443"`
	Profile     string `json:"profile,omitempty" enum:"intermediate,modern" doc:"Default intermediate (TLS 1.2+); modern is TLS 1.3 only"`
}

type Upstream struct {
	Name        string   `json:"name" maxLength:"30" doc:"Unique within the site"`
	Servers     []Server `json:"servers,omitempty" maxItems:"50"`
	Discovery   bool     `json:"discovery,omitempty" doc:"Add containers labelled ingrest.http.upstreams.<site>_<name>.port (ingrest.stream.upstreams for stream sites)"`
	Balance     string   `json:"balance,omitempty" enum:"round_robin,least_conn,ip_hash,ewma" doc:"Default round_robin; ewma picks the faster of two random servers by decaying response time and active requests"`
	Keepalive   int      `json:"keepalive,omitempty" minimum:"0" maximum:"1024" doc:"Idle connections kept open to the servers per worker; 0 uses the default 32 (HTTP sites); FastCGI reuses connections only when set, keep it under the pool size divided by edge workers"`
	NoKeepalive bool     `json:"keepalive_off,omitempty" doc:"Open a new connection for every request (HTTP sites)"`
	Sticky      bool     `json:"sticky,omitempty" doc:"Pin each client to one server with a cookie (HTTP sites)"`
	Health      *Health  `json:"health,omitempty" doc:"Active health checks: the web server stops sending traffic to servers that fail them"`
}

type Health struct {
	Path     string `json:"path,omitempty" maxLength:"255" doc:"HTTP sites: path requested with GET, a 2xx or 3xx answer passes; default /. Stream sites check that a TCP connection opens"`
	Host     string `json:"host,omitempty" maxLength:"253" doc:"HTTP sites: Host header of the check; default the first site domain"`
	Interval int    `json:"interval,omitempty" minimum:"0" maximum:"300" doc:"Seconds between checks; default 5"`
	Timeout  int    `json:"timeout,omitempty" minimum:"0" maximum:"60" doc:"Seconds to wait for an answer; default 2"`
	Fails    int    `json:"fails,omitempty" minimum:"0" maximum:"10" doc:"Failed checks in a row that mark a server unhealthy; default 2"`
	Passes   int    `json:"passes,omitempty" minimum:"0" maximum:"10" doc:"Passed checks in a row that bring it back; default 2"`
}

func (h Health) Defaults() Health {
	h.Interval = cmp.Or(h.Interval, 5)
	h.Timeout = cmp.Or(h.Timeout, 2)
	h.Fails = cmp.Or(h.Fails, 2)
	h.Passes = cmp.Or(h.Passes, 2)
	return h
}

type Server struct {
	Address string `json:"address" maxLength:"255" example:"127.0.0.1:8080" doc:"host:port, [ipv6]:port or unix:/run/ingrest/upstreams/<file>.sock. A container IP changes when the container is re-created: for containers use discovery or a port published on 127.0.0.1"`
	Weight  int    `json:"weight,omitempty" minimum:"0" maximum:"100"`
	Backup  bool   `json:"backup,omitempty"`
}

type Proxy struct {
	Upstream string `json:"upstream,omitempty" maxLength:"30" doc:"Name of an entry in spec.upstreams that serves location /; empty serves only the locations and answers 404 elsewhere"`
	HTTPS    bool   `json:"https,omitempty" doc:"Connect to the upstream over HTTPS and send the server name (host, or the host name of a single upstream server)"`
	Host     string `json:"host,omitempty" maxLength:"253" example:"app.example.com" doc:"Host header sent to the upstream instead of the requested host"`
	ProxyTuning
}

type ProxyTuning struct {
	ConnectTimeout int    `json:"connect_timeout,omitempty" minimum:"0" maximum:"75" doc:"Seconds; default 60"`
	ReadTimeout    int    `json:"read_timeout,omitempty" minimum:"0" maximum:"86400" doc:"Seconds; default 60"`
	SendTimeout    int    `json:"send_timeout,omitempty" minimum:"0" maximum:"86400" doc:"Seconds; defaults to read_timeout"`
	NoBuffering    bool   `json:"no_buffering,omitempty" doc:"Pass responses through as they arrive (SSE, streaming)"`
	NoReqBuffering bool   `json:"no_request_buffering,omitempty" doc:"Stream request bodies to the upstream instead of buffering them first (large uploads)"`
	BufferSize     string `json:"buffer_size,omitempty" maxLength:"8" example:"16k" doc:"proxy_buffer_size and the size of 8 proxy_buffers"`
	Retry          bool   `json:"retry,omitempty" doc:"Try the next server on errors, timeouts and 502, 503, 504"`
}

type Static struct {
	SPA             bool `json:"spa,omitempty" doc:"Serve index.html for unknown paths"`
	FrontController bool `json:"front_controller,omitempty" doc:"Send unknown paths and folders without an index file to /index.php through a PHP-FPM route (Laravel, Symfony, WordPress); needs a fastcgi location, the site root must hold index.php"`
	Listing         bool `json:"listing,omitempty"`
}

type Redirect struct {
	URL          string `json:"url" maxLength:"2048"`
	Status       int    `json:"status,omitempty" enum:"301,302,307,308" doc:"Default 301"`
	PreservePath bool   `json:"preserve_path,omitempty" doc:"Append the request URI to the target"`
}

type Stream struct {
	Port          int    `json:"port,omitempty" minimum:"0" maximum:"65535" doc:"Listen port; 443 with passthrough routes by SNI"`
	Protocol      string `json:"protocol,omitempty" enum:"tcp,udp" doc:"Default tcp"`
	Upstream      string `json:"upstream" maxLength:"30"`
	Passthrough   bool   `json:"passthrough,omitempty" doc:"Route TLS connections on port 443 by SNI using the site domains"`
	ProxyProtocol bool   `json:"proxy_protocol,omitempty" doc:"Send the PROXY protocol header to the upstream"`
}

type Location struct {
	Path        string  `json:"path" maxLength:"256"`
	Match       string  `json:"match,omitempty" enum:"prefix,exact,regex" doc:"Default prefix"`
	Action      string  `json:"action" enum:"proxy,fastcgi,inherit" doc:"proxy passes requests to an upstream, fastcgi runs PHP through a PHP-FPM upstream, inherit serves the path like the site itself (for own access rules). Anything else goes to spec.raw"`
	Upstream    string  `json:"upstream,omitempty" maxLength:"30"`
	HTTPS       bool    `json:"https,omitempty" doc:"proxy: connect to the upstream over HTTPS and send the server name (host, or the host name of a single upstream server)"`
	Host        string  `json:"host,omitempty" maxLength:"253" example:"api.example.com" doc:"proxy: Host header sent to the upstream instead of the requested host"`
	StripPrefix bool    `json:"strip_prefix,omitempty" doc:"proxy: drop the path prefix before passing the request, /api/users becomes /users; prefix paths ending in /"`
	ScriptRoot  string  `json:"script_root,omitempty" maxLength:"255" doc:"fastcgi: document root inside the PHP-FPM container; default /var/www/html/public"`
	MaxBodySize string  `json:"max_body_size,omitempty" maxLength:"8"`
	Access      *Access `json:"access,omitempty" doc:"inherit: replaces the site access rules for this location; on a prefix path it also covers regex routes and regex blocks of spec.raw that match under it, unless they set access rules of their own"`
	NoCache     bool    `json:"no_cache,omitempty" doc:"Skip the site proxy cache for this location"`
	Cache       *Cache  `json:"cache,omitempty" doc:"Own proxy cache for this location instead of the site cache; the disk limit stays with the zone"`
	ProxyTuning
}

type Header struct {
	Name  string `json:"name" maxLength:"64"`
	Value string `json:"value" maxLength:"1024"`
}

func invalid(field, format string, args ...any) error {
	return fielderr.New(ErrInvalid, field, format, args...)
}

func ValidName(name string) error {
	if !nameRe.MatchString(name) {
		if s := suggestName(name); s != "" {
			return invalid("name", "must be 1-40 lowercase letters, digits or dashes and start with a letter or digit, such as %q", s)
		}
		return invalid("name", "must be 1-40 lowercase letters, digits or dashes and start with a letter or digit")
	}
	return nil
}

func suggestName(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			b.WriteRune(r)
		case b.Len() > 0 && !strings.HasSuffix(b.String(), "-"):
			b.WriteByte('-')
		}
	}
	s := strings.TrimRight(b.String(), "-")
	if len(s) > 40 {
		s = strings.TrimRight(s[:40], "-")
	}
	if !nameRe.MatchString(s) {
		return ""
	}
	return s
}

func Reserved(name string) error {
	if name == "ingrest" || strings.HasPrefix(name, "ingrest-") || strings.HasPrefix(name, "00-") {
		return invalid("name", "%s is reserved for the panel", name)
	}
	return nil
}

const (
	PanelSite    = "ingrest-panel"
	PublicSite   = "ingrest-panel-public"
	PanelSocket  = "ingrest-panel.sock"
	PublicSocket = "ingrest-panel-public.sock"
)

type validator struct {
	upstreamsDir string
	panelPorts   []int
	local        func(netip.Addr) bool
	external     netip.Addr
	known        []Upstream
	resolve      func(host string) ([]netip.Addr, error)
	certExists   func(id string) (bool, error)
	containers   map[string]bool
	modules      []string
	zones        []string
	quic         *bool
}

func (v validator) site(s *Site) error {
	if err := ValidName(s.Name); err != nil {
		return err
	}
	sp := &s.Spec
	seen := map[string]bool{}
	for i, d := range sp.Domains {
		d = hostname.Normalize(d)
		sp.Domains[i] = d
		if !hostname.Valid(d) {
			return invalid(fmt.Sprintf("spec.domains[%d]", i), "invalid domain %q", d)
		}
		if seen[d] {
			return invalid(fmt.Sprintf("spec.domains[%d]", i), "duplicate domain %q", d)
		}
		seen[d] = true
	}
	ups := map[string]bool{}
	for i := range sp.Upstreams {
		if err := v.upstream(fmt.Sprintf("spec.upstreams[%d]", i), &sp.Upstreams[i], s.Type == TypeStream); err != nil {
			return err
		}
		if ups[sp.Upstreams[i].Name] {
			return invalid(fmt.Sprintf("spec.upstreams[%d].name", i), "duplicate upstream")
		}
		ups[sp.Upstreams[i].Name] = true
	}
	refUp := func(field, name string) error {
		if !ups[name] {
			return invalid(field, `unknown upstream %q: name an entry of spec.upstreams, such as {"name": "app", "servers": [{"address": "127.0.0.1:8080"}]}`, name)
		}
		return nil
	}
	sections := map[Type]bool{TypeProxy: sp.Proxy != nil, TypeStatic: sp.Static != nil, TypeRedirect: sp.Redirect != nil, TypeStream: sp.Stream != nil}
	for t, set := range sections {
		if set && t != s.Type {
			return invalid("spec."+string(t), "only allowed for %s sites", t)
		}
	}
	switch s.Type {
	case TypeProxy:
		if sp.Proxy == nil {
			return invalid("spec.proxy", "required for proxy sites")
		}
		if sp.Proxy.Upstream == "" && (sp.Proxy.HTTPS || sp.Proxy.Host != "") {
			return invalid("spec.proxy.upstream", "https and host need an upstream")
		}
		if sp.Proxy.Host != "" && !validHostHeader(sp.Proxy.Host) {
			return invalid("spec.proxy.host", "must be a host name, optionally with :port")
		}
		if sp.Proxy.Upstream != "" {
			if err := refUp("spec.proxy.upstream", sp.Proxy.Upstream); err != nil {
				return err
			}
		}
	case TypeStatic:
		if sp.Static == nil {
			sp.Static = &Static{}
		}
		if err := validFront(sp); err != nil {
			return err
		}
	case TypeRedirect:
		if sp.Redirect == nil {
			return invalid("spec.redirect", "required for redirect sites")
		}
		if err := validURL("spec.redirect.url", sp.Redirect.URL); err != nil {
			return err
		}
		if st := sp.Redirect.Status; st != 0 && !slices.Contains([]int{301, 302, 307, 308}, st) {
			return invalid("spec.redirect.status", "must be 301, 302, 307 or 308")
		}
	case TypeStream:
		return v.stream(s, refUp)
	default:
		return invalid("type", "must be proxy, static, redirect or stream")
	}
	if len(sp.Domains) == 0 {
		return invalid("spec.domains", "at least one domain is required")
	}
	if err := validSize("spec.max_body_size", sp.MaxBodySize); err != nil {
		return err
	}
	if err := validHeaders("spec.headers", sp.Headers); err != nil {
		return err
	}
	if err := validRaw("spec.raw", sp.Raw, nginxconf.CtxServer); err != nil {
		return err
	}
	if sp.Hidden != nil {
		if err := edge.ValidHiddenAllow("spec.hidden.allow", sp.Hidden.Allow); err != nil {
			var fe *fielderr.Error
			if errors.As(err, &fe) {
				return invalid(fe.Field, "%s", fe.Msg)
			}
			return err
		}
	}
	if err := v.tls(sp.TLS); err != nil {
		return err
	}
	if sp.TLS != nil && sp.TLS.HTTP3 && v.quic != nil && !*v.quic {
		return invalid("spec.tls.http3", "HTTP/3 is off in the web server settings; turn QUIC on there first")
	}
	if sp.Private != "" {
		if !netifs.MeshName(sp.Private) {
			return invalid("spec.private", "must be a private network interface name: tailscale*, wt* or wg*")
		}
		if sp.TLS != nil && sp.TLS.HTTP3 {
			return invalid("spec.tls.http3", "private sites do not support HTTP/3")
		}
	}
	if err := validRoot("spec.root", sp.Root); err != nil {
		return err
	}
	for i, dir := range sp.Read {
		if err := validRoot(fmt.Sprintf("spec.read[%d]", i), dir); err != nil {
			return err
		}
		if dir == "" || dir == "." {
			return invalid(fmt.Sprintf("spec.read[%d]", i), "must name a folder inside the site directory")
		}
	}
	if sp.Proxy != nil {
		if err := validTuning("spec.proxy", &sp.Proxy.ProxyTuning); err != nil {
			return err
		}
	}
	if err := validExtras(sp); err != nil {
		return err
	}
	if l := sp.Logs; l != nil && l.SkipStatic {
		switch {
		case l.Off:
			return invalid("spec.logs.skip_static", "the access log is off")
		case s.Type == TypeRedirect:
			return invalid("spec.logs.skip_static", "redirect sites serve no files")
		case sp.Custom != "":
			return invalid("spec.logs.skip_static", "custom sites keep their own access_log lines")
		}
	}
	if err := v.cache("spec.cache", sp.Cache); err != nil {
		return err
	}
	if b := sp.Browser; b != nil {
		if s.Type == TypeRedirect {
			return invalid("spec.browser_cache", "redirect sites serve no files")
		}
		for f, v := range map[string]*string{"html": &b.HTML, "assets": &b.Assets, "media": &b.Media} {
			if *v == "" {
				continue
			}
			term, ok := browserTerm(*v)
			if !ok {
				return invalid("spec.browser_cache."+f, "use no-cache or a duration up to a year such as 1h, 7d, 1y")
			}
			*v = term
		}
	}
	for i, a := range sp.Algorithms {
		if a != "gzip" && v.modules != nil && !slices.Contains(v.modules, a) {
			return invalid(fmt.Sprintf("spec.compression_algorithms[%d]", i), "the web server module %s is off", a)
		}
	}
	paths := map[string]bool{}
	for i := range sp.Locations {
		field := fmt.Sprintf("spec.locations[%d]", i)
		l := &sp.Locations[i]
		if l.Action == "inherit" && s.Type == TypeProxy && sp.Proxy.Upstream == "" {
			return invalid(field+".action", "the site has no main upstream to inherit; pick one in Backend")
		}
		if err := validLocation(field, l, refUp); err != nil {
			return err
		}
		if err := validAccess(field+".access", l.Access, len(sp.AuthUsers) > 0); err != nil {
			return err
		}
		if err := v.locationCache(field, s, l); err != nil {
			return err
		}
		key := l.Match + " " + l.Path
		if paths[key] {
			return invalid(field+".path", "duplicate location")
		}
		paths[key] = true
	}
	for _, n := range rawLocations(sp.Raw) {
		vals := n.Values()
		if slices.ContainsFunc(vals, func(v string) bool { return v == "/.ingrest" || strings.HasPrefix(v, "/.ingrest/") }) {
			return invalid("spec.raw", "/.ingrest/ is used by the web server")
		}
		if slices.ContainsFunc(vals, reservedRe.MatchString) {
			return invalid("spec.raw", "the ACME challenge path is served by the web server")
		}
		if m, p, ok := rawLocation(n); ok && paths[m+" "+p] {
			return invalid("spec.raw", "location %s is also a route; delete the route or change the path", strings.Join(vals, " "))
		}
	}
	browser := sp.Browser != nil && s.Type != TypeRedirect
	for _, v := range []struct {
		name string
		on   bool
	}{{browserVar(s.Name), browser}, {immutableVar(s.Name), browser && sp.Browser.Immutable}} {
		if !v.on && regexp.MustCompile(regexp.QuoteMeta(v.name)+`\b`).MatchString(sp.Raw) {
			return invalid("spec.raw", "%s exists only while the browser cache sets it; remove it from own directives first", v.name)
		}
	}
	return nil
}

func rawNodes(raw string) []*nginxconf.Node {
	if raw == "" {
		return nil
	}
	f, err := nginxconf.ParseString(raw)
	if err != nil {
		return nil
	}
	return f.Nodes
}

func rawLocations(raw string) []*nginxconf.Node {
	return nginxconf.FindAll(rawNodes(raw), "location")
}

func rawLocation(n *nginxconf.Node) (match, path string, ok bool) {
	if v := n.Values(); len(v) == 2 && v[0] == "^~" {
		return "prefix", v[1], true
	}
	return parseLocation(n)
}

func rawRoot(sp Spec) bool {
	return slices.ContainsFunc(rawLocations(sp.Raw), func(n *nginxconf.Node) bool {
		m, p, ok := rawLocation(n)
		return ok && m == "prefix" && p == "/"
	})
}

func (v validator) cache(field string, c *Cache) error {
	if c == nil {
		return nil
	}
	if c.TTL < 0 || c.TTL > 2592000 {
		return invalid(field+".ttl", "must be 0-2592000")
	}
	if err := validSize(field+".size", c.Size); err != nil {
		return err
	}
	for i, n := range c.BypassCookies {
		if !cookieRe.MatchString(n) {
			return invalid(fmt.Sprintf("%s.bypass_cookies[%d]", field, i), "use letters, digits and underscores")
		}
	}
	for i, n := range c.BypassHeaders {
		if !headerRe.MatchString(n) {
			return invalid(fmt.Sprintf("%s.bypass_headers[%d]", field, i), "invalid header name")
		}
	}
	if c.Zone != "" && v.zones != nil && !slices.Contains(v.zones, c.Zone) {
		return invalid(field+".zone", "unknown cache zone %q; create it in the web server settings", c.Zone)
	}
	return nil
}

var termUnits = map[byte]int64{'s': 1, 'm': 60, 'h': 3600, 'd': 86400, 'w': 7 * 86400, 'M': 30 * 86400, 'y': 365 * 86400}

func browserTerm(v string) (string, bool) {
	if v == "max" {
		return "1y", true
	}
	if !browserRe.MatchString(v) {
		return "", false
	}
	if v == "no-cache" {
		return v, true
	}
	n, _ := strconv.ParseInt(v[:len(v)-1], 10, 64)
	return v, n*termUnits[v[len(v)-1]] <= termUnits['y']
}

func (v validator) locationCache(field string, s *Site, l *Location) error {
	proxied := l.Action == "proxy" || (l.Action == "inherit" && s.Type == TypeProxy)
	if c := l.Cache; c != nil {
		if !proxied {
			return invalid(field+".cache", "only proxied routes have a proxy cache")
		}
		if l.NoCache {
			return invalid(field+".cache", "a route either skips the cache or has its own")
		}
		if c.Size != "" {
			return invalid(field+".cache.size", "the disk limit is set in the site cache or the shared zone")
		}
		if err := v.cache(field+".cache", c); err != nil {
			return err
		}
	}
	return nil
}

func (v validator) tls(t *TLS) error {
	if t == nil {
		return nil
	}
	if t.Profile == "" {
		t.Profile = "intermediate"
	}
	if t.Profile != "intermediate" && t.Profile != "modern" {
		return invalid("spec.tls.profile", "must be intermediate or modern")
	}
	if v.certExists == nil {
		return nil
	}
	ok, err := v.certExists(t.Certificate)
	if err != nil {
		return err
	}
	if !ok {
		return invalid("spec.tls.certificate", "unknown certificate")
	}
	return nil
}

func (v validator) stream(s *Site, refUp func(string, string) error) error {
	sp := &s.Spec
	if sp.Stream == nil {
		return invalid("spec.stream", "required for stream sites")
	}
	if sp.Proxy != nil || sp.Root != "" || len(sp.Locations) > 0 || len(sp.Headers) > 0 || sp.Raw != "" || sp.MaxBodySize != "" || sp.Compression || sp.Maintenance || sp.TLS != nil || sp.Private != "" ||
		len(sp.Listen) > 0 || sp.Canonical != "" || sp.Cache != nil || sp.Browser != nil || sp.RealIP != nil || sp.Access != nil || len(sp.AuthUsers) > 0 || len(sp.Request) > 0 || len(sp.Security) > 0 || len(sp.Algorithms) > 0 || sp.Compress != nil || sp.Logs != nil || sp.Custom != "" || sp.Hidden != nil {
		return invalid("spec", "stream sites only support domains, upstreams and stream")
	}
	st := sp.Stream
	if err := refUp("spec.stream.upstream", st.Upstream); err != nil {
		return err
	}
	if st.Protocol == "" {
		st.Protocol = "tcp"
	}
	if st.Protocol != "tcp" && st.Protocol != "udp" {
		return invalid("spec.stream.protocol", "must be tcp or udp")
	}
	if st.Protocol == "udp" {
		for i, u := range sp.Upstreams {
			if u.Health != nil {
				return invalid(fmt.Sprintf("spec.upstreams[%d].health", i), "health checks connect over TCP and cannot check UDP servers")
			}
		}
	}
	if st.Passthrough {
		if st.Port != 0 && st.Port != 443 {
			return invalid("spec.stream.port", "passthrough sites listen on 443")
		}
		st.Port = 443
		if st.Protocol != "tcp" {
			return invalid("spec.stream.protocol", "passthrough requires tcp")
		}
		if len(sp.Domains) == 0 {
			return invalid("spec.domains", "passthrough requires at least one domain")
		}
		return nil
	}
	if len(sp.Domains) > 0 {
		return invalid("spec.domains", "only passthrough stream sites use domains")
	}
	if st.Port < 1 || st.Port > 65535 {
		return invalid("spec.stream.port", "must be 1-65535")
	}
	if st.Protocol == "tcp" && (st.Port == 80 || st.Port == 443) {
		return invalid("spec.stream.port", "port %d is used by the HTTP server", st.Port)
	}
	return nil
}

func (v validator) upstream(field string, u *Upstream, stream bool) error {
	if !upNameRe.MatchString(u.Name) {
		return invalid(field+".name", "must be 1-30 lowercase letters, digits or dashes")
	}
	if len(u.Servers) == 0 && !u.Discovery {
		return invalid(field+".servers", "add a server or enable discovery")
	}
	switch u.Balance {
	case "", "round_robin", "least_conn", "ip_hash", "ewma":
	default:
		return invalid(field+".balance", "must be round_robin, least_conn, ip_hash or ewma")
	}
	if stream && u.Balance == "ip_hash" {
		return invalid(field+".balance", "ip_hash is not available for stream sites")
	}
	if stream && u.Sticky {
		return invalid(field+".sticky", "not available for stream sites")
	}
	if stream && (u.Keepalive > 0 || u.NoKeepalive) {
		return invalid(field+".keepalive", "not available for stream sites")
	}
	if u.NoKeepalive && u.Keepalive > 0 {
		return invalid(field+".keepalive", "set no value when keepalive is off")
	}
	if u.Keepalive < 0 || u.Keepalive > 1024 {
		return invalid(field+".keepalive", "must be 0-1024")
	}
	if err := v.health(field+".health", u.Health, stream); err != nil {
		return err
	}
	for i, srv := range u.Servers {
		f := fmt.Sprintf("%s.servers[%d]", field, i)
		if err := v.address(f+".address", srv.Address); err != nil {
			return err
		}
		if srv.Weight < 0 || srv.Weight > 100 {
			return invalid(f+".weight", "must be 0-100")
		}
		if srv.Backup && u.Balance == "ip_hash" {
			return invalid(f+".backup", "backup servers are not allowed with ip_hash")
		}
		if luaUpstream(*u, stream) && Dynamic(srv.Address) {
			return invalid(f+".address", "use an IP address, localhost or a unix socket with discovery, sticky sessions, health checks or ewma")
		}
	}
	return nil
}

func (v validator) health(field string, h *Health, stream bool) error {
	if h == nil {
		return nil
	}
	if stream && (h.Path != "" || h.Host != "") {
		return invalid(field+".path", "stream sites check TCP connections only")
	}
	if h.Path != "" && (!strings.HasPrefix(h.Path, "/") || len(h.Path) > 255 || strings.ContainsFunc(h.Path, func(r rune) bool { return r <= ' ' || r == 0x7f })) {
		return invalid(field+".path", "must start with / and contain no spaces")
	}
	if h.Host != "" && (!hostname.Syntax(h.Host) || hostname.Wildcard(h.Host)) {
		return invalid(field+".host", "must be a host name")
	}
	switch {
	case h.Interval < 0 || h.Interval > 300:
		return invalid(field+".interval", "must be 1-300")
	case h.Timeout < 0 || h.Timeout > 60:
		return invalid(field+".timeout", "must be 1-60")
	case h.Fails < 0 || h.Fails > 10:
		return invalid(field+".fails", "must be 1-10")
	case h.Passes < 0 || h.Passes > 10:
		return invalid(field+".passes", "must be 1-10")
	}
	if d := h.Defaults(); d.Timeout > d.Interval {
		return invalid(field+".timeout", "must not exceed the interval")
	}
	return nil
}

func (v validator) address(field, addr string) error {
	if sock, ok := strings.CutPrefix(addr, "unix:"); ok {
		clean := path.Clean(sock)
		if clean != sock || path.Dir(clean) != v.upstreamsDir || !strings.HasSuffix(clean, ".sock") || !upNameRe.MatchString(strings.TrimSuffix(path.Base(clean), ".sock")) {
			return invalid(field, "unix sockets must be %s/<name>.sock", v.upstreamsDir)
		}
		if panelSocket(clean) {
			return invalid(field, "%s belongs to the panel", path.Base(clean))
		}
		return nil
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return invalid(field, "must be host:port")
	}
	if usesAddress(v.known, addr) {
		v.external = netip.Addr{}
	}
	p, err := strconv.Atoi(port)
	if err != nil || p < 1 || p > 65535 {
		return invalid(field, "invalid port")
	}
	if a, err := netip.ParseAddr(host); err == nil {
		if a.Zone() != "" {
			return invalid(field, "invalid host %q", host)
		}
		return v.target(field, []netip.Addr{a}, p)
	}
	if !hostname.Syntax(host) || hostname.Wildcard(host) {
		return invalid(field, "invalid host %q", host)
	}
	if numericHost(host) {
		return invalid(field, "%q reads as a shortened or numeric IP address; write the address in full", host)
	}
	if v.resolve != nil {
		addrs, err := v.resolve(host)
		if err != nil && slices.Contains(v.panelPorts, p) {
			return invalid(field, "%q does not resolve, so it cannot be told apart from the panel on port %d: %v", host, p, err)
		}
		if err := v.target(field, addrs, p); err != nil {
			return err
		}
	}
	if v.containers[strings.ToLower(host)] {
		return invalid(field, "%q is a container name, which the web server cannot resolve from the host network; pick the container from the list so it joins the upstream through Docker labels", host)
	}
	return nil
}

var numericLabelRe = regexp.MustCompile(`(?i)^(?:[0-9]+|0x[0-9a-f]*)$`)

func numericHost(host string) bool {
	return numericLabelRe.MatchString(host[strings.LastIndexByte(host, '.')+1:])
}

func usesAddress(list []Upstream, addr string) bool {
	return slices.ContainsFunc(list, func(u Upstream) bool {
		return slices.ContainsFunc(u.Servers, func(s Server) bool { return s.Address == addr })
	})
}

func (v validator) target(field string, addrs []netip.Addr, port int) error {
	for _, a := range addrs {
		a = a.Unmap()
		if a.IsLinkLocalUnicast() {
			return invalid(field, "%s is link-local, where cloud metadata services live", a)
		}
		if slices.Contains(v.panelPorts, port) && (a.IsLoopback() || a.IsUnspecified() || a == v.external || v.local != nil && v.local(a)) {
			return invalid(field, "port %d on this host is the panel; serve the panel through the web server in panel access instead", port)
		}
	}
	return nil
}

func validLocation(field string, l *Location, refUp func(string, string) error) error {
	if l.Match == "" {
		l.Match = "prefix"
	}
	switch l.Match {
	case "prefix", "exact":
		if !locPathRe().MatchString(l.Path) {
			return invalid(field+".path", "must start with / and contain only URL characters")
		}
		if l.Path == "/.ingrest" || strings.HasPrefix(l.Path, "/.ingrest/") {
			return invalid(field+".path", "/.ingrest/ is used by the web server")
		}
		if reservedRe.MatchString(l.Path) {
			return invalid(field+".path", "reserved for ACME challenges")
		}
	case "regex":
		if l.Path == "" || len(l.Path) > 256 || strings.ContainsAny(l.Path, "\r\n\x00") {
			return invalid(field+".path", "invalid regular expression")
		}
		if nginxconf.SetsVariables(l.Path) {
			return invalid(field+".path", "named groups are not allowed: nginx turns them into variables")
		}
	default:
		return invalid(field+".match", "must be prefix, exact or regex")
	}
	if l.Action != "proxy" && (l.HTTPS || l.Host != "" || l.StripPrefix) {
		return invalid(field+".action", "https, host and strip_prefix are proxy settings")
	}
	if l.Action != "inherit" && l.Access != nil {
		return invalid(field+".access", "own access rules belong to protected paths; write them in spec.raw for other routes")
	}
	switch l.Action {
	case "proxy", "fastcgi":
		if err := refUp(field+".upstream", l.Upstream); err != nil {
			return err
		}
		if err := validTuning(field, &l.ProxyTuning); err != nil {
			return err
		}
		if l.Action == "fastcgi" {
			if l.ScriptRoot == "" {
				l.ScriptRoot = "/var/www/html/public"
			}
			if clean := path.Clean(l.ScriptRoot); clean != l.ScriptRoot || !path.IsAbs(clean) || !rootRe().MatchString(clean) {
				return invalid(field+".script_root", "must be a clean absolute path")
			}
		}
		if l.Host != "" && !validHostHeader(l.Host) {
			return invalid(field+".host", "must be a host name, optionally with :port")
		}
		if l.StripPrefix && (l.Match != "prefix" || !strings.HasSuffix(l.Path, "/")) {
			return invalid(field+".strip_prefix", "only prefix paths ending in / can drop their prefix")
		}
	case "inherit":
	default:
		return invalid(field+".action", "must be proxy, fastcgi or inherit; write other locations in spec.raw")
	}
	return validSize(field+".max_body_size", l.MaxBodySize)
}

func validFront(sp *Spec) error {
	if !sp.Static.FrontController {
		return nil
	}
	if sp.Static.SPA {
		return invalid("spec.static.front_controller", "choose either the SPA fallback or the PHP front controller")
	}
	if sp.Custom != "" {
		return invalid("spec.static.front_controller", "custom sites keep their own server block: write the fallback there")
	}
	php := slices.ContainsFunc(sp.Locations, servesFront) || rawServesFront(sp.Raw)
	if !php {
		return invalid("spec.static.front_controller", "needs a PHP-FPM route that serves /index.php")
	}
	return nil
}

const frontScript = "/index.php"

func servesFront(l Location) bool {
	return l.Action == "fastcgi" && matchesFront(l.Match, l.Path)
}

func matchesFront(match, p string) bool {
	switch match {
	case "exact":
		return p == frontScript
	case "regex", "iregex":
		if match == "iregex" {
			p = "(?i)" + p
		}
		re, err := regexp.Compile(p)
		return err != nil || re.MatchString(frontScript)
	default:
		return strings.HasPrefix(frontScript, p)
	}
}

func rawServesFront(text string) bool {
	if !strings.Contains(text, "fastcgi_pass") {
		return false
	}
	f, err := nginxconf.ParseString(text)
	if err != nil {
		return false
	}
	found := false
	nginxconf.Walk(f.Nodes, func(n *nginxconf.Node) bool {
		if found || n.Name != "location" {
			return !found
		}
		match, p, ok := locationMatch(n.Values())
		if !ok || !matchesFront(match, p) {
			return false
		}
		found = passesFastCGI(n.Block)
		return !found
	})
	return found
}

func locationMatch(v []string) (match, p string, ok bool) {
	mods := map[string]string{"=": "exact", "~*": "iregex", "~": "regex", "^~": "prefix"}
	switch len(v) {
	case 2:
		match, ok = mods[v[0]]
		return match, v[1], ok
	case 1:
		for _, m := range []string{"=", "~*", "^~", "~"} {
			if rest, cut := strings.CutPrefix(v[0], m); cut {
				return mods[m], rest, rest != ""
			}
		}
		return "prefix", v[0], strings.HasPrefix(v[0], "/")
	}
	return "", "", false
}

func passesFastCGI(nodes []*nginxconf.Node) bool {
	for _, n := range nodes {
		if n.Name == "fastcgi_pass" || n.Name != "location" && passesFastCGI(n.Block) {
			return true
		}
	}
	return false
}

func validHostHeader(h string) bool {
	if host, port, err := net.SplitHostPort(h); err == nil {
		p, err := strconv.Atoi(port)
		return err == nil && p > 0 && p < 65536 && hostname.Syntax(host) && !hostname.Wildcard(host)
	}
	return hostname.Syntax(h) && !hostname.Wildcard(h)
}

func validRoot(field, root string) error {
	if root == "" {
		return nil
	}
	clean := path.Clean(root)
	if clean != root || path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") || !rootRe().MatchString("/"+clean) {
		return invalid(field, "must be a clean relative path inside the site directory")
	}
	return nil
}

func validURL(field, u string) error {
	if !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "/") {
		return invalid(field, "must be an absolute http(s) URL or a path")
	}
	if strings.ContainsAny(u, " \"'\\{};\t\r\n\x00") {
		return invalid(field, "contains forbidden characters")
	}
	return nil
}

func validSize(field, size string) error {
	if size != "" && !sizeRe.MatchString(size) {
		return invalid(field, "must be a number with an optional k, m or g suffix")
	}
	return nil
}

func validHeaders(field string, hs []Header) error {
	for i, h := range hs {
		if !headerRe.MatchString(h.Name) {
			return invalid(fmt.Sprintf("%s[%d].name", field, i), "invalid header name")
		}
		if strings.ContainsAny(h.Value, "\r\n\x00") || h.Value == "" {
			return invalid(fmt.Sprintf("%s[%d].value", field, i), "must be a non-empty single line")
		}
	}
	return nil
}

func validRaw(field, raw string, ctx nginxconf.Context) error {
	if raw == "" {
		return nil
	}
	if strings.ContainsRune(raw, 0) {
		return invalid(field, "contains NUL")
	}
	issues := edge.CheckConfig(raw, ctx)
	if len(issues) == 0 {
		return nil
	}
	msgs := make([]string, 0, 3)
	for _, i := range issues[:min(len(issues), 3)] {
		msgs = append(msgs, fmt.Sprintf("line %d: %s", i.Line, i.Message))
	}
	return invalid(field, "%s", strings.Join(msgs, "; "))
}

func IsPanelSite(name string) bool { return name == PanelSite || name == PublicSite }

func panelSocket(p string) bool {
	b := path.Base(p)
	return b == PanelSocket || b == PublicSocket
}
