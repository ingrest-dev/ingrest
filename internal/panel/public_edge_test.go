package panel

import (
	"database/sql"
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/config"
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
	check("on with a domain", v, FamilyBoth, false, "https://hooks.example.com:")
	applies := fs.applies

	if v, err = put(pub(PanelPublic{Port: v.Public.Port, Domain: "hooks.example.com", Certificate: "cert-1", WebServer: new(true)})); err != nil {
		t.Fatal(err)
	}
	check("through the web server", v, FamilyBoth, true, "https://hooks.example.com")
	if v.PublicURL != "https://hooks.example.com" || fs.applies != applies+1 {
		t.Fatalf("edge url %q, applies %d", v.PublicURL, fs.applies-applies)
	}
	port := v.Public.Port

	if v, err = put(pub(PanelPublic{Port: port, Domain: "hooks.example.com", Certificate: "cert-1"})); err != nil {
		t.Fatal(err)
	}
	check("omitted web_server keeps it", v, FamilyBoth, true, "https://hooks.example.com")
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
