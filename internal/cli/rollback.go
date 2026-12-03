package cli

import (
	"context"
	"flag"
	"os"
	"path/filepath"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/panel"
)

func init() {
	register("rollback", "restore the panel binary saved before the last update, and its database snapshot when the schema changed", func(ctx context.Context, fs *flag.FlagSet, args []string) error {
		cfgPath := configFlag(fs)
		keepDB := fs.Bool("keep-db", false, "keep the current database instead of the snapshot taken before the update")
		snapshot := fs.Bool("snapshot", false, "restore the snapshot taken before the update even when the database schema did not change")
		actor := fs.String("actor", "cli", "who asked for the rollback, for the update history")
		guard := fs.Bool("guard", false, "roll back only when the installed version has not confirmed a clean start (run by the update guard timer)")
		binary := fs.String("binary", "", "panel binary to restore when the path saved with the update is gone (default: this executable)")
		if err := fs.Parse(args); err != nil {
			return err
		}
		cfg, err := config.Load(*cfgPath)
		if err != nil {
			return err
		}
		bin := *binary
		if bin == "" {
			bin = os.Getenv(panel.RollbackBinaryEnv)
		}
		if bin == "" {
			if bin, err = os.Executable(); err != nil {
				return err
			}
			if bin, err = filepath.EvalSymlinks(bin); err != nil {
				return err
			}
		}
		if *guard {
			return panel.GuardRollback(ctx, bin, cfg.Paths.Data, cfg.DatabasePath(), os.Stdout)
		}
		choice := panel.DBAuto
		switch {
		case *keepDB && *snapshot:
			return panel.ErrDBChoice
		case *keepDB:
			choice = panel.DBKeep
		case *snapshot:
			choice = panel.DBSnapshot
		}
		return panel.RollbackFiles(ctx, bin, cfg.Paths.Data, cfg.DatabasePath(), choice, *actor, os.Stdout)
	})
}
