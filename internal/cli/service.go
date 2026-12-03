package cli

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"text/template"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/systemd"
)

const (
	serviceName  = "ingrest.service"
	unitPath     = "/etc/systemd/system/" + serviceName
	tmpfilesPath = "/etc/tmpfiles.d/ingrest.conf"
)

//go:embed ingrest.service
var unitTemplate string

var unitTmpl = template.Must(template.New("unit").Parse(unitTemplate))

func init() {
	register("service install", "install, enable and start the systemd unit", func(ctx context.Context, fs *flag.FlagSet, args []string) error {
		cfgPath := configFlag(fs)
		if err := fs.Parse(args); err != nil {
			return err
		}
		return installService(ctx, *cfgPath)
	})
	register("service uninstall", "stop, disable and remove the systemd unit", func(ctx context.Context, fs *flag.FlagSet, args []string) error {
		if err := fs.Parse(args); err != nil {
			return err
		}
		return uninstallService(ctx)
	})
}

func renderUnit(binary string, cfg *config.Config) ([]byte, error) {
	var buf bytes.Buffer
	err := unitTmpl.Execute(&buf, map[string]any{"Binary": binary, "Config": cfg.Path()})
	return buf.Bytes(), err
}

func renderTmpfiles(cfg *config.Config) []byte {
	var buf bytes.Buffer
	dirs := []edge.Dir{{Path: cfg.Paths.Run, Mode: 0o755}, {Path: edge.PathsFor(cfg).Upstreams, Mode: 0o755}}
	for _, d := range dirs {
		fmt.Fprintf(&buf, "d %s %04o root root -\n", d.Path, d.Mode)
	}
	return buf.Bytes()
}

func installService(ctx context.Context, cfgPath string) error {
	abs, err := filepath.Abs(cfgPath)
	if err != nil {
		return err
	}
	cfg, err := config.Load(abs)
	if err != nil {
		return err
	}
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	if binary, err = filepath.EvalSymlinks(binary); err != nil {
		return err
	}
	unit, err := renderUnit(binary, cfg)
	if err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(tmpfilesPath, renderTmpfiles(cfg), 0o644); err != nil {
		return err
	}
	if out, err := exec.CommandContext(ctx, "systemd-tmpfiles", "--create", tmpfilesPath).CombinedOutput(); err != nil {
		return fmt.Errorf("systemd-tmpfiles: %w: %s", err, bytes.TrimSpace(out))
	}
	if err := fsutil.WriteFileAtomic(unitPath, unit, 0o644); err != nil {
		return err
	}
	if err := systemd.Run(ctx, "daemon-reload"); err != nil {
		return err
	}
	if err := systemd.Run(ctx, "enable", serviceName); err != nil {
		return err
	}
	if err := systemd.Run(ctx, "restart", serviceName); err != nil {
		return err
	}
	fmt.Printf("installed %s\n", unitPath)
	return nil
}

func syncUnit(ctx context.Context, cfg *config.Config) (bool, error) {
	if os.Getenv("INVOCATION_ID") == "" {
		return false, nil
	}
	cur, err := os.ReadFile(unitPath)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	binary, err := os.Executable()
	if err != nil {
		return false, err
	}
	if binary, err = filepath.EvalSymlinks(binary); err != nil {
		return false, err
	}
	unit, err := renderUnit(binary, cfg)
	if err != nil || bytes.Equal(cur, unit) {
		return false, err
	}
	if err := fsutil.WriteFileAtomic(unitPath, unit, 0o644); err != nil {
		return false, err
	}
	if err := systemd.Run(ctx, "daemon-reload"); err != nil {
		return false, err
	}
	return true, systemd.Run(ctx, "--no-block", "restart", serviceName)
}

func uninstallService(ctx context.Context) error {
	if _, err := os.Stat(unitPath); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err := systemd.Run(ctx, "disable", "--now", serviceName); err != nil {
		return err
	}
	if err := os.Remove(unitPath); err != nil {
		return err
	}
	if err := os.Remove(tmpfilesPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return systemd.Run(ctx, "daemon-reload")
}
