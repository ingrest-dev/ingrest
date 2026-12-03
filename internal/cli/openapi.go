package cli

import (
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"

	"github.com/ingrest-dev/ingrest/internal/app"
	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/secrets"
)

func init() {
	register("openapi", "print the OpenAPI document", runOpenAPI)
}

func runOpenAPI(ctx context.Context, fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "ingrest-openapi-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	cfg := config.Default()
	cfg.EntryPath = "/openapi-generator"
	cfg.TLS = config.TLS{Cert: "unused", Key: "unused"}
	cfg.Paths.Data = dir
	cfg.Paths.Run = dir
	if err := cfg.Save(filepath.Join(dir, "config.yaml")); err != nil {
		return err
	}
	if err := secrets.GenerateKey(cfg.MasterKeyPath()); err != nil {
		return err
	}
	a, err := app.New(ctx, cfg)
	if err != nil {
		return err
	}
	defer a.Close()
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(a.Server.Registry().API.OpenAPI())
}
