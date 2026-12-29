package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sort"
	"syscall"

	"github.com/ingrest-dev/ingrest/internal/backups"
	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/version"
)

type command struct {
	summary string
	run     func(ctx context.Context, fs *flag.FlagSet, args []string) error
}

var commands = map[string]command{}

func register(name, summary string, run func(ctx context.Context, fs *flag.FlagSet, args []string) error) {
	commands[name] = command{summary: summary, run: run}
}

func init() {
	register("version", "print version", func(context.Context, *flag.FlagSet, []string) error {
		fmt.Println(version.Version)
		return nil
	})
}

func Run(args []string) int {
	if len(args) > 0 && args[0] == backups.FenceCommand {
		fmt.Fprintf(os.Stderr, "error: %v\n", backups.RunFenced(args[1:]))
		return 1
	}
	backups.FenceExe = "/proc/self/exe"
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		usage(os.Stdout)
		return 0
	}
	name, rest := args[0], args[1:]
	if len(rest) > 0 {
		if _, ok := commands[name+" "+rest[0]]; ok {
			name, rest = name+" "+rest[0], rest[1:]
		}
	}
	cmd, ok := commands[name]
	if !ok {
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", name)
		usage(os.Stderr)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	fs := flag.NewFlagSet("ingrest "+name, flag.ContinueOnError)
	if err := cmd.run(ctx, fs, rest); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	return 0
}

func usage(w io.Writer) {
	fmt.Fprintln(w, "Usage: ingrest <command> [flags]")
	fmt.Fprintln(w)
	names := make([]string, 0, len(commands))
	for n := range commands {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		fmt.Fprintf(w, "  %-18s %s\n", n, commands[n].summary)
	}
}

func dataDir(cfgPath string) string {
	for _, p := range backups.SwapConfigPaths(cfgPath) {
		if cfg, err := config.Load(p); err == nil {
			return cfg.Paths.Data
		}
	}
	return config.Default().Paths.Data
}

func configFlag(fs *flag.FlagSet) *string {
	def := os.Getenv("INGREST_CONFIG")
	if def == "" {
		def = config.DefaultPath
	}
	return fs.String("config", def, "path to config file")
}
