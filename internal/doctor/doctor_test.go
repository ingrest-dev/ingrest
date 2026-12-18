package doctor

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/sites"
)

func TestCheckDev(t *testing.T) {
	if c := checkDev(config.Dev{}); c.Status != StatusOK {
		t.Fatalf("no test settings: %+v", c)
	}
	c := checkDev(config.Dev{InsecureSkip2FA: true, RateLimitExempt: []string{"10.0.0.2"}})
	if c.Status != StatusWarn || !strings.Contains(c.Detail, "dev.insecure_skip_2fa, dev.rate_limit_exempt") {
		t.Fatalf("test settings on: %+v", c)
	}
}

func TestListenOnInterfaces(t *testing.T) {
	procNet = t.TempDir()
	tcp := "  sl  local_address rem_address   st\n   0: 9064121F:5262 00000000:0000 0A 00000000:00000000\n   1: 0100007F:1F90 0100007F:D431 01 00000000:00000000\n"
	if err := os.WriteFile(filepath.Join(procNet, "tcp"), []byte(tcp), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Listen: ":21090", ListenFamily: config.FamilyIPv4, ListenInterfaces: []string{"ens3", "tailscale0"}}
	if c := checkPanelPort(t.Context(), cfg); c.Status != StatusOK || c.Detail != "0.0.0.0:21090@ens3, 0.0.0.0:21090@tailscale0" {
		t.Fatalf("panel bound to interfaces: %+v", c)
	}
	cfg.Listen = ":8080"
	if c := checkPanelPort(t.Context(), cfg); c.Status != StatusWarn {
		t.Fatalf("port 8080 is only an established connection, not a listener: %+v", c)
	}
}

func TestEdgeOnlySockets(t *testing.T) {
	base := t.TempDir()
	cfg := &config.Config{ListenEdgeOnly: true, PublicListen: ":9443", PublicEdgeOnly: true}
	cfg.Paths.Run = filepath.Join(base, "ingrest")
	dir := edge.PathsFor(cfg).Panel
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, c := range []Check{checkPanelPort(t.Context(), cfg), checkPublic(t.Context(), cfg)} {
		if c.Status != StatusWarn {
			t.Fatalf("no socket yet: %+v", c)
		}
	}
	for _, name := range []string{sites.PanelSocket, sites.PublicSocket} {
		ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ln.Close() })
	}
	for _, c := range []Check{checkPanelPort(t.Context(), cfg), checkPublic(t.Context(), cfg)} {
		if c.Status != StatusOK || !strings.HasPrefix(c.Detail, "port closed") {
			t.Fatalf("sockets in the edge panel dir: %+v", c)
		}
	}
}

func TestListenIPv6Only(t *testing.T) {
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp6", "[::]:0")
	if err != nil {
		t.Skip("no IPv6:", err)
	}
	t.Cleanup(func() { ln.Close() })
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	cfg := &config.Config{Listen: ":" + port, ListenFamily: config.FamilyIPv6}
	if c := checkPanelPort(t.Context(), cfg); c.Status != StatusOK {
		t.Fatalf("a panel on [::] only: %+v", c)
	}
}
