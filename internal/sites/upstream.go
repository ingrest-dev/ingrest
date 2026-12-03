package sites

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

const (
	checkTimeout     = 3 * time.Second
	checkConcurrency = 16
	maxCheckTargets  = 4
)

const (
	HintMeshNoInterface = "mesh_no_interface"
	HintMeshDNS         = "mesh_dns"
	HintContainerName   = "container_name"
	HintMeshPeer        = "mesh_peer_unreachable"
	HintNoResolver      = "no_resolver"
	HintNoContainers    = "no_containers"
	HintUDP             = "udp"
	HintSocketAccess    = "socket_access"
)

var (
	meshRanges   = []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("fd7a:115c:a1e0::/48")}
	meshSuffixes = []string{".ts.net", ".netbird.cloud", ".netbird.selfhosted"}
	hints        = map[string]string{
		HintMeshNoInterface: "The address is in a private network range, but the host has no interface in it: the host is not in that network or its client runs in userspace mode without TUN.",
		HintMeshDNS:         "The resolver does not know private network names (often --accept-dns=false): use the IP address or switch the resolver, e.g. to MagicDNS 100.100.100.100.",
		HintContainerName:   "This is a container name; the web server runs in the host network and cannot resolve it. Pick the container from the list instead.",
		HintMeshPeer:        "The private network interface is up, but the peer does not answer: it is offline or not allowed by the network ACL.",
		HintNoResolver:      "No DNS resolver is configured for the web server: set one in the web server resolver settings.",
		HintNoContainers:    "No running container carries the discovery label for this upstream.",
		HintUDP:             "UDP upstreams cannot be checked with a TCP connection.",
		HintSocketAccess:    "The panel normally grants the workers access to sockets in this folder right after they appear. Check that the ingrest-edge-proxy service is running.",
	}
)

type UpstreamCheckIn struct {
	Site      string     `json:"site,omitempty" maxLength:"63" doc:"Site name, used to find containers for discovery upstreams"`
	Protocol  string     `json:"protocol,omitempty" enum:"tcp,udp" doc:"Default tcp"`
	Stream    bool       `json:"stream,omitempty" doc:"Upstreams belong to a stream site"`
	Upstreams []Upstream `json:"upstreams" maxItems:"20"`
}

type UpstreamCheck struct {
	Upstream  string   `json:"upstream"`
	Address   string   `json:"address"`
	Container string   `json:"container,omitempty" doc:"Container found by discovery labels"`
	Dynamic   bool     `json:"dynamic" doc:"A host name that the web server re-resolves at runtime"`
	Resolved  []string `json:"resolved,omitempty"`
	Status    string   `json:"status" enum:"ok,failed,skipped"`
	LatencyMS int64    `json:"latency_ms,omitempty"`
	Error     string   `json:"error,omitempty"`
	Hint      string   `json:"hint,omitempty" enum:"mesh_no_interface,mesh_dns,container_name,mesh_peer_unreachable,no_resolver,no_containers,udp,socket_access"`
	HintText  string   `json:"hint_text,omitempty"`
}

type Containers func(ctx context.Context) ([]engine.ContainerInfo, error)

type checker struct {
	upstreams string
	resolvers []string
	names     map[string]bool
	local     []netip.Addr
	lookup    func(ctx context.Context, resolver, host string) ([]netip.Addr, error)
	dial      func(ctx context.Context, network, addr string) error
	access    func(path string) error
}

func Dynamic(addr string) bool {
	if strings.HasPrefix(addr, "unix:") {
		return false
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	_, err = netip.ParseAddr(host)
	return err != nil && !strings.EqualFold(host, "localhost")
}

func inMesh(a netip.Addr) bool {
	a = a.Unmap()
	return slices.ContainsFunc(meshRanges, func(p netip.Prefix) bool { return p.Contains(a) })
}

func meshName(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	return slices.ContainsFunc(meshSuffixes, func(s string) bool { return strings.HasSuffix(host, s) })
}

func lookupVia(ctx context.Context, resolver, host string) ([]netip.Addr, error) {
	r := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, edge.ResolverAddr(resolver))
	}}
	return r.LookupNetIP(ctx, "ip", host)
}

