package apps

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/registries"
)

func fakeBuildctl(t *testing.T, dir string) string {
	t.Helper()
	bin := filepath.Join(dir, "buildctl")
	script := fmt.Sprintf(`#!/bin/sh
echo "$DOCKER_CONFIG" > %[1]s/used
[ -n "$DOCKER_CONFIG" ] && ls -l "$DOCKER_CONFIG/config.json" > %[1]s/mode && cat "$DOCKER_CONFIG/config.json" > %[1]s/config
exit 0
`, dir)
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin
}

func scriptExec(bin string) func(context.Context, buildctlCall) error {
	return func(ctx context.Context, c buildctlCall) error {
		cmd := exec.CommandContext(ctx, bin, c.Args...)
		cmd.Env = append([]string{"PATH=/usr/bin:/bin"}, c.Env...)
		cmd.Stdout, cmd.Stderr = c.Stdout, c.Stderr
		return cmd.Run()
	}
}

func runFakeBuild(t *testing.T, s *Service, dir string, env []EnvVar) error {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM scratch\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "out"), 0o755); err != nil {
		t.Fatal(err)
	}
	b := &builder{exec: scriptExec(fakeBuildctl(t, dir))}
	spec := AppSpec{Build: AppBuild{Builder: "dockerfile"}}
	return s.build(t.Context(), b, buildRequest{
		spec: spec, env: env, workdir: dir, context: dir, output: filepath.Join(dir, "out"),
		logf: func(string, ...any) {}, log: io.Discard, mask: func(b []byte) []byte { return b },
	}, nil)
}

func TestBuildGetsRegistryCredentials(t *testing.T) {
	dir := t.TempDir()
	data := t.TempDir()
	s := &Service{deps: Deps{Data: data, Registries: func(context.Context) ([]registries.Auth, error) {
		return []registries.Auth{{Host: "registry.example.com", Username: "u", Password: "p"}, {Host: "docker.io", Username: "hub", Password: "q"}}, nil
	}}}
	if err := runFakeBuild(t, s, dir, nil); err != nil {
		t.Fatal(err)
	}
	config, err := os.ReadFile(filepath.Join(dir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"registry.example.com"`, base64.StdEncoding.EncodeToString([]byte("u:p")), `"https://index.docker.io/v1/"`} {
		if !strings.Contains(string(config), want) {
			t.Fatalf("no %s in %s", want, config)
		}
	}
	mode, _ := os.ReadFile(filepath.Join(dir, "mode"))
	if !strings.HasPrefix(string(mode), "-rw-------") {
		t.Fatalf("mode %s", mode)
	}
	for _, d := range []string{data, dir} {
		if left, _ := filepath.Glob(filepath.Join(d, ".auth-*")); len(left) != 0 {
			t.Fatalf("credentials left behind: %v", left)
		}
	}
}

func TestAppEnvCannotReplaceRegistryConfig(t *testing.T) {
	dir := t.TempDir()
	s := &Service{deps: Deps{Data: t.TempDir(), Registries: func(context.Context) ([]registries.Auth, error) {
		return []registries.Auth{{Host: "r.example.com", Username: "u", Password: "p"}}, nil
	}}}
	env := []EnvVar{{Key: "DOCKER_CONFIG", Value: "/tmp/attacker", Secret: true, Scope: "build"}}
	if err := runFakeBuild(t, s, dir, env); err != nil {
		t.Fatal(err)
	}
	used, _ := os.ReadFile(filepath.Join(dir, "used"))
	if strings.Contains(string(used), "attacker") {
		t.Fatalf("used %s", used)
	}
}

func TestBuildWithoutRegistries(t *testing.T) {
	dir := t.TempDir()
	s := &Service{deps: Deps{Data: t.TempDir(), Registries: func(context.Context) ([]registries.Auth, error) { return nil, nil }}}
	if err := runFakeBuild(t, s, dir, nil); err != nil {
		t.Fatal(err)
	}
	used, _ := os.ReadFile(filepath.Join(dir, "used"))
	if strings.TrimSpace(string(used)) != "" {
		t.Fatalf("used %q", used)
	}
}

func TestBuildStopsWhenCredentialsCannotBeRead(t *testing.T) {
	dir := t.TempDir()
	s := &Service{deps: Deps{Data: t.TempDir(), Registries: func(context.Context) ([]registries.Auth, error) {
		return nil, errors.New("sealed box")
	}}}
	if err := runFakeBuild(t, s, dir, nil); err == nil || !strings.Contains(err.Error(), "registry credentials") {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "used")); err == nil {
		t.Fatal("the build ran without its credentials")
	}
}
