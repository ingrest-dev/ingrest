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

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/ingrest-dev/ingrest/internal/registries"
	"github.com/ingrest-dev/ingrest/internal/store/db"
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
	return runFakeBuildFor(t, s, dir, env, nil)
}

func runFakeBuildFor(t *testing.T, s *Service, dir string, env []EnvVar, preview *PreviewInfo) error {
	t.Helper()
	if s.deps.Box == nil {
		s.deps.Box = newTestService(t).deps.Box
	}
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM scratch\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "out"), 0o755); err != nil {
		t.Fatal(err)
	}
	b := &builder{exec: scriptExec(fakeBuildctl(t, dir))}
	spec := AppSpec{Build: AppBuild{Builder: "dockerfile"}}
	req := (&deployRun{s: s, spec: spec, workdir: dir, preview: preview, log: io.Discard}).buildRequest(dir)
	req.env, req.output, req.logf = env, filepath.Join(dir, "out"), func(string, ...any) {}
	return s.build(t.Context(), b, req, nil)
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

func TestForkPreviewBuildsWithoutRegistryLogins(t *testing.T) {
	for _, c := range []struct {
		name    string
		preview *PreviewInfo
		logins  bool
	}{
		{"app", nil, true},
		{"preview of the repository", &PreviewInfo{Number: 1}, true},
		{"preview of a fork", &PreviewInfo{Number: 2, Fork: true}, false},
	} {
		dir := t.TempDir()
		s := newTestService(t)
		s.deps.Registries = func(context.Context) ([]registries.Auth, error) {
			return []registries.Auth{{Host: "r.example.com", Username: "u", Password: "p"}}, nil
		}
		if err := runFakeBuildFor(t, s, dir, nil, c.preview); err != nil {
			t.Fatal(err)
		}
		used, _ := os.ReadFile(filepath.Join(dir, "used"))
		if (strings.TrimSpace(string(used)) != "") != c.logins {
			t.Errorf("%s: DOCKER_CONFIG %q", c.name, used)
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

func TestBuildCacheScope(t *testing.T) {
	svc := newTestService(t)
	parent := db.App{ID: "parent", Name: "shop"}
	scope := func(app db.App) string {
		return (&deployRun{s: svc, app: app, src: parent}).buildRequest("src").cache
	}
	seen := map[string]bool{}
	for _, id := range []string{"parent", "other", "preview-1", "preview-2"} {
		c := scope(db.App{ID: id})
		if len(c) != 32 || seen[c] || c != scope(db.App{ID: id}) {
			t.Fatalf("%s: scope %q", id, c)
		}
		seen[c] = true
	}
	for _, name := range []string{"dockerfile", "static", BuilderCompose} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM scratch\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var args []string
		b := &builder{exec: func(_ context.Context, c buildctlCall) error { args = c.Args; return nil }}
		own := "1"
		req := buildRequest{spec: AppSpec{Build: AppBuild{Builder: name}}, workdir: dir, context: dir, image: "x", cache: "scope", logf: func(string, ...any) {}, log: io.Discard}
		if name == BuilderCompose {
			req.service = &composeService{name: "web", build: &types.BuildConfig{Context: dir, Args: types.MappingWithEquals{"BUILDKIT_CACHE_MOUNT_NS": &own}}}
		} else {
			req.env = []EnvVar{{Key: "BUILDKIT_CACHE_MOUNT_NS", Value: own}}
		}
		if err := svc.build(t.Context(), b, req, func(io.Reader) error { return nil }); err != nil {
			t.Fatal(err)
		}
		last := ""
		for _, a := range args {
			if v, ok := strings.CutPrefix(a, "build-arg:BUILDKIT_CACHE_MOUNT_NS="); ok {
				last = v
			}
		}
		if last != "scope" {
			t.Fatalf("%s: %v", name, args)
		}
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
