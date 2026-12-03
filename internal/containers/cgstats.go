package containers

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type cgroupReader struct {
	sys     string
	proc    string
	uidOf   func(runtime string) (uint32, bool)
	dirs    map[string]string
	misses  map[string]time.Time
	samples map[string]cgSample
	hostNet string
}

type cgSample struct {
	dir   string
	usage uint64
	at    time.Time
}

func newCgroupReader() *cgroupReader {
	return &cgroupReader{sys: "/sys/fs/cgroup", proc: "/proc", uidOf: rootlessUID, dirs: map[string]string{}, misses: map[string]time.Time{}, samples: map[string]cgSample{}}
}

func rootlessUID(runtime string) (uint32, bool) {
	uid, _, rootless := runtimeUser(runtime)
	return uid, rootless
}

func (r *cgroupReader) candidates(runtime, id string) []string {
	if !hex64.MatchString(id) {
		return nil
	}
	if r.uidOf != nil {
		if uid, rootless := r.uidOf(runtime); rootless {
			if uid == 0 {
				return nil
			}
			u := strconv.FormatUint(uint64(uid), 10)
			svc := filepath.Join(r.sys, "user.slice", "user-"+u+".slice", "user@"+u+".service")
			return []string{filepath.Join(svc, "user.slice", "docker-"+id+".scope"), filepath.Join(svc, "docker", id)}
		}
	}
	return []string{filepath.Join(r.sys, "system.slice", "docker-"+id+".scope"), filepath.Join(r.sys, "docker", id)}
}

const cgroupRetry = time.Minute

func (r *cgroupReader) dir(runtime, id string, now time.Time) string {
	if d, ok := r.dirs[id]; ok {
		return d
	}
	if at, ok := r.misses[id]; ok && now.Sub(at) < cgroupRetry && !now.Before(at) {
		return ""
	}
	for _, d := range r.candidates(runtime, id) {
		if _, err := os.Stat(filepath.Join(d, "cpu.stat")); err == nil {
			r.dirs[id] = d
			delete(r.misses, id)
			return d
		}
	}
	r.misses[id] = now
	return ""
}

func (r *cgroupReader) read(runtime, id string, now time.Time, hostMem int64) (ContainerStatsItem, bool) {
	d := r.dir(runtime, id, now)
	if d == "" {
		return ContainerStatsItem{}, false
	}
	cpu, err := os.ReadFile(filepath.Join(d, "cpu.stat"))
	if err != nil {
		r.forget(id)
		return ContainerStatsItem{}, false
	}
	usage := keyed(cpu, "usage_usec")
	item := ContainerStatsItem{ID: id}
	if prev, ok := r.samples[id]; ok && prev.dir == d && usage >= prev.usage {
		if wall := now.Sub(prev.at).Microseconds(); wall > 0 {
			item.CPU = float64(usage-prev.usage) / float64(wall) * 100
		}
	}
	r.samples[id] = cgSample{dir: d, usage: usage, at: now}
	mem := readUint(filepath.Join(d, "memory.current"))
	if stat, err := os.ReadFile(filepath.Join(d, "memory.stat")); err == nil {
		if v := keyed(stat, "inactive_file"); v < mem {
			mem -= v
		}
	}
	item.Memory = int64(min(mem, 1<<62))
	item.MemoryLimit = int64(min(readUint(filepath.Join(d, "memory.max")), 1<<62))
	if hostMem > 0 && (item.MemoryLimit == 0 || item.MemoryLimit > hostMem) {
		item.MemoryLimit = hostMem
	}
	item.Pids = readUint(filepath.Join(d, "pids.current"))
	item.BlockRead, item.BlockWrite = ioBytes(filepath.Join(d, "io.stat"))
	item.NetRx, item.NetTx = r.net(d)
	return item, true
}

func (r *cgroupReader) forget(id string) {
	delete(r.dirs, id)
	delete(r.samples, id)
}

func (r *cgroupReader) keep(seen map[string]bool) {
	for id := range r.dirs {
		if !seen[id] {
			delete(r.dirs, id)
		}
	}
	for id := range r.samples {
		if !seen[id] {
			delete(r.samples, id)
		}
	}
	for id := range r.misses {
		if !seen[id] {
			delete(r.misses, id)
		}
	}
}

func (r *cgroupReader) net(dir string) (uint64, uint64) {
	pid := firstPid(dir)
	if pid == "" {
		return 0, 0
	}
	ns, err := os.Readlink(filepath.Join(r.proc, pid, "ns", "net"))
	if err != nil {
		return 0, 0
	}
	if r.hostNet == "" {
		r.hostNet, _ = os.Readlink(filepath.Join(r.proc, "1", "ns", "net"))
	}
	if ns == r.hostNet {
		return 0, 0
	}
	raw, err := os.ReadFile(filepath.Join(r.proc, pid, "net", "dev"))
	if err != nil {
		return 0, 0
	}
	return netDev(raw)
}

func firstPid(dir string) string {
	raw, err := os.ReadFile(filepath.Join(dir, "cgroup.procs"))
	if err == nil {
		if pid, _, _ := strings.Cut(strings.TrimSpace(string(raw)), "\n"); pid != "" {
			return pid
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if e.IsDir() {
			if pid := firstPid(filepath.Join(dir, e.Name())); pid != "" {
				return pid
			}
		}
	}
	return ""
}

func netDev(raw []byte) (rx, tx uint64) {
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		name, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok || strings.TrimSpace(name) == "lo" {
			continue
		}
		f := strings.Fields(rest)
		if len(f) < 9 {
			continue
		}
		r, _ := strconv.ParseUint(f[0], 10, 64)
		t, _ := strconv.ParseUint(f[8], 10, 64)
		rx += r
		tx += t
	}
	return rx, tx
}

func ioBytes(path string) (read, write uint64) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, 0
	}
	for line := range strings.Lines(string(raw)) {
		for _, f := range strings.Fields(line) {
			k, v, ok := strings.Cut(f, "=")
			if !ok {
				continue
			}
			n, _ := strconv.ParseUint(v, 10, 64)
			switch k {
			case "rbytes":
				read += n
			case "wbytes":
				write += n
			}
		}
	}
	return read, write
}

func keyed(raw []byte, key string) uint64 {
	for line := range strings.Lines(string(raw)) {
		k, v, ok := strings.Cut(strings.TrimSpace(line), " ")
		if ok && k == key {
			n, _ := strconv.ParseUint(strings.TrimSpace(v), 10, 64)
			return n
		}
	}
	return 0
}

func readUint(path string) uint64 {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	n, _ := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
	return n
}
