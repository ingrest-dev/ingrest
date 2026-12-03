package app

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/firewall"
)

func TestAllowIPsMoveToTheFirewall(t *testing.T) {
	a, srv := newTestAppWith(t, func(c *config.Config) { c.AllowIPs = []string{"192.0.2.0/24", "198.51.100.7"} })
	ctx := t.Context()
	st, err := a.FW.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(st.Config.Access, func(p firewall.PortAccess) bool { return p.Service == firewall.ServicePanel })
	if i < 0 || strings.Join(st.Config.Access[i].Sources, " ") != "192.0.2.0/24 198.51.100.7" {
		t.Fatalf("panel access %+v", st.Config.Access)
	}
	if data, err := os.ReadFile(a.Config.Path()); err != nil || strings.Contains(string(data), "allow_ips") || len(a.Config.AllowIPs) != 0 {
		t.Fatalf("allow_ips stays in the config: %v %s", err, data)
	}
	if !a.Server.Restricted() {
		t.Fatal("the panel is open")
	}
	set, err := a.FW.PanelAccess(ctx)
	if err != nil || !set.Contains(netip.MustParseAddr("192.0.2.9")) || set.Contains(netip.MustParseAddr("127.0.0.1")) {
		t.Fatalf("panel set: %v", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/secret-entry-path", nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := srv.Client().Do(req); err == nil {
		resp.Body.Close()
		t.Fatalf("a request from outside the sources got %d", resp.StatusCode)
	}
}

func manyAllowIPs(extra ...string) []string {
	out := slices.Clone(extra)
	for i := range 129 {
		out = append(out, netip.AddrFrom4([4]byte{198, 51, byte(100 + i/250), byte(1 + i%250)}).String())
	}
	return out
}

func reachable(t *testing.T, srv *httptest.Server) bool {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/secret-entry-path", nil)
	if err != nil {
		t.Fatal(err)
	}
	c := srv.Client()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return true
}

func TestAllowIPsTheFirewallRefusesKeepLimitingThePanel(t *testing.T) {
	a, srv := newTestAppWith(t, func(c *config.Config) { c.AllowIPs = manyAllowIPs() })
	ctx := t.Context()
	if !a.Server.Restricted() || reachable(t, srv) {
		t.Fatal("the panel opened when allow_ips could not move")
	}
	if data, err := os.ReadFile(a.Config.Path()); err != nil || !strings.Contains(string(data), "allow_ips") {
		t.Fatalf("allow_ips dropped from the config: %v", err)
	}
	st, err := a.FW.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Config.Access) != 0 {
		t.Fatalf("access %+v", st.Config.Access)
	}
	kept := func(want int) {
		t.Helper()
		st, err := a.FW.State(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(st.KeptAllow) != want {
			t.Fatalf("state shows %d kept allow_ips, want %d", len(st.KeptAllow), want)
		}
	}
	kept(129)
	cfg := st.Config
	cfg.Access = []firewall.PortAccess{{Service: firewall.ServicePanel, Sources: []string{"127.0.0.1"}}}
	if _, err := a.FW.Apply(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	if !reachable(t, srv) {
		t.Fatal("panel sources of the firewall do not replace the kept allow_ips")
	}
	kept(0)
	cfg.Access = nil
	if _, err := a.FW.Apply(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	if !a.Server.Restricted() || reachable(t, srv) {
		t.Fatal("clearing the panel sources dropped the kept allow_ips")
	}
	kept(129)
}

func TestKeptAllowIPsLetTheirAddressesIn(t *testing.T) {
	a, srv := newTestAppWith(t, func(c *config.Config) { c.AllowIPs = manyAllowIPs("127.0.0.1") })
	if !a.Server.Restricted() || !reachable(t, srv) {
		t.Fatal("kept allow_ips refuse their own address")
	}
}

func TestClearingPanelSourcesChecksKeptAllowIPs(t *testing.T) {
	a, _ := newTestAppWith(t, func(c *config.Config) { c.AllowIPs = manyAllowIPs() })
	ctx := t.Context()
	st, err := a.FW.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cfg := st.Config
	me := firewall.Caller{Panel: netip.MustParseAddr("127.0.0.1")}
	cfg.Access = []firewall.PortAccess{{Service: firewall.ServicePanel, Sources: []string{"127.0.0.1"}}}
	if err := a.FW.CheckAccess(ctx, cfg, me); err != nil {
		t.Fatalf("panel sources with the caller refused: %v", err)
	}
	cfg.Access = nil
	if err := a.FW.CheckAccess(ctx, cfg, me); err == nil {
		t.Fatal("clearing the panel sources passed though the kept allow_ips lock the caller out")
	}
	keptCaller := firewall.Caller{Panel: netip.MustParseAddr("198.51.100.1")}
	if err := a.FW.CheckAccess(ctx, cfg, keptCaller); err != nil {
		t.Fatalf("a caller inside the kept allow_ips refused: %v", err)
	}
}
