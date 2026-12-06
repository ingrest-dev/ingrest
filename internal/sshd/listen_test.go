package sshd

import (
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

func TestListenEditSequence(t *testing.T) {
	s, h, _ := setup(t)
	ctx := t.Context()
	base := Settings{Port: 22, PasswordAuth: true, PermitRootLogin: "yes", AddressFamily: FamilyAny, ListenAddresses: []string{}}
	with := func(f func(*Settings)) Settings {
		st := base
		st.ListenAddresses = slices.Clone(base.ListenAddresses)
		f(&st)
		return st
	}
	check := func(step string, want Settings, pending bool) {
		t.Helper()
		st, err := s.Status(ctx)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if (st.Pending != nil) != pending {
			t.Fatalf("%s: pending %+v, want %v", step, st.Pending, pending)
		}
		got := st.Settings
		if got.Port != want.Port || got.AddressFamily != want.AddressFamily || !slices.Equal(got.ListenAddresses, want.ListenAddresses) {
			t.Fatalf("%s: settings %+v, want %+v", step, got, want)
		}
		socks, _ := h.sockets()
		cfg, err := s.config(ctx)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if pending {
			if !slices.Contains(cfg.Ports, st.Pending.Previous) || !slices.Contains(cfg.Ports, st.Pending.Port) {
				t.Fatalf("%s: both ports must listen while pending: %v", step, cfg.Ports)
			}
			prev := listen{Ports: []int{st.Pending.Previous}, Family: st.Pending.PreviousFamily, Addrs: st.Pending.PreviousAddresses}
			if err := merge(prev, listenOf(want)).socketForm(h.socket).check(socks); err != nil {
				t.Fatalf("%s: old and new must both listen: %v", step, err)
			}
			return
		}
		if cfg.Port != want.Port || cfg.AddressFamily != want.AddressFamily || !slices.Equal(cfg.ListenAddresses, want.ListenAddresses) {
			t.Fatalf("%s: sshd -T %+v, want %+v", step, cfg.Settings, want)
		}
		if err := listenOf(want).socketForm(h.socket).check(socks); err != nil {
			t.Fatalf("%s: sockets: %v", step, err)
		}
		if data, _ := os.ReadFile(s.paths.DropIn); strings.Contains(string(data), pendingMarker) {
			t.Fatalf("%s: marker left:\n%s", step, data)
		}
	}
	update := func(step string, st Settings) {
		t.Helper()
		if _, err := s.Update(ctx, st); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
	}
	check("start", base, false)

	one := with(func(st *Settings) { st.ListenAddresses = []string{"192.0.2.10"} })
	update("addresses", one)
	check("addresses pending", one, true)
	if _, err := s.Confirm(ctx); err != nil {
		t.Fatal(err)
	}
	check("addresses confirmed", one, false)

	hosted := s.hostAddrs
	gone := func() {
		s.hostAddrs = func() []SSHAddress {
			return slices.DeleteFunc(hosted(), func(a SSHAddress) bool { return a.Address == "192.0.2.10" })
		}
	}
	gone()
	if st, _ := s.Status(ctx); !slices.ContainsFunc(st.Addresses, func(a SSHAddress) bool { return a.Address == "192.0.2.10" && a.Gone }) {
		t.Fatalf("configured address missing from the choice: %+v", st.Addresses)
	}
	if _, err := s.Update(ctx, with(func(st *Settings) {
		st.ListenAddresses = []string{"192.0.2.10"}
		st.PermitRootLogin = "prohibit-password"
	})); err == nil {
		t.Fatal("a reload with no bindable address accepted")
	}
	check("only gone address refused", one, false)
	s.hostAddrs = hosted
	pair := with(func(st *Settings) { st.ListenAddresses = []string{"10.8.0.1", "192.0.2.10"} })
	update("pair", pair)
	if _, err := s.Confirm(ctx); err != nil {
		t.Fatal(err)
	}
	gone()
	noPassword := with(func(st *Settings) {
		st.ListenAddresses = []string{"10.8.0.1", "192.0.2.10"}
		st.PermitRootLogin = "prohibit-password"
	})
	update("other setting with a configured address gone from the host", noPassword)
	check("address kept", noPassword, false)
	movedGone := with(func(st *Settings) {
		st.ListenAddresses = []string{"10.8.0.1", "192.0.2.10"}
		st.PermitRootLogin = "prohibit-password"
		st.Port = 2200
	})
	if _, err := s.Update(ctx, movedGone); err == nil {
		t.Fatal("listen change kept an address gone from the host")
	}
	check("listen change with a gone address refused", noPassword, false)
	update("root login back", pair)
	check("root login back", pair, false)
	s.hostAddrs = hosted
	update("back to one", one)
	if _, err := s.Confirm(ctx); err != nil {
		t.Fatal(err)
	}
	check("back to one", one, false)

	gone()
	v6only := with(func(st *Settings) {
		st.AddressFamily = FamilyIPv6
		st.ListenAddresses = []string{"2001:db8::10"}
	})
	update("family switch away from a gone address", v6only)
	if st, _ := s.Status(ctx); st.Pending == nil || st.Pending.PreviousFamily != FamilyIPv6 {
		t.Fatalf("bridge family: %+v", st.Pending)
	}
	if _, err := s.Revert(ctx); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(s.paths.DropIn); !strings.Contains(string(data), "AddressFamily inet6\n") {
		t.Fatalf("revert target mixes the old family with the new addresses:\n%s", data)
	}
	s.hostAddrs = hosted
	update("one again", one)
	if _, err := s.Confirm(ctx); err != nil {
		t.Fatal(err)
	}
	check("one again", one, false)

	confirmed := func(step string, st Settings) {
		t.Helper()
		update(step, st)
		if _, err := s.Confirm(ctx); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		check(step, st, false)
	}
	confirmed("two addresses", with(func(st *Settings) { st.ListenAddresses = []string{"10.8.0.1", "192.0.2.10"} }))
	s.hostAddrs = func() []SSHAddress {
		return slices.DeleteFunc(hosted(), func(a SSHAddress) bool { return a.Address == "192.0.2.10" })
	}
	only := with(func(st *Settings) { st.ListenAddresses = []string{"10.8.0.1"} })
	update("drop the gone address", only)
	if data, _ := os.ReadFile(s.paths.DropIn); strings.Contains(string(data), "ListenAddress 192.0.2.10") {
		t.Fatalf("pending drop-in still binds the gone address:\n%s", data)
	}
	if _, err := s.Revert(ctx); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(s.paths.DropIn); strings.Contains(string(data), "ListenAddress 192.0.2.10") {
		t.Fatalf("revert restored the gone address:\n%s", data)
	}
	check("revert keeps the gone address out", only, false)
	s.hostAddrs = hosted
	confirmed("two addresses again", with(func(st *Settings) { st.ListenAddresses = []string{"10.8.0.1", "192.0.2.10"} }))
	s.hostAddrs = func() []SSHAddress {
		return slices.DeleteFunc(hosted(), func(a SSHAddress) bool { return a.Address == "192.0.2.10" })
	}
	update("drop the gone address again", only)
	if _, err := s.Confirm(ctx); err != nil {
		t.Fatal(err)
	}
	check("gone address dropped", only, false)
	s.hostAddrs = hosted
	confirmed("back to one address", one)

	v6 := with(func(st *Settings) { st.AddressFamily = FamilyIPv6 })
	update("family", v6)
	check("family pending", v6, true)
	if _, err := s.Revert(ctx); err != nil {
		t.Fatal(err)
	}
	check("family reverted", one, false)

	two := with(func(st *Settings) { st.Port = 2222; st.ListenAddresses = []string{"192.0.2.10", "10.8.0.1"} })
	update("port and address", two)
	two.ListenAddresses = []string{"10.8.0.1", "192.0.2.10"}
	check("port and address pending", two, true)
	if err := NewService(s.paths, s.run).Recover(ctx); err != nil {
		t.Fatal(err)
	}
	s.clearPending()
	check("recovered after a crash", one, false)

	var fe *fielderr.Error
	for _, bad := range []Settings{
		with(func(st *Settings) { st.ListenAddresses = []string{"203.0.113.9"} }),
		with(func(st *Settings) { st.AddressFamily = FamilyIPv6; st.ListenAddresses = []string{"192.0.2.10"} }),
		with(func(st *Settings) { st.AddressFamily = FamilyIPv4; st.ListenAddresses = []string{"2001:db8::10"} }),
		with(func(st *Settings) { st.ListenAddresses = []string{"127.0.0.1", "::1"} }),
		with(func(st *Settings) { st.ListenAddresses = []string{"fe80::1%eth0"} }),
		with(func(st *Settings) { st.ListenAddresses = []string{"192.0.2.10:22"} }),
		with(func(st *Settings) { st.AddressFamily = "unix" }),
	} {
		if _, err := s.Update(ctx, bad); !errors.As(err, &fe) {
			t.Fatalf("%+v accepted: %v", bad, err)
		}
		check("after a refused change", one, false)
	}

	wild := with(func(st *Settings) { st.ListenAddresses = []string{"::", "0.0.0.0"} })
	update("wildcards", wild)
	if _, err := s.Confirm(ctx); err != nil {
		t.Fatal(err)
	}
	check("wildcards read as every address", base, false)

	h.socket = true
	before, _ := os.ReadFile(s.paths.DropIn)
	if _, err := s.Update(ctx, v6); !errors.As(err, &fe) || fe.Field != "address_family" {
		t.Fatalf("ssh.socket keeps IPv4 on [::], change accepted: %v", err)
	}
	if after, _ := os.ReadFile(s.paths.DropIn); string(after) != string(before) {
		t.Fatalf("drop-in not restored:\n%s", after)
	}
	check("socket refused inet6", base, false)
	if err := listenOf(v6).socketForm(true).check([]Listener{{Addr: netip.IPv6Unspecified(), Port: 22, IPv4: true, IPv6: true}}); err == nil || !strings.Contains(err.Error(), "IPv4") {
		t.Fatalf("dual-stack socket passed an IPv6-only check: %v", err)
	}

	v4 := with(func(st *Settings) { st.AddressFamily = FamilyIPv4 })
	update("socket inet", v4)
	if _, err := s.Confirm(ctx); err != nil {
		t.Fatal(err)
	}
	check("socket inet confirmed", v4, false)
	if data, _ := os.ReadFile(s.paths.DropIn); !strings.Contains(string(data), "ListenAddress 0.0.0.0\n") {
		t.Fatalf("socket mode needs an explicit address:\n%s", data)
	}

	h.socket = false
	h.mu.Lock()
	h.brokenListen = true
	h.mu.Unlock()
	update("address the sockets ignore", with(func(st *Settings) { st.AddressFamily = FamilyIPv4; st.ListenAddresses = []string{"192.0.2.10"} }))
	before, _ = os.ReadFile(s.paths.DropIn)
	if _, err := s.Confirm(ctx); err == nil || !strings.Contains(err.Error(), "check sshd listeners") {
		t.Fatalf("listeners that ignore the address confirmed: %v", err)
	}
	if after, _ := os.ReadFile(s.paths.DropIn); string(after) != string(before) {
		t.Fatalf("drop-in not restored to the pending state:\n%s", after)
	}
	if _, err := s.Revert(ctx); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.brokenListen = false
	h.mu.Unlock()
	check("reverted after a failed confirm", v4, false)
}

func TestListenCheck(t *testing.T) {
	a := netip.MustParseAddr
	v4 := Listener{Addr: a("0.0.0.0"), Port: 22, IPv4: true}
	v6 := Listener{Addr: a("::"), Port: 22, IPv6: true}
	dual := Listener{Addr: a("::"), Port: 22, IPv4: true, IPv6: true}
	one := Listener{Addr: a("192.0.2.10"), Port: 22, IPv4: true}
	for _, c := range []struct {
		name  string
		want  listen
		socks []Listener
		err   string
	}{
		{"every address, two sockets", listen{[]int{22}, FamilyAny, nil}, []Listener{v4, v6}, ""},
		{"every address, dual socket", listen{[]int{22}, FamilyAny, nil}, []Listener{dual}, ""},
		{"every address, IPv6 missing", listen{[]int{22}, FamilyAny, nil}, []Listener{v4}, "every address"},
		{"IPv4 only", listen{[]int{22}, FamilyIPv4, nil}, []Listener{v4}, ""},
		{"IPv4 only, IPv6 still open", listen{[]int{22}, FamilyIPv4, nil}, []Listener{v4, v6}, "IPv6"},
		{"IPv6 only on a dual socket", listen{[]int{22}, FamilyIPv6, []string{"::"}}, []Listener{dual}, "IPv4"},
		{"one address", listen{[]int{22}, FamilyAny, []string{"192.0.2.10"}}, []Listener{one}, ""},
		{"one address and a wildcard", listen{[]int{22}, FamilyAny, []string{"192.0.2.10"}}, []Listener{one, v4}, "every address"},
		{"address missing", listen{[]int{22}, FamilyAny, []string{"192.0.2.10"}}, []Listener{v4}, "192.0.2.10:22"},
		{"second port missing", listen{[]int{22, 2222}, FamilyAny, nil}, []Listener{dual}, "2222"},
	} {
		err := c.want.check(c.socks)
		if c.err == "" && err != nil || c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)) {
			t.Fatalf("%s: %v, want %q", c.name, err, c.err)
		}
	}
}

