package panel

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/netifs"
	"github.com/ingrest-dev/ingrest/internal/netifs/netifstest"
	"github.com/ingrest-dev/ingrest/internal/sites"
)

func TestPublicWebServerAndFamilySequence(t *testing.T) {
	svc, fs, srv, cfg := newTest(t)
	cfg.Listen = ":24817"
	client := netip.MustParseAddr("203.0.113.7")
	put := func(in PanelAccess) (*PanelAccessView, error) {
		in.Port = 24817
		return svc.Update(t.Context(), in, client, true, "admin")
	}
	pub := func(p PanelPublic) PanelAccess {
		p.Enabled = true
		return PanelAccess{Public: &p}
	}
	check := func(step string, v *PanelAccessView, family string, edge bool, url string) {
		t.Helper()
		if v.Public.Family != family || v.Public.WebServer == nil || *v.Public.WebServer != edge {
			t.Fatalf("%s: view %+v", step, v.Public)
		}
		if !strings.HasPrefix(v.PublicURL, url) {
			t.Fatalf("%s: public url %q, want %q...", step, v.PublicURL, url)
		}
		if got := familyOfHost(srv.public); got != family {
			t.Fatalf("%s: server binds %q (%s)", step, srv.public, got)
		}
		if disk, err := config.Load(cfg.Path()); err != nil || disk.PublicListen != srv.public {
			t.Fatalf("%s: config %q, server %q (%v)", step, disk.PublicListen, srv.public, err)
		}
		list, err := svc.Sites(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		site := pick(list, sites.PublicSite)
		if (site != nil) != edge {
			t.Fatalf("%s: public edge site %+v", step, site)
		}
		if edge {
			if site.Spec.Domains[0] != "hooks.example.com" || site.Spec.Upstreams[0].Servers[0].Address != "unix:/run/ingrest-edge/panel/"+sites.PublicSocket {
				t.Fatalf("%s: public edge site %+v", step, site.Spec)
			}
			if fs.all == nil || pick(fs.all, sites.PublicSite) == nil {
				t.Fatalf("%s: the edge did not get the public site: %+v", step, fs.all)
			}
		}
	}

	v, err := put(pub(PanelPublic{Domain: "hooks.example.com", Certificate: "cert-1"}))
	if err != nil {
		t.Fatal(err)
	}
	check("on with a domain", v, FamilyAny, false, "https://hooks.example.com:")
	applies := fs.applies

	if v, err = put(pub(PanelPublic{Port: v.Public.Port, Domain: "hooks.example.com", Certificate: "cert-1", WebServer: new(true)})); err != nil {
		t.Fatal(err)
	}
	check("through the web server", v, FamilyAny, true, "https://hooks.example.com")
	if v.PublicURL != "https://hooks.example.com" || fs.applies != applies+1 {
		t.Fatalf("edge url %q, applies %d", v.PublicURL, fs.applies-applies)
	}
	port := v.Public.Port

	if v, err = put(pub(PanelPublic{Port: port, Domain: "hooks.example.com", Certificate: "cert-1"})); err != nil {
		t.Fatal(err)
	}
	check("omitted web_server keeps it", v, FamilyAny, true, "https://hooks.example.com")
	if fs.applies != applies+1 {
		t.Fatal("an unchanged public site was applied again")
	}

	if v, err = put(pub(PanelPublic{Port: port, Domain: "hooks.example.com", Certificate: "cert-1", Family: FamilyIPv4})); err != nil {
		t.Fatal(err)
	}
	check("ipv4", v, FamilyIPv4, true, "https://hooks.example.com")
	if _, p, _ := net.SplitHostPort(srv.public); p != itoa(port) {
		t.Fatalf("family change moved the port: %q", srv.public)
	}
	if v, err = put(pub(PanelPublic{Port: port, Domain: "hooks.example.com", Certificate: "cert-1", Family: FamilyIPv6})); err != nil {
		t.Fatal(err)
	}
	check("ipv6", v, FamilyIPv6, true, "https://hooks.example.com")

	in := PanelAccess{Domain: "hooks.example.com", Certificate: "cert-1", WebServer: new(true)}
	if _, err := put(in); !refused(err, "domain") {
		t.Fatalf("panel and public address on one domain through the web server: %v", err)
	}
	if v, err = put(PanelAccess{Domain: "hooks.example.com", Certificate: "cert-1"}); err != nil {
		t.Fatalf("the same domain on the panel port only: %v", err)
	}
	check("panel domain on its port", v, FamilyIPv6, true, "https://hooks.example.com")
	in = PanelAccess{Domain: "panel.example.com", Certificate: "cert-1", WebServer: new(true)}
	if _, err = put(in); err != nil {
		t.Fatal(err)
	}
	if fs.last == nil || pick(fs.all, sites.PublicSite) == nil {
		t.Fatalf("panel edge change dropped the public site: %+v", fs.all)
	}
	in.Public = &PanelPublic{Enabled: true, Port: port, Domain: "panel.example.com", Certificate: "cert-1", WebServer: new(true)}
	if _, err := put(in); !refused(err, "public.web_server") {
		t.Fatalf("public address moved onto the panel edge domain: %v", err)
	}

	in = PanelAccess{Domain: "panel.example.com", Certificate: "cert-1", Public: &PanelPublic{Enabled: true, Port: port, Domain: "hooks.example.com", Certificate: "cert-1", WebServer: new(false)}}
	if v, err = put(in); err != nil {
		t.Fatal(err)
	}
	check("web server off", v, FamilyIPv6, false, "https://hooks.example.com:")
	if pick(fs.all, sites.PublicSite) != nil || fs.last == nil {
		t.Fatalf("public site kept or panel site lost: %+v", fs.all)
	}

	in.Public = &PanelPublic{Enabled: true, Port: port, Domain: "hooks.example.com", Certificate: "cert-1", WebServer: new(true)}
	if _, err = put(in); err != nil {
		t.Fatal(err)
	}
	if v, err = put(PanelAccess{Domain: "panel.example.com", Certificate: "cert-1", Public: &PanelPublic{Enabled: false}}); err != nil {
		t.Fatal(err)
	}
	if v.Public.Enabled || srv.public != "" || pick(fs.all, sites.PublicSite) != nil || fs.last == nil {
		t.Fatalf("public off: view %+v server %q sites %+v", v.Public, srv.public, fs.all)
	}
	if _, err := svc.d.Store.Q.GetSetting(t.Context(), publicKey); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("public setting kept: %v", err)
	}
	list, _ := svc.Sites(t.Context())
	if pick(list, sites.PublicSite) != nil {
		t.Fatal("the edge still renders the public site")
	}
}

