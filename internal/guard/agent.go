package guard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cilium/tetragon/api/v1/tetragon"
	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/ingrest-dev/ingrest/internal/components"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

type Docker interface {
	ContainerInspect(ctx context.Context, id string, o client.ContainerInspectOptions) (client.ContainerInspectResult, error)
	ContainerCreate(ctx context.Context, o client.ContainerCreateOptions) (client.ContainerCreateResult, error)
	ContainerStart(ctx context.Context, id string, o client.ContainerStartOptions) (client.ContainerStartResult, error)
	ContainerRemove(ctx context.Context, id string, o client.ContainerRemoveOptions) (client.ContainerRemoveResult, error)
	ContainerStats(ctx context.Context, id string, o client.ContainerStatsOptions) (client.ContainerStatsResult, error)
	ImageInspect(ctx context.Context, ref string, o ...client.ImageInspectOption) (client.ImageInspectResult, error)
	ImagePull(ctx context.Context, ref string, o client.ImagePullOptions) (client.ImagePullResponse, error)
}

func DockerOf(engines engine.Lister) func(ctx context.Context) (Docker, error) {
	return func(ctx context.Context) (Docker, error) {
		rt, err := engine.Pick(ctx, engines, string(engine.Docker))
		if err != nil {
			return nil, err
		}
		return engine.APIOf(rt)
	}
}

func (s *Service) policiesDir() string { return filepath.Join(s.d.Data, "guard", "policies") }
func (s *Service) socketDir() string   { return filepath.Join(s.d.Data, "guard", "run") }

func (s *Service) Socket() string { return filepath.Join(s.socketDir(), "tetragon.sock") }

func agentConfig(spec string) *container.Config {
	return &container.Config{
		Image:      CurrentImage(),
		Entrypoint: []string{"/usr/bin/tetragon"},
		Cmd: []string{
			"--server-address", "unix://" + socketInside,
			"--health-server-address=",
			"--tracing-policy-dir", policiesInside,
			"--enable-process-cred",
			"--enable-ancestors=base",
			"--enable-ancestors=kprobe",
		},
		Env: []string{"GOMEMLIMIT=" + goMemLimit},
		Labels: map[string]string{
			labelSystem:    "true",
			labelComponent: Component,
			labelSpec:      spec,
		},
	}
}

func (s *Service) hostConfig() *container.HostConfig {
	return &container.HostConfig{
		Privileged:    true,
		PidMode:       "host",
		CgroupnsMode:  container.CgroupnsModeHost,
		NetworkMode:   "host",
		RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyUnlessStopped},
		LogConfig:     engine.LogConfig(),
		Resources:     container.Resources{Memory: memoryLimit, MemorySwap: memoryLimit},
		Tmpfs:         map[string]string{runInside: "mode=0700"},
		Binds: []string{
			"/sys/kernel:/sys/kernel",
			s.policiesDir() + ":" + policiesInside + ":ro",
			s.socketDir() + ":" + filepath.Dir(socketInside),
		},
	}
}

func current(ins container.InspectResponse, spec string) bool {
	return ins.Config != nil && ins.Config.Image == CurrentImage() && ins.Config.Labels[labelSpec] == spec
}

