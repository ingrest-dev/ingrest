package guard

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/cilium/tetragon/api/v1/tetragon"

	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store"
)

const (
	watchEvery   = 30 * time.Second
	readyTimeout = 3 * time.Minute
)

var ErrPartialList = errors.New("some container runtimes did not answer")

type Host interface {
	ReadFile(path string) ([]byte, error)
	Exists(path string) bool
	Run(ctx context.Context, name string, args ...string) error
}

//go:embed policies/*.yaml
var policyFiles embed.FS

type Deps struct {
	Store      *store.Store
	Runner     *jobs.Runner
	Drift      *drift.Board
	Data       string
	Panel      string
	Docker     func(ctx context.Context) (Docker, error)
	Containers func(ctx context.Context) ([]containers.ContainerSummary, error)
	Host       Host
	OnChange   func(op string)
	OnConnect  func(Connect)
	ConnOn     func(ctx context.Context) bool
}

type Service struct {
	d         Deps
	mu        sync.Mutex
	policies  map[string][]byte
	arch      string
	judge     judge
	wake      chan struct{}
	sick      int
	lost      int
	recreates int
	healthy   time.Time
	probe     func(context.Context) error
	virtMu    sync.Mutex
	virtKnown bool
	virt      bool

	setMu   sync.Mutex
	set     RuntimeSettings
	rpcMu   sync.Mutex
	rpc     tetragon.FineGuidanceSensorsClient
	cancel  context.CancelFunc
	filters string
	applied string
	syncMu  sync.Mutex

	flushMu sync.Mutex
	bufMu   sync.Mutex
	buf     map[string]*pending
	recent  []Recent
	limit   groupLimit

	ctrMu sync.Mutex
	ctrs  []containers.ContainerSummary
	ctrAt time.Time
	miss  map[string]time.Time

	stMu   sync.Mutex
	stream RuntimeStream
}

func NewService(d Deps) *Service {
	s := &Service{d: d, policies: map[string][]byte{}, arch: runtime.GOARCH, wake: make(chan struct{}, 1), set: defaultSettings(), buf: map[string]*pending{}}
	s.probe = s.health
	entries, _ := policyFiles.ReadDir("policies")
	for _, e := range entries {
		body, _ := policyFiles.ReadFile("policies/" + e.Name())
		s.policies[e.Name()] = body
	}
	s.judge = judge{panel: d.Panel, skipCtr: s.skipContainer, edgeCtr: s.edgeContainer, inTree: kernelModules()}
	d.Runner.Register(jobs.Kind{Name: JobAgent, Protected: true, Handler: s.runAgentJob})
	return s
}

func (s *Service) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) load(ctx context.Context) (stored, error) {
	var st stored
	_, err := store.LoadJSON(ctx, s.d.Store.Q, settingsKey, &st)
	return st, err
}

func (s *Service) save(ctx context.Context, st stored) error {
	return store.SaveJSON(ctx, s.d.Store.Q, settingsKey, st)
}

func (s *Service) changed(op string) {
	if s.d.OnChange != nil {
		s.d.OnChange(op)
	}
}

func (s *Service) AgentState(ctx context.Context) string {
	switch {
	case !s.Enabled(ctx):
		return "off"
	case s.streamStatus().Connected:
		return "running"
	}
	return "down"
}

func (s *Service) Enabled(ctx context.Context) bool {
	st, err := s.load(ctx)
	return err == nil && st.Enabled
}

