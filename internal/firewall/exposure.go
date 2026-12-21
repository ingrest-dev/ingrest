package firewall

import (
	"bufio"
	"context"
	"encoding/hex"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/engine"
)

const (
	StatusPublic     = "public"
	StatusRestricted = "restricted"
	StatusBlocked    = "blocked"
	StatusLocal      = "local"
)

type Exposure struct {
	Protocol  string           `json:"protocol" enum:"tcp,udp"`
	Port      int              `json:"port"`
	Addresses []string         `json:"addresses" doc:"Bound addresses"`
	Listeners []ExposureListen `json:"listeners" doc:"Where the port listens: each bound address with its families and interfaces"`
	Process   string           `json:"process,omitempty"`
	PID       int              `json:"pid,omitempty" doc:"Lowest process id holding the socket; systemd (1) only when no other process does"`
	Unit      string           `json:"unit,omitempty" doc:"systemd unit of that process, from its cgroup"`
	Container string           `json:"container,omitempty"`
	Target    string           `json:"target,omitempty" doc:"Container port the host port forwards to"`
	Status    string           `json:"status" enum:"public,restricted,blocked,local" doc:"Reachability from an arbitrary outside address under the active rules, the most open of families"`
	Via       string           `json:"via" doc:"What decided the status: disabled, rule id, essential, replication, policy or bind"`
	Families  []FamilyExposure `json:"families" doc:"Reachability per address family the port is bound on"`
}

type ExposureListen struct {
	Address    string   `json:"address"`
	Families   []string `json:"families" doc:"Families the socket accepts: a :: socket without IPV6_V6ONLY takes IPv4 too" enum:"ipv4,ipv6"`
	Interfaces []string `json:"interfaces" doc:"Interfaces holding the address; empty for a wildcard address, which listens on all of them"`
}

type FamilyExposure struct {
	Family string `json:"family" enum:"ipv4,ipv6"`
	Status string `json:"status" enum:"public,restricted,blocked,local"`
	Via    string `json:"via" doc:"What decided the status: disabled, rule id, essential, replication, policy or bind"`
}

var statusRank = map[string]int{StatusPublic: 0, StatusRestricted: 1, StatusBlocked: 2, StatusLocal: 3}

type socket struct {
	proto string
	addr  netip.Addr
	port  int
	inode string
}

func parseProcNet(path, proto string) ([]socket, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	want := "0A"
	if proto == "udp" {
		want = "07"
	}
	var out []socket
	sc := bufio.NewScanner(f)
	sc.Scan()
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 10 || fields[3] != want {
			continue
		}
		if proto == "udp" && !strings.HasSuffix(fields[2], ":0000") {
			continue
		}
		hostHex, portHex, ok := strings.Cut(fields[1], ":")
		if !ok {
			continue
		}
		port, err := strconv.ParseUint(portHex, 16, 16)
		if err != nil {
			continue
		}
		addr, ok := decodeAddr(hostHex)
		if !ok {
			continue
		}
		out = append(out, socket{proto: proto, addr: addr, port: int(port), inode: fields[9]})
	}
	return out, sc.Err()
}

func decodeAddr(h string) (netip.Addr, bool) {
	raw, err := hex.DecodeString(h)
	if err != nil || (len(raw) != 4 && len(raw) != 16) {
		return netip.Addr{}, false
	}
	for i := 0; i < len(raw); i += 4 {
		raw[i], raw[i+1], raw[i+2], raw[i+3] = raw[i+3], raw[i+2], raw[i+1], raw[i]
	}
	a, ok := netip.AddrFromSlice(raw)
	return a.Unmap(), ok
}

type sockOwner struct {
	comm string
	pid  int
	unit string
}

func socketOwners(proc string) map[string]sockOwner {
	owners := map[string]sockOwner{}
	dirs, _ := filepath.Glob(filepath.Join(proc, "[0-9]*"))
	pids := make([]int, 0, len(dirs))
	for _, d := range dirs {
		if n, err := strconv.Atoi(filepath.Base(d)); err == nil {
			pids = append(pids, n)
		}
	}
	slices.SortFunc(pids, func(a, b int) int { return cmpOwner(a, b) })
	for _, pid := range pids {
		dir := filepath.Join(proc, strconv.Itoa(pid))
		fds, err := os.ReadDir(filepath.Join(dir, "fd"))
		if err != nil {
			continue
		}
		var own *sockOwner
		for _, fd := range fds {
			link, err := os.Readlink(filepath.Join(dir, "fd", fd.Name()))
			if err != nil || !strings.HasPrefix(link, "socket:[") {
				continue
			}
			inode := strings.TrimSuffix(strings.TrimPrefix(link, "socket:["), "]")
			if _, seen := owners[inode]; seen {
				continue
			}
			if own == nil {
				b, _ := os.ReadFile(filepath.Join(dir, "comm"))
				own = &sockOwner{comm: strings.TrimSpace(string(b)), pid: pid, unit: cgroupUnit(filepath.Join(dir, "cgroup"))}
			}
			owners[inode] = *own
		}
	}
	return owners
}