func (s *Service) ensureAgent(ctx context.Context, logf func(string, ...any)) error {
	cli, err := s.d.Docker(ctx)
	if err != nil {
		return err
	}
	for _, dir := range []string{s.policiesDir(), s.socketDir()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	if err := s.writePolicies(); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(s.socketDir(), pidFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	res, err := cli.ContainerInspect(ctx, ContainerName, client.ContainerInspectOptions{})
	switch {
	case cerrdefs.IsNotFound(err):
		return s.createAgent(ctx, cli, logf)
	case err != nil:
		return err
	case !current(res.Container, s.specHash()):
		logf("Replacing the agent with Tetragon %s", CurrentVersion())
		if _, err := cli.ContainerRemove(ctx, ContainerName, client.ContainerRemoveOptions{Force: true}); err != nil {
			return err
		}
		return s.createAgent(ctx, cli, logf)
	case res.Container.State == nil || !res.Container.State.Running:
		logf("Starting the agent")
		_, err := cli.ContainerStart(ctx, ContainerName, client.ContainerStartOptions{})
		return err
	}
	return nil
}

func pullImage(ctx context.Context, cli Docker, image string, logf func(string, ...any)) error {
	if _, err := cli.ImageInspect(ctx, image); err == nil {
		return nil
	}
	logf("Pulling %s", image)
	err := engine.RetryPull(ctx, logf, func() error {
		rc, err := cli.ImagePull(ctx, image, client.ImagePullOptions{})
		if err != nil {
			return err
		}
		defer func() { _ = rc.Close() }()
		return rc.Wait(ctx)
	})
	if err != nil {
		return fmt.Errorf("pull tetragon: %w", err)
	}
	return nil
}

func (s *Service) VerifyImage(ctx context.Context, image string, logf func(string, ...any)) error {
	cli, err := s.d.Docker(ctx)
	if err != nil {
		return err
	}
	return components.RejectMissing(pullImage(ctx, cli, image, logf))
}

func (s *Service) ApplyImage(ctx context.Context, logf func(string, ...any)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.Enabled(ctx) {
		logf("Runtime security is off: the new image starts with it")
		return nil
	}
	if err := s.ensureAgent(ctx, logf); err != nil {
		return err
	}
	logf("Waiting for the agent to load its kernel programs")
	return s.waitHealthy(ctx, readyTimeout)
}

func (s *Service) createAgent(ctx context.Context, cli Docker, logf func(string, ...any)) error {
	image := CurrentImage()
	if err := pullImage(ctx, cli, image, logf); err != nil {
		return err
	}
	_ = os.Remove(s.Socket())
	res, err := cli.ContainerCreate(ctx, client.ContainerCreateOptions{Config: agentConfig(s.specHash()), HostConfig: s.hostConfig(), Name: ContainerName})
	if err != nil {
		return fmt.Errorf("create agent: %w", err)
	}
	logf("Starting Tetragon %s", CurrentVersion())
	if _, err := cli.ContainerStart(ctx, res.ID, client.ContainerStartOptions{}); err != nil {
		return fmt.Errorf("start agent: %w", err)
	}
	return nil
}

func (s *Service) waitHealthy(ctx context.Context, timeout time.Duration) error {
	cli, err := s.d.Docker(ctx)
	if err != nil {
		return err
	}
	start := time.Now()
	for {
		res, err := cli.ContainerInspect(ctx, ContainerName, client.ContainerInspectOptions{})
		if err != nil {
			return err
		}
		st := res.Container.State
		if st == nil || !st.Running && !st.Restarting {
			return fmt.Errorf("agent stopped: %s", lastLog(st))
		}
		probe := fmt.Errorf("the agent is restarting: %s", lastLog(st))
		if st.Running && !st.Restarting {
			probe = s.probe(ctx)
		}
		if probe == nil {
			return nil
		}
		limit := timeout
		if errors.Is(probe, errInitializing) {
			limit = 2 * timeout
		}
		if time.Since(start) > limit {
			return fmt.Errorf("agent is not ready after %s: %w", limit, probe)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(waitPoll):
		}
	}
}

func lastLog(st *container.State) string {
	if st == nil {
		return "no state"
	}
	if st.Error != "" {
		return st.Error
	}
	return fmt.Sprintf("exit code %d", st.ExitCode)
}

var errInitializing = errors.New("the agent is loading its kernel programs")

func startingFor(probe error) time.Duration {
	if errors.Is(probe, errInitializing) {
		return 2 * readyTimeout
	}
	return readyTimeout
}

func (s *Service) health(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, probeWait)
	defer cancel()
	s.rpcMu.Lock()
	c := s.rpc
	s.rpcMu.Unlock()
	if c != nil {
		res, err := askHealth(ctx, c)
		if err == nil {
			return healthOf(res.GetHealthStatus())
		}
		if ctx.Err() != nil {
			return err
		}
	}
	conn, err := grpc.NewClient("unix://"+s.Socket(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	res, err := askHealth(ctx, tetragon.NewFineGuidanceSensorsClient(conn))
	if err != nil {
		return err
	}
	return healthOf(res.GetHealthStatus())
}

func askHealth(ctx context.Context, c tetragon.FineGuidanceSensorsClient) (*tetragon.GetHealthStatusResponse, error) {
	res, err := c.GetHealth(ctx, &tetragon.GetHealthStatusRequest{EventSet: []tetragon.HealthStatusType{tetragon.HealthStatusType_HEALTH_STATUS_TYPE_STATUS}})
	if err != nil {
		return nil, fmt.Errorf("agent health: %w", err)
	}
	return res, nil
}

func healthOf(list []*tetragon.HealthStatus) error {
	if len(list) == 0 {
		return errors.New("agent health: no status")
	}
	for _, h := range list {
		switch h.GetStatus() {
		case tetragon.HealthStatusResult_HEALTH_STATUS_RUNNING:
		case tetragon.HealthStatusResult_HEALTH_STATUS_INITIALIZING:
			return errInitializing
		default:
			return fmt.Errorf("agent health: %s %s", strings.TrimPrefix(h.GetStatus().String(), "HEALTH_STATUS_"), textx.Clip(h.GetDetails(), 500))
		}
	}
	return nil
}

func (s *Service) dropContainer(ctx context.Context) error {
	cli, err := s.d.Docker(ctx)
	if err != nil {
		return err
	}
	if _, err := cli.ContainerRemove(ctx, ContainerName, client.ContainerRemoveOptions{Force: true}); err != nil && !cerrdefs.IsNotFound(err) {
		return err
	}
	return nil
}

func (s *Service) recreateAgent(ctx context.Context) error {
	if err := s.dropContainer(ctx); err != nil {
		return err
	}
	return s.ensureAgent(ctx, func(string, ...any) {})
}

func (s *Service) removeAgent(ctx context.Context) error {
	if err := s.dropContainer(ctx); err != nil {
		return err
	}
	return os.RemoveAll(filepath.Join(s.d.Data, "guard"))
}

func (s *Service) agentState(ctx context.Context, withMemory bool) RuntimeAgent {
	out := RuntimeAgent{State: "absent", Version: CurrentVersion(), Image: CurrentImage(), MemoryLimit: memoryLimit, Kernel: s.kernel()}
	cli, err := s.d.Docker(ctx)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	ictx, cancel := context.WithTimeout(ctx, inspectWait)
	defer cancel()
	res, err := cli.ContainerInspect(ictx, ContainerName, client.ContainerInspectOptions{})
	if cerrdefs.IsNotFound(err) {
		return out
	}
	if err != nil {
		out.Error = err.Error()
		return out
	}
	c := res.Container
	if c.Config != nil {
		out.Image = c.Config.Image
	}
	st := c.State
	if st == nil || !st.Running {
		out.State = "stopped"
		out.Error = lastLog(st)
		return out
	}
	started, err := time.Parse(time.RFC3339Nano, st.StartedAt)
	if err == nil {
		out.StartedAt = &started
	}
	if st.Restarting {
		out.State = "unhealthy"
		out.Error = "the agent is restarting: " + lastLog(st)
		return out
	}
	switch probe := s.probe(ctx); {
	case probe == nil:
		out.State = "running"
	case err == nil && time.Since(started) < startingFor(probe):
		out.State = "starting"
	default:
		out.State = "unhealthy"
		out.Error = probe.Error()
	}
	if withMemory {
		out.MemoryBytes = memoryOf(ctx, cli, c.ID)
	}
	return out
}

func memoryOf(ctx context.Context, cli Docker, id string) int64 {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := cli.ContainerStats(ctx, id, client.ContainerStatsOptions{})
	if err != nil {
		return 0
	}
	defer func() { _ = res.Body.Close() }()
	var st container.StatsResponse
	if err := json.NewDecoder(res.Body).Decode(&st); err != nil {
		return 0
	}
	usage := st.MemoryStats.Usage
	if v, ok := st.MemoryStats.Stats["inactive_file"]; ok && v < usage {
		usage -= v
	}
	return int64(min(usage, 1<<62))
}

func (s *Service) kernel() string {
	raw, err := s.d.Host.ReadFile("/proc/sys/kernel/osrelease")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}
