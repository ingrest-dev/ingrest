package metrics

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/mounts"
	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"
	"github.com/shirou/gopsutil/v4/net"
)

type Sample struct {
	At        time.Time `json:"at"`
	CPU       float64   `json:"cpu" doc:"Busy CPU percent without iowait"`
	User      float64   `json:"user"`
	System    float64   `json:"system"`
	IOWait    float64   `json:"iowait"`
	Steal     float64   `json:"steal"`
	Load1     float64   `json:"load1"`
	Load5     float64   `json:"load5"`
	Load15    float64   `json:"load15"`
	MemUsed   float64   `json:"mem_used" doc:"Bytes"`
	MemCache  float64   `json:"mem_cache" doc:"Bytes"`
	MemTotal  float64   `json:"mem_total" doc:"Bytes"`
	SwapUsed  float64   `json:"swap_used" doc:"Bytes"`
	SwapTotal float64   `json:"swap_total" doc:"Bytes"`
	NetRx     float64   `json:"net_rx" doc:"Bytes per second"`
	NetTx     float64   `json:"net_tx" doc:"Bytes per second"`
	DiskRead  float64   `json:"disk_read" doc:"Bytes per second"`
	DiskWrite float64   `json:"disk_write" doc:"Bytes per second"`
	HTTPReq   float64   `json:"http_req" doc:"Requests per second"`
	HTTP5xx   float64   `json:"http_5xx" doc:"5xx responses per second"`
	Conntrack float64   `json:"conntrack" doc:"Connection tracking entries in use; 0 without the conntrack module"`
	CTMax     float64   `json:"conntrack_max" doc:"Size of the connection tracking table"`
}

type MetricsMount struct {
	Path   string   `json:"path"`
	Device string   `json:"device"`
	FSType string   `json:"fstype"`
	Total  int64    `json:"total"`
	Used   int64    `json:"used"`
	Free   int64    `json:"free"`
	Days   float64  `json:"days,omitempty" doc:"Days until full at the growth rate of the last week; 0 when not growing"`
	Inodes int64    `json:"inodes,omitempty" doc:"Inodes in total; 0 when the filesystem allocates them on demand"`
	IUsed  int64    `json:"inodes_used,omitempty" doc:"Inodes in use"`
	Stale  bool     `json:"stale,omitempty" doc:"The filesystem did not answer in time; sizes are from the last answer"`
	Remote bool     `json:"remote,omitempty" doc:"Network filesystem (NFS, SMB, sshfs, rclone and similar); disk rules without a target skip it"`
	Also   []string `json:"-"`
}

type counters struct {
	at                   time.Time
	cpu                  cpu.TimesStat
	rx, tx, read, writes uint64
}

type collector struct {
	prev    *counters
	sysDir  string
	procDir string
}

func (c *collector) sample(ctx context.Context, now time.Time) (Sample, bool) {
	s := Sample{At: now}
	cur := &counters{at: now}
	if t, err := cpu.TimesWithContext(ctx, false); err == nil && len(t) > 0 {
		cur.cpu = t[0]
	}
	if l, err := load.AvgWithContext(ctx); err == nil {
		s.Load1, s.Load5, s.Load15 = l.Load1, l.Load5, l.Load15
	}
	if vm, err := mem.VirtualMemoryWithContext(ctx); err == nil {
		s.MemTotal = float64(vm.Total)
		s.MemUsed = float64(vm.Total - min(vm.Available, vm.Total))
		s.MemCache = float64(vm.Buffers + vm.Cached)
		s.SwapTotal = float64(vm.SwapTotal)
		s.SwapUsed = float64(vm.SwapTotal - min(vm.SwapFree, vm.SwapTotal))
	}
	s.Conntrack, s.CTMax = c.conntrack()
	if ifs, err := net.IOCountersWithContext(ctx, true); err == nil {
		for _, n := range ifs {
			if physicalInterface(n.Name) {
				cur.rx += n.BytesRecv
				cur.tx += n.BytesSent
			}
		}
	}
	if ds, err := disk.IOCountersWithContext(ctx); err == nil {
		for name, d := range ds {
			if c.wholeDisk(name) {
				cur.read += d.ReadBytes
				cur.writes += d.WriteBytes
			}
		}
	}
	prev := c.prev
	c.prev = cur
	if prev == nil {
		return s, false
	}
	secs := cur.at.Sub(prev.at).Seconds()
	if secs <= 0 {
		return s, false
	}
	s.User, s.System, s.IOWait, s.Steal, s.CPU = cpuPercent(prev.cpu, cur.cpu)
	s.NetRx = rate(prev.rx, cur.rx, secs)
	s.NetTx = rate(prev.tx, cur.tx, secs)
	s.DiskRead = rate(prev.read, cur.read, secs)
	s.DiskWrite = rate(prev.writes, cur.writes, secs)
	return s, true
}

