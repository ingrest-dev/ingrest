package egress

import (
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/resolver"
)

const (
	settingsKey = "egress"
	Unit        = "ingrest-dns.service"
	UnitPath    = "/etc/systemd/system/" + Unit
	RunDir      = "/run/ingrest-dns"
	Control     = RunDir + "/control.sock"
	ResolvedDir = "/etc/systemd/resolved.conf.d"
	ResolvedCfg = ResolvedDir + "/zz-ingrest.conf"
	ResolvedOld = ResolvedDir + "/60-ingrest.conf"
	ResolvConf  = "/etc/resolv.conf"
	SysctlFile  = "/etc/sysctl.d/60-ingrest-egress.conf"
	AcctPath    = "/proc/sys/net/netfilter/nf_conntrack_acct"

	DefaultSubnet = "10.253.0.0/24"

	JobDNS     = "egress.dns"
	JobConn    = "egress.connections"
	JobRestart = "egress.restart"

	AgentOff = "off"

	MagicDNS          = "100.100.100.100"
	WorkloadHost      = resolver.WorkloadHost
	WorkloadUnknown   = resolver.WorkloadUnknown
	prefixRootless    = "rootless:"
	prefixContainer   = "container:"
	prefixStack       = "stack:"
	minRetention      = 1
	maxRetention      = 365
	defaultRetention  = 30
	defaultLearnDays  = 7
	maxUpstreams      = 8
	maxWorkloadLength = 200
	maxCacheSize      = 100000
)

var (
	ErrInvalid  = errors.New("invalid request")
	ErrNotFound = errors.New("not found")
	ErrDisabled = errors.New("feature is off")

	defaultFallback  = []string{"9.9.9.9", "1.1.1.1"}
	defaultBootstrap = []string{"9.9.9.9", "1.1.1.1"}
	resolvedStub     = []netip.Addr{netip.MustParseAddr("127.0.0.53"), netip.MustParseAddr("127.0.0.54")}
)

func invalid(field, format string, args ...any) error {
	return fielderr.New(ErrInvalid, field, format, args...)
}

type OutboundDNSSettings struct {
	Upstreams  []string           `json:"upstreams" maxItems:"8" doc:"In order. Plain IP, tls://, https:// or quic://"`
	Fallback   []string           `json:"fallback" maxItems:"8" minItems:"1" doc:"Plain servers tried when all upstreams fail"`
	Bootstrap  []string           `json:"bootstrap" maxItems:"8" minItems:"1" doc:"Plain servers that resolve upstream host names"`
	Routes     []OutboundDNSRoute `json:"routes,omitempty" maxItems:"16" doc:"Names under a domain go only to its servers, for example a tailnet to MagicDNS"`
	Cache      bool               `json:"cache"`
	CacheSize  int                `json:"cache_size" minimum:"100" maximum:"100000"`
	StaleHours int                `json:"stale_hours" minimum:"0" maximum:"168" doc:"How long expired answers may be served while upstreams are down"`
	LogRaw     bool               `json:"log_raw" doc:"Keep the last raw queries in memory for the live view"`
	Retention  int                `json:"retention_days" minimum:"1" maximum:"365"`
}

type OutboundDNSRoute struct {
	Domain    string   `json:"domain" maxLength:"253" doc:"The domain and every name under it"`
	Upstreams []string `json:"upstreams" minItems:"1" maxItems:"4" doc:"Plain IP, tls://, https:// or quic://"`
}

type OutboundConnSettings struct {
	Retention int `json:"retention_days" minimum:"1" maximum:"365"`
	LearnDays int `json:"learn_days" minimum:"0" maximum:"90" doc:"New destinations of a workload raise no alerts during this period"`
}

type dnsState struct {
	Enabled     bool                `json:"enabled"`
	Passthrough bool                `json:"passthrough"`
	Subnet      string              `json:"subnet"`
	Host        bool                `json:"host"`
	PrevDocker  []string            `json:"prev_docker"`
	PrevUsers   map[string][]string `json:"prev_users"`
	Users       map[string]string   `json:"users"`
	Stale       map[string]string   `json:"stale,omitempty"`
	Enabling    *enabling           `json:"enabling,omitempty"`
}

type enabling struct {
	Subnet      string              `json:"subnet"`
	Restart     bool                `json:"restart"`
	RestartRoot bool                `json:"restart_root"`
	PrevDocker  []string            `json:"prev_docker"`
	PrevUsers   map[string][]string `json:"prev_users"`
}

