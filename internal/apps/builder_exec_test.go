package apps

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/ingrest-dev/ingrest/internal/engine"
)

func tarOf(t *testing.T, entries ...tar.Header) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, h := range entries {
		body := ""
		if h.Typeflag == tar.TypeReg {
			body = "data:" + h.Name
			h.Size = int64(len(body))
		}
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.Close()
	return buf.Bytes()
}

func TestExtractTree(t *testing.T) {
	dir := t.TempDir()
	raw := tarOf(t,
		tar.Header{Name: "./", Typeflag: tar.TypeDir, Mode: 0o755},
		tar.Header{Name: "./index.html", Typeflag: tar.TypeReg, Mode: 0o644},
		tar.Header{Name: "assets/app.js", Typeflag: tar.TypeReg, Mode: 0o4755},
		tar.Header{Name: "latest", Typeflag: tar.TypeSymlink, Linkname: "index.html"},
		tar.Header{Name: "copy.html", Typeflag: tar.TypeLink, Linkname: "./index.html"},
	)
	if err := extractTree(bytes.NewReader(raw), dir); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "copy.html")); string(b) != "data:./index.html" {
		t.Fatalf("hard link %q", b)
	}
	if fi, err := os.Stat(filepath.Join(dir, "assets", "app.js")); err != nil || fi.Mode().Perm() != 0o755 || fi.Mode()&os.ModeSetuid != 0 {
		t.Fatalf("mode %v %v", fi.Mode(), err)
	}
	if l, _ := os.Readlink(filepath.Join(dir, "latest")); l != "index.html" {
		t.Fatalf("symlink %q", l)
	}
	for name, h := range map[string]tar.Header{
		"parent":   {Name: "../escape", Typeflag: tar.TypeReg},
		"absolute": {Name: "/etc/passwd", Typeflag: tar.TypeReg},
		"link out": {Name: "x", Typeflag: tar.TypeLink, Linkname: "../../etc/passwd"},
		"device":   {Name: "dev", Typeflag: tar.TypeChar},
	} {
		if err := extractTree(bytes.NewReader(tarOf(t, h)), t.TempDir()); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	out := t.TempDir()
	raw = tarOf(t, tar.Header{Name: "esc", Typeflag: tar.TypeSymlink, Linkname: "/etc"}, tar.Header{Name: "esc/passwd", Typeflag: tar.TypeReg})
	if err := extractTree(bytes.NewReader(raw), out); err == nil {
		t.Fatal("write through an outside symlink was accepted")
	}
}