func TestSocketRestartsAndBootRecover(t *testing.T) {
	s, h, _ := setup(t)
	ctx := t.Context()
	h.socket = true
	st := Settings{Port: 22, PasswordAuth: true, PermitRootLogin: "yes", AddressFamily: FamilyAny, ListenAddresses: []string{}}
	for i := range 8 {
		st.AddressFamily = []string{FamilyIPv4, FamilyAny}[i%2]
		if _, err := s.Update(ctx, st); err != nil {
			t.Fatalf("change %d: %v", i, err)
		}
		if _, err := s.Confirm(ctx); err != nil {
			t.Fatalf("confirm %d: %v", i, err)
		}
	}

	st.AddressFamily = FamilyIPv4
	if _, err := s.Update(ctx, st); err != nil {
		t.Fatal(err)
	}
	h.privsep = filepath.Join(t.TempDir(), "sshd")
	fresh := NewService(s.paths, s.run)
	fresh.paths.Privsep = h.privsep
	if err := fresh.Recover(ctx); err != nil {
		t.Fatalf("recover at boot without /run/sshd: %v", err)
	}
	if data, _ := os.ReadFile(s.paths.DropIn); strings.Contains(string(data), pendingMarker) || strings.Contains(string(data), "AddressFamily inet") {
		t.Fatalf("not recovered:\n%s", data)
	}
}

