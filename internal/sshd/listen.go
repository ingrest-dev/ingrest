package sshd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
)

const (
	FamilyAny  = "any"
	FamilyIPv4 = "ipv4"
	FamilyIPv6 = "ipv6"

	maxListen = 16
)

var addressFamilies = []string{FamilyAny, FamilyIPv4, FamilyIPv6}

var sshdFamilies = map[string]string{FamilyAny: "any", FamilyIPv4: "inet", FamilyIPv6: "inet6"}

func familyOf(sshd string) (string, bool) {
	for f, v := range sshdFamilies {
		if v == sshd || f == sshd {
			return f, true
		}
	}
	return "", false
}

type Listener struct {
	Addr netip.Addr
	Port int
	IPv4 bool
	IPv6 bool
}

type SSHAddress struct {
	Address   string `json:"address"`
	Interface string `json:"interface"`
	Gone      bool   `json:"gone,omitempty" doc:"Set for sshd but no longer an address of this server"`
}

type listen struct {
	Ports  []int    `json:"ports"`
	Family string   `json:"family"`
	Addrs  []string `json:"addrs"`
}

func listenOf(st Settings) listen {
	return listen{Ports: []int{st.Port}, Family: st.AddressFamily, Addrs: slices.Clone(st.ListenAddresses)}
}

func (l listen) equal(o listen) bool {
	return slices.Equal(l.Ports, o.Ports) && l.Family == o.Family && slices.Equal(l.Addrs, o.Addrs)
}

func merge(a, b listen) listen {
	out := listen{Family: a.Family}
	for _, p := range append(slices.Clone(a.Ports), b.Ports...) {
		if !slices.Contains(out.Ports, p) {
			out.Ports = append(out.Ports, p)
		}
	}
	if a.Family != b.Family {
		out.Family = FamilyAny
	}
	if len(a.Addrs) > 0 && len(b.Addrs) > 0 {
		all := append(slices.Clone(a.Addrs), b.Addrs...)
		for _, x := range all {
			if !slices.Contains(out.Addrs, x) && !underWildcard(all, x) {
				out.Addrs = append(out.Addrs, x)
			}
		}
	}
	return out
}

func underWildcard(list []string, x string) bool {
	a := netip.MustParseAddr(x)
	return !a.IsUnspecified() && slices.ContainsFunc(list, func(w string) bool {
		u := netip.MustParseAddr(w)
		return u.IsUnspecified() && u.Is4() == a.Is4()
	})
}

func absent(host []SSHAddress, a string) bool {
	ip, err := netip.ParseAddr(a)
	return err == nil && !ip.IsUnspecified() && !slices.ContainsFunc(host, func(h SSHAddress) bool { return h.Address == a })
}

func present(host []SSHAddress, prev, next listen) listen {
	if len(prev.Addrs) == 0 {
		return prev
	}
	out := prev
	out.Addrs = slices.DeleteFunc(slices.Clone(prev.Addrs), func(a string) bool { return absent(host, a) })
	if len(out.Addrs) == 0 {
		out.Addrs, out.Family = slices.Clone(next.Addrs), next.Family
	}
	return out
}

func wildcards(family string) []string {
	switch family {
	case FamilyIPv4:
		return []string{"0.0.0.0"}
	case FamilyIPv6:
		return []string{"::"}
	}
	return []string{"0.0.0.0", "::"}
}

func (l listen) socketForm(socket bool) listen {
	if socket && len(l.Addrs) == 0 && l.Family != FamilyAny {
		l.Addrs = wildcards(l.Family)
	}
	return l
}

func (l listen) lines() []byte {
	var b []byte
	for _, p := range l.Ports {
		b = fmt.Appendf(b, "Port %d\n", p)
	}
	b = fmt.Appendf(b, "AddressFamily %s\n", sshdFamilies[l.Family])
	for _, a := range l.Addrs {
		b = fmt.Appendf(b, "ListenAddress %s\n", a)
	}
	return b
}

func marker(prev listen) []byte {
	raw, _ := json.Marshal(prev)
	return fmt.Appendf(nil, "%s%s\n", pendingMarker, raw)
}

