package egress

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/systemd"
)

type OSHost struct{}

func (OSHost) ReadFile(path string) ([]byte, error) { return os.ReadFile(path) }

func (OSHost) WriteFile(path string, data []byte, perm os.FileMode) error {
	if strings.HasPrefix(path, "/proc/") {
		return os.WriteFile(path, data, perm)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.Chmod(dir, os.ModeDir|0o755); err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(path, data, perm)
}

func (OSHost) RemoveFile(path string) error { return os.Remove(path) }

func (OSHost) ListDir(path string) ([]string, error) {
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

func (OSHost) Systemctl(ctx context.Context, args ...string) error { return systemd.Run(ctx, args...) }

func (OSHost) UnitActive(ctx context.Context, unit string) bool { return systemd.IsActive(ctx, unit) }

func (OSHost) Run(ctx context.Context, name string, args ...string) error {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (OSHost) Nft(ctx context.Context, script string) error {
	cmd := exec.CommandContext(ctx, "nft", "-f", "-")
	cmd.Stdin = strings.NewReader(script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("nft: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (OSHost) NftOutput(ctx context.Context, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, "nft", args...).Output()
}
