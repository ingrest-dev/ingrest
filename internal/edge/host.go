package edge

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/systemd"
)

type OSHost struct{}

func (OSHost) IPv6() bool {
	addrs, err := os.ReadFile("/proc/net/if_inet6")
	if err != nil {
		return false
	}
	routes, err := os.ReadFile("/proc/net/ipv6_route")
	return err == nil && hostIPv6(string(addrs), string(routes))
}

func hostIPv6(addrs, routes string) bool {
	global := false
	for line := range strings.Lines(addrs) {
		f := strings.Fields(line)
		if len(f) >= 6 && f[3] == "00" && f[5] != "lo" {
			global = true
			break
		}
	}
	if !global {
		return false
	}
	for line := range strings.Lines(routes) {
		f := strings.Fields(line)
		if len(f) >= 10 && f[1] == "00" && strings.Trim(f[0], "0") == "" && f[9] != "lo" {
			return true
		}
	}
	return false
}

func (OSHost) ReadFile(path string) ([]byte, error) { return os.ReadFile(path) }

func (OSHost) WriteFile(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(path, data, perm)
}

func (OSHost) RemoveFile(path string) error { return os.Remove(path) }

func (OSHost) Systemctl(ctx context.Context, args ...string) error { return systemd.Run(ctx, args...) }

func (OSHost) UnitActive(ctx context.Context, unit string) bool { return systemd.IsActive(ctx, unit) }
