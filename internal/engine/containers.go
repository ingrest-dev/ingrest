package engine

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

type Mount struct {
	Source   string
	Target   string
	ReadOnly bool
}

type ContainerSpec struct {
	Name            string
	Image           string
	Cmd             []string
	Labels          map[string]string
	HostNetwork     bool
	Mounts          []Mount
	Tmpfs           []string
	ReadOnlyRootfs  bool
	RestartAlways   bool
	NoNewPrivileges bool
	HealthCmd       []string
	HealthInterval  time.Duration
	CapAdd          []string `json:",omitempty"`
	CapDrop         []string `json:",omitempty"`
	SecurityOpt     []string `json:",omitempty"`
	Env             []string `json:",omitempty"`
	Entrypoint      []string `json:",omitempty"`
	WorkDir         string   `json:",omitempty"`
	NoNetwork       bool     `json:",omitempty"`
	CPUShares       int64    `json:",omitempty"`
	BlkioWeight     uint16   `json:",omitempty"`
	Memory          int64    `json:",omitempty"`
}

type ContainerState struct {
	ID       string
	Name     string
	Image    string
	Labels   map[string]string
	Running  bool
	Status   string
	Health   string
	Started  time.Time
	Restarts int
	ExitCode int
	Mounts   map[string]string
}

type buildMessage struct {
	Stream      string `json:"stream"`
	Status      string `json:"status"`
	Error       string `json:"error"`
	ErrorDetail *struct {
		Message string `json:"message"`
	} `json:"errorDetail"`
}

func (r *engineRuntime) ImageExists(ctx context.Context, ref string) (bool, error) {
	_, err := r.cli.ImageInspect(ctx, ref)
	if cerrdefs.IsNotFound(err) {
		return false, nil
	}
	return err == nil, err
}

func (r *engineRuntime) BuildImage(ctx context.Context, tag string, dockerfile []byte, labels map[string]string, out io.Writer) error {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: "Dockerfile", Mode: 0o644, Size: int64(len(dockerfile)), Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	if _, err := tw.Write(dockerfile); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	res, err := r.cli.ImageBuild(ctx, &buf, client.ImageBuildOptions{
		Tags: []string{tag}, Labels: labels, Remove: true, ForceRemove: true, PullParent: true, Dockerfile: "Dockerfile",
	})
	if err != nil {
		return err
	}
	defer res.Body.Close()
	dec := json.NewDecoder(res.Body)
	for {
		var m buildMessage
		if err := dec.Decode(&m); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return fmt.Errorf("build output: %w", err)
		}
		if m.ErrorDetail != nil && m.ErrorDetail.Message != "" {
			return errors.New(m.ErrorDetail.Message)
		}
		if m.Error != "" {
			return errors.New(m.Error)
		}
		if text := strings.TrimRight(m.Stream+m.Status, "\n"); text != "" {
			fmt.Fprintln(out, text)
		}
	}
}

func (r *engineRuntime) PullImage(ctx context.Context, ref string, out io.Writer) (string, error) {
	logf := func(format string, args ...any) { fmt.Fprintf(out, format+"\n", args...) }
	if err := RetryPull(ctx, logf, func() error { return r.pull(ctx, ref, out) }); err != nil {
		return "", err
	}
	ins, err := r.cli.ImageInspect(ctx, ref)
	if err != nil {
		return "", err
	}
	return DigestRef(ref, ins.RepoDigests)
}

func (r *engineRuntime) pull(ctx context.Context, ref string, out io.Writer) error {
	res, err := r.cli.ImagePull(ctx, ref, client.ImagePullOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = res.Close() }()
	for m, err := range res.JSONMessages(ctx) {
		if err != nil {
			return err
		}
		if m.Error != nil {
			return errors.New(m.Error.Message)
		}
		if m.ID == "" && m.Status != "" {
			fmt.Fprintln(out, m.Status)
		}
	}
	return nil
}

func DigestRef(ref string, digests []string) (string, error) {
	repo := familiar(RefRepo(ref))
	if _, d, ok := strings.Cut(ref, "@"); ok {
		for _, rd := range digests {
			if familiar(RefRepo(rd)) == repo && strings.HasSuffix(rd, "@"+d) {
				return rd, nil
			}
		}
		return "", fmt.Errorf("pulled %s but the image does not carry that digest", ref)
	}
	for _, rd := range digests {
		if familiar(RefRepo(rd)) == repo {
			return rd, nil
		}
	}
	return "", fmt.Errorf("the registry gave no digest for %s", ref)
}

func familiar(repo string) string {
	for _, p := range []string{"docker.io/", "index.docker.io/", "registry-1.docker.io/"} {
		if rest, ok := strings.CutPrefix(repo, p); ok {
			repo = rest
			break
		}
	}
	return strings.TrimPrefix(repo, "library/")
}

func RefRepo(ref string) string {
	if i := strings.Index(ref, "@"); i >= 0 {
		ref = ref[:i]
	}
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		ref = ref[:i]
	}
	return ref
}

