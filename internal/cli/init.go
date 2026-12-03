package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strconv"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/randutil"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/tlsutil"
)

func init() {
	register("init", "create config, keys, TLS certificate and database (idempotent)", runInit)
}

func runInit(ctx context.Context, fs *flag.FlagSet, args []string) error {
	cfgPath := configFlag(fs)
	root := fs.String("root", "", "prefix for all data paths (development and tests)")
	listen := fs.String("listen", "", "listen address, random high port by default")
	quiet := fs.Bool("quiet", false, "do not print the config path and setup link")
	if err := fs.Parse(args); err != nil {
		return err
	}
	path, err := filepath.Abs(*cfgPath)
	if err != nil {
		return err
	}
	cfg, err := ensureConfig(ctx, path, *root, *listen)
	if err != nil {
		return err
	}
	if err := ensureDirs(cfg); err != nil {
		return err
	}
	if err := ensureMasterKey(cfg.MasterKeyPath()); err != nil {
		return err
	}
	if err := ensureTLS(cfg); err != nil {
		return err
	}
	if err := ensurePublicTLS(cfg); err != nil {
		return err
	}
	st, err := store.OpenMigrated(ctx, cfg.DatabasePath())
	if err != nil {
		return err
	}
	defer st.Close()
	if *quiet {
		return nil
	}
	fmt.Printf("config: %s\n", cfg.Path())
	return printSetupLink(ctx, cfg, st)
}

func ensureConfig(ctx context.Context, path, root, listen string) (*config.Config, error) {
	if _, err := os.Stat(path); err == nil {
		return config.Load(path)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	cfg := config.Default()
	if root != "" {
		abs, err := filepath.Abs(root)
		if err != nil {
			return nil, err
		}
		cfg.Paths.Data = filepath.Join(abs, cfg.Paths.Data)
		cfg.Paths.Edge = filepath.Join(abs, cfg.Paths.Edge)
		cfg.Paths.Run = filepath.Join(abs, cfg.Paths.Run)
		cfg.Paths.Sites = filepath.Join(abs, cfg.Paths.Sites)
		cfg.Paths.Stacks = filepath.Join(abs, cfg.Paths.Stacks)
		cfg.Paths.Apps = filepath.Join(abs, cfg.Paths.Apps)
	}
	if listen == "" {
		port, err := freePort(ctx)
		if err != nil {
			return nil, err
		}
		listen = ":" + strconv.Itoa(port)
	}
	cfg.Listen = listen
	cfg.EntryPath = config.NewSecretPath()
	cfg.PublicPath = config.NewSecretPath()
	dir := filepath.Dir(path)
	cfg.TLS = config.TLS{Cert: filepath.Join(dir, "tls", "cert.pem"), Key: filepath.Join(dir, "tls", "key.pem")}
	cfg.PublicTLS = config.PublicTLSPaths(dir)
	for range 50 {
		port, err := freePort(ctx)
		if err != nil {
			return nil, err
		}
		if host, main, _ := net.SplitHostPort(cfg.Listen); strconv.Itoa(port) != main {
			cfg.PublicListen = net.JoinHostPort(host, strconv.Itoa(port))
			break
		}
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if err := cfg.Save(path); err != nil {
		return nil, err
	}
	return cfg, nil
}

func ensureDirs(cfg *config.Config) error {
	dirs := []struct {
		path string
		perm os.FileMode
	}{
		{cfg.Paths.Data, 0o700},
		{cfg.Paths.Edge, 0o750},
		{cfg.Paths.Run, 0o755},
		{cfg.Paths.Sites, 0o755},
		{filepath.Dir(cfg.TLS.Cert), 0o700},
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d.path, d.perm); err != nil {
			return err
		}
	}
	return nil
}

func ensureMasterKey(path string) error {
	if _, err := os.Stat(path); err == nil {
		_, err := secrets.LoadKey(path)
		return err
	}
	return secrets.GenerateKey(path)
}

func ensureTLS(cfg *config.Config) error {
	_, certErr := os.Stat(cfg.TLS.Cert)
	_, keyErr := os.Stat(cfg.TLS.Key)
	if certErr == nil && keyErr == nil {
		return nil
	}
	return tlsutil.GenerateNeutral(cfg.TLS.Cert, cfg.TLS.Key)
}

func ensurePublicTLS(cfg *config.Config) error {
	if cfg.PublicListen == "" {
		return nil
	}
	_, certErr := os.Stat(cfg.PublicTLS.Cert)
	_, keyErr := os.Stat(cfg.PublicTLS.Key)
	if certErr == nil && keyErr == nil {
		return nil
	}
	return tlsutil.GenerateNeutral(cfg.PublicTLS.Cert, cfg.PublicTLS.Key)
}

func freePort(ctx context.Context) (int, error) {
	var lc net.ListenConfig
	for range 50 {
		port := randutil.Int(20000, 60000)
		l, err := lc.Listen(ctx, "tcp", ":"+strconv.Itoa(port))
		if err != nil {
			continue
		}
		l.Close()
		return port, nil
	}
	return 0, errors.New("no free port found")
}
