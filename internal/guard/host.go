package guard

import (
	"context"
	"os"
	"os/exec"
)

type OSHost struct{}

func (OSHost) ReadFile(path string) ([]byte, error) { return os.ReadFile(path) }

func (OSHost) Exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func (OSHost) Run(ctx context.Context, name string, args ...string) error {
	return exec.CommandContext(ctx, name, args...).Run()
}
