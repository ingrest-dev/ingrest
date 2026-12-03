package cli

import (
	"context"
	"flag"
	"fmt"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/systemd"
)

func init() {
	register("panel listen-reset", "open the panel port again, on every interface and IP version", runPanelListenReset)
}

func runPanelListenReset(ctx context.Context, fs *flag.FlagSet, args []string) error {
	cfgPath := configFlag(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	if cfg.ListenFamily == "" && len(cfg.ListenInterfaces) == 0 && !cfg.ListenEdgeOnly {
		fmt.Println("The panel already listens on every interface and IP version.")
		return nil
	}
	cfg.ListenFamily, cfg.ListenInterfaces, cfg.ListenEdgeOnly = "", nil, false
	if err := cfg.Save(cfg.Path()); err != nil {
		return err
	}
	recordConsoleConfig(ctx, cfg, "panelListenReset")
	if err := systemd.Run(ctx, "try-restart", "ingrest"); err != nil {
		fmt.Printf("Saved. Restart the panel to apply it: systemctl restart ingrest (%v)\n", err)
		return nil
	}
	fmt.Printf("The panel listens on %s again, every interface and IP version.\n", cfg.Listen)
	return nil
}