func TestBuildPathsStayInsideTheApp(t *testing.T) {
	data := t.TempDir()
	app := filepath.Join(data, "apps", "a1")
	files := filepath.Join(t.TempDir(), "srv", "apps", "shop")
	req := buildRequest{workdir: filepath.Join(app, "builds", "3"), roots: []string{files}}
	if err := req.buildable(filepath.Join(req.workdir, "src"), filepath.Join(app, "source", "web"), filepath.Join(files, "releases", "6-abc", "app")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/etc", filepath.Join(data, "apps", "a2", "builds", "1"), filepath.Join(req.workdir, "..", "..", "..", "a2"), data, filepath.Join(files, "..", "other"), files + "x"} {
		if err := req.buildable(p); err == nil {
			t.Errorf("%s accepted", p)
		}
	}
	src := filepath.Join(req.workdir, "src")
	other := filepath.Join(data, "apps", "a2", "source")
	for _, d := range []string{src, other, filepath.Join(app, "source")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, target := range map[string]string{"host": "/etc", "neighbour": other, "own": filepath.Join(app, "source"), "dangling": filepath.Join(other, "gone"), "loop": filepath.Join(src, "loop")} {
		if err := os.Symlink(target, filepath.Join(src, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"host", "neighbour", "dangling", "loop"} {
		for _, p := range []string{filepath.Join(src, name), filepath.Join(src, name, "missing", "Dockerfile")} {
			if err := req.buildable(p); err == nil {
				t.Errorf("symlink path %s accepted", p)
			}
		}
	}
	if err := req.buildable(filepath.Join(src, "own", "missing")); err != nil {
		t.Errorf("missing path under an own symlink refused: %v", err)
	}
	if err := req.buildable(filepath.Join(src, "own")); err != nil {
		t.Errorf("symlink inside the app refused: %v", err)
	}
}

func TestComposeContextOutsideTheAppIsRefused(t *testing.T) {
	data := t.TempDir()
	work := filepath.Join(data, "apps", "a1", "builds", "1")
	src := filepath.Join(work, "src")
	if err := os.MkdirAll(src, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "Dockerfile"), []byte("FROM scratch\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ran := false
	b := &builder{exec: func(context.Context, buildctlCall) error { ran = true; return nil }}
	s := &Service{deps: Deps{Data: data}}
	svc := &composeService{name: "web", build: buildWithContexts(src, map[string]string{"host": "/etc"})}
	err := s.build(t.Context(), b, buildRequest{
		spec: AppSpec{Build: AppBuild{Builder: BuilderCompose}}, workdir: work, context: src, image: "x", service: svc,
		logf: func(string, ...any) {}, log: io.Discard, mask: func(b []byte) []byte { return b },
	}, func(io.Reader) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "outside the app") || ran {
		t.Fatalf("err %v ran %v", err, ran)
	}
}

func TestRailpackRunsInItsImage(t *testing.T) {
	data := t.TempDir()
	work := filepath.Join(data, "apps", "a1", "builds", "7")
	src := filepath.Join(work, "src")
	if err := os.MkdirAll(src, 0o700); err != nil {
		t.Fatal(err)
	}
	var spec engine.ContainerSpec
	var call buildctlCall
	b := &builder{
		run: func(_ context.Context, s engine.ContainerSpec) (int, []byte, error) {
			spec = s
			return 0, []byte("plan ready\n"), nil
		},
		exec: func(_ context.Context, c buildctlCall) error { call = c; return nil },
	}
	s := &Service{deps: Deps{Data: data}}
	var log bytes.Buffer
	env := []EnvVar{{Key: "PLAIN", Value: "p", Scope: "build"}, {Key: "TOKEN", Value: "s3cret", Secret: true, Scope: "build"}}
	err := s.build(t.Context(), b, buildRequest{
		spec: AppSpec{Build: AppBuild{Builder: "railpack"}}, env: env, workdir: work, context: src, image: "app:1", cache: "app-a1",
		logf: func(string, ...any) {}, log: &log, mask: func(b []byte) []byte { return b },
	}, func(io.Reader) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	plan := filepath.Join(work, "plan")
	if spec.Image != RailpackFrontend || !slices.Equal(spec.Entrypoint, []string{"/railpack"}) || spec.Cmd[0] != "prepare" || !spec.NoNewPrivileges {
		t.Fatalf("spec %+v", spec)
	}
	want := []engine.Mount{{Source: src, Target: src, ReadOnly: true}, {Source: plan, Target: plan}, {Source: RailpackVolume, Target: miseDir}}
	if !slices.Equal(spec.Mounts, want) {
		t.Fatalf("mounts %+v", spec.Mounts)
	}
	args := strings.Join(spec.Cmd, " ")
	if strings.Contains(args, "s3cret") || !strings.Contains(args, "--env TOKEN") || !strings.Contains(args, "--env PLAIN=p") {
		t.Fatalf("args %s", args)
	}
	if !slices.Contains(spec.Env, "TOKEN=s3cret") || !slices.Contains(spec.Env, "RAILPACK_DISABLE_TELEMETRY=1") {
		t.Fatalf("env %v", spec.Env)
	}
	if !strings.Contains(log.String(), "plan ready") {
		t.Fatalf("log %q", log.String())
	}
	got := strings.Join(call.Args, " ")
	if !strings.Contains(got, "--local dockerfile="+plan) || !strings.Contains(got, "source="+RailpackFrontend) || !strings.Contains(got, "--opt build-arg:cache-key=app-a1") || strings.Contains(got, "s3cret") || strings.Contains(got, "--addr") {
		t.Fatalf("buildctl %s", got)
	}
	if !slices.Contains(call.Env, "TOKEN=s3cret") || !slices.Contains(call.Env, "PLAIN=p") {
		t.Fatalf("buildctl env %v", call.Env)
	}
}

func TestStaticBuildUnpacksTheTar(t *testing.T) {
	data := t.TempDir()
	work := filepath.Join(data, "apps", "a1", "builds", "2")
	src := filepath.Join(work, "src")
	out := filepath.Join(t.TempDir(), "release")
	for _, d := range []string{src, out} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	raw := tarOf(t, tar.Header{Name: "index.html", Typeflag: tar.TypeReg, Mode: 0o644})
	var args []string
	b := &builder{exec: func(_ context.Context, c buildctlCall) error {
		args = c.Args
		_, err := c.Stdout.Write(raw)
		return err
	}}
	s := &Service{deps: Deps{Data: data}}
	err := s.build(t.Context(), b, buildRequest{
		spec: AppSpec{Build: AppBuild{Builder: "static"}}, workdir: work, context: src, output: out,
		logf: func(string, ...any) {}, log: io.Discard, mask: func(b []byte) []byte { return b },
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(args, "type=tar,dest=-") {
		t.Fatalf("args %v", args)
	}
	if b, _ := os.ReadFile(filepath.Join(out, "index.html")); string(b) != "data:index.html" {
		t.Fatalf("output %q", b)
	}
}

func TestImageVersion(t *testing.T) {
	if BuildkitVersion() == "" || strings.ContainsAny(BuildkitVersion()+RailpackVersion(), "v@:/") {
		t.Fatalf("%q %q", BuildkitVersion(), RailpackVersion())
	}
	for ref, want := range map[string]string{
		"moby/buildkit:v0.26.1@sha256:ab":             "0.26.1",
		"localhost:5000/moby/buildkit@sha256:ab":      "",
		"localhost:5000/moby/buildkit:v1.2@sha256:ab": "1.2",
		"ghcr.io/aquasecurity/trivy:0.76.2":           "0.76.2",
	} {
		if got := engine.ImageVersion(ref); got != want {
			t.Errorf("%s: %q, want %q", ref, got, want)
		}
	}
	for root, ok := range map[string]bool{"app:v2": false, "a/b:c": false, "web": true} {
		src := AppSource{Provider: "git", Auth: "none", URL: "https://example.com/o/r.git", Trigger: "manual", Root: root, Paths: []string{"docs/a:b/*"}}
		if err := src.normalize(); (err == nil) != ok {
			t.Errorf("root %s: %v", root, err)
		}
	}
}

func buildWithContexts(dir string, extra map[string]string) *types.BuildConfig {
	return &types.BuildConfig{Context: dir, AdditionalContexts: types.Mapping(extra)}
}
