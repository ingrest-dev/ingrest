package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/ingrest-dev/ingrest/internal/resolver"
)

func main() {
	cfg := flag.String("config", "", "resolver config file")
	ctl := flag.String("control", "", "control socket")
	flag.Parse()
	if *cfg == "" || *ctl == "" {
		fmt.Fprintln(os.Stderr, "usage: ingrest-dns --config FILE --control SOCKET")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := resolver.Serve(ctx, *cfg, *ctl); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
