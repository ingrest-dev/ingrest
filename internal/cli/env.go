package cli

import (
	"context"
	"flag"
	"fmt"
	"net"
	"os"

	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/hostaddr"
	"github.com/ingrest-dev/ingrest/internal/panel"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/tlsutil"
)

type env struct {
	cfg  *config.Config
	st   *store.Store
	box  *secrets.Box
	auth *auth.Service
}

func withEnv(run func(context.Context, *env) error) func(context.Context, *flag.FlagSet, []string) error {
	return func(ctx context.Context, fs *flag.FlagSet, args []string) error {
		cfgPath := configFlag(fs)
		if err := fs.Parse(args); err != nil {
			return err
		}
		e, err := openEnv(ctx, *cfgPath)
		if err != nil {
			return err
		}
		defer e.Close()
		return run(ctx, e)
	}
}

func openEnv(ctx context.Context, cfgPath string) (*env, error) {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return nil, err
	}
	box, err := secrets.LoadKey(cfg.MasterKeyPath())
	if err != nil {
		return nil, err
	}
	st, err := store.OpenMigrated(ctx, cfg.DatabasePath())
	if err != nil {
		return nil, err
	}
	svc, err := auth.NewService(cfg, st, box)
	if err != nil {
		st.Close()
		return nil, err
	}
	return &env{cfg: cfg, st: st, box: box, auth: svc}, nil
}

func (e *env) Close() {
	if e.st != nil {
		e.st.Close()
		e.st = nil
	}
}

func panelURLs(cfg *config.Config) []string {
	if cfg.ListenEdgeOnly {
		if u := edgeURL(cfg); u != "" {
			return []string{u}
		}
	}
	host, port, _ := net.SplitHostPort(cfg.Listen)
	var urls []string
	for _, o := range cfg.Origins {
		urls = append(urls, o+cfg.EntryPath)
	}
	hosts, everywhere := tlsutil.PrimaryIPs(), len(cfg.ListenInterfaces) == 0
	if ip := net.ParseIP(host); ip != nil && !ip.IsUnspecified() {
		hosts, everywhere = []string{host}, false
		if ip.IsLoopback() && len(urls) > 0 {
			hosts = nil
		}
	}
	for _, h := range outwardHosts(cfg, hosts, everywhere) {
		if ip := net.ParseIP(h); ip != nil && (cfg.ListenFamily == config.FamilyIPv4 && ip.To4() == nil || cfg.ListenFamily == config.FamilyIPv6 && ip.To4() != nil) {
			continue
		}
		urls = append(urls, fmt.Sprintf("https://%s%s", net.JoinHostPort(h, port), cfg.EntryPath))
	}
	if len(urls) == 0 {
		urls = append(urls, fmt.Sprintf("https://%s%s", net.JoinHostPort("127.0.0.1", port), cfg.EntryPath))
	}
	return urls
}

func outwardHosts(cfg *config.Config, hosts []string, everywhere bool) []string {
	if _, err := os.Stat(cfg.DatabasePath()); err != nil {
		return hosts
	}
	ctx := context.Background()
	st, err := store.Open(ctx, cfg.DatabasePath())
	if err != nil {
		return hosts
	}
	defer st.Close()
	return hostaddr.StoredHosts(ctx, st, hosts, everywhere)
}

func edgeURL(cfg *config.Config) string {
	ctx := context.Background()
	st, err := store.Open(ctx, cfg.DatabasePath())
	if err != nil {
		return ""
	}
	defer st.Close()
	if d := panel.EdgeDomain(ctx, st); d != "" {
		return "https://" + d + cfg.EntryPath
	}
	return ""
}
