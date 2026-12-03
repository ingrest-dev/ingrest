package cli

import (
	"context"
	"flag"
	"io"
	"os"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/postgres"
)

func init() {
	register("postgres shutdown-stop", "stop managed PostgreSQL and poolers before Docker goes down", func(ctx context.Context, fs *flag.FlagSet, args []string) error {
		return runPgShutdown(ctx, fs, args, postgres.ShutdownStop)
	})
	register("postgres boot-start", "start the PostgreSQL containers stopped at shutdown", func(ctx context.Context, fs *flag.FlagSet, args []string) error {
		return runPgShutdown(ctx, fs, args, postgres.BootStart)
	})
}

func runPgShutdown(ctx context.Context, fs *flag.FlagSet, args []string, run func(context.Context, postgres.ShutdownDocker, string, io.Writer) error) error {
	socket := fs.String("socket", engine.DefaultSockets[0], "Docker socket")
	state := fs.String("state", "", "file with the containers stopped at shutdown")
	if err := fs.Parse(args); err != nil {
		return err
	}
	rt, err := engine.Connect(ctx, *socket)
	if err != nil {
		return err
	}
	cli, err := engine.APIOf(rt)
	if err != nil {
		return err
	}
	return run(ctx, cli, *state, os.Stdout)
}
