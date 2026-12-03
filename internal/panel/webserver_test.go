package panel

import (
	"errors"
	"net/netip"
	"slices"
	"testing"
)

func TestPanelDomainWebServerSequence(t *testing.T) {
	svc, fs, srv, cfg := newTest(t)
	client := netip.MustParseAddr("203.0.113.7")
	const entry = "/entry-path-123"
	check := func(step, domain, certHost string, viaEdge bool, urls ...string) {
		t.Helper()
		site := mainSite(t, svc)
		if (site != nil) != viaEdge {
			t.Fatalf("%s: edge site %+v, want %v", step, site, viaEdge)
		}
		if viaEdge && site.Spec.Domains[0] != domain {
			t.Fatalf("%s: edge site domains %v", step, site.Spec.Domains)
		}
		if ed, _ := svc.EdgeDomain(t.Context()); (ed != "") != viaEdge {
			t.Fatalf("%s: edge domain %q", step, ed)
		}
		if srv.panelHost != certHost || (certHost != "") != (srv.panelCert != "") {
			t.Fatalf("%s: panel port certificate %q %q, want %q", step, srv.panelHost, srv.panelCert, certHost)
		}
		v, err := svc.Access(t.Context(), client)
		if err != nil {
			t.Fatal(err)
		}
		if v.WebServer == nil || *v.WebServer != viaEdge || v.Domain != domain {
			t.Fatalf("%s: view %+v", step, v.PanelAccess)
		}
		if !slices.Equal(v.URLs, urls) {
			t.Fatalf("%s: urls %v, want %v", step, v.URLs, urls)
		}
	}
	update := func(in PanelAccess) {
		t.Helper()
		in.Port = 24817
		if _, err := svc.Update(t.Context(), in, client, false, "admin"); err != nil {
			t.Fatal(err)
		}
	}
	ip := "https://127.0.0.1:24817" + entry
	direct := "https://panel.example.com:24817" + entry
	edge := "https://panel.example.com" + entry

	if err := svc.saveJSON(t.Context(), accessKey, domainSetting{Domain: "panel.example.com", Certificate: "cert-1", WebServer: true}); err != nil {
		t.Fatal(err)
	}
	if err := svc.ApplyPanelCert(t.Context()); err != nil {
		t.Fatal(err)
	}
	check("stored setting with the web server", "panel.example.com", "panel.example.com", true, edge, direct, ip)

	update(PanelAccess{Domain: "panel.example.com", Certificate: "cert-1"})
	check("allowlist save without the field", "panel.example.com", "panel.example.com", true, edge, direct, ip)
	if fs.applies != 0 {
		t.Fatalf("an unchanged edge site was applied %d times", fs.applies)
	}

	update(PanelAccess{Domain: "panel.example.com", Certificate: "cert-1", WebServer: new(false)})
	check("web server off", "panel.example.com", "panel.example.com", false, direct, ip)
	if fs.applies != 1 || fs.last != nil {
		t.Fatalf("edge site not removed: %d %+v", fs.applies, fs.last)
	}

	cfg.ListenInterfaces = []string{"wg0"}
	update(PanelAccess{Domain: "panel.example.com", Certificate: "cert-1"})
	check("private network allows the direct domain", "panel.example.com", "panel.example.com", false, direct, ip)
	if _, err := svc.Update(t.Context(), PanelAccess{Domain: "panel.example.com", Certificate: "cert-1", WebServer: new(true), Port: 24817}, client, false, "admin"); !errors.Is(err, ErrPanelDomain) {
		t.Fatalf("web server under the private network restriction: %v", err)
	}
	check("refused web server changes nothing", "panel.example.com", "panel.example.com", false, direct, ip)
	cfg.ListenInterfaces = nil

	update(PanelAccess{Domain: "panel.example.com", Certificate: "cert-1", WebServer: new(true)})
	check("web server on", "panel.example.com", "panel.example.com", true, edge, direct, ip)
	if fs.applies != 2 || fs.last == nil {
		t.Fatalf("edge site not applied: %d", fs.applies)
	}

	update(PanelAccess{Domain: "panel.example.com"})
	check("certificate removed", "panel.example.com", "", true, "http://panel.example.com"+entry, ip)

	update(PanelAccess{})
	check("domain removed", "", "", false, ip)
	if fs.last != nil {
		t.Fatalf("edge site kept: %+v", fs.last)
	}

	update(PanelAccess{Domain: "panel.example.com", Certificate: "cert-1"})
	check("new domain starts without the web server", "panel.example.com", "panel.example.com", false, direct, ip)

	update(PanelAccess{Domain: "panel.example.com", WebServer: new(false)})
	check("direct domain without a certificate", "panel.example.com", "", false, ip)
}