func TestContainerLinksHidden(t *testing.T) {
	for name, hidden := range map[string]bool{"docker0": true, "docker_gwbridge": true, "br-2eb3f7bfd4dd": true, "veth5834c90": true, "podman0": true, "cni0": true, "eth0": false, "tailscale0": false, "lo": false, "wg0": false} {
		if containerLink(name) != hidden {
			t.Fatalf("%s hidden %v", name, !hidden)
		}
	}
}

func TestGoneAddressKeptInAnyOrder(t *testing.T) {
	host := []SSHAddress{{Address: "192.0.2.10", Interface: "eth0"}}
	cur := Settings{Port: 22, AddressFamily: FamilyAny, ListenAddresses: []string{"198.51.100.3", "192.0.2.10"}, PermitRootLogin: "yes"}
	st := cur
	st.ListenAddresses = []string{"192.0.2.10", "198.51.100.3"}
	st.PermitRootLogin = "no"
	if err := cleanListen(host, &st, cur); err != nil {
		t.Fatalf("unchanged listen set refused: %v", err)
	}
	moved := st
	moved.ListenAddresses = slices.Clone(cur.ListenAddresses)
	moved.Port = 2200
	if err := cleanListen(host, &moved, cur); err == nil {
		t.Fatal("port change with a gone address accepted")
	}
	if got := withCurrent(host, cur.ListenAddresses); len(got) != 2 || !got[1].Gone || got[0].Gone {
		t.Fatalf("gone flag: %+v", got)
	}
}

