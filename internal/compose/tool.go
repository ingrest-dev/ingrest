package compose

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ingrest-dev/ingrest/internal/registries"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const MinVersion = "2.23.1"

var ErrMissing = errors.New("docker compose " + MinVersion + " or newer is not installed: install the docker-compose-plugin package from the Docker repository ('ingrest runtime install docker' sets up Docker with it) or the distribution compose plugin")

var PluginPaths = []string{
	"/usr/libexec/docker/cli-plugins/docker-compose",
	"/usr/lib/docker/cli-plugins/docker-compose",
	"/usr/local/libexec/docker/cli-plugins/docker-compose",
	"/usr/local/lib/docker/cli-plugins/docker-compose",
}

type Tool struct {
	Paths []string

	mu    sync.Mutex
	known map[string]probe
}

type probe struct {
	mod     time.Time
	size    int64
	version string
	err     error
	at      time.Time
}

const probeRetry = time.Minute

func NewTool() *Tool {
	return &Tool{Paths: PluginPaths}
}

var versionCore = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)`)

func (t *Tool) Find(ctx context.Context) (string, string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var old []string
	for _, path := range t.Paths {
		fi, err := os.Stat(path)
		if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o111 == 0 {
			continue
		}
		p, ok := t.known[path]
		if !ok || !p.mod.Equal(fi.ModTime()) || p.size != fi.Size() || (p.err != nil && time.Since(p.at) >= probeRetry) {
			v, err := pluginVersion(ctx, path)
			if err != nil && ctx.Err() != nil {
				return "", "", err
			}
			p = probe{mod: fi.ModTime(), size: fi.Size(), version: v, err: err, at: time.Now()}
			if t.known == nil {
				t.known = map[string]probe{}
			}
			t.known[path] = p
		}
		if p.err != nil {
			old = append(old, fmt.Sprintf("%s: %v", path, p.err))
			continue
		}
		if !atLeast(p.version, MinVersion) {
			old = append(old, path+" is "+p.version)
			continue
		}
		return path, p.version, nil
	}
	if len(old) > 0 {
		return "", "", fmt.Errorf("%w (found %s)", ErrMissing, strings.Join(old, "; "))
	}
	return "", "", ErrMissing
}

func (t *Tool) Version(ctx context.Context) string {
	_, v, err := t.Find(ctx)
	if err != nil {
		return ""
	}
	return v
}

func pluginVersion(ctx context.Context, path string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "version", "--short")
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "DOCKER_CLI_HINTS=false", "OTEL_SDK_DISABLED=true"}
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("version: %w", err)
	}
	m := versionCore.FindStringSubmatch(strings.TrimSpace(string(out)))
	if m == nil {
		return "", fmt.Errorf("unexpected version %q", textx.Cut(strings.TrimSpace(string(out)), 64))
	}
	return m[1] + "." + m[2] + "." + m[3], nil
}

func atLeast(v, minimum string) bool {
	a, b := versionCore.FindStringSubmatch(v), versionCore.FindStringSubmatch(minimum)
	if a == nil || b == nil {
		return false
	}
	for i := 1; i <= 3; i++ {
		x, _ := strconv.Atoi(a[i])
		y, _ := strconv.Atoi(b[i])
		if x != y {
			return x > y
		}
	}
	return true
}

type Invocation struct {
	Project  string
	Dir      string
	File     string
	More     []string
	Stdin    []byte
	EnvFile  string
	EnvFiles []string
	Profiles []string
	Socket   string
	Auths    []RegistryAuth
	Args     []string
	Out      io.Writer
	Cred     *syscall.Credential
}

type RegistryAuth = registries.Auth

var pullCommands = map[string]bool{"up": true, "pull": true, "create": true, "run": true, "build": true}

type lineSink []string

func (l *lineSink) Write(p []byte) (int, error) {
	*l = append(*l, string(p))
	return len(p), nil
}

func (t *Tool) rootlessAuths(ctx context.Context, bin string, inv Invocation) []RegistryAuth {
	if len(inv.Auths) == 0 || len(inv.Args) == 0 || !pullCommands[inv.Args[0]] {
		return nil
	}
	var config lineSink
	if err := t.run(ctx, bin, inv, nil, []string{"config", "--format", "json"}, &config); err != nil {
		slog.Warn("compose config for registry logins", "project", inv.Project, "err", err)
		return nil
	}
	return registries.ForImages(inv.Auths, pulledImages(config))
}

func (t *Tool) Hashes(ctx context.Context, inv Invocation) (map[string]string, error) {
	bin, _, err := t.Find(ctx)
	if err != nil {
		return nil, err
	}
	var lines lineSink
	if err := t.run(ctx, bin, inv, nil, []string{"config", "--hash", "*"}, &lines); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, l := range lines {
		if m := hashLine.FindStringSubmatch(strings.TrimSpace(l)); m != nil {
			out[m[1]] = m[2]
		}
	}
	return out, nil
}

var hashLine = regexp.MustCompile(`^(\S+) ([0-9a-f]{64})$`)

var layerLine = regexp.MustCompile(`^\s*[0-9a-f]{12} `)

func (t *Tool) Run(ctx context.Context, inv Invocation) error {
	bin, _, err := t.Find(ctx)
	if err != nil {
		return err
	}
	auths := inv.Auths
	if inv.Cred != nil {
		auths = t.rootlessAuths(ctx, bin, inv)
	}
	return t.run(ctx, bin, inv, auths, inv.Args, inv.Out)
}

func (t *Tool) run(ctx context.Context, bin string, inv Invocation, auths []RegistryAuth, command []string, out io.Writer) error {
	cfg, err := os.MkdirTemp("", "ingrest-compose-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(cfg) }()
	if err := registries.WriteDockerConfig(cfg, auths); err != nil {
		return err
	}
	if inv.Cred != nil {
		uid, gid := int(inv.Cred.Uid), int(inv.Cred.Gid)
		if err := os.Lchown(cfg, uid, gid); err != nil {
			return err
		}
		if err := os.Lchown(filepath.Join(cfg, "config.json"), uid, gid); err != nil {
			return err
		}
	}
	file := filepath.Join(inv.Dir, inv.File)
	if inv.Stdin != nil {
		file = "-"
	}
	args := []string{"--ansi", "never", "--progress", "plain", "--project-name", inv.Project, "--project-directory", inv.Dir, "--file", file}
	for _, f := range inv.More {
		args = append(args, "--file", filepath.Join(inv.Dir, f))
	}
	if inv.EnvFile != "" {
		args = append(args, "--env-file", inv.EnvFile)
	}
	for _, f := range inv.EnvFiles {
		args = append(args, "--env-file", filepath.Join(inv.Dir, f))
	}
	for _, p := range inv.Profiles {
		args = append(args, "--profile", p)
	}
	args = append(args, command...)
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = inv.Dir
	if inv.Stdin != nil {
		cmd.Stdin = bytes.NewReader(inv.Stdin)
	}
	cmd.Env = []string{
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"HOME=" + cfg,
		"DOCKER_HOST=unix://" + inv.Socket,
		"DOCKER_CONFIG=" + cfg,
		"DOCKER_CLI_HINTS=false",
		"DOCKER_CLI_OTEL_EXPORTER_OTLP_ENDPOINT=",
		"OTEL_SDK_DISABLED=true",
		"COMPOSE_ANSI=never",
		"COMPOSE_PROGRESS=plain",
		"COMPOSE_MENU=false",
	}
	if inv.Cred != nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: inv.Cred}
	}
	cmd.WaitDelay = 10 * time.Second
	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			if line := strings.TrimRight(sc.Text(), "\r"); line != "" && !layerLine.MatchString(line) {
				_, _ = io.WriteString(out, line)
			}
		}
		_, _ = io.Copy(io.Discard, pr)
	}()
	err = cmd.Run()
	_ = pw.Close()
	<-done
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return fmt.Errorf("docker compose %s exited with code %d", command[0], ee.ExitCode())
		}
		return fmt.Errorf("docker compose %s: %w", command[0], err)
	}
	return nil
}