func (r *engineRuntime) Container(ctx context.Context, name string) (*ContainerState, error) {
	ctx, cancel := context.WithTimeout(ctx, readWait)
	defer cancel()
	res, err := r.cli.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	if cerrdefs.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	c := res.Container
	st := &ContainerState{ID: c.ID, Name: strings.TrimPrefix(c.Name, "/"), Restarts: c.RestartCount, Mounts: map[string]string{}}
	for _, m := range c.Mounts {
		st.Mounts[m.Destination] = m.Source
	}
	if c.Config != nil {
		st.Image, st.Labels = c.Config.Image, c.Config.Labels
	}
	if c.State != nil {
		st.Running, st.Status, st.ExitCode = c.State.Running, string(c.State.Status), c.State.ExitCode
		if c.State.Health != nil {
			st.Health = string(c.State.Health.Status)
		}
		st.Started, _ = time.Parse(time.RFC3339Nano, c.State.StartedAt)
	}
	return st, nil
}

const (
	healthStartPeriod   = 30 * time.Second
	healthStartInterval = 2 * time.Second
)

func (r *engineRuntime) CreateContainer(ctx context.Context, spec ContainerSpec) (string, error) {
	cfg := &container.Config{Image: spec.Image, Cmd: spec.Cmd, Labels: spec.Labels, Env: spec.Env, WorkingDir: spec.WorkDir, Entrypoint: spec.Entrypoint}
	if len(spec.HealthCmd) > 0 {
		cfg.Healthcheck = &container.HealthConfig{
			Test: append([]string{"CMD"}, spec.HealthCmd...), Interval: spec.HealthInterval, Timeout: 5 * time.Second, Retries: 2,
			StartPeriod: healthStartPeriod, StartInterval: healthStartInterval,
		}
	}
	hc := &container.HostConfig{ReadonlyRootfs: spec.ReadOnlyRootfs, LogConfig: LogConfig()}
	switch {
	case spec.HostNetwork:
		hc.NetworkMode = "host"
	case spec.NoNetwork:
		hc.NetworkMode = "none"
	}
	hc.CPUShares, hc.BlkioWeight = spec.CPUShares, spec.BlkioWeight
	hc.Memory, hc.MemorySwap = spec.Memory, spec.Memory
	if spec.RestartAlways {
		hc.RestartPolicy = container.RestartPolicy{Name: container.RestartPolicyAlways}
	}
	if spec.NoNewPrivileges {
		hc.SecurityOpt = []string{"no-new-privileges"}
	}
	hc.SecurityOpt = append(hc.SecurityOpt, spec.SecurityOpt...)
	hc.CapAdd, hc.CapDrop = spec.CapAdd, spec.CapDrop
	for _, m := range spec.Mounts {
		bind := m.Source + ":" + m.Target
		if m.ReadOnly {
			bind += ":ro"
		}
		hc.Binds = append(hc.Binds, bind)
	}
	if len(spec.Tmpfs) > 0 {
		hc.Tmpfs = map[string]string{}
		for _, p := range spec.Tmpfs {
			hc.Tmpfs[p] = ""
		}
	}
	res, err := r.cli.ContainerCreate(ctx, client.ContainerCreateOptions{Config: cfg, HostConfig: hc, Name: spec.Name})
	if err != nil {
		return "", err
	}
	return res.ID, nil
}

func (r *engineRuntime) StartContainer(ctx context.Context, id string) error {
	_, err := r.cli.ContainerStart(ctx, id, client.ContainerStartOptions{})
	return err
}

func (r *engineRuntime) StopContainer(ctx context.Context, id string, timeout time.Duration) error {
	secs := int(timeout.Seconds())
	_, err := r.cli.ContainerStop(ctx, id, client.ContainerStopOptions{Timeout: &secs})
	return err
}

func (r *engineRuntime) RemoveContainer(ctx context.Context, id string) error {
	_, err := r.cli.ContainerRemove(ctx, id, client.ContainerRemoveOptions{Force: true})
	if cerrdefs.IsNotFound(err) {
		return nil
	}
	return err
}

func (r *engineRuntime) RenameContainer(ctx context.Context, id, name string) error {
	_, err := r.cli.ContainerRename(ctx, id, client.ContainerRenameOptions{NewName: name})
	return err
}

func (r *engineRuntime) SignalContainer(ctx context.Context, id, signal string) error {
	_, err := r.cli.ContainerKill(ctx, id, client.ContainerKillOptions{Signal: signal})
	return err
}

const maxOutput = 8 << 20

type capped struct{ bytes.Buffer }