func TestPublicFamilyPinned(t *testing.T) {
	svc, _, _, _ := newTest(t)
	in := PanelAccess{Port: 24817, Public: &PanelPublic{Enabled: true, Family: FamilyIPv6}}
	if _, err := svc.Update(t.Context(), in, netip.MustParseAddr("203.0.113.7"), true, "admin"); !refused(err, "public.family") {
		t.Fatalf("IPv6 on a public port pinned to 127.0.0.1: %v", err)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestPublicOffKeepsEverythingWhenTheWebServerFails(t *testing.T) {
	svc, fs, srv, cfg := newTest(t)
	cfg.Listen = ":24817"
	client := netip.MustParseAddr("203.0.113.7")
	in := PanelAccess{Port: 24817, Public: &PanelPublic{Enabled: true, Port: 24900, Domain: "hooks.example.com", Certificate: "cert-1", WebServer: new(true)}}
	if _, err := svc.Update(t.Context(), in, client, true, "admin"); err != nil {
		t.Fatal(err)
	}
	fs.fail = errors.New("edge down")
	in.Public = &PanelPublic{Enabled: false}
	if _, err := svc.Update(t.Context(), in, client, true, "admin"); err == nil {
		t.Fatal("want the web server error")
	}
	disk, err := config.Load(cfg.Path())
	if err != nil || disk.PublicListen == "" || cfg.PublicListen != disk.PublicListen || srv.public != disk.PublicListen {
		t.Fatalf("public address after a failed off: disk %q running %q server %q (%v)", disk.PublicListen, cfg.PublicListen, srv.public, err)
	}
	if pub, err := svc.publicSetting(t.Context()); err != nil || pub.Domain != "hooks.example.com" {
		t.Fatalf("setting %+v %v", pub, err)
	}
	if os.Geteuid() == 0 {
		return
	}
	fs.fail = nil
	dir := filepath.Dir(cfg.Path())
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	applies := fs.applies
	_, err = svc.Update(t.Context(), in, client, true, "admin")
	if cerr := os.Chmod(dir, 0o700); cerr != nil {
		t.Fatal(cerr)
	}
	if err == nil {
		t.Fatal("a config that cannot be saved must fail the change")
	}
	if pub, err := svc.publicSetting(t.Context()); err != nil || pub.Domain != "hooks.example.com" || fs.applies != applies {
		t.Fatalf("the public site went while config.yaml keeps the public listener: %+v %v", pub, err)
	}
}

func TestPublicInterfacesSequence(t *testing.T) {
	svc, _, srv, cfg := newTest(t)
	cfg.Listen = ":24817"
	svc.d.Interfaces = netifstest.Source(
		netifstest.Iface("eth0", true, "198.51.100.10", "2001:db8::10"),
		netifstest.Iface("wg0", true, "10.8.0.1"),
		netifstest.Iface("tailscale0", true, "100.64.0.2"),
		netifstest.Iface("wg1", false, "10.9.0.1"),
		netifstest.Iface("wg2", true),
	)
	srv.missing = []string{"wg9"}
	client := netip.MustParseAddr("203.0.113.7")
	notified := 0
	svc.d.OnAccess = func(context.Context) { notified++ }
	port := 0
	put := func(p *PanelPublic) (*PanelAccessView, error) {
		if p != nil && p.Enabled && p.Port == 0 {
			p.Port = port
		}
		return svc.Update(t.Context(), PanelAccess{Port: 24817, Public: p}, client, true, "admin")
	}
	check := func(step string, v *PanelAccessView, want []string, notify bool, host string, listening bool) {
		t.Helper()
		if u, _ := url.Parse(v.PublicURL); u.Hostname() != host {
			t.Fatalf("%s: public URL %q, want host %q", step, v.PublicURL, host)
		}
		if v.PublicListening != listening {
			t.Fatalf("%s: public port listening %v, want %v", step, v.PublicListening, listening)
		}
		if v.Public.Interfaces == nil {
			v.Public.Interfaces = []string{}
		}
		if !slices.Equal(v.Public.Interfaces, want) {
			t.Fatalf("%s: view %v, want %v", step, v.Public.Interfaces, want)
		}
		disk, err := config.Load(cfg.Path())
		if err != nil || !slices.Equal(append([]string{}, disk.PublicInterfaces...), want) || !slices.Equal(append([]string{}, cfg.PublicInterfaces...), want) {
			t.Fatalf("%s: config on disk %v, in memory %v (%v)", step, disk.PublicInterfaces, cfg.PublicInterfaces, err)
		}
		if !slices.Equal(append([]string{}, srv.publicIfaces...), want) {
			t.Fatalf("%s: the public port listens on %v, want %v", step, srv.publicIfaces, want)
		}
		pub, _ := svc.publicSetting(t.Context())
		if len(want) > 0 && pub.viaEdge() {
			t.Fatalf("%s: interfaces %v together with the web server", step, want)
		}
		if (notified > 0) != notify {
			t.Fatalf("%s: firewall notified %d times, want %v", step, notified, notify)
		}
		notified = 0
		if v.Public.Enabled {
			port = v.Public.Port
		}
	}
	const domain, cert = "hooks.example.com", "cert-1"
	steps := []struct {
		name   string
		in     *PanelPublic
		want   []string
		notify bool
		field  string
		host   string
		idle   bool
	}{
		{name: "on", in: &PanelPublic{Enabled: true}, want: []string{}, notify: true, host: "192.0.2.10"},
		{name: "two interfaces, one twice", in: &PanelPublic{Enabled: true, Interfaces: []string{"wg0", "eth0", "wg0"}}, want: []string{"eth0", "wg0"}, notify: true, host: "198.51.100.10"},
		{name: "omitted keeps them", in: &PanelPublic{Enabled: true, Family: FamilyIPv4}, want: []string{"eth0", "wg0"}, notify: true, host: "198.51.100.10"},
		{name: "same list again", in: &PanelPublic{Enabled: true, Family: FamilyIPv4, Interfaces: []string{"wg0", "eth0"}}, want: []string{"eth0", "wg0"}, host: "198.51.100.10"},
		{name: "bad name points at its own index", in: &PanelPublic{Enabled: true, Interfaces: []string{"eth0", "bad name!"}}, want: []string{"eth0", "wg0"}, field: "public.interfaces[1]", host: "198.51.100.10"},
		{name: "not on the host yet", in: &PanelPublic{Enabled: true, Interfaces: []string{"wg9"}}, want: []string{"wg9"}, notify: true, idle: true},
		{name: "web server refused while interfaces stay", in: &PanelPublic{Enabled: true, Domain: domain, Certificate: cert, WebServer: new(true)}, want: []string{"wg9"}, field: "public.web_server", idle: true},
		{name: "domain without the web server", in: &PanelPublic{Enabled: true, Domain: domain, Certificate: cert, WebServer: new(false)}, want: []string{"wg9"}, host: domain, idle: true},
		{name: "empty list clears", in: &PanelPublic{Enabled: true, Domain: domain, Certificate: cert, Interfaces: []string{}}, want: []string{}, notify: true, host: domain},
		{name: "through the web server", in: &PanelPublic{Enabled: true, Domain: domain, Certificate: cert, WebServer: new(true)}, want: []string{}, host: domain},
		{name: "interfaces refused with the web server", in: &PanelPublic{Enabled: true, Domain: domain, Certificate: cert, Interfaces: []string{"tailscale0"}}, want: []string{}, field: "public.interfaces", host: domain},
		{name: "web server off and tailnet only at once", in: &PanelPublic{Enabled: true, Domain: domain, Certificate: cert, WebServer: new(false), Interfaces: []string{"tailscale0"}}, want: []string{"tailscale0"}, notify: true, host: domain},
		{name: "tailnet only without a domain", in: &PanelPublic{Enabled: true, Domain: "", Interfaces: []string{"tailscale0"}}, want: []string{"tailscale0"}, host: "100.64.0.2"},
		{name: "IPv6 on eth0", in: &PanelPublic{Enabled: true, Family: FamilyIPv6, Interfaces: []string{"eth0"}}, want: []string{"eth0"}, notify: true, host: "2001:db8::10"},
		{name: "down interface listens without an address", in: &PanelPublic{Enabled: true, Family: FamilyAny, Interfaces: []string{"wg1"}}, want: []string{"wg1"}, notify: true},
		{name: "up without an address", in: &PanelPublic{Enabled: true, Interfaces: []string{"wg2"}}, want: []string{"wg2"}, notify: true},
		{name: "IPv6 where only IPv4 is", in: &PanelPublic{Enabled: true, Family: FamilyIPv6, Interfaces: []string{"wg0"}}, want: []string{"wg0"}, notify: true},
		{name: "off", in: &PanelPublic{}, want: []string{}, notify: true, idle: true},
		{name: "on again listens everywhere", in: &PanelPublic{Enabled: true}, want: []string{}, notify: true, host: "192.0.2.10"},
	}
	for _, step := range steps {
		v, err := put(step.in)
		if step.field != "" {
			var fe *fielderr.Error
			if !errors.As(err, &fe) || fe.Field != step.field {
				t.Fatalf("%s: error %v, want field %s", step.name, err, step.field)
			}
			if v, err = svc.Access(t.Context(), client); err != nil {
				t.Fatal(err)
			}
		} else if err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		check(step.name, v, step.want, step.notify, step.host, !step.idle)
	}
}

func TestPublicInterfacesNeedAnUnpinnedHost(t *testing.T) {
	svc, _, srv, cfg := newTest(t)
	cfg.Listen = ":24817"
	client := netip.MustParseAddr("203.0.113.7")
	put := func(p *PanelPublic) (*PanelAccessView, error) {
		return svc.Update(t.Context(), PanelAccess{Port: 24817, Public: p}, client, true, "admin")
	}
	v, err := put(&PanelPublic{Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	pinned := "192.0.2.5:" + strconv.Itoa(v.Public.Port)
	srv.public, cfg.PublicListen = pinned, pinned
	if err := cfg.Save(cfg.Path()); err != nil {
		t.Fatal(err)
	}
	for _, in := range []*PanelPublic{
		{Enabled: true, Port: v.Public.Port, Interfaces: []string{"eth0"}},
		{Enabled: true, Port: v.Public.Port, Family: FamilyAny, Interfaces: []string{"eth0", "wg0"}},
	} {
		var fe *fielderr.Error
		if _, err := put(in); !errors.As(err, &fe) || fe.Field != "public.interfaces" {
			t.Fatalf("interfaces on a pinned host %v: %v", in.Interfaces, err)
		}
		disk, err := config.Load(cfg.Path())
		if err != nil || len(disk.PublicInterfaces) > 0 || len(srv.publicIfaces) > 0 {
			t.Fatalf("config after a refusal: %v %v, bound %v", disk, err, srv.publicIfaces)
		}
	}
}

func TestPublicURLSkipsInterfacesThatAreDown(t *testing.T) {
	svc, _, _, cfg := newTest(t)
	cfg.Listen = ":24817"
	eth0, wg0 := true, true
	svc.d.Interfaces = func(...string) []netifs.HostInterface {
		return []netifs.HostInterface{netifstest.Iface("eth0", eth0, "198.51.100.10"), netifstest.Iface("wg0", wg0, "10.8.0.1")}
	}
	client := netip.MustParseAddr("203.0.113.7")
	if _, err := svc.Update(t.Context(), PanelAccess{Port: 24817, Public: &PanelPublic{Enabled: true, Interfaces: []string{"eth0", "wg0"}}}, client, true, "admin"); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		name      string
		eth0, wg0 bool
		host      string
	}{
		{"both up", true, true, "198.51.100.10"},
		{"eth0 down", false, true, "10.8.0.1"},
		{"both down: no URL, routes stay on the main port", false, false, ""},
		{"eth0 back", true, false, "198.51.100.10"},
	} {
		eth0, wg0 = step.eth0, step.wg0
		v, err := svc.Access(t.Context(), client)
		if err != nil {
			t.Fatal(err)
		}
		if u, _ := url.Parse(v.PublicURL); u.Hostname() != step.host {
			t.Fatalf("%s: public URL %q, want host %q", step.name, v.PublicURL, step.host)
		}
	}
}