type connState struct {
	Enabled  bool `json:"enabled"`
	PrevAcct int  `json:"prev_acct,omitempty"`
}

type stored struct {
	DNS       dnsState             `json:"dns"`
	Conn      connState            `json:"conn"`
	DNSConfig OutboundDNSSettings  `json:"dns_settings"`
	ConnCfg   OutboundConnSettings `json:"conn_settings"`
}

func defaults() stored {
	return stored{
		DNSConfig: OutboundDNSSettings{Upstreams: []string{}, Fallback: slices.Clone(defaultFallback), Bootstrap: slices.Clone(defaultBootstrap), Cache: true, CacheSize: resolver.DefaultCacheSize, StaleHours: 24, Retention: defaultRetention},
		ConnCfg:   OutboundConnSettings{Retention: defaultRetention, LearnDays: defaultLearnDays},
	}
}

var zonePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,15}$`)

var routeDomain = regexp.MustCompile(`^[a-z0-9_-]+(\.[a-z0-9_-]+)*$`)

func tailnetRoute(routes []OutboundDNSRoute, suffix string) []OutboundDNSRoute {
	if suffix == "" || slices.ContainsFunc(routes, func(r OutboundDNSRoute) bool { return r.Domain == suffix }) {
		return routes
	}
	return append(routes, OutboundDNSRoute{Domain: suffix, Upstreams: []string{MagicDNS}})
}

func validUpstream(s string) bool {
	if a, err := netip.ParseAddrPort(s); err == nil {
		return a.IsValid() && validZone(a.Addr().Zone())
	}
	if plainIP(s) {
		return true
	}
	for _, p := range []string{"tls://", "https://", "quic://", "tcp://", "udp://"} {
		if rest, ok := strings.CutPrefix(s, p); ok {
			return rest != "" && utf8.ValidString(rest) && !strings.ContainsFunc(rest, func(r rune) bool { return !unicode.IsGraphic(r) || r == ' ' || strings.ContainsRune("\"'\\", r) }) && resolver.CheckUpstream(s) == nil
		}
	}
	return false
}

func plainIP(s string) bool {
	a, err := netip.ParseAddr(s)
	return err == nil && validZone(a.Zone())
}

func validZone(z string) bool { return z == "" || zonePattern.MatchString(z) }

func (d *OutboundDNSSettings) normalize() error {
	if len(d.Upstreams) == 0 {
		return invalid("upstreams", "at least one upstream is required")
	}
	if len(d.Upstreams) > maxUpstreams {
		return invalid("upstreams", "at most %d upstreams", maxUpstreams)
	}
	for i, u := range d.Upstreams {
		d.Upstreams[i] = strings.TrimSpace(u)
		if !validUpstream(d.Upstreams[i]) {
			return invalid(fmt.Sprintf("upstreams[%d]", i), "%q is not an IP or a tls://, https:// or quic:// address", u)
		}
	}
	if len(d.Fallback) == 0 {
		return invalid("fallback", "at least one fallback server is required")
	}
	for i, u := range d.Fallback {
		d.Fallback[i] = strings.TrimSpace(u)
		if !plainIP(d.Fallback[i]) {
			return invalid(fmt.Sprintf("fallback[%d]", i), "%q must be a plain IP address", u)
		}
	}
	if len(d.Bootstrap) == 0 {
		return invalid("bootstrap", "at least one bootstrap server is required")
	}
	for i, u := range d.Bootstrap {
		d.Bootstrap[i] = strings.TrimSpace(u)
		if !plainIP(d.Bootstrap[i]) {
			return invalid(fmt.Sprintf("bootstrap[%d]", i), "%q must be a plain IP address", u)
		}
	}
	if d.Routes == nil {
		d.Routes = []OutboundDNSRoute{}
	}
	seen := map[string]bool{}
	for i := range d.Routes {
		r := &d.Routes[i]
		r.Domain = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(r.Domain)), ".")
		field := fmt.Sprintf("routes[%d]", i)
		if !routeDomain.MatchString(r.Domain) {
			return invalid(field+".domain", "%q is not a domain", r.Domain)
		}
		if seen[r.Domain] {
			return invalid(field+".domain", "%s is listed twice", r.Domain)
		}
		seen[r.Domain] = true
		if len(r.Upstreams) == 0 {
			return invalid(field+".upstreams", "at least one server is required")
		}
		for j, u := range r.Upstreams {
			r.Upstreams[j] = strings.TrimSpace(u)
			if !validUpstream(r.Upstreams[j]) {
				return invalid(fmt.Sprintf("%s.upstreams[%d]", field, j), "%q is not an IP or a tls://, https:// or quic:// address", u)
			}
		}
	}
	if d.Retention < minRetention || d.Retention > maxRetention {
		return invalid("retention_days", "must be between %d and %d", minRetention, maxRetention)
	}
	return nil
}

func (c *OutboundConnSettings) normalize() error {
	if c.Retention < minRetention || c.Retention > maxRetention {
		return invalid("retention_days", "must be between %d and %d", minRetention, maxRetention)
	}
	if c.LearnDays > c.Retention {
		return invalid("learn_days", "must not exceed the retention of %d days", c.Retention)
	}
	return nil
}

func upstreamAddr(u string) (netip.Addr, bool) {
	u = strings.TrimPrefix(strings.TrimPrefix(u, "udp://"), "tcp://")
	if a, err := netip.ParseAddrPort(u); err == nil {
		return a.Addr().Unmap(), true
	}
	a, err := netip.ParseAddr(u)
	return a.Unmap(), err == nil
}

func loopsBack(u string, p netip.Prefix, host bool) bool {
	a, ok := upstreamAddr(u)
	if !ok {
		return false
	}
	return p.Contains(a) || (host && slices.Contains(resolvedStub, a))
}

func (d *OutboundDNSSettings) checkLoops(p netip.Prefix, host bool) error {
	for i, r := range d.Routes {
		for j, u := range r.Upstreams {
			if loopsBack(u, p, host) {
				return invalid(fmt.Sprintf("routes[%d].upstreams[%d]", i, j), "%s leads back to the resolver itself", u)
			}
		}
	}
	for field, list := range map[string][]string{"upstreams": d.Upstreams, "fallback": d.Fallback, "bootstrap": d.Bootstrap} {
		for i, u := range list {
			if loopsBack(u, p, host) {
				return invalid(fmt.Sprintf("%s[%d]", field, i), "%s leads back to the resolver itself", u)
			}
		}
	}
	return nil
}

func parseSubnet(s string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(strings.TrimSpace(s))
	if err != nil {
		return p, invalid("subnet", "%q is not a subnet", s)
	}
	p = p.Masked()
	if !p.Addr().Is4() || p.Bits() < 16 || p.Bits() > 28 {
		return p, invalid("subnet", "use an IPv4 subnet between /16 and /28")
	}
	if !p.Addr().IsPrivate() {
		return p, invalid("subnet", "%s is not a private range", p)
	}
	return p, nil
}

func (d dnsState) resolverAddr() (netip.Addr, error) {
	p, err := parseSubnet(d.Subnet)
	if err != nil {
		return netip.Addr{}, err
	}
	return nthAddr(p, 1), nil
}

func nthAddr(p netip.Prefix, n int) netip.Addr {
	a := p.Addr()
	for range n {
		a = a.Next()
	}
	return a
}

type OutboundPlanItem struct {
	Code string   `json:"code" doc:"Message code"`
	Args []string `json:"args" doc:"Message arguments"`
}

type OutboundPlan struct {
	Feature     string             `json:"feature" enum:"dns,connections"`
	Enable      bool               `json:"enable"`
	Changes     []OutboundPlanItem `json:"changes"`
	Conflicts   []OutboundPlanItem `json:"conflicts" doc:"Things to know before applying"`
	Blockers    []OutboundPlanItem `json:"blockers" doc:"Reasons this cannot be applied"`
	Restart     []string           `json:"restart" doc:"Containers that pick the change up only after a restart"`
	Daemons     []string           `json:"daemons" doc:"Docker daemons that restart only if restart is requested"`
	LiveRestore bool               `json:"live_restore" doc:"Docker keeps containers running across a daemon restart, so it restarts without being asked and containers need their own restart"`
	Subnet      string             `json:"subnet,omitempty"`
	Address     string             `json:"address,omitempty"`
	Upstreams   []string           `json:"upstreams,omitempty" doc:"Upstreams that will be used"`
	HostDNS     string             `json:"host_dns" enum:"resolved,other" doc:"How this host resolves names: systemd-resolved can be pointed at the resolver"`
}

type OutboundPrereq struct {
	DNS         string `json:"dns,omitempty" doc:"Why DNS cannot be enabled"`
	Connections string `json:"connections,omitempty" enum:"agent," doc:"Why connection tracking cannot be enabled: agent means runtime security is off"`
}

type OutboundContainer struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Runtime  string `json:"runtime"`
	Workload string `json:"workload"`
}

type OutboundDNSStatus struct {
	Enabled     bool                      `json:"enabled"`
	Passthrough bool                      `json:"passthrough" doc:"Turned off, but running containers still point at the resolver"`
	Running     bool                      `json:"running"`
	Subnet      string                    `json:"subnet,omitempty"`
	Address     string                    `json:"address,omitempty"`
	Host        bool                      `json:"host" doc:"This host uses the resolver too"`
	Users       map[string]string         `json:"users" doc:"Resolver address of each rootless user"`
	Since       *time.Time                `json:"since,omitempty"`
	Totals      resolver.ResolverTotals   `json:"totals" doc:"Counters since the resolver started"`
	CacheSize   int                       `json:"cache_size"`
	Upstreams   []resolver.UpstreamStatus `json:"upstreams"`
	Tailnet     string                    `json:"tailnet,omitempty" doc:"MagicDNS domain of the tailnet this node is in"`
	Stale       []string                  `json:"stale_daemons" doc:"Docker daemons that still hand out the previous DNS server because they have not restarted"`
	Pending     []OutboundContainer       `json:"pending" doc:"Running containers that have not picked the resolver up, or that still use it after DNS was turned off"`
	Settings    OutboundDNSSettings       `json:"settings"`
}

type OutboundConnStatus struct {
	Enabled   bool                 `json:"enabled"`
	Agent     string               `json:"agent" enum:"running,down,off" doc:"State of the runtime security agent that reports connections"`
	Events    int64                `json:"events" doc:"Outbound connections reported since the panel started"`
	LastEvent *time.Time           `json:"last_event,omitempty"`
	Settings  OutboundConnSettings `json:"settings"`
}

type OutboundStatus struct {
	DNS         OutboundDNSStatus  `json:"dns"`
	Connections OutboundConnStatus `json:"connections"`
	Prereq      OutboundPrereq     `json:"prereq"`
}

type OutboundDestination struct {
	ID        string    `json:"id"`
	Workload  string    `json:"workload"`
	Binary    string    `json:"binary,omitempty" doc:"Program that connected"`
	Host      string    `json:"host,omitempty" doc:"Domain name from DNS; empty for a direct IP connection"`
	Uncertain bool      `json:"uncertain,omitempty" doc:"The name comes from another workload"`
	IP        string    `json:"ip"`
	Port      int       `json:"port"`
	Proto     string    `json:"proto" enum:"tcp,udp"`
	ASN       int       `json:"asn,omitempty"`
	Org       string    `json:"org,omitempty"`
	Country   string    `json:"country,omitempty"`
	Category  string    `json:"category,omitempty" enum:"telemetry,cdn,payments,mining,bad,cloud,"`
	Conns     int64     `json:"conns" doc:"Connections; repeats of one process to one address count once a minute"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
}

