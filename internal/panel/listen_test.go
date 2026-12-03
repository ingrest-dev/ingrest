package panel

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/server"
)

type listenRig struct {
	t      *testing.T
	svc    *Service
	cfg    *config.Config
	binds  []string
	refuse map[string]bool
	sites  *fakeSites
	fw     atomic.Int32
}

func newListenRig(t *testing.T) *listenRig {
	svc, fs, _, cfg := newTest(t)
	cfg.Listen = ":24817"
	if err := cfg.Save(cfg.Path()); err != nil {
		t.Fatal(err)
	}
	r := &listenRig{t: t, svc: svc, cfg: cfg, binds: cfg.Binds(), refuse: map[string]bool{}, sites: fs}
	svc.d.Interfaces = func([]string) ([]PanelInterface, error) {
		return []PanelInterface{
			{Name: "lo", Addrs: []string{"127.0.0.1", "::1"}, Up: true},
			{Name: "eth0", Addrs: []string{"192.0.2.10", "2001:db8::10"}, Up: true},
			{Name: "wg0", Addrs: []string{"10.8.0.1"}, Up: true},
		}, nil
	}
	svc.d.SetBinds = func(b []string) { r.binds = slices.Clone(b) }
	svc.d.Listening = func() []string {
		var out []string
		for _, b := range r.binds {
			if !r.refuse[b] {
				out = append(out, b)
			}
		}
		return out
	}
	svc.d.OnAccess = func(context.Context) { r.fw.Add(1) }
	return r
}

func via(local string) context.Context {
	ap := netip.MustParseAddrPort(local)
	return context.WithValue(context.Background(), http.LocalAddrContextKey, net.TCPAddrFromAddrPort(ap))
}

func (r *listenRig) set(ctx context.Context, fam string, local bool, ifaces ...string) error {
	r.t.Helper()
	in := PanelAccess{Port: 24817, Listen: &PanelListen{Family: fam, Interfaces: ifaces}}
	_, err := r.svc.Update(ctx, in, netip.MustParseAddr("192.0.2.99"), local, "admin")
	return err
}

func (r *listenRig) check(step, wantFamily string, wantIfaces ...string) {
	r.t.Helper()
	disk, err := config.Load(r.cfg.Path())
	if err != nil {
		r.t.Fatalf("%s: %v", step, err)
	}
	if disk.ListenFamily != r.cfg.ListenFamily || !slices.Equal(disk.ListenInterfaces, r.cfg.ListenInterfaces) {
		r.t.Fatalf("%s: config file %q %v differs from the running config %q %v", step, disk.ListenFamily, disk.ListenInterfaces, r.cfg.ListenFamily, r.cfg.ListenInterfaces)
	}
	if r.cfg.ListenFamily != wantFamily || !slices.Equal(r.cfg.ListenInterfaces, wantIfaces) {
		r.t.Fatalf("%s: listen %q %v, want %q %v", step, r.cfg.ListenFamily, r.cfg.ListenInterfaces, wantFamily, wantIfaces)
	}
	if !slices.Equal(r.binds, r.cfg.Binds()) {
		r.t.Fatalf("%s: server listens on %v, config says %v", step, r.binds, r.cfg.Binds())
	}
	if r.svc.pending != nil {
		r.t.Fatalf("%s: a change is still pending", step)
	}
	v, err := r.svc.Access(context.Background(), netip.Addr{})
	if err != nil {
		r.t.Fatal(err)
	}
	fam := wantFamily
	if fam == "" {
		fam = FamilyBoth
	}
	if v.Listen.Family != fam || !slices.Equal(v.Listen.Interfaces, append([]string{}, wantIfaces...)) || len(v.HostInterfaces) != 3 {
		r.t.Fatalf("%s: view %+v", step, v.Listen)
	}
}

func refused(err error, field string) bool {
	var fe *fielderr.Error
	return errors.As(err, &fe) && fe.Field == field
}