func (c *collector) conntrack() (used, limit float64) {
	dir := c.procDir
	if dir == "" {
		dir = "/proc"
	}
	read := func(name string) float64 {
		raw, err := os.ReadFile(filepath.Join(dir, "sys/net/netfilter", name))
		if err != nil {
			return 0
		}
		v, _ := strconv.ParseFloat(strings.TrimSpace(string(raw)), 64)
		return v
	}
	limit = read("nf_conntrack_max")
	if limit <= 0 {
		return 0, 0
	}
	return read("nf_conntrack_count"), limit
}

func rate(prev, cur uint64, secs float64) float64 {
	if cur < prev {
		return 0
	}
	return float64(cur-prev) / secs
}

func cpuPercent(a, b cpu.TimesStat) (user, system, iowait, steal, busy float64) {
	total := func(t cpu.TimesStat) float64 {
		return t.User + t.Nice + t.System + t.Idle + t.Iowait + t.Irq + t.Softirq + t.Steal
	}
	d := total(b) - total(a)
	if d <= 0 {
		return 0, 0, 0, 0, 0
	}
	pct := func(x float64) float64 { return clamp(x / d * 100) }
	user = pct(b.User + b.Nice - a.User - a.Nice)
	system = pct(b.System + b.Irq + b.Softirq - a.System - a.Irq - a.Softirq)
	iowait = pct(b.Iowait - a.Iowait)
	steal = pct(b.Steal - a.Steal)
	busy = clamp(100 - pct(b.Idle-a.Idle) - iowait)
	return user, system, iowait, steal, busy
}

func clamp(v float64) float64 { return max(0, min(100, v)) }

var virtualPrefixes = []string{"lo", "veth", "docker", "br-", "cni", "virbr", "vnet", "tap", "fw", "flannel", "cali", "vxlan", "kube", "ifb", "dummy"}

func physicalInterface(name string) bool {
	return !slices.ContainsFunc(virtualPrefixes, func(p string) bool { return strings.HasPrefix(name, p) })
}

var skipDisks = []string{"loop", "ram", "zram", "sr", "dm-", "nbd", "md", "fd"}

func (c *collector) wholeDisk(name string) bool {
	if slices.ContainsFunc(skipDisks, func(p string) bool { return strings.HasPrefix(name, p) }) {
		return false
	}
	dir := c.sysDir
	if dir == "" {
		dir = "/sys/block"
	}
	_, err := os.Stat(filepath.Join(dir, name))
	return err == nil
}

func fromTable(tab mounts.Table, prev []MetricsMount) []MetricsMount {
	last := map[string]MetricsMount{}
	for _, m := range prev {
		last[m.Path] = m
	}
	out := []MetricsMount{}
	for _, f := range tab.Filesystems() {
		if f.Stale {
			if m, ok := last[f.Mount]; ok {
				m.Stale, m.Also = true, f.Also
				out = append(out, m)
			}
			continue
		}
		out = append(out, MetricsMount{Path: f.Mount, Also: f.Also, Remote: f.Remote, Device: f.Device, FSType: f.Fstype, Total: int64(min(f.Total, 1<<62)), Used: int64(min(f.Used, 1<<62)), Free: int64(min(f.Free, 1<<62)), Inodes: int64(min(f.Inodes, 1<<62)), IUsed: int64(min(f.IUsed, 1<<62))})
	}
	return out
}
