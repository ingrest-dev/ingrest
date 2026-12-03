package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/doctor"
)

var errChecksFailed = errors.New("some checks failed")

func init() {
	register("doctor", "check configuration, keys, database, service and host requirements", runDoctor)
}

func runDoctor(ctx context.Context, fs *flag.FlagSet, args []string) error {
	cfgPath := configFlag(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Printf("%-5s %-12s %s\n", doctor.StatusFail, "config", err)
		return errChecksFailed
	}
	failed := false
	for _, r := range doctor.Run(ctx, cfg) {
		fmt.Printf("%-5s %-12s %s\n", r.Status, r.Name, r.Detail)
		failed = failed || r.Status == doctor.StatusFail
	}
	if failed {
		return errChecksFailed
	}
	return nil
}