func TestPanelListenSequence(t *testing.T) {
	r := newListenRig(t)
	v4 := via("192.0.2.10:24817")
	v6 := via("[2001:db8::10]:24817")
	mapped := via("[::ffff:192.0.2.10]:24817")
	r.check("start", "")

	if err := r.set(v6, FamilyIPv4, false); err != nil || r.svc.pending == nil {
		t.Fatalf("IPv4 only from an IPv6 connection must wait for confirmation: %v", err)
	}
	if _, err := r.svc.Cancel(v6, netip.Addr{}); err != nil {
		t.Fatal(err)
	}
	r.check("pending family dropped", "")
	if err := r.set(mapped, FamilyIPv4, false); err != nil {
		t.Fatalf("IPv4 only from a v4-mapped connection: %v", err)
	}
	r.check("ipv4", FamilyIPv4)
	if !slices.Equal(r.binds, []string{"0.0.0.0:24817"}) {
		t.Fatalf("binds %v", r.binds)
	}

	if err := r.set(v4, FamilyIPv4, false, "wg0"); err != nil || r.svc.pending == nil {
		t.Fatalf("interface list without the one in use must wait for confirmation: %v", err)
	}
	if _, err := r.svc.Cancel(v4, netip.Addr{}); err != nil {
		t.Fatal(err)
	}
	r.check("pending interface dropped", FamilyIPv4)
	if err := r.set(v4, FamilyIPv4, false, "nope0"); !refused(err, "listen.interfaces[0]") {
		t.Fatalf("unknown interface: %v", err)
	}
	r.check("unknown interface", FamilyIPv4)

	if err := r.set(v4, FamilyIPv4, false, "wg0", "eth0", "eth0"); err != nil {
		t.Fatal(err)
	}
	r.check("eth0 and wg0", FamilyIPv4, "eth0", "wg0")
	if !slices.Equal(r.binds, []string{"0.0.0.0:24817@eth0", "0.0.0.0:24817@wg0"}) {
		t.Fatalf("binds %v", r.binds)
	}

	r.refuse["[::]:24817@eth0"] = true
	if err := r.set(v4, FamilyIPv6, true, "eth0"); !refused(err, "listen") {
		t.Fatalf("a listen that fails must roll back: %v", err)
	}
	r.check("failed listen rolled back", FamilyIPv4, "eth0", "wg0")
	in := PanelAccess{Port: 24817, Listen: &PanelListen{Family: FamilyIPv6, Interfaces: []string{"eth0"}}}
	if _, err := r.svc.Update(v4, in, netip.MustParseAddr("192.0.2.99"), true, "admin"); !refused(err, "listen") {
		t.Fatalf("a listen that fails must refuse the whole request: %v", err)
	}
	r.check("failed listen keeps the allowlist", FamilyIPv4, "eth0", "wg0")
	delete(r.refuse, "[::]:24817@eth0")

	r.sites.fail = errors.New("config test failed")
	in = PanelAccess{Port: 24817, Domain: "panel.example.com", WebServer: new(true), Listen: &PanelListen{Family: FamilyIPv4, Interfaces: []string{"eth0"}}}
	if _, err := r.svc.Update(v4, in, netip.MustParseAddr("192.0.2.99"), true, "admin"); err == nil {
		t.Fatal("the domain failed to apply but the request succeeded")
	}
	r.check("listen reverted after a later step failed", FamilyIPv4, "eth0", "wg0")
	r.sites.fail = nil

	if err := r.set(v4, FamilyIPv6, true, "wg0"); err != nil {
		t.Fatalf("the local socket may change anything: %v", err)
	}
	r.check("local socket", FamilyIPv6, "wg0")

	if _, err := r.svc.Update(v4, PanelAccess{Port: 24817}, netip.Addr{}, true, "admin"); err != nil {
		t.Fatal(err)
	}
	r.check("omitted listen keeps it", FamilyIPv6, "wg0")

	if err := r.set(v6, FamilyBoth, false); err != nil {
		t.Fatal(err)
	}
	r.check("back to every interface", "")
	if !slices.Equal(r.binds, []string{":24817"}) {
		t.Fatalf("binds %v", r.binds)
	}
}

func TestPanelListenFixedAddress(t *testing.T) {
	r := newListenRig(t)
	r.cfg.Listen = "192.0.2.10:24817"
	if err := r.set(context.Background(), FamilyIPv4, true); !refused(err, "listen") {
		t.Fatalf("listen pinned to an address: %v", err)
	}
}

func TestPanelListenURLs(t *testing.T) {
	r := newListenRig(t)
	ctx := via("192.0.2.10:24817")
	for _, c := range []struct {
		fam    string
		ifaces []string
		want   []string
	}{
		{FamilyBoth, nil, []string{"https://192.0.2.10:24817/entry-path-123"}},
		{FamilyIPv6, []string{"eth0"}, []string{"https://[2001:db8::10]:24817/entry-path-123"}},
		{FamilyBoth, []string{"eth0", "wg0"}, []string{"https://192.0.2.10:24817/entry-path-123", "https://[2001:db8::10]:24817/entry-path-123"}},
		{FamilyIPv4, []string{"wg0"}, []string{"https://10.8.0.1:24817/entry-path-123"}},
		{FamilyIPv4, nil, []string{"https://192.0.2.10:24817/entry-path-123"}},
		{FamilyIPv6, nil, []string{"https://[2001:db8::10]:24817/entry-path-123"}},
	} {
		if err := r.set(ctx, c.fam, true, c.ifaces...); err != nil {
			t.Fatal(err)
		}
		v, err := r.svc.Access(ctx, netip.Addr{})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(v.URLs, c.want) {
			t.Fatalf("%s %v: urls %v, want %v", c.fam, c.ifaces, v.URLs, c.want)
		}
	}
}

