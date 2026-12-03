package cli

import (
	"context"
	"errors"
	"flag"

	"github.com/ingrest-dev/ingrest/internal/egress"
	"github.com/ingrest-dev/ingrest/internal/resolver"
)

func init() {
	register("dns-proxy", "serve DNS for containers and this host (run by "+egress.Unit+")", runDNSProxy)
}

func runDNSProxy(ctx context.Context, fs *flag.FlagSet, args []string) error {
	cfg := fs.String("config", "", "resolver config file")
	ctl := fs.String("control", egress.Control, "control socket")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *cfg == "" {
		return errors.New("usage: ingrest dns-proxy --config FILE")
	}
	return resolver.Serve(ctx, *cfg, *ctl)
}
