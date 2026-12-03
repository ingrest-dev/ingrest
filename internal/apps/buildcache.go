package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/components"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/systasks"
)

type BuildCache struct {
	Present     bool  `json:"present" doc:"BuildKit was set up: its container or cache volume exists"`
	Stopped     bool  `json:"stopped" doc:"BuildKit is not running while idle: size is the volume size, and reclaimable is an upper bound"`
	Size        int64 `json:"size"`
	Reclaimable int64 `json:"reclaimable" doc:"Bytes not used by a running build"`
	Records     int   `json:"records"`
}

type buildRecord struct {
	Size       int64     `json:"size"`
	InUse      bool      `json:"inUse"`
	LastUsedAt time.Time `json:"lastUsedAt"`
}

const (
	cachePruneWait   = 5 * time.Minute
	inspectWait      = 6 * time.Second
	builderIdle      = 15 * time.Minute
	builderIdleCheck = 5 * time.Minute
	builderStopWait  = 30 * time.Second
)

type builderState struct {
	rt      engine.Runtime
	cli     *client.Client
	present bool
	volume  bool
	running bool
}

func (st builderState) setUp() bool { return st.present || st.volume }

func (s *Service) builderState(ctx context.Context) (builderState, error) {
	var st builderState
	rt, err := s.builderRuntime(ctx)
	if errors.Is(err, errNoBuilder) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if st.cli, err = engine.APIOf(rt); err != nil {
		return st, err
	}
	st.rt = rt
	ictx, cancel := context.WithTimeout(ctx, inspectWait)
	defer cancel()
	ins, err := st.cli.ContainerInspect(ictx, buildkitName, client.ContainerInspectOptions{})
	if cerrdefs.IsNotFound(err) {
		_, err = st.cli.VolumeInspect(ictx, buildkitVolume, client.VolumeInspectOptions{})
		st.volume = err == nil
		if cerrdefs.IsNotFound(err) {
			err = nil
		}
		return st, err
	} else if err != nil {
		return st, err
	}
	st.present = true
	st.running = ins.Container.State != nil && ins.Container.State.Running
	return st, nil
}

func (s *Service) existingBuilder(ctx context.Context) (*builder, bool, error) {
	st, err := s.builderState(ctx)
	if err != nil {
		return nil, false, err
	}
	if !st.running {
		return nil, st.setUp(), nil
	}
	return newBuilder(st.rt, st.cli), true, nil
}

func (b *builder) records(ctx context.Context) ([]buildRecord, error) {
	out, err := b.output(ctx, "du", "--format", "{{json .}}")
	if err != nil {
		return nil, fmt.Errorf("buildctl du: %w", err)
	}
	var recs []buildRecord
	if err := json.Unmarshal(out, &recs); err != nil {
		return nil, fmt.Errorf("buildctl du: %w", err)
	}
	return recs, nil
}

func usageOf(recs []buildRecord) BuildCache {
	u := BuildCache{Present: true, Records: len(recs)}
	for _, r := range recs {
		u.Size += r.Size
		if !r.InUse {
			u.Reclaimable += r.Size
		}
	}
	return u
}

func (s *Service) BuildCacheUsage(ctx context.Context) (BuildCache, error) {
	b, present, err := s.existingBuilder(ctx)
	if err != nil {
		return BuildCache{Present: present}, err
	}
	if b == nil {
		if !present {
			return BuildCache{}, nil
		}
		size, err := s.volumeSize(ctx)
		return BuildCache{Present: true, Stopped: true, Size: size, Reclaimable: size}, err
	}
	recs, err := b.records(ctx)
	if err != nil {
		return BuildCache{Present: true}, err
	}
	return usageOf(recs), nil
}

func (s *Service) PruneBuildCache(ctx context.Context, keep time.Duration) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, cachePruneWait)
	defer cancel()
	select {
	case s.buildSem <- struct{}{}:
		defer s.releaseBuilder()
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	b, present, err := s.existingBuilder(ctx)
	if err != nil {
		return 0, err
	}
	if b == nil {
		if !present {
			return 0, nil
		}
		if b, err = s.ensureBuilder(ctx, func(string, ...any) {}); err != nil {
			return 0, err
		}
	}
	before, err := b.records(ctx)
	if err != nil {
		return 0, err
	}
	args := []string{"prune"}
	if keep > 0 {
		args = append(args, "--keep-duration", strconv.FormatInt(int64(keep/time.Second), 10)+"s")
	}
	if _, err := b.output(ctx, args...); err != nil {
		return 0, fmt.Errorf("buildctl prune: %w", err)
	}
	after, err := b.records(ctx)
	if err != nil {
		return 0, err
	}
	return max(0, usageOf(before).Size-usageOf(after).Size), nil
}

