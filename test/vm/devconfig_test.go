//go:build vm

package vm

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/ingrest-dev/ingrest/internal/config"
)

func TestDevScript(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	before := "listen: 0.0.0.0:8443\ndev:\n    insecure_skip_2fa: true\n    firewall_confirm: 1m\n\n    outbound_flush: 1m\nentry_path: /abc\ntls:\n    cert: /c\n    key: /k\n"
	if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if out, err := exec.CommandContext(t.Context(), "sh", "-c", devScript(path)).CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	if err := yaml.Unmarshal(raw, cfg); err != nil {
		t.Fatalf("%v\n%s", err, raw)
	}
	var want []string
	for _, kv := range devConfig {
		want = append(want, kv[0])
	}
	got := cfg.Dev.Timers()
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("dev timers %v, want %v\n%s", got, want, raw)
	}
	if cfg.Dev.FirewallConfirm.String() != "5s" || cfg.Dev.InsecureSkip2FA {
		t.Errorf("old dev block survived: %+v", cfg.Dev)
	}
	if cfg.Listen != "0.0.0.0:8443" || cfg.EntryPath != "/abc" || cfg.TLS.Cert != "/c" || cfg.TLS.Key != "/k" {
		t.Errorf("other settings lost:\n%s", raw)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("config mode %v %v", fi.Mode(), err)
	}
}