func cmpOwner(a, b int) int {
	switch {
	case a == b:
		return 0
	case a == 1:
		return 1
	case b == 1:
		return -1
	}
	return a - b
}

func cgroupUnit(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var unit string
	for line := range strings.Lines(string(b)) {
		_, cg, ok := strings.Cut(strings.TrimSpace(line), "::")
		if !ok {
			continue
		}
		for part := range strings.SplitSeq(cg, "/") {
			if strings.HasSuffix(part, ".service") || strings.HasSuffix(part, ".scope") && !strings.HasSuffix(unit, ".service") {
				unit = part
			}
		}
	}
	return unit
}

func hostSockets() ([]socket, error) { return listeners("/proc") }

func listeners(proc string) ([]socket, error) {
	var all []socket
	for _, src := range []struct{ file, proto string }{{"tcp", "tcp"}, {"tcp6", "tcp"}, {"udp", "udp"}, {"udp6", "udp"}} {
		list, err := parseProcNet(filepath.Join(proc, "net", src.file), src.proto)
		if err != nil {
			return nil, err
		}
		all = append(all, list...)
	}
	return all, nil
}

func portMatches(r Rule, proto string, port int) bool {
	if r.Protocol != "any" && r.Protocol != proto {
		return false
	}
	ranges, _ := parsePorts(r.Ports)
	if len(ranges) == 0 {
		return true
	}
	return slices.ContainsFunc(ranges, func(p portRange) bool { return p.contains(port) })
}

func sourcesIn(r Rule, v6 bool) bool {
	return len(r.Sources) == 0 || r.Action == "only" || familySources(r, v6)
}

func familySources(r Rule, v6 bool) bool {
	return slices.ContainsFunc(r.Sources, func(s string) bool { return strings.HasPrefix(s, "@") || isV6(s) == v6 })
}

func evaluate(cfg Config, ess []Port, family, proto string, port int, forward bool) (string, string) {
	if !cfg.Enabled || (forward && !cfg.Containers) {
		return StatusPublic, "disabled"
	}
	v6 := family == FamilyIPv6
	partial := false
	for _, r := range cfg.Rules {
		if r.Disabled || !portMatches(r, proto, port) || !r.matchesFamily(v6) || !sourcesIn(r, v6) {
			continue
		}
		if r.Action == "only" && r.Interface == "" {
			if !familySources(r, v6) {
				return StatusBlocked, r.ID
			}
			return StatusRestricted, r.ID
		}
		if len(r.Sources) > 0 || r.Interface != "" {
			if r.Action == "accept" || r.Action == "only" {
				partial = true
			}
			continue
		}
		if r.Action == "accept" {
			return StatusPublic, r.ID
		}
		if partial {
			return StatusRestricted, r.ID
		}
		return StatusBlocked, r.ID
	}
	if i := slices.IndexFunc(ess, func(p Port) bool { return p.Protocol == proto && p.Port == port }); !forward && i >= 0 {
		if ess[i].limited() {
			return StatusRestricted, "essential"
		}
		return StatusPublic, "essential"
	}
	if cfg.Policy == "accept" {
		return StatusPublic, "policy"
	}
	if partial {
		return StatusRestricted, "policy"
	}
	return StatusBlocked, "policy"
}

func (s *Service) Exposure(ctx context.Context) ([]Exposure, error) {
	confirmed, pending, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	cfg := effective(confirmed, pending)
	ess, err := s.essentials(ctx)
	if err != nil {
		return nil, err
	}
	ess = withAccess(ess, cfg)
	socks, err := s.sockets()
	if err != nil {
		return nil, err
	}
	owners := socketOwners("/proc")
	diag, _ := diagSockets()
	out := buildExposure(cfg, ess, socks, owners, diag, bindV6Only("/proc"), s.published(ctx), loadHostIfaces().find)
	peerExposure(out, cfg, s.peerPorts(ctx))
	return out, nil
}

type publishedPort struct {
	engine.PublishedPort
	rootless bool
}

func (s *Service) published(ctx context.Context) []publishedPort {
	var runtimes []engine.Runtime
	if s.env.Runtimes != nil {
		runtimes = s.env.Runtimes(ctx)
	}
	var out []publishedPort
	for _, rt := range runtimes {
		pl, ok := rt.(engine.PortLister)
		if !ok {
			continue
		}
		ports, err := pl.PublishedPorts(ctx)
		if err != nil {
			continue
		}
		for _, p := range ports {
			out = append(out, publishedPort{p, rt.User() != ""})
		}
	}
	return out
}

type bound struct{ seen, open bool }