func (s *Service) releaseBuilder() {
	s.builderUsed = s.now()
	<-s.buildSem
}

func (s *Service) BuilderIdleTask() systasks.Task {
	return systasks.Task{Key: "apps.builder", Every: builderIdleCheck, First: builderIdleCheck, Pausable: true, Run: func(ctx context.Context, _ bool) error {
		return s.stopIdleBuilder(ctx)
	}}
}

func (s *Service) stopIdleBuilder(ctx context.Context) error {
	select {
	case s.buildSem <- struct{}{}:
		defer func() { <-s.buildSem }()
	default:
		return nil
	}
	if !s.builderUsed.IsZero() && s.now().Sub(s.builderUsed) < builderIdle {
		return nil
	}
	st, err := s.builderState(ctx)
	if client.IsErrConnectionFailed(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !st.present {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, builderStopWait)
	defer cancel()
	if st.running {
		if _, err := st.cli.ContainerStop(ctx, buildkitName, client.ContainerStopOptions{}); err != nil {
			return err
		}
	}
	_, err = st.cli.ContainerRemove(ctx, buildkitName, client.ContainerRemoveOptions{})
	if cerrdefs.IsNotFound(err) {
		return nil
	}
	return err
}

func (s *Service) volumeSize(ctx context.Context) (int64, error) {
	rt, err := s.builderRuntime(ctx)
	if err != nil {
		return 0, err
	}
	cli, err := engine.APIOf(rt)
	if err != nil {
		return 0, err
	}
	du, err := cli.DiskUsage(ctx, client.DiskUsageOptions{Volumes: true, Verbose: true})
	if err != nil {
		return 0, err
	}
	for _, v := range du.Volumes.Items {
		if v.Name == buildkitVolume && v.UsageData != nil {
			return max(0, v.UsageData.Size), nil
		}
	}
	return 0, nil
}

func (s *Service) VerifyBuildkit(ctx context.Context, image string, logf func(string, ...any)) error {
	rt, err := s.builderRuntime(ctx)
	if err != nil {
		return err
	}
	logf("Pulling %s", image)
	return components.RejectMissing(engine.Pull(ctx, rt, image))
}

func (s *Service) VerifyRailpack(ctx context.Context, image string, logf func(string, ...any)) error {
	rt, err := s.builderRuntime(ctx)
	if err != nil {
		return err
	}
	logf("Pulling %s", image)
	if err := engine.Pull(ctx, rt, image); err != nil {
		return components.RejectMissing(err)
	}
	logf("Running railpack --version from %s", image)
	code, out, err := engine.RunPulled(ctx, rt, engine.ContainerSpec{
		Name: "ingrest-railpack-check", Image: image, Entrypoint: []string{"/railpack"}, Cmd: []string{"--version"},
		NoNetwork: true, NoNewPrivileges: true, Labels: map[string]string{labelSystem: "true", labelComponent: "railpack"},
	})
	if err != nil {
		return err
	}
	return railpackResult(code, out)
}

func railpackResult(code int, out []byte) error {
	err := fmt.Errorf("railpack --version exited with %d: %s", code, strings.TrimSpace(string(out)))
	switch {
	case code == 0:
		return nil
	case code >= 128:
		return err
	}
	return components.Reject(err)
}

func (s *Service) DropBuilderImage(ctx context.Context, ref string) (bool, error) {
	rt, err := s.builderRuntime(ctx)
	if err != nil {
		return false, err
	}
	return engine.RemoveUnusedImage(ctx, rt, ref)
}

func (s *Service) BuilderPresent(ctx context.Context) bool {
	st, err := s.builderState(ctx)
	return err == nil && st.setUp()
}

func (s *Service) RefreshBuilder(ctx context.Context, logf func(string, ...any)) error {
	select {
	case s.buildSem <- struct{}{}:
		defer s.releaseBuilder()
	case <-ctx.Done():
		return ctx.Err()
	}
	st, err := s.builderState(ctx)
	if err != nil {
		return err
	}
	if !st.running {
		logf("BuildKit is not running: the next build starts the new version")
		return nil
	}
	_, err = s.ensureBuilder(ctx, logf)
	return err
}
