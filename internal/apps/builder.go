package apps

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/compose-spec/compose-go/v2/types"
	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/hostres"
	"github.com/ingrest-dev/ingrest/internal/registries"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	buildkitName   = "ingrest-buildkit"
	buildkitVolume = "ingrest-buildkit"
	labelSystem    = "dev.ingrest.system"
	labelComponent = "dev.ingrest.component"
	LabelApp       = "dev.ingrest.app"
	LabelRelease   = "dev.ingrest.release"
	LabelVolume    = "dev.ingrest.app.volume"
)

const (
	buildkitAddr   = "unix:///run/buildkit/buildkitd.sock"
	labelSpec      = "dev.ingrest.spec"
	RailpackVolume = "ingrest-railpack-mise"
	miseDir        = "/tmp/railpack/mise"
)

type buildctlCall struct {
	Args   []string
	Env    []string
	Stdout io.Writer
	Stderr io.Writer
}

type builder struct {
	rt   engine.Runtime
	cli  *client.Client
	exec func(ctx context.Context, c buildctlCall) error
	run  func(ctx context.Context, spec engine.ContainerSpec) (int, []byte, error)
}

func newBuilder(rt engine.Runtime, cli *client.Client) *builder {
	b := &builder{rt: rt, cli: cli}
	b.exec = b.dockerExec
	b.run = b.runOnce
	return b
}

func (b *builder) dockerExec(ctx context.Context, c buildctlCall) error {
	code, err := engine.ExecStream(ctx, b.cli, buildkitName, engine.ExecOptions{
		Cmd: append([]string{"buildctl", "--addr", buildkitAddr}, c.Args...), Env: c.Env, Stdout: c.Stdout, Stderr: c.Stderr,
	})
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("buildctl exited with status %d", code)
	}
	return nil
}

func (b *builder) runOnce(ctx context.Context, spec engine.ContainerSpec) (int, []byte, error) {
	return engine.RunPulled(ctx, b.rt, spec)
}

func (b *builder) output(ctx context.Context, args ...string) ([]byte, error) {
	var out, errOut bytes.Buffer
	if err := b.exec(ctx, buildctlCall{Args: args, Stdout: &out, Stderr: &errOut}); err != nil {
		if msg := strings.TrimSpace(errOut.String()); msg != "" {
			return nil, fmt.Errorf("%w: %s", err, textx.Tail(msg, 500))
		}
		return nil, err
	}
	return out.Bytes(), nil
}

func (s *Service) runtimeOf(ctx context.Context, name string) (engine.Runtime, error) {
	if name == "" {
		return engine.Pick(ctx, s.deps.Engines, "")
	}
	list, _ := s.deps.Engines.All(ctx)
	for _, rt := range list {
		if rt.Name() == name {
			return rt, nil
		}
	}
	return nil, fmt.Errorf("%w: %s", engine.ErrRuntimeMissing, name)
}

var errNoBuilder = errors.New("builds need Docker")

func (s *Service) builderRuntime(ctx context.Context) (engine.Runtime, error) {
	rt, err := s.runtimeOf(ctx, "")
	if err != nil {
		return nil, errNoBuilder
	}
	return rt, nil
}

func (s *Service) buildRoots() []string {
	roots := []string{filepath.Join(s.deps.Data, "apps")}
	if s.deps.AppsRoot != "" {
		roots = append(roots, s.deps.AppsRoot)
	}
	return roots
}

func (s *Service) buildkitSpec(conf string) string {
	parts := append([]string{CurrentBuildkit()}, s.buildRoots()...)
	if conf != "" {
		parts = append(parts, conf)
	}
	h := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(h[:8])
}

