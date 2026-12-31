package containers

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/netip"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/crash"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/mounts"
	"github.com/ingrest-dev/ingrest/internal/relchan"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	runtimeTimeout = 15 * time.Second
	mutateWait     = 30 * time.Second
	removeTimeout  = 2 * time.Minute
	pruneCacheWait = 5 * time.Minute
	maxDieIDs      = 4096
	inspectWorkers = 8
)

var ctrRefRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)

type Runtimes interface {
	All(ctx context.Context) ([]engine.Runtime, []engine.Probe)
}

type SiteInfo struct {
	ID        string
	Name      string
	Domain    string
	Domains   []string
	Discovery []string
	Ports     []SitePort
}

type SitePort struct {
	IP       netip.Addr
	Port     int
	Protocol string
}

func (p SitePort) servedBy(c ContainerPortItem) bool {
	if c.Public == 0 || c.Public != p.Port || c.Protocol != p.Protocol {
		return false
	}
	ip, err := netip.ParseAddr(c.IP)
	if err != nil || ip.IsUnspecified() {
		return true
	}
	if !p.IP.IsValid() {
		return ip == netip.MustParseAddr("127.0.0.1") || ip == netip.IPv6Loopback()
	}
	return ip.Unmap() == p.IP.Unmap()
}

type Deps struct {
	Sites      func(ctx context.Context) ([]SiteInfo, error)
	HostMemory func() int64
	Registry   func(ctx context.Context, id, host string) (*RegistryCred, error)
	EnsureSite func(ctx context.Context, name, domain, server, actor string) (string, error)
	Discovery  func(ctx context.Context) (string, error)
	Store      *store.Store
	Box        *secrets.Box

	StackManaged func(ctx context.Context, ref StackRef) error
	StackLibrary func(ctx context.Context, ref StackRef) bool
	StackID      func(ctx context.Context, ref StackRef) (string, bool)
	StackUpdate  func(ctx context.Context, out io.Writer, ref StackRef, service string) error
	StackCanTag  func(ctx context.Context, ref StackRef, service, from, tag string) error
	StackRetag   func(ctx context.Context, out io.Writer, ref StackRef, service, from, oldTag, newTag, actor string) (func(context.Context) error, error)
	Snapshot     func(ctx context.Context, out io.Writer, reason, runtime string, volumes []string) error

	VolumeBackups func(ctx context.Context) (map[string][]string, error)

	CheckImage func(ctx context.Context, logf func(string, ...any), runtime, image, subject string) error
	Fixable    func(ctx context.Context, logf func(string, ...any), runtime, image string) (map[string]bool, error)
	Window     func(ctx context.Context) relchan.Window

	SystemImages func(context.Context) []string
}

type Service struct {
	engines Runtimes
	broker  *events.Broker
	deps    Deps
	now     func() time.Time

	mu        sync.Mutex
	dies      map[string][]time.Time
	diesSwept time.Time

	timeout    time.Duration
	stableWait time.Duration
	settleWait time.Duration
	healthPoll time.Duration
	rmWait     time.Duration
	recovery   time.Duration

	cacheMu   sync.Mutex
	cacheGen  uint64
	runGen    atomic.Uint64
	cacheAt   time.Time
	cacheList []ContainerSummary

	stats *statsHub
	reg   *registryClient

	heldMu sync.Mutex
	held   map[string]int
	tagMu  sync.Mutex

	pruneMu sync.Mutex

	platMu    sync.Mutex
	platforms map[string][]string
}

func NewService(engines Runtimes, broker *events.Broker, deps Deps) *Service {
	s := &Service{engines: engines, broker: broker, deps: deps, now: time.Now, dies: map[string][]time.Time{}, held: map[string]int{}, platforms: map[string][]string{}, timeout: runtimeTimeout, stableWait: 2 * time.Second, settleWait: 10 * time.Second, healthPoll: 2 * time.Second}
	s.stats = newStatsHub(s)
	s.reg = newRegistryClient(func(ctx context.Context, host string) (*RegistryCred, error) {
		if deps.Registry == nil {
			return nil, nil
		}
		return deps.Registry(ctx, "", host)
	})
	return s
}

func (s *Service) SetWaits(remove, recoverEvery time.Duration) {
	if remove > 0 {
		s.rmWait = remove
	}
	if recoverEvery > 0 {
		s.recovery = recoverEvery
	}
}

