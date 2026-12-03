package cli

import (
	"context"
	"flag"
	"fmt"
	"path/filepath"

	"github.com/ingrest-dev/ingrest/internal/firewall"
	"github.com/ingrest-dev/ingrest/internal/systemd"
)

var (
	panelActive               = func(ctx context.Context) bool { return systemd.IsActive(ctx, "ingrest") }
	restartPanel              = func(ctx context.Context) error { return systemd.Run(ctx, "restart", "ingrest") }
	hostNFT      firewall.NFT = firewall.OSNFT{}
)

func init() {
	register("firewall reset", "disable the firewall and clear the panel sources; saved rules are kept", withEnv(runFirewallReset))
	register("firewall restore-forwards", "load saved port forwards at boot", runRestoreForwards)
	register("firewall restore", "load the last firewall rules at boot, before the network is up", runRestoreBoot)
}

func runRestoreBoot(ctx context.Context, fs *flag.FlagSet, args []string) error {
	dir := fs.String("dir", "", "directory with the saved rules")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return firewall.RestoreBoot(ctx, *dir, hostNFT)
}

func runRestoreForwards(ctx context.Context, fs *flag.FlagSet, args []string) error {
	dir := fs.String("dir", "", "directory with the saved forwards")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return firewall.RestoreForwards(ctx, *dir, hostNFT, firewall.OSCmd)
}

func firewallDir(e *env) string { return filepath.Join(e.cfg.Paths.Data, "firewall") }

func runFirewallReset(ctx context.Context, e *env) error {
	if err := firewall.Reset(ctx, e.st, hostNFT, firewallDir(e)); err != nil {
		return err
	}
	if len(e.cfg.AllowIPs) > 0 {
		next := *e.cfg
		next.AllowIPs = nil
		if err := next.Save(e.cfg.Path()); err != nil {
			return err
		}
	}
	recordConsole(ctx, e.st, "firewallReset")
	fmt.Println("Firewall disabled: the nftables table inet ingrest was removed and the panel sources were cleared. Other rules are kept; enable the firewall in the panel to restore them. Port forwards are not affected.")
	if !panelActive(ctx) {
		fmt.Println("The panel is not running: every address reaches it once it starts.")
		return nil
	}
	fmt.Println("Restarting the panel: every address reaches it once it is back. A terminal opened in the panel closes now.")
	if err := restartPanel(ctx); err != nil {
		fmt.Printf("Restart the panel so every address reaches it: systemctl restart ingrest (%v)\n", err)
	}
	return nil
}
