package panel

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

func TestPublicAddressEditSequence(t *testing.T) {
	svc, _, srv, cfg := newTest(t)
	notified := 0
	svc.d.OnAccess = func(_ context.Context) { notified++ }
	client := netip.MustParseAddr("203.0.113.7")
	base := PanelAccess{Port: 24817}
	put := func(pub *PanelPublic, restricted ...string) (*PanelAccessView, error) {
		in := base
		in.Public = pub
		srv.restricted = len(restricted) > 0
		return svc.Update(t.Context(), in, client, true, "admin")
	}
	saved := func() *config.Config {
		t.Helper()
		c, err := config.Load(cfg.Path())
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	invariants := func(step string, v *PanelAccessView, on bool) {
		t.Helper()
		if (srv.public != "") != on || v.Public.Enabled != on || (v.PublicURL != "") != on {
			t.Fatalf("%s: server %q view %+v url %q", step, srv.public, v.Public, v.PublicURL)
		}
		if c := saved(); c.PublicListen != srv.public || cfg.PublicListen != srv.public {
			t.Fatalf("%s: saved %q live %q server %q", step, c.PublicListen, cfg.PublicListen, srv.public)
		}
		if on {
			_, p, _ := net.SplitHostPort(srv.public)
			if p == "24817" || p == "80" || p == "443" || v.Public.Port == 0 || strconv.Itoa(v.Public.Port) != p {
				t.Fatalf("%s: port %s view %d", step, p, v.Public.Port)
			}
			if _, err := os.Stat(cfg.PublicTLS.Cert); err != nil || srv.own != cfg.PublicTLS.Cert {
				t.Fatalf("%s: own certificate %q loaded %q: %v", step, cfg.PublicTLS.Cert, srv.own, err)
			}
		}
	}

	v, err := put(nil)
	if err != nil {
		t.Fatal(err)
	}
	invariants("untouched", v, false)
	if v, err = put(nil, "203.0.113.0/24"); err != nil || len(v.Warnings) != 1 || v.Warnings[0] != WarnPublicOff {
		t.Fatalf("allowlist with the public address off: %v %v", v, err)
	}
	if notified != 0 {
		t.Fatalf("a panel save without changes notified the firewall %d times", notified)
	}

	v, err = put(&PanelPublic{Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	invariants("enabled", v, true)
	if notified != 1 {
		t.Fatalf("enabling the public address notified %d times, want one", notified)
	}
	if len(v.Warnings) != 0 || !strings.HasPrefix(v.PublicURL, "https://127.0.0.1:") {
		t.Fatalf("enabled view %+v", v)
	}
	first := srv.public

	if v, err = put(&PanelPublic{Enabled: true}); err != nil || srv.public != first {
		t.Fatalf("re-saving keeps the port: %q %v", srv.public, err)
	}
	invariants("kept", v, true)
	if notified != 1 {
		t.Fatalf("re-saving notified the firewall: %d", notified)
	}

	port := freeTestPort(t)
	if v, err = put(&PanelPublic{Enabled: true, Port: port}); err != nil {
		t.Fatal(err)
	}
	invariants("new port", v, true)
	if v.Public.Port != port {
		t.Fatalf("port %d", v.Public.Port)
	}

	for _, bad := range []PanelPublic{
		{Enabled: true, Port: 443},
		{Enabled: true, Port: 24817},
		{Enabled: true, Port: port, Domain: "*.example.com"},
		{Enabled: true, Port: port, Domain: "hooks.example.com", Certificate: "cert-2"},
		{Enabled: true, Port: port, Domain: "other.example.com", Certificate: "cert-1"},
	} {
		_, err := put(&bad)
		var fe *fielderr.Error
		if !errors.As(err, &fe) || !strings.HasPrefix(fe.Field, "public.") {
			t.Fatalf("%+v accepted: %v", bad, err)
		}
		v, _ = svc.Access(t.Context(), client)
		invariants("refused", v, true)
		if v.Public.Port != port || v.Public.Domain != "" || srv.cert != "" {
			t.Fatalf("a refused change applied: %+v cert %q", v.Public, srv.cert)
		}
	}

	if v, err = put(&PanelPublic{Enabled: true, Port: port, Domain: "Hooks.Example.com", Certificate: "cert-1"}); err != nil {
		t.Fatal(err)
	}
	invariants("domain", v, true)
	if v.Public.Domain != "hooks.example.com" || !strings.HasSuffix(srv.cert, "cert-1.pem") || v.PublicURL != "https://hooks.example.com:"+strconv.Itoa(port) {
		t.Fatalf("domain view %+v url %q cert %q", v.Public, v.PublicURL, srv.cert)
	}
	if svc.PublicCertificate(t.Context()) != "cert-1" {
		t.Fatal("the public certificate is not reported as used")
	}

	if v, err = put(&PanelPublic{Enabled: true, Port: port}); err != nil || srv.cert != "" || v.Public.Domain != "" {
		t.Fatalf("domain removed: %+v cert %q %v", v.Public, srv.cert, err)
	}
	invariants("domain removed", v, true)

	srv.failListen = true
	other := freeTestPort(t)
	if _, err := put(&PanelPublic{Enabled: true, Port: other}); err == nil {
		t.Fatal("a port that cannot be bound was accepted")
	}
	srv.failListen = false
	v, _ = svc.Access(t.Context(), client)
	invariants("bind failed", v, true)
	if v.Public.Port != port {
		t.Fatalf("a failed bind moved the port to %d", v.Public.Port)
	}

	if v, err = put(&PanelPublic{Enabled: false}); err != nil {
		t.Fatal(err)
	}
	invariants("off", v, false)
	if svc.PublicCertificate(t.Context()) != "" || len(svc.PublicOff()) != 1 {
		t.Fatal("off still reports the public address")
	}
	if v, err = put(&PanelPublic{Enabled: false}); err != nil {
		t.Fatal(err)
	}
	invariants("off again", v, false)
	if notified != 3 {
		t.Fatalf("firewall notified %d times", notified)
	}
}

func freeTestPort(t *testing.T) int {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestPublicAddressAppliesOnlyAfterTheWholeUpdateValidates(t *testing.T) {
	svc, _, srv, cfg := newTest(t)
	client := netip.MustParseAddr("203.0.113.7")
	update := func(in PanelAccess) (*PanelAccessView, error) {
		return svc.Update(t.Context(), in, client, true, "admin")
	}
	port := freeTestPort(t)
	if _, err := update(PanelAccess{Port: 24817, Public: &PanelPublic{Enabled: true, Port: port}}); err != nil {
		t.Fatal(err)
	}
	on := srv.public

	other := freeTestPort(t)
	if _, err := update(PanelAccess{Port: 443, Public: &PanelPublic{Enabled: true, Port: other}}); err == nil {
		t.Fatal("main port 443 accepted")
	}
	if srv.public != on || cfg.PublicListen != on {
		t.Fatalf("a refused update moved the public port: server %q config %q", srv.public, cfg.PublicListen)
	}

	wild := ":" + strconv.Itoa(port)
	srv.public, cfg.PublicListen = wild, wild
	if _, err := update(PanelAccess{Port: 24817, Public: &PanelPublic{Enabled: true, Port: port}}); err != nil || srv.public != wild {
		t.Fatalf("re-saving the same port rebound it: %q %v", srv.public, err)
	}
	if _, err := update(PanelAccess{Port: 24817, Public: &PanelPublic{Enabled: true, Port: other}}); err != nil || srv.public != ":"+strconv.Itoa(other) {
		t.Fatalf("a new port changed the host: %q %v", srv.public, err)
	}

	restrict := func(on bool) {
		cfg.ListenInterfaces = nil
		if on {
			cfg.ListenInterfaces = []string{"wg0"}
		}
	}
	restrict(true)
	if _, err := update(PanelAccess{Port: 24817, Domain: "panel.example.com", WebServer: new(true)}); !errors.Is(err, ErrPanelDomain) {
		t.Fatalf("a panel domain while restricted to the private network: %v", err)
	}
	if v, err := update(PanelAccess{Port: 24817}); err != nil || v.Domain != "" {
		t.Fatalf("other changes while restricted: %v %v", v, err)
	}
	restrict(false)
	if v, err := update(PanelAccess{Port: 24817, Domain: "panel.example.com", WebServer: new(true)}); err != nil || v.Domain != "panel.example.com" {
		t.Fatalf("a panel domain without the restriction: %v %v", v, err)
	}
	restrict(true)
	if _, err := update(PanelAccess{Port: 24817, Domain: "panel.example.com"}); err != nil {
		t.Fatalf("keeping the existing domain is not a new one: %v", err)
	}
}

func TestPortAndPublicInOneUpdate(t *testing.T) {
	svc, _, srv, cfg := newTest(t)
	client := netip.MustParseAddr("203.0.113.7")
	update := func(in PanelAccess) (*PanelAccessView, error) {
		return svc.Update(t.Context(), in, client, true, "admin")
	}
	invariants := func(step, listen, entry string) {
		t.Helper()
		c, err := config.Load(cfg.Path())
		if err != nil {
			t.Fatal(err)
		}
		if c.Listen != listen || cfg.Listen != listen || c.EntryPath != entry || cfg.EntryPath != entry {
			t.Fatalf("%s: saved %q %q live %q %q, want %q %q", step, c.Listen, c.EntryPath, cfg.Listen, cfg.EntryPath, listen, entry)
		}
		if c.PublicListen != srv.public || cfg.PublicListen != srv.public {
			t.Fatalf("%s: public saved %q live %q server %q", step, c.PublicListen, cfg.PublicListen, srv.public)
		}
	}

	panelPort, pubPort := freeTestPort(t), freeTestPort(t)
	listen := "127.0.0.1:" + strconv.Itoa(panelPort)
	v, err := update(PanelAccess{Port: panelPort, EntryPath: "/Entry_Path_456", Public: &PanelPublic{Enabled: true, Port: pubPort}})
	if err != nil || !v.Restart {
		t.Fatalf("port, entry path and public address: %v %v", v, err)
	}
	invariants("together", listen, "/Entry_Path_456")
	if srv.public != "127.0.0.1:"+strconv.Itoa(pubPort) {
		t.Fatalf("public %q", srv.public)
	}

	next := freeTestPort(t)
	if _, err := update(PanelAccess{Port: next, Public: &PanelPublic{Enabled: true, Port: next}}); err == nil {
		t.Fatal("the public port equal to the new panel port was accepted")
	}
	invariants("same ports refused", listen, "/Entry_Path_456")

	if _, err := update(PanelAccess{Port: next, Public: &PanelPublic{Enabled: false}}); err != nil {
		t.Fatal(err)
	}
	invariants("port with public off", "127.0.0.1:"+strconv.Itoa(next), "/Entry_Path_456")
	if srv.public != "" {
		t.Fatalf("public still on: %q", srv.public)
	}
}