func (s *Service) removeWait() time.Duration { return cmp.Or(s.rmWait, removeTimeout) }

type handle struct {
	rt  engine.Runtime
	cli *client.Client
}

func (s *Service) runtimes(ctx context.Context) []handle {
	list, _ := s.engines.All(ctx)
	out := make([]handle, 0, len(list))
	for _, rt := range list {
		if p, ok := rt.(engine.APIProvider); ok {
			out = append(out, handle{rt: rt, cli: p.API()})
		}
	}
	return out
}

func (s *Service) limit() time.Duration { return s.timeout }

func (s *Service) eachHandle(ctx context.Context, fn func(ctx context.Context, i int, h handle) error) []error {
	hs := s.runtimes(ctx)
	errs := make([]error, len(hs))
	var wg sync.WaitGroup
	for i, h := range hs {
		wg.Go(func() {
			defer crash.Recover("containers.runtime", func(r any) { errs[i] = fmt.Errorf("%s: internal error: %v", h.rt.Name(), r) })
			rctx, cancel := context.WithTimeout(ctx, s.limit())
			defer cancel()
			if err := fn(rctx, i, h); err != nil {
				errs[i] = fmt.Errorf("%s: %w", h.rt.Name(), err)
			}
		})
	}
	wg.Wait()
	return slices.DeleteFunc(errs, func(err error) bool { return err == nil })
}

func errorTexts(errs []error) []string {
	out := make([]string, 0, len(errs))
	for _, err := range errs {
		out = append(out, err.Error())
	}
	return out
}

func (s *Service) List(ctx context.Context) ([]ContainerSummary, error) {
	out, _, err := s.list(ctx)
	return out, err
}

func containerIDs(ctx context.Context, h handle) ([]string, error) {
	res, err := h.cli.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(res.Items))
	for _, c := range res.Items {
		ids = append(ids, c.ID)
	}
	return ids, nil
}

func inspectAll(ctx context.Context, h handle, ids []string) ([]container.InspectResponse, []error) {
	var (
		mu   sync.Mutex
		wg   sync.WaitGroup
		out  []container.InspectResponse
		errs []error
	)
	sem := make(chan struct{}, inspectWorkers)
	labels := newLabelCache(h.cli)
	for _, id := range ids {
		wg.Go(func() {
			defer crash.Recover("containers.inspect", func(r any) {
				mu.Lock()
				defer mu.Unlock()
				errs = append(errs, fmt.Errorf("%s: container %s: internal error: %v", h.rt.Name(), shortID(id), r))
			})
			sem <- struct{}{}
			defer func() { <-sem }()
			ins, err := h.cli.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
			if err == nil {
				labels.drop(ctx, &ins.Container)
			}
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				out = append(out, ins.Container)
			case !cerrdefs.IsNotFound(err):
				errs = append(errs, fmt.Errorf("%s: container %s: %w", h.rt.Name(), shortID(id), err))
			}
		})
	}
	wg.Wait()
	return out, errs
}

type Inventory struct {
	Items  []ContainerSummary
	Failed []string
}

func (s *Service) Inventory(ctx context.Context, expected []string) (Inventory, error) {
	res, err := s.scan(ctx)
	if err != nil {
		return Inventory{}, err
	}
	failed := res.failed
	for _, name := range expected {
		if !slices.Contains(res.answered, name) {
			failed = append(failed, name)
		}
	}
	slices.Sort(failed)
	return Inventory{Items: res.items, Failed: slices.Compact(failed)}, nil
}

func (s *Service) list(ctx context.Context) ([]ContainerSummary, []string, error) {
	res, err := s.scan(ctx)
	if err != nil {
		return nil, nil, err
	}
	if len(res.items) == 0 && len(res.errs) > 0 {
		return nil, nil, errors.Join(res.errs...)
	}
	return res.items, res.warns, nil
}

type scanResult struct {
	items    []ContainerSummary
	warns    []string
	errs     []error
	failed   []string
	answered []string
}

