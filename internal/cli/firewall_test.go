package cli

import (
	"context"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/config"
)

func TestFirewallResetDropsAllowIPsAndRestartsThePanel(t *testing.T) {
	cfgPath := initTemp(t)
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.AllowIPs = []string{"192.0.2.0/24"}
	if err := cfg.Save(cfgPath); err != nil {
		t.Fatal(err)
	}
	restarts := 0
	old, oldActive := restartPanel, panelActive
	panelActive = func(context.Context) bool { return true }
	restartPanel = func(context.Context) error {
		restarts++
		if cfg, err := config.Load(cfgPath); err != nil || len(cfg.AllowIPs) != 0 {
			t.Errorf("the panel restarts before allow_ips are gone: %v", err)
		}
		return nil
	}
	t.Cleanup(func() { restartPanel, panelActive = old, oldActive })
	if code := Run([]string{"firewall", "reset", "--config", cfgPath}); code != 0 {
		t.Fatalf("firewall reset exit %d", code)
	}
	if restarts != 1 {
		t.Fatalf("firewall reset restarted the panel %d times; a running panel would write its allow_ips back", restarts)
	}
	cfg, err = config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.AllowIPs) != 0 {
		t.Fatalf("allow_ips stay after a reset: %v", cfg.AllowIPs)
	}
}

func TestLiveAccessNote(t *testing.T) {
	if n := liveAccessNote(0, 0); n != "" {
		t.Fatalf("nothing left: %q", n)
	}
	if n := liveAccessNote(2, 1); n != "Still valid: 2 API tokens and 1 MCP connections. If someone else may have had access, revoke the ones you do not know on the Tokens page." {
		t.Fatalf("note %q", n)
	}
}