func TestDebianSocketEditSequence(t *testing.T) {
	s, h, _ := setup(t)
	ctx := t.Context()
	if err := os.Remove(s.paths.SocketGenerator); err != nil {
		t.Fatal(err)
	}
	h.debian, h.socket, h.fromSocket = true, true, true
	nonlocal := func(step string, want bool) {
		t.Helper()
		_, err := os.Stat(s.paths.Sysctl)
		if (err == nil) != want {
			t.Fatalf("%s: sysctl file present %v, want %v", step, err == nil, want)
		}
		v4, _ := os.ReadFile(filepath.Join(s.paths.ProcSys, "net", "ipv4", "ip_nonlocal_bind"))
		if want && strings.TrimSpace(string(v4)) != "1" {
			t.Fatalf("%s: ip_nonlocal_bind not on: %q", step, v4)
		}
	}
	base := Settings{Port: 22, PasswordAuth: true, PermitRootLogin: "yes", AddressFamily: FamilyAny, ListenAddresses: []string{}}
	one := base
	one.AddressFamily, one.ListenAddresses = FamilyIPv4, []string{"192.0.2.10"}
	two := one
	two.Port, two.ListenAddresses = 2222, []string{"10.8.0.1", "192.0.2.10"}
	alive := func(step string, want Settings) {
		t.Helper()
		h.mu.Lock()
		dead := h.dead
		h.mu.Unlock()
		socks, _ := h.sockets()
		if dead || len(socks) == 0 {
			t.Fatalf("%s: nothing listens for SSH: %v", step, h.log())
		}
		cfg, err := s.config(ctx)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if !h.socket {
			if err := listenOf(want).check(socks); err != nil {
				t.Fatalf("%s: %v", step, err)
			}
		}
		if cfg.Port != want.Port || cfg.AddressFamily != want.AddressFamily || !slices.Equal(cfg.ListenAddresses, want.ListenAddresses) {
			t.Fatalf("%s: sshd -T %+v, want %+v", step, cfg.Settings, want)
		}
		nonlocal(step, len(want.ListenAddresses) > 0)
	}
	calls := func() string {
		h.mu.Lock()
		defer h.mu.Unlock()
		out := strings.Join(h.calls, "\n")
		h.calls = nil
		return out
	}
	change := func(step string, st Settings, confirm bool) {
		t.Helper()
		if _, err := s.Update(ctx, st); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if confirm {
			if _, err := s.Confirm(ctx); err != nil {
				t.Fatalf("%s confirm: %v", step, err)
			}
		}
	}

	alive("start", base)
	calls()
	auth := base
	auth.PermitRootLogin = "prohibit-password"
	change("root login only", auth, false)
	if log := calls(); strings.Contains(log, "ssh.socket") && !strings.Contains(log, "is-active") || strings.Contains(log, "restart") {
		t.Fatalf("an auth change touched the units:\n%s", log)
	}
	alive("root login only", auth)
	change("root login back", base, false)
	calls()

	change("one address", one, false)
	log := calls()
	if strings.Contains(log, "restart ssh.socket") || !strings.Contains(log, "disable --now ssh.socket") || !strings.Contains(log, "restart ssh.service") {
		t.Fatalf("socket not left for the service:\n%s", log)
	}
	if h.socket {
		t.Fatal("ssh.socket still active")
	}
	if _, err := s.Confirm(ctx); err != nil {
		t.Fatal(err)
	}
	alive("one address confirmed", one)

	change("port and two addresses", two, true)
	if log := calls(); strings.Contains(log, "disable --now") || !strings.Contains(log, "reload ssh.service") {
		t.Fatalf("service mode should reload:\n%s", log)
	}
	alive("port and two addresses", two)
	change("back to every address", base, true)
	alive("back to every address", base)

	h.mu.Lock()
	h.socket, h.fromSocket, h.restartErr, h.svcDisabled = true, true, errors.New("Job for ssh.service failed"), true
	h.mu.Unlock()
	before, _ := os.ReadFile(s.paths.DropIn)
	if _, err := s.Update(ctx, one); err == nil {
		t.Fatal("a failed service start was accepted")
	}
	if after, _ := os.ReadFile(s.paths.DropIn); string(after) != string(before) {
		t.Fatalf("drop-in not restored:\n%s", after)
	}
	if !h.socket {
		t.Fatalf("socket not brought back after the service failed:\n%s", calls())
	}
	if !h.svcDisabled {
		t.Fatalf("ssh.service left enabled next to the socket after a failed move:\n%s", calls())
	}
	alive("service failed, socket back", base)
	calls()

	h.mu.Lock()
	h.restartErr = nil
	h.mu.Unlock()
	change("one address after the failure", one, false)
	if h.svcDisabled {
		t.Fatal("ssh.service not enabled after leaving the socket")
	}
	if _, err := s.Revert(ctx); err != nil {
		t.Fatal(err)
	}
	alive("reverted", base)
	change("one address again", one, true)
	alive("one address again", one)

	if err := os.Remove(s.paths.Sysctl); err != nil {
		t.Fatal(err)
	}
	if err := NewService(s.paths, s.run).Recover(ctx); err != nil {
		t.Fatal(err)
	}
	alive("panel start restores the sysctl file", one)
	change("every address at the end", base, true)
	alive("every address at the end", base)
}

func TestFamilyWireNames(t *testing.T) {
	for api, wire := range map[string]string{FamilyAny: "any", FamilyIPv4: "inet", FamilyIPv6: "inet6"} {
		l := listen{Ports: []int{22}, Family: api, Addrs: []string{}}
		if !strings.Contains(string(l.lines()), "AddressFamily "+wire+"\n") {
			t.Errorf("%s renders %q", api, l.lines())
		}
		for _, in := range []string{api, wire} {
			if f, ok := familyOf(in); !ok || f != api {
				t.Errorf("familyOf(%s) = %s %v", in, f, ok)
			}
		}
		old, ok := parseMarker(pendingMarker + `{"ports":[2200],"family":"` + wire + `","addrs":[]}`)
		if !ok || old.Family != api {
			t.Errorf("marker with %s = %+v %v", wire, old, ok)
		}
	}
	for _, bad := range []string{"", "both", "INET"} {
		if _, ok := familyOf(bad); ok {
			t.Errorf("familyOf(%q) accepted", bad)
		}
	}
}
