package node

import (
	"context"
	"math"
	"net/netip"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/mem"

	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/hostres"
	"github.com/ingrest-dev/ingrest/internal/store"
)

const LocalID = store.LocalNode

type HostInfo struct {
	Hostname       string
	OS             string
	Platform       string
	Version        string
	Kernel         string
	Arch           string
	CPUs           int
	CPUModel       string
	MemoryTotal    uint64
	SwapTotal      uint64
	Addrs          []HostAddr
	Uptime         time.Duration
	Virtualization string
}

type HostAddr struct {
	Iface string
	Addr  netip.Addr
}

func hostAddrs() []HostAddr {
	var out []HostAddr
	for _, a := range hostres.GlobalAddrs(nil) {
		out = append(out, HostAddr(a))
	}
	return out
}

func cpuModel(ctx context.Context) string {
	list, err := cpu.InfoWithContext(ctx)
	if err != nil || len(list) == 0 {
		return ""
	}
	return strings.Join(strings.Fields(list[0].ModelName), " ")
}

type RuntimeStatus struct {
	Info  engine.Info
	Error string
}

type Node interface {
	ID() string
	Host(ctx context.Context) (HostInfo, error)
	Runtimes(ctx context.Context) []RuntimeStatus
	Runtime(ctx context.Context, kind engine.Kind) (engine.Runtime, error)
	Edge() *edge.Manager
}

const staticTTL = time.Hour

type staticHost struct {
	info  *host.InfoStat
	model string
	at    time.Time
}

type Local struct {
	engines *engine.Discovery
	edge    *edge.Manager

	mu     sync.Mutex
	static staticHost
}

func NewLocal(engines *engine.Discovery, m *edge.Manager) *Local {
	return &Local{engines: engines, edge: m}
}

func (l *Local) Edge() *edge.Manager { return l.edge }

func (l *Local) ID() string { return LocalID }

func (l *Local) staticInfo(ctx context.Context) (*host.InfoStat, string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.static.info != nil && time.Since(l.static.at) < staticTTL {
		return l.static.info, l.static.model, nil
	}
	h, err := host.InfoWithContext(ctx)
	if err != nil {
		return nil, "", err
	}
	l.static = staticHost{info: h, model: cpuModel(ctx), at: time.Now()}
	return h, l.static.model, nil
}

func (l *Local) Host(ctx context.Context) (HostInfo, error) {
	h, model, err := l.staticInfo(ctx)
	if err != nil {
		return HostInfo{}, err
	}
	vm, err := mem.VirtualMemoryWithContext(ctx)
	if err != nil {
		return HostInfo{}, err
	}
	var swap uint64
	if sw, err := mem.SwapMemoryWithContext(ctx); err == nil {
		swap = sw.Total
	}
	name := h.Hostname
	if live, err := os.Hostname(); err == nil && live != "" {
		name = live
	}
	return HostInfo{
		Hostname:       name,
		OS:             h.OS,
		Platform:       h.Platform,
		Version:        h.PlatformVersion,
		Kernel:         h.KernelVersion,
		Arch:           h.KernelArch,
		CPUs:           runtime.NumCPU(),
		CPUModel:       model,
		MemoryTotal:    vm.Total,
		SwapTotal:      swap,
		Addrs:          hostAddrs(),
		Uptime:         time.Since(time.Unix(int64(min(h.BootTime, math.MaxInt64)), 0)).Truncate(time.Second),
		Virtualization: h.VirtualizationSystem,
	}, nil
}

func (l *Local) Runtimes(ctx context.Context) []RuntimeStatus {
	list, failed := l.engines.All(ctx)
	out := make([]RuntimeStatus, 0, len(list)+len(failed))
	for _, rt := range list {
		info, err := rt.Info(ctx)
		st := RuntimeStatus{Info: info}
		if err != nil {
			st.Info = engine.Info{Kind: rt.Kind(), User: rt.User(), Socket: rt.Socket()}
			st.Error = err.Error()
		}
		out = append(out, st)
	}
	for _, p := range failed {
		out = append(out, RuntimeStatus{Info: engine.Info{Socket: p.Socket}, Error: p.Error})
	}
	return out
}

func (l *Local) Runtime(ctx context.Context, kind engine.Kind) (engine.Runtime, error) {
	return l.engines.Runtime(ctx, kind)
}