func (s *Service) ensureBuilder(ctx context.Context, logf func(string, ...any)) (*builder, error) {
	rt, err := s.builderRuntime(ctx)
	if err != nil {
		return nil, err
	}
	cli, err := engine.APIOf(rt)
	if err != nil {
		return nil, err
	}
	conf, err := buildkitMirrors(ctx, cli)
	if err != nil {
		return nil, err
	}
	b := newBuilder(rt, cli)
	ins, err := cli.ContainerInspect(ctx, buildkitName, client.ContainerInspectOptions{})
	switch {
	case cerrdefs.IsNotFound(err):
		if err := s.createBuildkit(ctx, cli, conf, logf); err != nil {
			return nil, err
		}
	case err != nil:
		return nil, err
	case ins.Container.Config != nil && ins.Container.Config.Labels[labelSpec] != s.buildkitSpec(conf):
		if ins.Container.Config.Image == CurrentBuildkit() {
			logf("The settings of BuildKit changed: it starts again, the build cache stays")
		} else {
			logf("Upgrading BuildKit to v%s", BuildkitVersion())
		}
		if _, err := cli.ContainerRemove(ctx, buildkitName, client.ContainerRemoveOptions{Force: true}); err != nil {
			return nil, err
		}
		if err := s.createBuildkit(ctx, cli, conf, logf); err != nil {
			return nil, err
		}
	case ins.Container.State == nil || !ins.Container.State.Running:
		if err := noRestart(ctx, cli); err != nil {
			return nil, err
		}
		if err := writeBuildkitConfig(ctx, cli, buildkitName, conf); err != nil {
			return nil, fmt.Errorf("configure buildkit: %w", err)
		}
		logf("Starting BuildKit")
		if _, err := cli.ContainerStart(ctx, buildkitName, client.ContainerStartOptions{}); err != nil {
			return nil, err
		}
	}
	deadline := time.Now().Add(60 * time.Second)
	for {
		_, err := b.output(ctx, "debug", "workers")
		if err == nil {
			return b, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("buildkit is not ready: %w", err)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func noRestart(ctx context.Context, cli *client.Client) error {
	_, err := cli.ContainerUpdate(ctx, buildkitName, client.ContainerUpdateOptions{RestartPolicy: &container.RestartPolicy{Name: container.RestartPolicyDisabled}})
	return err
}

func (s *Service) createBuildkit(ctx context.Context, cli *client.Client, conf string, logf func(string, ...any)) error {
	image := CurrentBuildkit()
	if _, err := cli.ImageInspect(ctx, image); err != nil {
		logf("Pulling %s", image)
		err := engine.RetryPull(ctx, logf, func() error {
			rc, err := cli.ImagePull(ctx, image, client.ImagePullOptions{})
			if err != nil {
				return err
			}
			defer func() { _ = rc.Close() }()
			return engine.DrainJSON(rc)
		})
		if err != nil {
			return fmt.Errorf("pull buildkit: %w", err)
		}
	}
	_, _ = cli.VolumeCreate(ctx, client.VolumeCreateOptions{Name: buildkitVolume, Labels: map[string]string{labelSystem: "true"}})
	mounts := []mount.Mount{{Type: mount.TypeVolume, Source: buildkitVolume, Target: "/var/lib/buildkit"}}
	for _, root := range s.buildRoots() {
		if err := os.MkdirAll(root, 0o700); err != nil {
			return err
		}
		mounts = append(mounts, mount.Mount{Type: mount.TypeBind, Source: root, Target: root, ReadOnly: true})
	}
	cfg := &container.Config{
		Image:  image,
		Cmd:    []string{"--addr", buildkitAddr},
		Labels: map[string]string{labelSystem: "true", labelComponent: "buildkit", labelSpec: s.buildkitSpec(conf)},
	}
	hc := &container.HostConfig{
		Privileged:    true,
		RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyDisabled},
		Mounts:        mounts,
	}
	res, err := cli.ContainerCreate(ctx, client.ContainerCreateOptions{Config: cfg, HostConfig: hc, Name: buildkitName})
	if err != nil {
		return fmt.Errorf("create buildkit: %w", err)
	}
	if err := writeBuildkitConfig(ctx, cli, res.ID, conf); err != nil {
		return fmt.Errorf("configure buildkit: %w", err)
	}
	logf("Starting BuildKit v%s", BuildkitVersion())
	if _, err := cli.ContainerStart(ctx, res.ID, client.ContainerStartOptions{}); err != nil {
		return fmt.Errorf("start buildkit: %w", err)
	}
	return nil
}

func (b *builder) limit(ctx context.Context, cpu float64, memMiB int) error {
	if cpu <= 0 {
		cpu = float64(runtime.NumCPU())
	}
	res := container.Resources{NanoCPUs: int64(cpu * 1e9), MemorySwap: -1}
	if memMiB > 0 {
		res.Memory = int64(memMiB) << 20
	} else {
		res.Memory = hostres.ReadMemory().Total
	}
	_, err := b.cli.ContainerUpdate(ctx, buildkitName, client.ContainerUpdateOptions{Resources: &res})
	return err
}

type buildRequest struct {
	spec    AppSpec
	env     []EnvVar
	workdir string
	context string
	image   string
	output  string
	logf    func(string, ...any)
	log     io.Writer
	mask    func([]byte) []byte
	salt    []byte
	cache   string
	fork    bool
	service *composeService
	roots   []string
}

type composeService struct {
	name    string
	build   *types.BuildConfig
	secrets types.Secrets
	env     types.Mapping
}

func buildEnv(env []EnvVar) (plain, secret []EnvVar) {
	for _, e := range env {
		if e.Scope == "runtime" {
			continue
		}
		if e.Secret {
			secret = append(secret, e)
		} else {
			plain = append(plain, e)
		}
	}
	return
}

func secretsHash(salt []byte, env []EnvVar) string {
	h := hmac.New(sha256.New, salt)
	for _, e := range env {
		_, _ = fmt.Fprintf(h, "%s=%s\n", e.Key, e.Value)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (s *Service) build(ctx context.Context, b *builder, req buildRequest, load func(io.Reader) error) error {
	plain, secret := buildEnv(req.env)
	if err := req.buildable(req.context); err != nil {
		return err
	}
	args := []string{"build", "--progress", "plain", "--local", "context=" + req.context}
	var env []string
	switch req.spec.Build.Builder {
	case "railpack":
		planDir, err := s.railpackPlan(ctx, b, req, plain, secret)
		if err != nil {
			return err
		}
		args = append(args, "--local", "dockerfile="+planDir, "--frontend", "gateway.v0", "--opt", "source="+CurrentRailpack())
		if req.cache != "" {
			args = append(args, "--opt", "build-arg:cache-key="+req.cache)
		}
		if len(secret)+len(plain) > 0 {
			args = append(args, "--opt", "build-arg:secrets-hash="+secretsHash(req.salt, append(slices.Clone(plain), secret...)))
		}
		args, env = secretArgs(args, env, append(slices.Clone(plain), secret...))
	case "dockerfile":
		df := req.spec.Build.Dockerfile
		if df == "" {
			df = "Dockerfile"
		}
		full := filepath.Join(req.context, filepath.FromSlash(df))
		if fi, err := os.Stat(full); err != nil || !fi.Mode().IsRegular() {
			return fmt.Errorf("%s was not found in the repository", df)
		}
		if err := req.buildable(full); err != nil {
			return err
		}
		args = append(args, "--local", "dockerfile="+filepath.Dir(full), "--frontend", "dockerfile.v0", "--opt", "filename="+filepath.Base(full))
		if t := req.spec.Build.Target; t != "" {
			args = append(args, "--opt", "target="+t)
		}
		for _, e := range plain {
			args = append(args, "--opt", "build-arg:"+e.Key+"="+e.Value)
		}
		args, env = secretArgs(args, env, secret)
	case "static":
		dir := filepath.Join(req.workdir, "static")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(staticDockerfile(req.spec.Build, plain, secret)), 0o600); err != nil {
			return err
		}
		args = append(args, "--local", "dockerfile="+dir, "--frontend", "dockerfile.v0")
		for _, e := range plain {
			args = append(args, "--opt", "build-arg:"+e.Key+"="+e.Value)
		}
		args, env = secretArgs(args, env, secret)
	}
	if req.service != nil {
		extra, envs, paths, err := composeBuildArgs(req.workdir, req.service)
		if err != nil {
			return err
		}
		if err := req.buildable(paths...); err != nil {
			return fmt.Errorf("service %s: %w", req.service.name, err)
		}
		args = append(args, extra...)
		env = append(env, envs...)
	}
	if req.spec.Build.NoCache || (req.service != nil && req.service.build.NoCache) {
		args = append(args, "--no-cache")
	}
	if req.output != "" {
		args = append(args, "--output", "type=tar,dest=-")
	} else {
		args = append(args, "--output", "type=docker,name="+req.image)
	}
	if req.cache != "" && req.spec.Build.Builder != "railpack" {
		args = append(args, "--opt", "build-arg:BUILDKIT_CACHE_MOUNT_NS="+req.cache)
	}
	config := ""
	if req.fork {
		req.logf("Building without registry logins: the pull request comes from a fork")
	} else {
		dir, cleanup, err := s.registryConfig(ctx, req.workdir)
		if err != nil {
			return err
		}
		defer cleanup()
		config = dir
	}
	env = append(env, "BUILDKIT_COLORS=", "NO_COLOR=1")
	if config != "" {
		env = append(env, "DOCKER_CONFIG="+config)
	}
	req.logf("$ buildctl build (%s)", req.spec.Build.Builder)
	out := &lineWriter{w: req.log, mask: req.mask}
	consume := load
	if req.output != "" {
		consume = func(r io.Reader) error { return extractTree(r, req.output) }
	}
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := consume(pr)
		_, _ = io.Copy(io.Discard, pr)
		done <- err
	}()
	err := b.exec(ctx, buildctlCall{Args: args, Env: env, Stdout: pw, Stderr: out})
	_ = pw.CloseWithError(err)
	consumeErr := <-done
	out.Flush()
	if err != nil {
		return fmt.Errorf("build failed: %w", err)
	}
	return consumeErr
}

func (r buildRequest) buildable(paths ...string) error {
	var roots []string
	for _, root := range append([]string{filepath.Dir(filepath.Dir(r.workdir))}, r.roots...) {
		if real, ok := resolvePath(root); ok {
			roots = append(roots, real)
		}
	}
	for _, p := range paths {
		real, ok := resolvePath(p)
		if !ok || !slices.ContainsFunc(roots, func(root string) bool { return inside(root, real) }) {
			return fmt.Errorf("build path %s is outside the app checkout", p)
		}
	}
	return nil
}

func inside(root, p string) bool {
	_, ok := within(root, p)
	return ok
}

func secretArgs(args, env []string, list []EnvVar) ([]string, []string) {
	for _, e := range list {
		args = append(args, "--secret", "id="+e.Key+",env="+e.Key)
		env = append(env, e.Key+"="+e.Value)
	}
	return args, env
}

func (s *Service) railpackPlan(ctx context.Context, b *builder, req buildRequest, plain, secret []EnvVar) (string, error) {
	planDir := filepath.Join(req.workdir, "plan")
	if err := os.MkdirAll(planDir, 0o700); err != nil {
		return "", err
	}
	pargs := []string{"prepare", req.context, "--plan-out", filepath.Join(planDir, "railpack-plan.json"), "--info-out", filepath.Join(planDir, "railpack-info.json")}
	for _, e := range plain {
		pargs = append(pargs, "--env", e.Key+"="+e.Value)
	}
	for _, e := range secret {
		pargs = append(pargs, "--env", e.Key)
	}
	if c := req.spec.Build.Install; c != "" {
		pargs = append(pargs, "--env", "RAILPACK_INSTALL_CMD="+c)
	}
	if c := req.spec.Build.Command; c != "" {
		pargs = append(pargs, "--build-cmd", c)
	}
	if c := req.spec.Run.Start; c != "" {
		pargs = append(pargs, "--start-cmd", c)
	}
	env := []string{"RAILPACK_DISABLE_TELEMETRY=1", "DO_NOT_TRACK=1", "NO_COLOR=1", "HOME=/tmp"}
	for _, e := range secret {
		env = append(env, e.Key+"="+e.Value)
	}
	req.logf("$ railpack prepare")
	code, logs, err := b.run(ctx, engine.ContainerSpec{
		Name: "ingrest-railpack-" + filepath.Base(filepath.Dir(filepath.Dir(req.workdir))) + "-" + filepath.Base(req.workdir), Image: CurrentRailpack(),
		Entrypoint: []string{"/railpack"}, Cmd: pargs, Env: env, WorkDir: req.workdir, NoNewPrivileges: true,
		Labels: map[string]string{labelSystem: "true", labelComponent: "railpack"},
		Mounts: []engine.Mount{
			{Source: req.context, Target: req.context, ReadOnly: true},
			{Source: planDir, Target: planDir},
			{Source: RailpackVolume, Target: miseDir},
		},
	})
	out := &lineWriter{w: req.log, mask: req.mask}
	_, _ = out.Write(logs)
	out.Flush()
	if err == nil && code != 0 {
		err = fmt.Errorf("railpack exited with status %d", code)
	}
	if err != nil {
		if info := railpackError(filepath.Join(planDir, "railpack-info.json")); info != "" {
			return "", fmt.Errorf("railpack: %s", info)
		}
		return "", fmt.Errorf("railpack prepare: %w", err)
	}
	return planDir, nil
}

func (s *Service) registryConfig(ctx context.Context, workdir string) (string, func(), error) {
	none := func() {}
	if s.deps.Registries == nil {
		return "", none, nil
	}
	auths, err := s.deps.Registries(ctx)
	if err != nil {
		return "", none, fmt.Errorf("registry credentials: %w", err)
	}
	if len(auths) == 0 {
		return "", none, nil
	}
	dir, err := os.MkdirTemp(workdir, ".auth-")
	if err != nil {
		return "", none, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	if err := registries.WriteDockerConfig(dir, auths); err != nil {
		cleanup()
		return "", none, err
	}
	return dir, cleanup, nil
}

func railpackError(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var info struct {
		Success bool `json:"success"`
		Logs    []struct {
			Level string `json:"level"`
			Msg   string `json:"msg"`
		} `json:"logs"`
	}
	if json.Unmarshal(raw, &info) != nil || info.Success {
		return ""
	}
	var msgs []string
	for _, l := range info.Logs {
		if l.Level == "error" {
			msgs = append(msgs, l.Msg)
		}
	}
	return strings.Join(msgs, "; ")
}

func staticDockerfile(b AppBuild, plain, secret []EnvVar) string {
	var w strings.Builder
	fmt.Fprintf(&w, "FROM %s AS build\nWORKDIR /app\n", b.Image)
	for _, e := range plain {
		fmt.Fprintf(&w, "ARG %s\nENV %s=${%s}\n", e.Key, e.Key, e.Key)
	}
	w.WriteString("COPY . .\n")
	mounts := ""
	for _, e := range secret {
		mounts += fmt.Sprintf(" --mount=type=secret,id=%s,env=%s", e.Key, e.Key)
	}
	if b.Install != "" {
		fmt.Fprintf(&w, "RUN%s %s\n", mounts, shellJSON(b.Install))
	}
	fmt.Fprintf(&w, "RUN%s %s\n", mounts, shellJSON(b.Command))
	fmt.Fprintf(&w, "FROM scratch\nCOPY --from=build /app/%s/ /\n", b.Output)
	return w.String()
}

func shellJSON(cmd string) string {
	raw, _ := json.Marshal([]string{"/bin/sh", "-c", cmd})
	return string(raw)
}

type lineWriter struct {
	w    io.Writer
	mask func([]byte) []byte
	buf  bytes.Buffer
}

func (l *lineWriter) Write(p []byte) (int, error) {
	l.buf.Write(p)
	for {
		i := bytes.IndexByte(l.buf.Bytes(), '\n')
		if i < 0 {
			break
		}
		line := l.buf.Next(i + 1)
		l.emit(line)
	}
	if l.buf.Len() > 64<<10 {
		l.emit(l.buf.Next(l.buf.Len()))
	}
	return len(p), nil
}

func (l *lineWriter) emit(line []byte) {
	line = bytes.TrimRight(line, "\r\n")
	if len(bytes.TrimSpace(line)) == 0 {
		return
	}
	if l.mask != nil {
		line = l.mask(line)
	}
	_, _ = l.w.Write(append(line, '\n'))
}

func (l *lineWriter) Flush() {
	if l.buf.Len() > 0 {
		l.emit(l.buf.Next(l.buf.Len()))
	}
}
