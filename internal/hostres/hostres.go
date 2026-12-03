package hostres

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/mounts"
)

const (
	MiB         = 1 << 20
	smallMemory = 1024 * MiB
	diskMargin  = 64 * MiB
)

type Memory struct {
	Total     int64
	Available int64
}

func ReadMemory() Memory {
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return Memory{}
	}
	m := ParseMeminfo(string(raw))
	return Memory{Total: m["MemTotal"], Available: m["MemAvailable"]}
}

func TuneSmallServer() bool {
	gc, limit, ok := smallServer(ReadMemory().Total)
	if !ok || os.Getenv("GOGC") != "" || os.Getenv("GOMEMLIMIT") != "" {
		return false
	}
	debug.SetGCPercent(gc)
	debug.SetMemoryLimit(limit)
	return true
}

func smallServer(total int64) (int, int64, bool) {
	if total <= 0 || total >= smallMemory {
		return 0, 0, false
	}
	return 50, 120 * MiB, true
}

func FreeBytes(path string) int64 {
	u, _ := mounts.StatPath(context.Background(), path)
	return mounts.Bytes(u.Free)
}

func TotalBytes(path string) int64 {
	u, _ := mounts.StatPath(context.Background(), path)
	return mounts.Bytes(u.Total)
}

func CheckFree(path, what string, need int64) error {
	need += diskMargin
	for {
		if _, err := os.Stat(path); err == nil || filepath.Dir(path) == path {
			break
		}
		path = filepath.Dir(path)
	}
	if free := FreeBytes(path); free < need {
		return fmt.Errorf("%s: need %d MB free on %s, have %d MB", what, need/MiB, path, free/MiB)
	}
	return nil
}

func ParseMeminfo(raw string) map[string]int64 {
	out := map[string]int64{}
	for line := range strings.Lines(raw) {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		f := strings.Fields(v)
		if len(f) == 0 {
			continue
		}
		n, err := strconv.ParseInt(f[0], 10, 64)
		if err != nil {
			continue
		}
		if len(f) > 1 && f[1] == "kB" {
			n <<= 10
		}
		out[k] = n
	}
	return out
}

func CPUShare(cpus int, fraction, floor float64) int64 {
	v := max(float64(cpus)*fraction, floor)
	v = min(v, float64(cpus))
	return int64(v * 1e9)
}

func CPUs() int { return runtime.NumCPU() }

func PortFree(ctx context.Context, host string, port int) bool {
	var lc net.ListenConfig
	l, err := lc.Listen(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return false
	}
	_ = l.Close()
	return true
}