func parseMarker(line string) (listen, bool) {
	if port, ok := strings.CutPrefix(line, legacyMarker); ok {
		p, err := strconv.Atoi(strings.TrimSpace(port))
		if err != nil || p < 1 || p > 65535 {
			return listen{}, false
		}
		return listen{Ports: []int{p}, Family: FamilyAny, Addrs: []string{}}, true
	}
	var l listen
	rest, ok := strings.CutPrefix(line, pendingMarker)
	if !ok || json.Unmarshal([]byte(rest), &l) != nil || len(l.Ports) == 0 {
		return listen{}, false
	}
	l.Family, ok = familyOf(l.Family)
	return l, ok
}

func effectiveAddrs(hosts []netip.Addr, family string) []string {
	out := []string{}
	for _, h := range hosts {
		if s := h.String(); !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	wild := wildcards(family)
	slices.Sort(wild)
	if slices.Equal(out, wild) {
		return []string{}
	}
	return out
}

func withCurrent(host []SSHAddress, current []string) []SSHAddress {
	for _, c := range current {
		if absent(host, c) {
			host = append(host, SSHAddress{Address: c, Gone: true})
		}
	}
	return host
}

func cleanListen(host []SSHAddress, st *Settings, cur Settings) error {
	if st.AddressFamily == "" {
		st.AddressFamily = FamilyAny
	}
	if !slices.Contains(addressFamilies, st.AddressFamily) {
		return invalid("address_family", "must be any, ipv4 or ipv6")
	}
	if len(st.ListenAddresses) > maxListen {
		return invalid("listen_addresses", "at most %d addresses", maxListen)
	}
	var gone []string
	out := []string{}
	loopback := true
	for _, raw := range st.ListenAddresses {
		a, err := netip.ParseAddr(strings.Trim(strings.TrimSpace(raw), "[]"))
		if err != nil || a.Zone() != "" {
			return invalid("listen_addresses", "%q is not an IP address", raw)
		}
		a = a.Unmap()
		switch {
		case a.Is4() && st.AddressFamily == FamilyIPv6:
			return invalid("listen_addresses", "%s is IPv4 but the address family is IPv6 only", a)
		case a.Is6() && st.AddressFamily == FamilyIPv4:
			return invalid("listen_addresses", "%s is IPv6 but the address family is IPv4 only", a)
		case absent(host, a.String()):
			if !slices.Contains(cur.ListenAddresses, a.String()) {
				return invalid("listen_addresses", "%s is not an address of this server", a)
			}
			gone = append(gone, a.String())
		}
		if !a.IsLoopback() {
			loopback = false
		}
		if !slices.Contains(out, a.String()) {
			out = append(out, a.String())
		}
	}
	for _, x := range out {
		if underWildcard(out, x) {
			return invalid("listen_addresses", "%s is already covered by the wildcard address of its family: sshd cannot listen on both", x)
		}
	}
	if len(out) > 0 && loopback {
		return invalid("listen_addresses", "only loopback addresses: SSH would be reachable from this server only")
	}
	slices.Sort(out)
	if wild := wildcards(st.AddressFamily); slices.Equal(out, wild) {
		out = []string{}
	}
	st.ListenAddresses = out
	was := listenOf(cur)
	slices.Sort(was.Addrs)
	switch {
	case len(gone) > 0 && !listenOf(*st).equal(was):
		return invalid("listen_addresses", "%s is no longer an address of this server: remove it to change where SSH listens", gone[0])
	case len(gone) > 0 && len(gone) == len(out):
		return invalid("listen_addresses", "%s is no longer an address of this server: sshd could not bind any address after a reload", gone[0])
	}
	return nil
}

func (s *Service) socketTakesIPv4(ctx context.Context, st Settings) bool {
	if st.AddressFamily != FamilyIPv6 || len(st.ListenAddresses) > 0 && !slices.Contains(st.ListenAddresses, "::") {
		return false
	}
	out, err := s.run(ctx, "systemctl", "show", "ssh.socket", "--property=BindIPv6Only", "--value")
	if err != nil {
		return false
	}
	switch strings.TrimSpace(string(out)) {
	case "ipv6-only":
		return false
	case "default":
		return !s.v6onlyDefault()
	}
	return true
}

func bindV6OnlyDefault() bool {
	raw, err := os.ReadFile("/proc/sys/net/ipv6/bindv6only")
	return err == nil && strings.TrimSpace(string(raw)) == "1"
}

func hostAddresses() []SSHAddress {
	out := []SSHAddress{}
	ifs, err := net.Interfaces()
	if err != nil {
		return out
	}
	for _, ifc := range ifs {
		if containerLink(ifc.Name) {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip, ok := netip.AddrFromSlice(n.IP)
			if !ok || ip.IsLinkLocalUnicast() {
				continue
			}
			out = append(out, SSHAddress{Address: ip.Unmap().String(), Interface: ifc.Name})
		}
	}
	return out
}

func containerLink(name string) bool {
	return slices.ContainsFunc([]string{"docker", "br-", "veth", "podman", "cni"}, func(p string) bool { return strings.HasPrefix(name, p) })
}

func (l listen) check(socks []Listener) error {
	for _, p := range l.Ports {
		var on []Listener
		for _, sk := range socks {
			if sk.Port == p {
				on = append(on, sk)
			}
		}
		wild := func(v4 bool) bool {
			return slices.ContainsFunc(on, func(sk Listener) bool {
				return sk.Addr.IsUnspecified() && (v4 && sk.IPv4 || !v4 && sk.IPv6)
			})
		}
		need4, need6 := l.Family != FamilyIPv6, l.Family != FamilyIPv4
		if len(l.Addrs) == 0 {
			if need4 && !wild(true) || need6 && !wild(false) {
				return fmt.Errorf("sshd does not listen on every address on port %d", p)
			}
		}
		for _, raw := range l.Addrs {
			a := netip.MustParseAddr(raw)
			if !slices.ContainsFunc(on, func(sk Listener) bool { return sk.Addr == a }) {
				return fmt.Errorf("sshd does not listen on %s", net.JoinHostPort(a.String(), strconv.Itoa(p)))
			}
		}
		if len(l.Addrs) > 0 && !slices.ContainsFunc(l.Addrs, func(a string) bool { return netip.MustParseAddr(a).IsUnspecified() }) && (wild(true) || wild(false)) {
			return fmt.Errorf("port %d still listens on every address", p)
		}
		if !need4 && wild(true) {
			return fmt.Errorf("port %d still accepts IPv4: under ssh.socket set BindIPv6Only=ipv6-only in the socket unit", p)
		}
		if !need6 && wild(false) {
			return fmt.Errorf("port %d still accepts IPv6", p)
		}
	}
	return nil
}

func (s *Service) waitListening(want listen) error {
	if s.listeners == nil {
		return nil
	}
	deadline := time.Now().Add(s.settle)
	for {
		socks, err := s.listeners()
		if err == nil {
			err = want.check(socks)
		}
		if err == nil || time.Now().After(deadline) {
			return err
		}
		time.Sleep(s.settle / 20)
	}
}

const nonlocalConf = "net.ipv4.ip_nonlocal_bind = 1\n-net.ipv6.ip_nonlocal_bind = 1\n"

func boundAddrs(dropIn []byte) bool {
	for _, l := range strings.Split(string(dropIn), "\n") {
		if v, ok := strings.CutPrefix(l, "ListenAddress "); ok {
			if a, err := netip.ParseAddr(strings.TrimSpace(v)); err == nil && !a.IsUnspecified() {
				return true
			}
		}
	}
	return false
}

func (s *Service) syncNonlocal() {
	if s.paths.Sysctl == "" {
		return
	}
	data, _ := os.ReadFile(s.paths.DropIn)
	if !boundAddrs(data) {
		if err := os.Remove(s.paths.Sysctl); err != nil && !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("remove the sshd sysctl file", "err", err)
		}
		return
	}
	if err := fsutil.WriteFileAtomic(s.paths.Sysctl, []byte(nonlocalConf), 0o644); err != nil {
		slog.Warn("sshd may not bind its addresses at boot", "err", err)
	}
	for _, key := range []string{"net/ipv4/ip_nonlocal_bind", "net/ipv6/ip_nonlocal_bind"} {
		if err := os.WriteFile(filepath.Join(s.paths.ProcSys, key), []byte("1\n"), 0o600); err != nil && !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("allow sshd to bind addresses that are not up yet", "key", key, "err", err)
		}
	}
}