func (b *bound) add(loopback bool) {
	b.seen = true
	if !loopback {
		b.open = true
	}
}

func buildExposure(cfg Config, ess []Port, socks []socket, owners map[string]sockOwner, diag map[string]sockDiag, v6default bool, published []publishedPort, ifaces func(netip.Addr, uint32) []string) []Exposure {
	type key struct {
		proto string
		port  int
	}
	type entry struct {
		e      *Exposure
		v4, v6 bound
		direct bool
	}
	byKey := map[key]*entry{}
	var order []key
	get := func(k key) *entry {
		if e, ok := byKey[k]; ok {
			return e
		}
		e := &entry{e: &Exposure{Protocol: k.proto, Port: k.port, Addresses: []string{}, Listeners: []ExposureListen{}}}
		byKey[k] = e
		order = append(order, k)
		return e
	}
	addAddr := func(e *Exposure, addr string, ifindex uint32, families ...string) {
		if !slices.Contains(e.Addresses, addr) {
			e.Addresses = append(e.Addresses, addr)
		}
		i := slices.IndexFunc(e.Listeners, func(l ExposureListen) bool { return l.Address == addr })
		if i < 0 {
			l := ExposureListen{Address: addr, Families: []string{}, Interfaces: []string{}}
			if a, err := netip.ParseAddr(addr); err == nil && ifaces != nil {
				l.Interfaces = ifaces(a, ifindex)
			}
			e.Listeners = append(e.Listeners, l)
			i = len(e.Listeners) - 1
		}
		for _, f := range families {
			if !slices.Contains(e.Listeners[i].Families, f) {
				e.Listeners[i].Families = append(e.Listeners[i].Families, f)
			}
		}
	}
	for _, sk := range socks {
		en := get(key{sk.proto, sk.port})
		if o := owners[sk.inode]; o.comm != "" && (en.e.Process == "" || cmpOwner(o.pid, en.e.PID) < 0) {
			en.e.Process, en.e.PID, en.e.Unit = o.comm, o.pid, o.unit
		}
		d := diag[sk.inode]
		if sk.addr.Is4() {
			addAddr(en.e, sk.addr.String(), d.ifindex, FamilyIPv4)
			en.v4.add(sk.addr.IsLoopback())
			continue
		}
		en.v6.add(sk.addr.IsLoopback())
		only := d.v6only
		if !d.known {
			only = v6default
		}
		if sk.addr.IsUnspecified() && !only {
			en.v4.add(false)
			addAddr(en.e, sk.addr.String(), d.ifindex, FamilyIPv4, FamilyIPv6)
			continue
		}
		addAddr(en.e, sk.addr.String(), d.ifindex, FamilyIPv6)
	}
	for _, p := range published {
		en := get(key{p.Protocol, p.HostPort})
		en.e.Container = p.Container
		en.direct = p.rootless
		en.e.Target = fmt.Sprintf("%d/%s", p.ContainerPort, p.Protocol)
		ip := p.IP
		if ip == "" {
			ip = "0.0.0.0"
		}
		a, err := netip.ParseAddr(ip)
		switch {
		case err != nil:
			addAddr(en.e, ip, 0, FamilyIPv4)
			en.v4.add(false)
		case a.Unmap().Is4():
			addAddr(en.e, ip, 0, FamilyIPv4)
			en.v4.add(a.IsLoopback())
		default:
			addAddr(en.e, ip, 0, FamilyIPv6)
			en.v6.add(a.IsLoopback())
		}
	}
	out := make([]Exposure, 0, len(order))
	for _, k := range order {
		en := byKey[k]
		e := en.e
		slices.Sort(e.Addresses)
		slices.SortFunc(e.Listeners, func(a, b ExposureListen) int { return strings.Compare(a.Address, b.Address) })
		for i := range e.Listeners {
			slices.Sort(e.Listeners[i].Families)
		}
		forward := e.Container != "" && !en.direct
		e.Families = []FamilyExposure{}
		for _, f := range []struct {
			name string
			b    bound
		}{{FamilyIPv4, en.v4}, {FamilyIPv6, en.v6}} {
			if !f.b.seen {
				continue
			}
			fe := FamilyExposure{Family: f.name, Status: StatusLocal, Via: "bind"}
			if f.b.open {
				fe.Status, fe.Via = evaluate(cfg, ess, f.name, k.proto, k.port, forward)
			}
			e.Families = append(e.Families, fe)
		}
		e.Status, e.Via = StatusLocal, "bind"
		for _, fe := range e.Families {
			if statusRank[fe.Status] < statusRank[e.Status] {
				e.Status, e.Via = fe.Status, fe.Via
			}
		}
		out = append(out, *e)
	}
	slices.SortFunc(out, func(a, b Exposure) int {
		if a.Port != b.Port {
			return a.Port - b.Port
		}
		return strings.Compare(a.Protocol, b.Protocol)
	})
	return out
}