func TestPanelListenInterfaceGone(t *testing.T) {
	r := newListenRig(t)
	ctx := via("192.0.2.10:24817")
	if err := r.set(ctx, FamilyBoth, false, "wg0", "eth0"); err != nil {
		t.Fatal(err)
	}
	r.check("both interfaces", "", "eth0", "wg0")
	r.svc.d.Interfaces = func([]string) ([]PanelInterface, error) {
		return []PanelInterface{{Name: "eth0", Addrs: []string{"192.0.2.10", "2001:db8::10"}, Up: true}}, nil
	}
	v, err := r.svc.Access(ctx, netip.Addr{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(v.HostInterfaces, func(i PanelInterface) bool { return i.Name == "wg0" && !i.Up }) {
		t.Fatalf("a chosen interface that is gone is not offered, so it cannot be removed: %+v", v.HostInterfaces)
	}
	if err := r.set(ctx, FamilyIPv4, false, "eth0", "wg0"); err != nil {
		t.Fatalf("keeping a chosen interface that is gone: %v", err)
	}
	if r.cfg.ListenFamily != FamilyIPv4 || !slices.Equal(r.cfg.ListenInterfaces, []string{"eth0", "wg0"}) {
		t.Fatalf("ipv4 with the gone interface kept: %q %v", r.cfg.ListenFamily, r.cfg.ListenInterfaces)
	}
	if err := r.set(ctx, FamilyIPv4, false, "eth0"); err != nil {
		t.Fatalf("removing the gone interface: %v", err)
	}
	if !slices.Equal(r.cfg.ListenInterfaces, []string{"eth0"}) || !slices.Equal(r.binds, r.cfg.Binds()) {
		t.Fatalf("gone interface removed: %v, binds %v", r.cfg.ListenInterfaces, r.binds)
	}
	if err := r.set(ctx, FamilyIPv4, false, "eth0", "wg0"); !refused(err, "listen.interfaces[1]") {
		t.Fatalf("adding an interface that does not exist: %v", err)
	}
	r.cfg.ListenInterfaces = []string{"wg9", "eth0"}
	if err := r.set(ctx, FamilyIPv4, false, "eth0", "wg9"); err != nil {
		t.Fatalf("the same list in another order is no change: %v", err)
	}
}

func TestPanelListenPendingSequence(t *testing.T) {
	r := newListenRig(t)
	eth := via("192.0.2.10:24817")
	wg := via("10.8.0.1:24817")
	client := netip.MustParseAddr("192.0.2.99")
	pending := func(step string, binds []string, audience []string, urls ...string) {
		t.Helper()
		if r.svc.pending == nil {
			t.Fatalf("%s: nothing pending", step)
		}
		if !slices.Equal(r.binds, binds) {
			t.Fatalf("%s: binds %v, want %v", step, r.binds, binds)
		}
		if got := r.svc.AudienceInterfaces(); !slices.Equal(got, audience) {
			t.Fatalf("%s: firewall audience %v, want %v", step, got, audience)
		}
		v, err := r.svc.Access(context.Background(), netip.Addr{})
		if err != nil {
			t.Fatal(err)
		}
		if v.Pending == nil || !slices.Equal(v.Pending.URLs, urls) {
			t.Fatalf("%s: pending view %+v, want urls %v", step, v.Pending, urls)
		}
	}
	confirmURL := func(host string) string {
		return "https://" + net.JoinHostPort(host, "24817") + "/entry-path-123?to=%2Fsettings%23panel"
	}

	if err := r.set(eth, FamilyBoth, false, "wg0"); err != nil {
		t.Fatal(err)
	}
	pending("wg0 from eth0", []string{":24817"}, nil, confirmURL("10.8.0.1"))
	if r.fw.Load() == 0 {
		t.Fatal("pending change did not refresh the firewall")
	}
	if disk, _ := config.Load(r.cfg.Path()); len(disk.ListenInterfaces) != 0 {
		t.Fatalf("a pending change reached the config: %v", disk.ListenInterfaces)
	}
	if _, err := r.svc.Confirm(eth, netip.MustParseAddr("192.0.2.10"), client); !errors.Is(err, ErrConfirmFrom) {
		t.Fatalf("confirm from the address being cut off: %v", err)
	}
	if _, err := r.svc.Confirm(eth, netip.Addr{}, client); !errors.Is(err, ErrConfirmLocal) {
		t.Fatalf("confirm over the local socket: %v", err)
	}
	if _, err := r.svc.Confirm(server.WithListenDevice(eth, "eth0"), netip.MustParseAddr("10.8.0.1"), client); !errors.Is(err, ErrConfirmFrom) {
		t.Fatalf("the listener device must win over the address: %v", err)
	}
	plan := listenPlan{interfaces: []string{"wg0"}}
	if !r.svc.reaches(server.WithListenDevice(eth, "wg0"), plan, netip.MustParseAddr("192.0.2.10")) {
		t.Fatal("eth0's address reached through the wg0 socket")
	}
	pending("refused confirms keep it", []string{":24817"}, nil, confirmURL("10.8.0.1"))
	if _, err := r.svc.Confirm(wg, netip.MustParseAddr("10.8.0.1"), client); err != nil {
		t.Fatal(err)
	}
	r.check("confirmed wg0", "", "wg0")
	if got := r.svc.AudienceInterfaces(); !slices.Equal(got, []string{"wg0"}) {
		t.Fatalf("firewall audience %v", got)
	}

	if err := r.set(wg, FamilyBoth, false, "eth0"); err != nil {
		t.Fatal(err)
	}
	pending("eth0 from wg0", []string{":24817@wg0", ":24817@eth0"}, []string{"eth0", "wg0"}, confirmURL("192.0.2.10"), confirmURL("2001:db8::10"))
	if _, err := r.svc.Update(wg, PanelAccess{Port: 24817}, netip.MustParseAddr("10.8.0.5"), false, "admin"); err != nil {
		t.Fatal(err)
	}
	pending("allowlist save keeps it", []string{":24817@wg0", ":24817@eth0"}, []string{"eth0", "wg0"}, confirmURL("192.0.2.10"), confirmURL("2001:db8::10"))
	if _, err := r.svc.Update(wg, PanelAccess{Port: 24817, EdgeOnly: new(false)}, netip.MustParseAddr("10.8.0.5"), false, "admin"); err != nil {
		t.Fatal(err)
	}
	pending("the same edge only keeps it", []string{":24817@wg0", ":24817@eth0"}, []string{"eth0", "wg0"}, confirmURL("192.0.2.10"), confirmURL("2001:db8::10"))
	in := PanelAccess{Port: 24817, Domain: "panel.example.com", WebServer: new(true)}
	if _, err := r.svc.Update(wg, in, netip.MustParseAddr("10.8.0.5"), false, "admin"); !errors.Is(err, ErrPanelDomain) {
		t.Fatalf("web server while interfaces are chosen: %v", err)
	}
	r.svc.expire(r.svc.seq)
	r.check("expired", "", "wg0")

	dir := filepath.Dir(r.cfg.Path())
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	in = PanelAccess{Port: 24817, Listen: &PanelListen{Family: FamilyBoth, Interfaces: []string{"eth0"}}}
	_, err := r.svc.Update(wg, in, netip.MustParseAddr("10.8.0.5"), true, "admin")
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err == nil && os.Geteuid() == 0 {
		t.Skip("root writes into a read-only directory")
	}
	if err == nil {
		t.Fatal("a config that cannot be saved must fail the change")
	}
	r.check("a failed request leaves nothing pending", "", "wg0")

	if err := r.set(wg, FamilyBoth, false, "eth0"); err != nil {
		t.Fatal(err)
	}
	if err := r.set(wg, FamilyBoth, false, "wg0"); err != nil {
		t.Fatal(err)
	}
	r.check("saving the current listen drops the pending one", "", "wg0")

	if err := r.set(wg, FamilyBoth, false, "eth0"); err != nil {
		t.Fatal(err)
	}
	if err := r.set(wg, FamilyBoth, false, "eth0", "wg0"); err != nil {
		t.Fatal(err)
	}
	r.check("a change that keeps the caller replaces the pending one", "", "eth0", "wg0")

	in = PanelAccess{Port: 24900, Listen: &PanelListen{Family: FamilyBoth, Interfaces: []string{"eth0"}}}
	if _, err := r.svc.Update(wg, in, netip.MustParseAddr("10.8.0.5"), false, "admin"); !refused(err, "listen") {
		t.Fatalf("port and a cutting listen at once: %v", err)
	}
	r.check("port refused", "", "eth0", "wg0")

	if err := r.set(eth, FamilyBoth, true, "eth0"); err != nil {
		t.Fatal(err)
	}
	r.check("local socket applies at once", "", "eth0")
	if err := r.set(eth, FamilyIPv4, false, "eth0"); err != nil {
		t.Fatal(err)
	}
	r.check("ipv4 from ipv4", FamilyIPv4, "eth0")
	if err := r.set(eth, FamilyIPv6, false, "eth0"); err != nil {
		t.Fatal(err)
	}
	pending("ipv6 from ipv4", []string{"0.0.0.0:24817@eth0", "[::]:24817@eth0"}, []string{"eth0"}, confirmURL("2001:db8::10"))
	if _, err := r.svc.Confirm(via("[2001:db8::10]:24817"), netip.MustParseAddr("2001:db8::10"), client); err != nil {
		t.Fatal(err)
	}
	r.check("confirmed ipv6", FamilyIPv6, "eth0")

	if err := r.set(via("[2001:db8::10]:24817"), FamilyBoth, false); err != nil {
		t.Fatal(err)
	}
	r.check("every interface", "")
	if got := r.svc.AudienceInterfaces(); got != nil {
		t.Fatalf("firewall audience %v", got)
	}
}

func TestPanelListenPendingExpires(t *testing.T) {
	r := newListenRig(t)
	r.svc.d.ConfirmWindow = 20 * time.Millisecond
	if err := r.set(via("192.0.2.10:24817"), FamilyBoth, false, "wg0"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		r.svc.mu.Lock()
		left := r.svc.pending != nil
		r.svc.mu.Unlock()
		if !left {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("pending change never expired")
		}
		time.Sleep(5 * time.Millisecond)
	}
	r.svc.mu.Lock()
	defer r.svc.mu.Unlock()
	if !slices.Equal(r.binds, []string{":24817"}) {
		t.Fatalf("binds after expiry %v", r.binds)
	}
}

func TestReachesThroughAVRFMaster(t *testing.T) {
	svc, _, _, _ := newTest(t)
	svc.d.Interfaces = func([]string) ([]PanelInterface, error) {
		return []PanelInterface{
			{Name: "eth1", Addrs: []string{"192.0.2.10"}, Up: true},
			{Name: "eth2", Addrs: []string{"198.51.100.10"}, Up: true},
		}, nil
	}
	root := t.TempDir()
	old := sysNet
	sysNet = root
	t.Cleanup(func() { sysNet = old })
	for _, d := range []string{"eth1", "eth2", "vrf-blue"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("../vrf-blue", filepath.Join(root, "eth1", "master")); err != nil {
		t.Fatal(err)
	}
	plan := listenPlan{interfaces: []string{"vrf-blue"}}
	ctx := t.Context()
	if !svc.reaches(ctx, plan, netip.MustParseAddr("192.0.2.10")) {
		t.Fatal("a VRF slave address does not reach the VRF master socket")
	}
	if svc.reaches(ctx, plan, netip.MustParseAddr("198.51.100.10")) {
		t.Fatal("an address outside the VRF reaches it")
	}
	if svc.reaches(server.WithListenDevice(ctx, "eth2"), plan, netip.MustParseAddr("192.0.2.10")) {
		t.Fatal("a known listener device lost to the address guess")
	}
}

func TestFirstAddrs(t *testing.T) {
	ifaces := []PanelInterface{
		{Name: "lo", Addrs: []string{"127.0.0.1", "::1"}},
		{Name: "eth0", Addrs: []string{"fe80::1", "192.0.2.10", "2001:db8::10", "192.0.2.11"}},
		{Name: "wg0", Addrs: []string{"10.8.0.1", "fd00::1"}},
	}
	for _, c := range []struct {
		names  []string
		family string
		v4, v6 string
	}{
		{nil, "", "192.0.2.10", "2001:db8::10"},
		{nil, FamilyIPv4, "192.0.2.10", ""},
		{nil, FamilyIPv6, "", "2001:db8::10"},
		{[]string{"wg0"}, "", "10.8.0.1", "fd00::1"},
		{[]string{"lo"}, "", "", ""},
	} {
		if v4, v6 := firstAddrs(ifaces, c.names, c.family); v4 != c.v4 || v6 != c.v6 {
			t.Errorf("%v %q: got %q %q, want %q %q", c.names, c.family, v4, v6, c.v4, c.v6)
		}
	}
}
