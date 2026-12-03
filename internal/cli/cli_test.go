package cli

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/doctor"
)

func initTemp(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	cfgPath := filepath.Join(root, "etc", "config.yaml")
	if code := Run([]string{"init", "--config", cfgPath, "--root", root, "--listen", "127.0.0.1:0", "--quiet"}); code != 0 {
		t.Fatalf("init exit %d", code)
	}
	return cfgPath
}

func TestBackup(t *testing.T) {
	cfgPath := initTemp(t)
	out := filepath.Join(t.TempDir(), "b.tar.gz")
	if code := Run([]string{"backup", "--config", cfgPath, "--out", out}); code != 0 {
		t.Fatalf("backup exit %d", code)
	}
	info, err := os.Stat(out)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("backup mode %v", info.Mode().Perm())
	}
	f, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	var names []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Size == 0 {
			t.Fatalf("%s is empty", h.Name)
		}
		names = append(names, h.Name)
	}
	for _, want := range []string{"ingrest/config.yaml", "ingrest/master.key", "ingrest/tls/cert.pem", "ingrest/tls/key.pem", "ingrest/ingrest.db"} {
		if !slices.Contains(names, want) {
			t.Fatalf("missing %s in %v", want, names)
		}
	}
}

func TestDoctor(t *testing.T) {
	cfgPath := initTemp(t)
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range doctor.Run(t.Context(), cfg) {
		if r.Status == doctor.StatusFail {
			t.Fatalf("%s failed: %s", r.Name, r.Detail)
		}
	}
	missing := filepath.Join(t.TempDir(), "missing.yaml")
	if err := runDoctor(t.Context(), flag.NewFlagSet("doctor", flag.ContinueOnError), []string{"--config", missing}); !errors.Is(err, errChecksFailed) {
		t.Fatalf("missing config: %v", err)
	}
}

func TestRenderUnit(t *testing.T) {
	cfg := config.Default()
	cfg.EntryPath, cfg.Listen = "/abcdefgh12", ":1"
	cfg.TLS = config.TLS{Cert: "/c", Key: "/k"}
	if err := cfg.Save(filepath.Join(t.TempDir(), "config.yaml")); err != nil {
		t.Fatal(err)
	}
	unit, err := renderUnit("/opt/ingrest/bin/ingrest", cfg)
	if err != nil {
		t.Fatal(err)
	}
	s := string(unit)
	if !strings.Contains(s, "ExecStart=/opt/ingrest/bin/ingrest serve --config "+cfg.Path()) || strings.Contains(s, "RuntimeDirectory") {
		t.Fatal(s)
	}
	tmpfiles := string(renderTmpfiles(cfg))
	for _, want := range []string{"d /run/ingrest 0755", "d /run/ingrest/upstreams 0755"} {
		if !strings.Contains(tmpfiles, want) {
			t.Fatal(tmpfiles)
		}
	}
}

func TestInitRootPrefixesPaths(t *testing.T) {
	cfgPath := initTemp(t)
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Dir(filepath.Dir(cfgPath))
	def := config.Default().Paths
	for got, want := range map[string]string{cfg.Paths.Data: def.Data, cfg.Paths.Edge: def.Edge, cfg.Paths.Run: def.Run, cfg.Paths.Sites: def.Sites, cfg.Paths.Stacks: def.Stacks, cfg.Paths.Apps: def.Apps} {
		if got != filepath.Join(root, want) {
			t.Errorf("path %s not under %s", got, root)
		}
	}
	if _, err := os.Stat(cfg.Paths.Edge); err != nil {
		t.Fatal(err)
	}
}

func TestWithEnvStopsOnABadConfig(t *testing.T) {
	ran := false
	run := withEnv(func(context.Context, *env) error { ran = true; return nil })
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if err := run(t.Context(), fs, []string{"--config", filepath.Join(t.TempDir(), "missing.yaml")}); err == nil || ran {
		t.Fatalf("err %v, ran %v", err, ran)
	}
	fs = flag.NewFlagSet("t", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if err := run(t.Context(), fs, []string{"--nope"}); err == nil || ran {
		t.Fatalf("bad flag: err %v, ran %v", err, ran)
	}
}
