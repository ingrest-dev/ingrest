package containers

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/crash"
	"github.com/ingrest-dev/ingrest/internal/realtime"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

const (
	statsInterval = 2 * time.Second
	runningMaxAge = 30 * time.Second
)

type cpuSample struct {
	total  uint64
	system uint64
	at     time.Time
}

type runningSet struct {
	gen uint64
	at  time.Time
	ids []string
}

type statsHub struct {
	svc     *Service
	runMu   sync.Mutex
	running map[string]runningSet
	feed    *realtime.Feed[[]ContainerStatsItem]
	newCG   func() *cgroupReader
	now     func() time.Time
}

func newStatsHub(s *Service) *statsHub {
	h := &statsHub{svc: s, running: map[string]runningSet{}, newCG: newCgroupReader, now: time.Now}
	h.feed = realtime.NewFeed(h.loop)
	return h
}

func (s *Service) SubscribeStats(ctx context.Context) <-chan []ContainerStatsItem {
	return s.stats.subscribe(ctx)
}

func (h *statsHub) subscribe(ctx context.Context) <-chan []ContainerStatsItem {
	return h.feed.Subscribe(ctx)
}

func (h *statsHub) loop(ctx context.Context, publish func([]ContainerStatsItem)) {
	prev := map[string]cpuSample{}
	cg := h.newCG()
	tick := time.NewTicker(statsInterval)
	defer tick.Stop()
	for {
		publish(h.collect(ctx, cg, prev))
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (h *statsHub) collect(ctx context.Context, cg *cgroupReader, prev map[string]cpuSample) []ContainerStatsItem {
	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		out = []ContainerStatsItem{}
	)
	seen := map[string]bool{}
	sem := make(chan struct{}, 8)
	hostMem := h.svc.hostMemory()
	h.svc.eachHandle(ctx, func(lctx context.Context, _ int, rh handle) error {
		ids, err := h.runningIDs(lctx, rh)
		if err != nil {
			return err
		}
		for _, id := range ids {
			mu.Lock()
			seen[id] = true
			item, ok := cg.read(rh.rt.Name(), id, h.now(), hostMem)
			if ok {
				out = append(out, item)
			}
			mu.Unlock()
			if ok {
				continue
			}
			wg.Add(1)
			go func(id string) {
				defer wg.Done()
				defer crash.Recover("containers.stats", nil)
				sem <- struct{}{}
				defer func() { <-sem }()
				st, ok := fetchStats(ctx, rh.cli, id)
				if !ok {
					return
				}
				mu.Lock()
				item := toStatsItem(id, st, prev[id], hostMem)
				prev[id] = cpuSample{total: st.CPUStats.CPUUsage.TotalUsage, system: st.CPUStats.SystemUsage, at: st.Read}
				out = append(out, item)
				mu.Unlock()
			}(id)
		}
		return nil
	})
	wg.Wait()
	cg.keep(seen)
	for id := range prev {
		if !seen[id] {
			delete(prev, id)
		}
	}
	return out
}

func (h *statsHub) runningIDs(ctx context.Context, rh handle) ([]string, error) {
	key := rh.rt.Socket()
	gen := h.svc.runningGen()
	now := h.now()
	h.runMu.Lock()
	cur, ok := h.running[key]
	h.runMu.Unlock()
	if ok && cur.gen == gen && now.Sub(cur.at) < runningMaxAge && !now.Before(cur.at) {
		return cur.ids, nil
	}
	res, err := rh.cli.ContainerList(ctx, client.ContainerListOptions{Filters: client.Filters{}.Add("status", "running")})
	if err != nil {
		h.runMu.Lock()
		delete(h.running, key)
		h.runMu.Unlock()
		return nil, err
	}
	ids := make([]string, 0, len(res.Items))
	for _, c := range res.Items {
		ids = append(ids, c.ID)
	}
	h.runMu.Lock()
	h.running[key] = runningSet{gen: gen, at: now, ids: ids}
	h.runMu.Unlock()
	return ids, nil
}

func (s *Service) hostMemory() int64 {
	if s.deps.HostMemory == nil {
		return 0
	}
	return s.deps.HostMemory()
}

func fetchStats(ctx context.Context, cli *client.Client, id string) (container.StatsResponse, bool) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := cli.ContainerStats(ctx, id, client.ContainerStatsOptions{})
	if err != nil {
		return container.StatsResponse{}, false
	}
	defer func() { _ = res.Body.Close() }()
	var st container.StatsResponse
	if err := json.NewDecoder(res.Body).Decode(&st); err != nil {
		return container.StatsResponse{}, false
	}
	return st, true
}

func toStatsItem(id string, st container.StatsResponse, prev cpuSample, hostMem int64) ContainerStatsItem {
	item := ContainerStatsItem{ID: id, Pids: st.PidsStats.Current}
	if prev.system > 0 && st.CPUStats.SystemUsage > prev.system && st.CPUStats.CPUUsage.TotalUsage >= prev.total {
		cpus := float64(st.CPUStats.OnlineCPUs)
		if cpus == 0 {
			cpus = float64(len(st.CPUStats.CPUUsage.PercpuUsage))
		}
		if cpus == 0 {
			cpus = 1
		}
		delta := float64(st.CPUStats.CPUUsage.TotalUsage - prev.total)
		system := float64(st.CPUStats.SystemUsage - prev.system)
		item.CPU = delta / system * cpus * 100
	}
	mem := st.MemoryStats
	usage := mem.Usage
	for _, key := range []string{"inactive_file", "total_inactive_file", "cache"} {
		if v, ok := mem.Stats[key]; ok && v < usage {
			usage -= v
			break
		}
	}
	item.Memory = int64(min(usage, 1<<62))
	item.MemoryLimit = int64(min(mem.Limit, 1<<62))
	if hostMem > 0 && (item.MemoryLimit == 0 || item.MemoryLimit > hostMem) {
		item.MemoryLimit = hostMem
	}
	for _, n := range st.Networks {
		item.NetRx += n.RxBytes
		item.NetTx += n.TxBytes
	}
	for _, e := range st.BlkioStats.IoServiceBytesRecursive {
		switch strings.ToLower(e.Op) {
		case "read":
			item.BlockRead += e.Value
		case "write":
			item.BlockWrite += e.Value
		}
	}
	return item
}