func (s *Service) scan(ctx context.Context) (scanResult, error) {
	sites, err := s.sites(ctx)
	if err != nil {
		return scanResult{}, err
	}
	var (
		mu       sync.Mutex
		out      []ContainerSummary
		errs     []error
		warns    []string
		failed   []string
		answered []string
	)
	for _, h := range s.runtimes(ctx) {
		answered = append(answered, h.rt.Name())
	}
	listErrs := s.eachHandle(ctx, func(ctx context.Context, _ int, h handle) error {
		ids, err := containerIDs(ctx, h)
		if err != nil {
			mu.Lock()
			failed = append(failed, h.rt.Name())
			mu.Unlock()
			return err
		}
		found, ierrs := inspectAll(ctx, h, ids)
		mu.Lock()
		defer mu.Unlock()
		for _, ins := range found {
			out = append(out, s.summary(h.rt.Name(), ins, sites))
		}
		errs = append(errs, ierrs...)
		warns = append(warns, errorTexts(ierrs)...)
		if len(ierrs) > 0 {
			failed = append(failed, h.rt.Name())
		}
		return nil
	})
	errs = append(errs, listErrs...)
	warns = append(warns, errorTexts(listErrs)...)
	slices.SortFunc(out, func(a, b ContainerSummary) int {
		if a.System != b.System {
			if a.System {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.Name, b.Name)
	})
	if out == nil {
		out = []ContainerSummary{}
	}
	slices.Sort(warns)
	return scanResult{items: out, warns: warns, errs: errs, failed: failed, answered: answered}, nil
}

func (s *Service) Cached(ctx context.Context, maxAge time.Duration) ([]ContainerSummary, error) {
	s.cacheMu.Lock()
	gen := s.cacheGen
	if s.cacheList != nil && s.now().Sub(s.cacheAt) < maxAge {
		list := s.cacheList
		s.cacheMu.Unlock()
		return list, nil
	}
	s.cacheMu.Unlock()
	list, err := s.List(ctx)
	if err != nil {
		return nil, err
	}
	s.cacheMu.Lock()
	if s.cacheGen == gen {
		s.cacheList, s.cacheAt = list, s.now()
	}
	s.cacheMu.Unlock()
	return list, nil
}

func (s *Service) runningGen() uint64 {
	return s.runGen.Load()
}

func (s *Service) invalidate() {
	s.cacheMu.Lock()
	s.cacheGen++
	s.cacheList = nil
	s.cacheMu.Unlock()
}

func (s *Service) sites(ctx context.Context) ([]SiteInfo, error) {
	if s.deps.Sites == nil {
		return nil, nil
	}
	return s.deps.Sites(ctx)
}

type runtimeKey struct{}

func withRuntime(ctx context.Context, name string) context.Context {
	if name == "" {
		return ctx
	}
	return context.WithValue(ctx, runtimeKey{}, name)
}

func validRef(id string) bool { return ctrRefRe.MatchString(id) }

func answersFor(ins container.InspectResponse, id string) bool {
	if hex64.MatchString(id) {
		return ins.ID == id
	}
	return trimName(ins.Name) == id || strings.HasPrefix(ins.ID, id)
}

func (s *Service) find(ctx context.Context, id string) (handle, container.InspectResponse, error) {
	if !validRef(id) {
		return handle{}, container.InspectResponse{}, ErrNotFound
	}
	want, _ := ctx.Value(runtimeKey{}).(string)
	hs := slices.DeleteFunc(s.runtimes(ctx), func(h handle) bool { return want != "" && h.rt.Name() != want })
	found := make([]*container.InspectResponse, len(hs))
	errs := make([]error, len(hs))
	var wg sync.WaitGroup
	for i, h := range hs {
		wg.Go(func() {
			defer crash.Recover("containers.find", func(r any) { errs[i] = fmt.Errorf("internal error: %v", r) })
			rctx, cancel := context.WithTimeout(ctx, s.limit())
			defer cancel()
			res, err := h.cli.ContainerInspect(rctx, id, client.ContainerInspectOptions{})
			switch {
			case err == nil && answersFor(res.Container, id):
				dropImageLabels(rctx, h.cli, &res.Container)
				found[i] = &res.Container
			case err != nil && !cerrdefs.IsNotFound(err):
				errs[i] = fmt.Errorf("%s: %w", h.rt.Name(), runtimeErr(err))
			}
		})
	}
	wg.Wait()
	var match []int
	for i := range hs {
		if found[i] != nil {
			match = append(match, i)
		}
	}
	failed := errors.Join(errs...)
	switch {
	case len(match) > 1:
		names := make([]string, 0, len(match))
		for _, i := range match {
			names = append(names, hs[i].rt.Name())
		}
		return handle{}, container.InspectResponse{}, &RuntimeError{Err: fmt.Errorf("%s exists in %s; pass runtime to pick one", id, strings.Join(names, " and "))}
	case failed != nil && (len(match) == 0 || !hex64.MatchString(id)):
		return handle{}, container.InspectResponse{}, &RuntimeError{Err: fmt.Errorf("%s cannot be resolved while a runtime fails; pass runtime to pick one: %w", id, failed)}
	case len(match) == 0:
		return handle{}, container.InspectResponse{}, ErrNotFound
	}
	return hs[match[0]], *found[match[0]], nil
}

func (s *Service) findIn(ctx context.Context, runtime, id string) (handle, container.InspectResponse, error) {
	if !validRef(id) {
		return handle{}, container.InspectResponse{}, ErrNotFound
	}
	for _, h := range s.runtimes(ctx) {
		name := h.rt.Name()
		if (runtime != "" && name != runtime) || (runtime == "" && engine.UserOf(name) != "") {
			continue
		}
		ins, err := h.cli.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
		if err == nil && answersFor(ins.Container, id) {
			dropImageLabels(ctx, h.cli, &ins.Container)
			return h, ins.Container, nil
		}
		if err != nil && !cerrdefs.IsNotFound(err) {
			return handle{}, container.InspectResponse{}, fmt.Errorf("%s: %w", name, runtimeErr(err))
		}
	}
	return handle{}, container.InspectResponse{}, ErrNotFound
}

func (s *Service) Get(ctx context.Context, id string) (*ContainerDetail, error) {
	h, ins, err := s.find(ctx, id)
	if err != nil {
		return nil, err
	}
	sites, err := s.sites(ctx)
	if err != nil {
		return nil, err
	}
	d := &ContainerDetail{ContainerSummary: s.summary(h.rt.Name(), ins, sites), Labels: map[string]string{}, EnvKeys: []string{}, Mounts: []ContainerMount{}, Command: []string{}, Entrypoint: []string{}}
	if c := ins.Config; c != nil {
		d.Command = nonNil(c.Cmd)
		d.Entrypoint = nonNil(c.Entrypoint)
		d.WorkingDir = c.WorkingDir
		d.User = c.User
		d.Tty = c.Tty
		if c.Labels != nil {
			d.Labels = c.Labels
		}
		for _, kv := range c.Env {
			k, _, _ := strings.Cut(kv, "=")
			d.EnvKeys = append(d.EnvKeys, k)
		}
	}
	if hc := ins.HostConfig; hc != nil && hc.PidsLimit != nil {
		d.PidsLimit = *hc.PidsLimit
	}
	if ins.State != nil {
		d.Error = ins.State.Error
	}
	for _, m := range ins.Mounts {
		d.Mounts = append(d.Mounts, ContainerMount{Type: string(m.Type), Name: m.Name, Source: m.Source, Destination: m.Destination, ReadWrite: m.RW})
	}
	return d, nil
}

func nonNil(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

func (s *Service) Env(ctx context.Context, id string) (map[string]string, error) {
	_, ins, err := s.find(ctx, id)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	if ins.Config != nil {
		for _, kv := range ins.Config.Env {
			k, v, _ := strings.Cut(kv, "=")
			out[k] = v
		}
	}
	return out, nil
}

func (s *Service) Inspect(ctx context.Context, id string) (map[string]any, error) {
	h, ins, err := s.find(ctx, id)
	if err != nil {
		return nil, err
	}
	ictx, cancel := context.WithTimeout(ctx, s.limit())
	defer cancel()
	res, err := h.cli.ContainerInspect(ictx, ins.ID, client.ContainerInspectOptions{})
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(res.Raw, &out); err != nil {
		return nil, err
	}
	if cfg, ok := out["Config"].(map[string]any); ok {
		if env, ok := cfg["Env"].([]any); ok {
			for i, kv := range env {
				if str, ok := kv.(string); ok {
					k, _, _ := strings.Cut(str, "=")
					env[i] = k + "=••••"
				}
			}
		}
	}
	maskLogConfig(out)
	return out, nil
}

func maskLogConfig(out map[string]any) {
	hc, _ := out["HostConfig"].(map[string]any)
	lc, _ := hc["LogConfig"].(map[string]any)
	opts, _ := lc["Config"].(map[string]any)
	for k := range opts {
		opts[k] = masked
	}
}

func (s *Service) summary(runtime string, ins container.InspectResponse, sites []SiteInfo) ContainerSummary {
	c := ContainerSummary{
		ID:           ins.ID,
		Name:         strings.TrimPrefix(ins.Name, "/"),
		Runtime:      runtime,
		ImageID:      ins.Image,
		RestartCount: ins.RestartCount,
		Ports:        []ContainerPortItem{},
		Networks:     []ContainerNetworkItem{},
		Sites:        []ContainerSiteRef{},
	}
	if t, err := time.Parse(time.RFC3339Nano, ins.Created); err == nil {
		c.CreatedAt = t
	}
	labels := map[string]string{}
	if cfg := ins.Config; cfg != nil {
		c.Image = cfg.Image
		if cfg.Labels != nil {
			labels = cfg.Labels
		}
	}
	c.System = labels[LabelSystem] == "true"
	c.Role = labels[LabelRole]
	c.Stack = stackOf(labels[LabelProject])
	c.Service = labels[LabelService]
	if st := ins.State; st != nil {
		c.State = string(st.Status)
		c.ExitCode = st.ExitCode
		c.OOMKilled = st.OOMKilled
		c.StartedAt = parseTime(st.StartedAt)
		c.FinishedAt = parseTime(st.FinishedAt)
		if st.Health != nil && st.Health.Status != container.NoHealthcheck && st.Health.Status != "" {
			c.Health = string(st.Health.Status)
			c.FailingStreak = st.Health.FailingStreak
		}
	}
	if hc := ins.HostConfig; hc != nil {
		c.NetworkMode = string(hc.NetworkMode)
		c.HostNetwork = hc.NetworkMode == "host"
		c.MemoryLimit = hc.Memory
		switch {
		case hc.NanoCPUs > 0:
			c.CPULimit = float64(hc.NanoCPUs) / 1e9
		case hc.CPUQuota > 0 && hc.CPUPeriod > 0:
			c.CPULimit = float64(hc.CPUQuota) / float64(hc.CPUPeriod)
		}
		c.RestartPolicy = string(hc.RestartPolicy.Name)
	}
	c.Ports = portItems(ins)
	if ns := ins.NetworkSettings; ns != nil {
		for name, ep := range ns.Networks {
			if ep == nil {
				continue
			}
			n := ContainerNetworkItem{Name: name, Aliases: ep.Aliases}
			if ep.IPAddress.IsValid() {
				n.IP = ep.IPAddress.String()
			}
			if ep.GlobalIPv6Address.IsValid() {
				n.IPv6 = ep.GlobalIPv6Address.String()
			}
			c.Networks = append(c.Networks, n)
		}
	}
	slices.SortFunc(c.Ports, func(a, b ContainerPortItem) int {
		return cmp.Or(cmp.Compare(a.Private, b.Private), cmp.Compare(a.Protocol, b.Protocol), cmp.Compare(a.IP, b.IP))
	})
	slices.SortFunc(c.Networks, func(a, b ContainerNetworkItem) int { return cmp.Compare(a.Name, b.Name) })
	c.RecentDies = s.recentDies(c.ID)
	c.RestartLoop = c.State == "restarting" || (c.RecentDies >= loopDies && c.RestartPolicy != "" && c.RestartPolicy != "no")
	discovered := labels
	if engine.UserOf(runtime) != "" {
		discovered = nil
	}
	c.Sites = linkSites(discovered, c.Ports, sites)
	return c
}

func portItems(ins container.InspectResponse) []ContainerPortItem {
	ports := network.PortMap{}
	if ns := ins.NetworkSettings; ns != nil && len(ns.Ports) > 0 {
		ports = ns.Ports
	} else {
		if ins.Config != nil {
			for port := range ins.Config.ExposedPorts {
				ports[port] = nil
			}
		}
		if ins.HostConfig != nil {
			maps.Copy(ports, ins.HostConfig.PortBindings)
		}
	}
	items := []ContainerPortItem{}
	for port, binds := range ports {
		private := int(port.Num())
		proto := string(port.Proto())
		if len(binds) == 0 {
			items = append(items, ContainerPortItem{Private: private, Protocol: proto})
			continue
		}
		for _, b := range binds {
			pub, _ := strconv.Atoi(b.HostPort)
			item := ContainerPortItem{Private: private, Public: pub, Protocol: proto}
			if b.HostIP.IsValid() {
				item.IP = b.HostIP.String()
			}
			if !slices.Contains(items, item) {
				items = append(items, item)
			}
		}
	}
	return items
}

func linkSites(labels map[string]string, ports []ContainerPortItem, sites []SiteInfo) []ContainerSiteRef {
	out := []ContainerSiteRef{}
	for _, site := range sites {
		via := ""
		for _, up := range site.Discovery {
			for _, prefix := range []string{"ingrest.http.upstreams.", "ingrest.stream.upstreams."} {
				if _, ok := labels[prefix+up+".port"]; ok {
					via = "discovery"
				}
			}
		}
		if via == "" {
			for _, p := range ports {
				if slices.ContainsFunc(site.Ports, func(want SitePort) bool { return want.servedBy(p) }) {
					via = "port"
				}
			}
		}
		if via != "" {
			out = append(out, ContainerSiteRef{ID: site.ID, Name: site.Name, Domain: site.Domain, Via: via})
		}
	}
	return out
}

func parseTime(v string) *time.Time {
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil || t.Year() < 2000 {
		return nil
	}
	return &t
}

func (s *Service) noteDie(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if _, ok := s.dies[id]; !ok && len(s.dies) >= maxDieIDs {
		s.makeDieRoom(now)
	}
	list := append(s.dies[id], now)
	s.dies[id] = trimDies(list, now)
}

func (s *Service) makeDieRoom(now time.Time) {
	if now.Sub(s.diesSwept) >= time.Minute {
		s.diesSwept = now
		for id, list := range s.dies {
			if len(trimDies(list, now)) == 0 {
				delete(s.dies, id)
			}
		}
	}
	for id := range s.dies {
		if len(s.dies) < maxDieIDs {
			return
		}
		delete(s.dies, id)
	}
}

func (s *Service) forget(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.dies, id)
}

func (s *Service) recentDies(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := trimDies(s.dies[id], s.now())
	if len(list) == 0 {
		delete(s.dies, id)
	} else {
		s.dies[id] = list
	}
	return len(list)
}

func trimDies(list []time.Time, now time.Time) []time.Time {
	i := 0
	for i < len(list) && now.Sub(list[i]) > loopWindow {
		i++
	}
	return list[i:]
}

var actions = map[string]bool{"start": true, "stop": true, "restart": true, "pause": true, "unpause": true, "kill": true}

func (s *Service) Action(ctx context.Context, id, action string) (*ContainerSummary, error) {
	if !actions[action] {
		return nil, invalid("action", "unknown action %q", action)
	}
	h, ins, err := s.find(ctx, id)
	if err != nil {
		return nil, err
	}
	if systemContainer(ins) && action != "restart" {
		return nil, ErrSystem
	}
	ctx, cancel := context.WithTimeout(ctx, actionWait(ins))
	defer cancel()
	switch action {
	case "start":
		_, err = h.cli.ContainerStart(ctx, ins.ID, client.ContainerStartOptions{})
	case "stop":
		_, err = h.cli.ContainerStop(ctx, ins.ID, client.ContainerStopOptions{})
	case "restart":
		_, err = h.cli.ContainerRestart(ctx, ins.ID, client.ContainerRestartOptions{})
	case "pause":
		_, err = h.cli.ContainerPause(ctx, ins.ID, client.ContainerPauseOptions{})
	case "unpause":
		_, err = h.cli.ContainerUnpause(ctx, ins.ID, client.ContainerUnpauseOptions{})
	case "kill":
		_, err = h.cli.ContainerKill(ctx, ins.ID, client.ContainerKillOptions{})
	}
	if err != nil {
		return nil, runtimeErr(err)
	}
	return s.afterAction(ctx, h, ins, ins.ID)
}

func actionWait(ins container.InspectResponse) time.Duration {
	if ins.Config != nil && ins.Config.StopTimeout != nil {
		return mutateWait + time.Duration(*ins.Config.StopTimeout)*time.Second
	}
	return mutateWait + 10*time.Second
}

func (s *Service) afterAction(ctx context.Context, h handle, ins container.InspectResponse, ref string) (*ContainerSummary, error) {
	res, err := h.cli.ContainerInspect(ctx, ref, client.ContainerInspectOptions{})
	switch {
	case err == nil:
		ins = res.Container
	case cerrdefs.IsNotFound(err) && ins.State != nil:
		st := *ins.State
		st.Status, st.Running, st.Pid = container.StateExited, false, 0
		ins.State = &st
	default:
		return nil, err
	}
	sites, _ := s.sites(ctx)
	sum := s.summary(h.rt.Name(), ins, sites)
	return &sum, nil
}

func (s *Service) Remove(ctx context.Context, id string, volumes bool) (string, error) {
	h, ins, err := s.find(ctx, id)
	if err != nil {
		return "", err
	}
	if systemContainer(ins) {
		return "", ErrSystem
	}
	if err := s.notSwapping(ctx, ins); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, s.removeWait())
	defer cancel()
	if _, err := h.cli.ContainerRemove(ctx, ins.ID, client.ContainerRemoveOptions{Force: true, RemoveVolumes: volumes}); err != nil {
		return "", runtimeErr(err)
	}
	s.forget(ins.ID)
	spec := ""
	if ins.Config != nil {
		spec = ins.Config.Labels[LabelSpec]
	}
	s.removed(ctx, h, trimName(ins.Name), spec)
	return trimName(ins.Name), nil
}

