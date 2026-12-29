package app

import (
	"path/filepath"

	"github.com/ingrest-dev/ingrest/internal/config"
)

func agentDir(cfg *config.Config) string { return filepath.Join(cfg.Paths.Data, "agent") }

func controllerDir(cfg *config.Config) string { return filepath.Join(cfg.Paths.Data, "controller") }

func certsExportDir(cfg *config.Config) string { return filepath.Join(cfg.Paths.Data, "certs-export") }

func liveSecrets(cfg *config.Config, certs string) []string {
	return []string{
		agentDir(cfg), controllerDir(cfg), certs, certsExportDir(cfg),
		cfg.TLS.Key, cfg.PublicTLS.Key, config.PublicTLSPaths(cfg.Dir()).Key,
	}
}