func (s *Service) inContainer(ctx context.Context) bool {
	s.virtMu.Lock()
	defer s.virtMu.Unlock()
	if s.virtKnown {
		return s.virt
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err := s.d.Host.Run(ctx, "systemd-detect-virt", "--container", "--quiet")
	var exit *exec.ExitError
	s.virt = err == nil
	s.virtKnown = err == nil || errors.Is(err, exec.ErrNotFound) || errors.As(err, &exit) && ctx.Err() == nil
	return s.virt
}

func (s *Service) prereq(ctx context.Context) string {
	switch {
	case s.arch != "amd64" && s.arch != "arm64":
		return "arch"
	case s.inContainer(ctx):
		return "container"
	case !s.d.Host.Exists("/sys/kernel/btf/vmlinux"):
		return "btf"
	case !s.d.Host.Exists("/sys/fs/cgroup/cgroup.controllers"):
		return "cgroup"
	}
	if _, err := s.d.Docker(ctx); err != nil {
		return "docker"
	}
	return ""
}

func (s *Service) Status(ctx context.Context) (*RuntimeStatus, error) {
	st, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	out := &RuntimeStatus{Enabled: st.Enabled, Prereq: s.prereq(ctx), Stream: s.streamStatus(), Day: s.counts(ctx)}
	out.Agent = s.agentState(ctx, true)
	return out, nil
}

func (s *Service) Plan(ctx context.Context, in RuntimeAgentApply) (*RuntimePlan, error) {
	st, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	p := &RuntimePlan{Enable: in.Enable, Changes: []RuntimePlanItem{}, Notes: []RuntimePlanItem{}, Blockers: []RuntimePlanItem{}}
	if !in.Enable {
		if !st.Enabled {
			p.Blockers = append(p.Blockers, item("already_off"))
			return p, nil
		}
		p.Changes = append(p.Changes, item("remove_agent"))
		if s.d.ConnOn != nil && s.d.ConnOn(ctx) {
			p.Notes = append(p.Notes, item("conn_stops"))
		}
		return p, nil
	}
	if st.Enabled {
		p.Blockers = append(p.Blockers, item("already_on"))
		return p, nil
	}
	if r := s.prereq(ctx); r != "" {
		p.Blockers = append(p.Blockers, item("prereq_"+r))
		return p, nil
	}
	p.Changes = append(p.Changes, item("pull_image", CurrentVersion()), item("run_agent"), item("memory", "400 MiB"))
	p.Notes = append(p.Notes, item("privileged"), item("kernel_events"))
	return p, nil
}

func (s *Service) Submit(ctx context.Context, in RuntimeAgentApply, actor string) (string, error) {
	p, err := s.Plan(ctx, in)
	if err != nil {
		return "", err
	}
	if len(p.Blockers) > 0 {
		return "", &BlockedError{Code: p.Blockers[0].Code}
	}
	j, err := s.d.Runner.Submit(ctx, jobs.Spec{Kind: JobAgent, Target: "agent", LockKey: "guard", Actor: actor, Params: in})
	if err != nil {
		return "", err
	}
	return j.ID, nil
}

type BlockedError struct{ Code string }

func (e *BlockedError) Error() string { return "cannot apply: " + e.Code }

func (s *Service) runAgentJob(ctx context.Context, run *jobs.Run) (any, error) {
	var in RuntimeAgentApply
	if err := run.Params(&in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.changed("update")
	defer s.poke()
	st, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	logf := func(f string, a ...any) { run.Logf(f, a...) }
	if !in.Enable {
		run.Log("Removing the agent")
		st.Enabled = false
		if err := s.save(ctx, st); err != nil {
			return nil, err
		}
		s.d.Drift.Clear(driftKey)
		if err := s.removeAgent(ctx); err != nil {
			return nil, err
		}
		run.Log("Runtime security is off")
		return nil, nil
	}
	if r := s.prereq(ctx); r != "" {
		return nil, &BlockedError{Code: "prereq_" + r}
	}
	if err := s.ensureAgent(ctx, logf); err != nil {
		return nil, errors.Join(err, s.removeAgent(context.WithoutCancel(ctx)))
	}
	run.Log("Waiting for the agent to load its kernel programs")
	if err := s.waitHealthy(ctx, readyTimeout); err != nil {
		return nil, errors.Join(err, s.removeAgent(context.WithoutCancel(ctx)))
	}
	st.Enabled = true
	if err := s.save(ctx, st); err != nil {
		return nil, errors.Join(err, s.removeAgent(context.WithoutCancel(ctx)))
	}
	run.Log("Runtime security is on")
	return nil, nil
}

func (s *Service) Init(ctx context.Context) {
	if st, err := s.load(ctx); err == nil {
		s.setMu.Lock()
		s.set = st.settings()
		s.setMu.Unlock()
		s.rulesChanged(ctx)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.Enabled(ctx) {
		return
	}
	if err := s.ensureAgent(ctx, func(f string, a ...any) { slog.Info("runtime agent", "step", fmt.Sprintf(f, a...)) }); err != nil {
		slog.Error("start runtime agent", "err", err)
	}
}

func (s *Service) Watch(ctx context.Context) {
	t := time.NewTicker(watchEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.check(ctx)
		}
	}
}

func (s *Service) check(ctx context.Context) {
	if !s.mu.TryLock() {
		return
	}
	defer s.mu.Unlock()
	if !s.Enabled(ctx) {
		s.sick, s.lost, s.recreates, s.healthy = 0, 0, 0, time.Time{}
		s.d.Drift.Clear(driftKey)
		return
	}
	a := s.agentState(ctx, false)
	if a.State == "absent" && a.Error != "" {
		if s.lost++; s.lost < lostChecks {
			return
		}
	} else {
		s.lost = 0
	}
	switch a.State {
	case "running":
		s.sick = 0
		if s.healthy.IsZero() {
			s.healthy = time.Now()
		}
		if time.Since(s.healthy) >= stableFor {
			s.recreates = 0
		}
		s.d.Drift.Clear(driftKey)
		return
	case "starting":
		s.sick, s.healthy = 0, time.Time{}
		return
	case "absent", "stopped":
		s.sick, s.healthy = 0, time.Time{}
		if a.State == "absent" && a.Error != "" {
			break
		}
		if err := s.ensureAgent(ctx, func(string, ...any) {}); err != nil {
			slog.Error("restart runtime agent", "err", err)
		}
	case "unhealthy":
		s.healthy = time.Time{}
		s.sick++
		if s.sick >= sickChecks<<min(s.recreates, maxBackoff) {
			s.sick = 0
			s.recreates++
			if err := s.recreateAgent(ctx); err != nil {
				slog.Error("recreate runtime agent", "err", err)
			}
		} else if s.sick < sickAlert {
			return
		}
	}
	s.d.Drift.Set(drift.Item{Key: driftKey, Code: "guard_agent_down", Args: []string{a.State}, Link: "/runtime"})
}

func (s *Service) specHash() string {
	h := sha256.New()
	h.Write([]byte(specVersion))
	cfg := agentConfig("")
	for _, a := range slices.Concat(cfg.Cmd, cfg.Env) {
		h.Write([]byte(a + "\x00"))
	}
	for _, name := range slices.Sorted(maps.Keys(s.policies)) {
		h.Write([]byte(name))
		h.Write(s.policies[name])
	}
	return specVersion + "-" + hex.EncodeToString(h.Sum(nil))[:12]
}

func (s *Service) writePolicies() error {
	dir := s.policiesDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if _, ok := s.policies[e.Name()]; !ok {
			if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
				return err
			}
		}
	}
	for name, body := range s.policies {
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o600); err != nil {
			return err
		}
	}
	return nil
}