type OutboundName struct {
	ID        string    `json:"id"`
	Workload  string    `json:"workload"`
	Name      string    `json:"name" doc:"* sums the names above the limit of new names per workload and hour"`
	Category  string    `json:"category,omitempty" enum:"telemetry,cdn,payments,mining,bad,cloud,"`
	Queries   int64     `json:"queries"`
	NXDomain  int64     `json:"nxdomain"`
	ServFail  int64     `json:"servfail"`
	Blocked   int64     `json:"blocked"`
	Cached    int64     `json:"cached"`
	LatencyMs float64   `json:"latency_ms" doc:"Average"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
}

type OutboundWorkloadStat struct {
	Workload string `json:"workload"`
	Conns    int64  `json:"conns"`
	Queries  int64  `json:"queries"`
	NXDomain int64  `json:"nxdomain"`
	ServFail int64  `json:"servfail"`
	Blocked  int64  `json:"blocked"`
	Cached   int64  `json:"cached"`
}

type OutboundHourStat struct {
	Hour     time.Time `json:"hour"`
	Conns    int64     `json:"conns"`
	Queries  int64     `json:"queries"`
	NXDomain int64     `json:"nxdomain"`
	ServFail int64     `json:"servfail"`
	Blocked  int64     `json:"blocked"`
	Cached   int64     `json:"cached"`
}

type OutboundSummary struct {
	Workloads []OutboundWorkloadStat `json:"workloads"`
	Hours     []OutboundHourStat     `json:"hours"`
}