func dialTCP(ctx context.Context, network, addr string) error {
	var d net.Dialer
	c, err := d.DialContext(ctx, network, addr)
	if err != nil {
		return err
	}
	return c.Close()
}

func localAddrs() []netip.Addr {
	addrs, _ := net.InterfaceAddrs()
	out := make([]netip.Addr, 0, len(addrs))
	for _, a := range addrs {
		if p, err := netip.ParsePrefix(a.String()); err == nil {
			out = append(out, p.Addr())
		}
	}
	return out
}

func containerNames(list []engine.ContainerInfo) map[string]bool {
	names := map[string]bool{}
	for _, c := range list {
		if c.HostNet {
			continue
		}
		for _, n := range c.DNSNames() {
			names[strings.ToLower(n)] = true
		}
	}
	return names
}

func discoveryLabel(stream bool, site, upstream string) string {
	return edge.DiscoveryLabel(stream, UpstreamName(site, upstream))
}

func (c *checker) hint(r *UpstreamCheck, code string) {
	r.Hint, r.HintText = code, hints[code]
}

func (c *checker) meshInterface() bool {
	return slices.ContainsFunc(c.local, inMesh)
}

func (c *checker) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	if strings.EqualFold(host, "localhost") {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	var errs []error
	for _, res := range c.resolvers {
		addrs, err := c.lookup(ctx, res, host)
		if err == nil && len(addrs) > 0 {
			return addrs, nil
		}
		errs = append(errs, err)
	}
	return nil, errors.Join(errs...)
}

func (c *checker) check(ctx context.Context, r *UpstreamCheck, network string) {
	if network == "udp" {
		r.Status = "skipped"
		c.hint(r, HintUDP)
		return
	}
	if sock, ok := strings.CutPrefix(r.Address, "unix:"); ok {
		if c.access != nil {
			if err := c.access(sock); err != nil {
				r.Status, r.Error = "failed", err.Error()
				c.hint(r, HintSocketAccess)
				return
			}
		}
		c.dialAll(ctx, r, "unix", []string{sock})
		return
	}
	host, port, err := net.SplitHostPort(r.Address)
	if err != nil {
		r.Status, r.Error = "failed", "must be host:port"
		return
	}
	var addrs []netip.Addr
	if a, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{a}
	} else {
		r.Dynamic = Dynamic(r.Address)
		if c.names[strings.ToLower(host)] {
			r.Status = "failed"
			c.hint(r, HintContainerName)
			return
		}
		if r.Dynamic && len(c.resolvers) == 0 {
			r.Status = "failed"
			c.hint(r, HintNoResolver)
			return
		}
		addrs, err = c.resolve(ctx, host)
		if err != nil {
			r.Status, r.Error = "failed", "cannot resolve "+host+": "+err.Error()
			if meshName(host) {
				c.hint(r, HintMeshDNS)
			}
			return
		}
	}
	targets := make([]string, 0, min(len(addrs), maxCheckTargets))
	for _, a := range addrs[:min(len(addrs), maxCheckTargets)] {
		if r.Dynamic {
			r.Resolved = append(r.Resolved, a.String())
		}
		targets = append(targets, net.JoinHostPort(a.String(), port))
	}
	c.dialAll(ctx, r, "tcp", targets)
	if r.Status == "failed" && slices.ContainsFunc(addrs, inMesh) {
		if c.meshInterface() {
			c.hint(r, HintMeshPeer)
		} else {
			c.hint(r, HintMeshNoInterface)
		}
	}
}

func (c *checker) dialAll(ctx context.Context, r *UpstreamCheck, network string, targets []string) {
	start := time.Now()
	var errs []string
	for _, t := range targets {
		dctx, cancel := context.WithTimeout(ctx, checkTimeout)
		err := c.dial(dctx, network, t)
		cancel()
		if err != nil {
			errs = append(errs, err.Error())
		}
	}
	r.LatencyMS = time.Since(start).Milliseconds()
	if len(errs) > 0 {
		r.Status, r.Error = "failed", strings.Join(errs, "; ")
		return
	}
	r.Status = "ok"
}

