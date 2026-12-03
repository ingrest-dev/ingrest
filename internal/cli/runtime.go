package cli

import (
	"context"
	"errors"
	"flag"
	"os"

	"github.com/ingrest-dev/ingrest/internal/runtimes"
)

func init() {
	register("runtime install", "install or update Docker (get.docker.com): runtime install docker", runRuntimeInstall)
}

func runRuntimeInstall(ctx context.Context, fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 || runtimes.Kind(fs.Arg(0)) != runtimes.Docker {
		return errors.New("usage: ingrest runtime install docker")
	}
	if os.Geteuid() != 0 {
		return errors.New("run as root")
	}
	return runtimes.NewService(runtimes.Deps{}).Install(ctx, os.Stdout)
}