func (s *Service) removed(ctx context.Context, h handle, name, spec string) {
	if s.deps.Store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.limit())
	defer cancel()
	if !strings.Contains(name, backupMarker) {
		if err := s.deps.Store.Q.DeleteUpdatePolicy(ctx, db.DeleteUpdatePolicyParams{NodeID: store.LocalNode, Runtime: h.rt.Name(), Name: name}); err != nil {
			slog.Warn("container policy cleanup", "container", name, "err", err)
		}
	}
	if spec == "" {
		return
	}
	res, err := h.cli.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: client.Filters{}.Add("label", LabelSpec+"="+spec)})
	if err != nil {
		slog.Warn("container spec cleanup", "spec", spec, "err", err)
		return
	}
	if len(res.Items) > 0 {
		return
	}
	if err := s.deps.Store.Q.DeleteContainerSpec(ctx, spec); err != nil {
		slog.Warn("container spec cleanup", "spec", spec, "err", err)
	}
}

type RuntimeError struct{ Err error }

func (e *RuntimeError) Error() string { return e.Err.Error() }

func (e *RuntimeError) Unwrap() error { return e.Err }

func runtimeErr(err error) error {
	if cerrdefs.IsNotFound(err) {
		return ErrNotFound
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("docker did not answer in time, the outcome is unknown: %w", err)
	}
	if cerrdefs.IsConflict(err) || cerrdefs.IsInvalidArgument(err) || cerrdefs.IsFailedPrecondition(err) {
		return &RuntimeError{Err: err}
	}
	return err
}

func (s *Service) RootFS(ctx context.Context, id string) (string, error) {
	h, ins, err := s.find(ctx, id)
	if err != nil {
		return "", err
	}
	if h.rt.User() != "" {
		return "", errors.New("rootless containers are not supported")
	}
	if ins.State == nil || !ins.State.Running {
		return "", errors.New("the container is not running")
	}
	if ins.GraphDriver != nil {
		if dir := ins.GraphDriver.Data["MergedDir"]; dir != "" && filepath.IsAbs(dir) {
			return dir, nil
		}
	}
	info, err := h.rt.Info(ctx)
	if err != nil || !info.ContainerdImages || !filepath.IsAbs(info.RootDir) || ins.Driver == "" || !hex64.MatchString(ins.ID) {
		return "", ErrNoRootFS
	}
	dir := filepath.Join(info.RootDir, "rootfs", ins.Driver, ins.ID)
	if filepath.Base(filepath.Dir(dir)) != ins.Driver || !mountedAt(dir) {
		return "", ErrNoRootFS
	}
	return dir, nil
}

func mountedAt(dir string) bool {
	t, err := mounts.Load()
	return err == nil && t.MountPoint(dir)
}