func (c *checker) discovery(list []engine.ContainerInfo, label string, up string) []UpstreamCheck {
	var out []UpstreamCheck
	for _, ct := range list {
		port, ok := ct.Labels[label]
		if !ok || !ct.Running {
			continue
		}
		r := UpstreamCheck{Upstream: up, Container: ct.Name}
		if ct.HostNet {
			r.Status, r.Error = "failed", "containers in the host network are not discovered; publish the port and add it as a server"
			out = append(out, r)
			continue
		}
		if !edge.ValidPort(port) {
			r.Status, r.Error = "failed", fmt.Sprintf("label %s has an invalid port %q", label, port)
			out = append(out, r)
			continue
		}
		ip := edge.ContainerAddr(ct)
		if ip == "" {
			r.Status, r.Error = "failed", "the container has no network address"
			out = append(out, r)
			continue
		}
		r.Address = net.JoinHostPort(ip, port)
		out = append(out, r)
	}
	if len(out) == 0 {
		r := UpstreamCheck{Upstream: up, Status: "skipped"}
		c.hint(&r, HintNoContainers)
		out = append(out, r)
	}
	return out
}

func (s *Service) SetContainers(fn Containers) { s.containers = fn }

func (s *Service) containerList(ctx context.Context) []engine.ContainerInfo {
	if s.containers == nil {
		return nil
	}
	list, err := s.containers(ctx)
	if err != nil {
		return nil
	}
	return list
}

func (s *Service) CheckUpstreams(ctx context.Context, in UpstreamCheckIn) ([]UpstreamCheck, error) {
	res, err := s.edge.Resolver(ctx)
	if err != nil {
		return nil, err
	}
	list := s.containerList(ctx)
	c := &checker{upstreams: s.edge.Paths().Upstreams, resolvers: res.Servers, names: containerNames(list), local: localAddrs(), lookup: lookupVia, dial: dialTCP}
	worker := s.edge.Worker()
	c.access = func(path string) error { return edge.WorkerCanConnect(path, worker) }
	return c.run(ctx, in, list), nil
}

func (c *checker) run(ctx context.Context, in UpstreamCheckIn, list []engine.ContainerInfo) []UpstreamCheck {
	network := "tcp"
	if in.Protocol == "udp" {
		network = "udp"
	}
	var out []UpstreamCheck
	for _, u := range in.Upstreams {
		for _, srv := range u.Servers {
			r := UpstreamCheck{Upstream: u.Name, Address: srv.Address}
			var fe *fielderr.Error
			if err := (validator{upstreamsDir: c.upstreams}).address("", srv.Address); errors.As(err, &fe) {
				r.Status, r.Error = "failed", fe.Msg
			}
			out = append(out, r)
		}
		if u.Discovery && in.Site != "" {
			out = append(out, c.discovery(list, discoveryLabel(in.Stream, in.Site, u.Name), u.Name)...)
		}
	}
	sem := make(chan struct{}, checkConcurrency)
	var wg sync.WaitGroup
	for i := range out {
		if out[i].Status != "" {
			continue
		}
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			c.check(ctx, &out[i], network)
		})
	}
	wg.Wait()
	if out == nil {
		out = []UpstreamCheck{}
	}
	return out
}

type UpstreamContainerPort struct {
	Port      int    `json:"port"`
	Protocol  string `json:"protocol"`
	Published int    `json:"published,omitempty" doc:"Host port the container port is published on"`
	Address   string `json:"address,omitempty" doc:"Upstream server address that works without labels, when the port is published"`
}