func (c *capped) Write(p []byte) (int, error) {
	if room := maxOutput - c.Len(); room > 0 {
		_, _ = c.Buffer.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

type Execer interface {
	Exec(ctx context.Context, id string, cmd []string) (int, []byte, error)
}

func (r *engineRuntime) Exec(ctx context.Context, id string, cmd []string) (int, []byte, error) {
	created, err := r.cli.ExecCreate(ctx, id, client.ExecCreateOptions{AttachStdout: true, AttachStderr: true, Cmd: cmd})
	if err != nil {
		return 0, nil, err
	}
	att, err := r.cli.ExecAttach(ctx, created.ID, client.ExecAttachOptions{})
	if err != nil {
		return 0, nil, err
	}
	defer att.Close()
	defer context.AfterFunc(ctx, att.Close)()
	out := &capped{}
	if _, err := stdcopy.StdCopy(out, out, att.Reader); err != nil {
		return 0, out.Bytes(), err
	}
	for range 50 {
		res, err := r.cli.ExecInspect(ctx, created.ID, client.ExecInspectOptions{})
		if err != nil {
			return 0, out.Bytes(), err
		}
		if !res.Running {
			return res.ExitCode, out.Bytes(), nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return 0, out.Bytes(), errors.New("exec did not finish")
}

const (
	onceLabel = "dev.ingrest.once"
	onceStale = 10 * time.Minute
)

func (r *engineRuntime) sweepOnce(ctx context.Context, name string) {
	res, err := r.cli.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: client.Filters{}.Add("label", onceLabel)})
	if err != nil {
		return
	}
	for _, c := range res.Items {
		if r.tracked(c.ID) {
			continue
		}
		orphan := name != "" && slices.Contains(c.Names, "/"+name)
		if orphan || c.State != container.StateRunning && time.Since(time.Unix(c.Created, 0)) > onceStale {
			_ = r.RemoveContainer(ctx, c.ID)
		}
	}
}

func (r *engineRuntime) tracked(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.once[id]
}

func (r *engineRuntime) track(id string, on bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if on {
		if r.once == nil {
			r.once = map[string]bool{}
		}
		r.once[id] = true
		return
	}
	delete(r.once, id)
}

var ErrOutOfMemory = errors.New("the container ran out of memory")

func (r *engineRuntime) RunOnce(ctx context.Context, spec ContainerSpec) (int, []byte, error) {
	spec.RestartAlways = false
	r.sweepOnce(ctx, spec.Name)
	spec.Labels = maps.Clone(spec.Labels)
	if spec.Labels == nil {
		spec.Labels = map[string]string{}
	}
	spec.Labels[onceLabel] = "true"
	id, err := r.CreateContainer(ctx, spec)
	if err != nil {
		return 0, nil, err
	}
	r.track(id, true)
	defer func() {
		rctx, cancel := Detached(ctx)
		defer cancel()
		_ = r.RemoveContainer(rctx, id)
		r.track(id, false)
	}()
	if err := r.StartContainer(ctx, id); err != nil {
		return 0, nil, err
	}
	wait := r.cli.ContainerWait(ctx, id, client.ContainerWaitOptions{Condition: container.WaitConditionNotRunning})
	var code int
	select {
	case res := <-wait.Result:
		code = int(res.StatusCode)
	case err := <-wait.Error:
		return 0, nil, err
	}
	if code != 0 && spec.Memory > 0 {
		res, err := r.cli.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
		if err == nil && res.Container.State != nil && res.Container.State.OOMKilled {
			return code, nil, ErrOutOfMemory
		}
	}
	logs, err := r.cli.ContainerLogs(ctx, id, client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true})
	if err != nil {
		return code, nil, err
	}
	defer logs.Close()
	out := &capped{}
	if _, err := stdcopy.StdCopy(out, out, logs); err != nil {
		return code, out.Bytes(), err
	}
	return code, out.Bytes(), nil
}

type FileReader interface {
	ReadImageFile(ctx context.Context, spec ContainerSpec, path string) ([]byte, error)
}

func (r *engineRuntime) ReadImageFile(ctx context.Context, spec ContainerSpec, path string) ([]byte, error) {
	r.sweepOnce(ctx, "")
	ref := spec.Image
	labels := maps.Clone(spec.Labels)
	if labels == nil {
		labels = map[string]string{}
	}
	labels[onceLabel] = "true"
	spec = ContainerSpec{Image: ref, Entrypoint: []string{path}, NoNetwork: true, NoNewPrivileges: true, CapDrop: []string{"ALL"}, Labels: labels}
	id, err := r.CreateContainer(ctx, spec)
	if err != nil {
		return nil, err
	}
	r.track(id, true)
	defer func() {
		rctx, cancel := Detached(ctx)
		defer cancel()
		_ = r.RemoveContainer(rctx, id)
		r.track(id, false)
	}()
	res, err := r.cli.CopyFromContainer(ctx, id, client.CopyFromContainerOptions{SourcePath: path})
	if cerrdefs.IsNotFound(err) {
		return nil, fmt.Errorf("%s in %s: %w", path, ref, fs.ErrNotExist)
	}
	if err != nil {
		return nil, err
	}
	defer res.Content.Close()
	tr := tar.NewReader(res.Content)
	h, err := tr.Next()
	if err != nil {
		return nil, err
	}
	if h.Typeflag != tar.TypeReg {
		return nil, fmt.Errorf("%s in %s is not a regular file", path, ref)
	}
	if h.Size > maxOutput {
		return nil, fmt.Errorf("%s in %s is larger than %d bytes", path, ref, maxOutput)
	}
	return io.ReadAll(io.LimitReader(tr, maxOutput))
}
