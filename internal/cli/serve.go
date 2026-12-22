package cli

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"time"

	"github.com/ingrest-dev/ingrest/internal/app"
	"github.com/ingrest-dev/ingrest/internal/backups"
	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/crash"
	"github.com/ingrest-dev/ingrest/internal/hostres"
)

func init() {
	register("serve", "run the panel", runServe)
}

func runServe(ctx context.Context, fs *flag.FlagSet, args []string) error {
	cfgPath := configFlag(fs)
	debug := fs.Bool("debug", false, "debug logging")
	if err := fs.Parse(args); err != nil {
		return err
	}
	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: level})))
	if hostres.TuneSmallServer() {
		slog.Info("small server: garbage collection tuned for low memory")
	}
	if err := backups.RecoverSwap(ctx, dataDir(*cfgPath)); err != nil {
		return err
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	if changed, err := syncUnit(ctx, cfg); changed {
		slog.Info("service unit updated, restarting")
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(30 * time.Second):
			slog.Warn("service restart did not happen, starting with the old unit", "err", err)
		}
	} else if err != nil {
		slog.Warn("service unit update failed", "err", err)
	}
	if _, err := crash.Arm(cfg.Paths.Data); err != nil {
		slog.Warn("crash output", "err", err)
	}
	a, err := app.New(ctx, cfg)
	if err != nil {
		return err
	}
	defer a.Close()
	return a.Run(ctx)
}