type UpstreamContainer struct {
	ID           string                  `json:"id"`
	Runtime      string                  `json:"runtime"`
	Discoverable bool                    `json:"discoverable" doc:"Runs in the runtime the web server discovers containers from, so discovery labels work"`
	Name         string                  `json:"name"`
	Image        string                  `json:"image"`
	State        string                  `json:"state"`
	Running      bool                    `json:"running"`
	HostNetwork  bool                    `json:"host_network"`
	Networks     []string                `json:"networks"`
	Ports        []UpstreamContainerPort `json:"ports"`
	Upstreams    []string                `json:"upstreams" doc:"Upstreams this container joins through discovery labels"`
}

func upstreamLabel(key string) (string, bool) {
	for _, kind := range []string{"ingrest.http.upstreams.", "ingrest.stream.upstreams."} {
		if rest, ok := strings.CutPrefix(key, kind); ok {
			if name, ok := strings.CutSuffix(rest, ".port"); ok && name != "" {
				return name, true
			}
		}
	}
	return "", false
}

func (s *Service) UpstreamContainers(ctx context.Context) ([]UpstreamContainer, error) {
	if s.containers == nil {
		return []UpstreamContainer{}, nil
	}
	list, err := s.containers(ctx)
	if err != nil {
		return nil, err
	}
	kind := s.discoveryKind(ctx)
	out := make([]UpstreamContainer, 0, len(list))
	for _, c := range list {
		if c.Name == edge.ContainerName {
			continue
		}
		uc := UpstreamContainer{ID: c.ID[:min(12, len(c.ID))], Runtime: string(c.Runtime), Discoverable: c.Runtime == kind, Name: c.Name, Image: c.Image, State: c.State, Running: c.Running, HostNetwork: c.HostNet, Networks: []string{}, Ports: []UpstreamContainerPort{}, Upstreams: []string{}}
		for _, n := range c.Networks {
			uc.Networks = append(uc.Networks, n.Name)
		}
		seen := map[string]int{}
		for _, p := range c.Ports {
			key := fmt.Sprintf("%d/%s", p.Private, p.Protocol)
			i, ok := seen[key]
			if !ok {
				uc.Ports = append(uc.Ports, UpstreamContainerPort{Port: p.Private, Protocol: p.Protocol})
				i = len(uc.Ports) - 1
				seen[key] = i
			}
			if p.Public == 0 || uc.Ports[i].Address != "" {
				continue
			}
			host := "127.0.0.1"
			if a, err := netip.ParseAddr(p.IP); err == nil && !a.IsUnspecified() {
				host = a.String()
			} else if err == nil && a.Is6() {
				host = "::1"
			}
			uc.Ports[i].Published = p.Public
			uc.Ports[i].Address = net.JoinHostPort(host, strconv.Itoa(p.Public))
		}
		slices.SortFunc(uc.Ports, func(a, b UpstreamContainerPort) int { return a.Port - b.Port })
		for key := range c.Labels {
			if name, ok := upstreamLabel(key); ok {
				uc.Upstreams = append(uc.Upstreams, name)
			}
		}
		slices.Sort(uc.Upstreams)
		out = append(out, uc)
	}
	slices.SortFunc(out, func(a, b UpstreamContainer) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

func (s *Service) discoveryKind(ctx context.Context) engine.Kind {
	if s.edge == nil {
		return ""
	}
	kind, _ := s.edge.DiscoveryRuntime(ctx)
	return kind
}

var rawSocketRe = regexp.MustCompile(`unix:(/[^\s;:"']+)`)

func rawSocket(text string) bool {
	for _, m := range rawSocketRe.FindAllStringSubmatch(text, -1) {
		if !panelSocket(m[1]) {
			return true
		}
	}
	return false
}

func NeedsEdgeProxy(list []Site) bool {
	for _, site := range list {
		if !site.Enabled || IsPanelSite(site.Name) {
			continue
		}
		if rawSocket(site.Spec.Raw) || rawSocket(site.Spec.Custom) {
			return true
		}
		for _, u := range site.Spec.Upstreams {
			if u.Discovery {
				return true
			}
			for _, srv := range u.Servers {
				if strings.HasPrefix(srv.Address, "unix:") && !panelSocket(srv.Address) {
					return true
				}
			}
		}
	}
	return false
}
