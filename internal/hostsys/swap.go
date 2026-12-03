package hostsys

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/hostres"
)

const (
	SwapPath    = "/ingrest.swap"
	SwapUnit    = "ingrest.swap.swap"
	swapUnitDir = "/etc/systemd/system"

	JobSwapSet    = "host.swap"
	JobSwapRemove = "host.swap-remove"

	MinSwapMB   = 128
	MaxSwapMB   = 64 * 1024
	diskReserve = 512 << 20
	swapMargin  = 64 << 20
)

var (
	ErrSwapBusy   = errors.New("not enough free memory to take the pages back from swap")
	ErrSwapDisk   = errors.New("not enough free disk space")
	ErrSwapNone   = errors.New("the panel does not manage a swap file here")
	swapFiles     = []string{"ext4", "xfs", "btrfs"}
	swapUnitLines = "[Unit]\nDescription=Ingrest swap file\n\n[Swap]\nWhat=" + SwapPath + "\nTimeoutSec=1h\n\n[Install]\nWantedBy=swap.target\n"
)

type SwapDevice struct {
	Path string `json:"path"`
	Type string `json:"type" enum:"file,partition,zram"`
	Size int64  `json:"size"`
	Used int64  `json:"used"`
}

type HostSwap struct {
	Supported    bool         `json:"supported"`
	Reason       string       `json:"reason,omitempty" enum:"container,filesystem" doc:"Why a swap file cannot be managed here"`
	Filesystem   string       `json:"filesystem,omitempty"`
	Managed      bool         `json:"managed" doc:"The panel manages the swap file"`
	Path         string       `json:"path"`
	Size         int64        `json:"size" doc:"Size of the managed file"`
	DiskFree     int64        `json:"disk_free"`
	MaxSize      int64        `json:"max_size" doc:"Largest file that fits on the disk"`
	MemTotal     int64        `json:"mem_total"`
	MemAvailable int64        `json:"mem_available"`
	SwapTotal    int64        `json:"swap_total"`
	SwapUsed     int64        `json:"swap_used"`
	Devices      []SwapDevice `json:"devices"`
}

type SwapInput struct {
	SizeMB int `json:"size_mb" minimum:"128" maximum:"65536" doc:"Size of the swap file in MiB"`
}

func parseSwaps(raw string) []SwapDevice {
	out := []SwapDevice{}
	sc := bufio.NewScanner(strings.NewReader(raw))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 4 || f[0] == "Filename" {
			continue
		}
		size, _ := strconv.ParseInt(f[2], 10, 64)
		used, _ := strconv.ParseInt(f[3], 10, 64)
		kind := f[1]
		if strings.HasPrefix(f[0], "/dev/zram") {
			kind = "zram"
		}
		out = append(out, SwapDevice{Path: strings.ReplaceAll(f[0], `\040`, " "), Type: kind, Size: size << 10, Used: used << 10})
	}
	return out
}

func (s *Service) swapManaged() bool {
	_, err := os.Stat(s.path(swapUnitDir + "/" + SwapUnit))
	return err == nil
}

func (s *Service) diskFree(p string) int64 {
	return hostres.FreeBytes(p)
}

func (s *Service) Swap(ctx context.Context) *HostSwap {
	out := &HostSwap{Path: SwapPath, Devices: []SwapDevice{}, Managed: s.swapManaged()}
	if raw, err := os.ReadFile(s.path("/proc/swaps")); err == nil {
		out.Devices = parseSwaps(string(raw))
	}
	if raw, err := os.ReadFile(s.path("/proc/meminfo")); err == nil {
		m := hostres.ParseMeminfo(string(raw))
		out.MemTotal, out.MemAvailable = m["MemTotal"], m["MemAvailable"]
		out.SwapTotal, out.SwapUsed = m["SwapTotal"], m["SwapTotal"]-m["SwapFree"]
	}
	if fi, err := os.Stat(s.path(SwapPath)); err == nil {
		out.Size = fi.Size()
	}
	if s.inContainer(ctx) {
		out.Reason = "container"
		return out
	}
	if raw, err := s.d.Exec(ctx, "findmnt", "-no", "FSTYPE", "--target", s.path("/")); err == nil {
		out.Filesystem = strings.TrimSpace(string(raw))
	}
	if !slices.Contains(swapFiles, out.Filesystem) {
		out.Reason = "filesystem"
		return out
	}
	out.Supported = true
	out.DiskFree = s.diskFree(s.path("/"))
	out.MaxSize = max(0, min(out.DiskFree-diskReserve, MaxSwapMB<<20))
	return out
}

func (s *Service) CheckSwap(ctx context.Context, sizeMB int) error {
	st := s.Swap(ctx)
	if !st.Supported {
		return fmt.Errorf("swap files are not supported here: %s", st.Reason)
	}
	if sizeMB < MinSwapMB || sizeMB > MaxSwapMB {
		return fmt.Errorf("size must be between %d and %d MiB", MinSwapMB, MaxSwapMB)
	}
	if int64(sizeMB)<<20 > st.MaxSize {
		return fmt.Errorf("%w: at most %d MiB fit", ErrSwapDisk, st.MaxSize>>20)
	}
	return nil
}

func (s *Service) memoryForSwapoff() error {
	raw, err := os.ReadFile(s.path("/proc/meminfo"))
	if err != nil {
		return err
	}
	m := hostres.ParseMeminfo(string(raw))
	raw, err = os.ReadFile(s.path("/proc/swaps"))
	if err != nil {
		return err
	}
	var used int64
	for _, d := range parseSwaps(string(raw)) {
		if d.Path == SwapPath {
			used = d.Used
		}
	}
	if used+swapMargin > m["MemAvailable"] {
		return fmt.Errorf("%w: %d MiB in the file, %d MiB available", ErrSwapBusy, used>>20, m["MemAvailable"]>>20)
	}
	return nil
}

func (s *Service) writeSwapFile(ctx context.Context, fsType, path string, sizeMB int) error {
	if fsType == "btrfs" {
		_, err := s.d.Exec(ctx, "btrfs", "filesystem", "mkswapfile", "--size", strconv.Itoa(sizeMB)+"m", path)
		return err
	}
	if _, err := s.d.Exec(ctx, "fallocate", "-l", strconv.Itoa(sizeMB)+"M", path); err != nil {
		return err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return err
	}
	_, err := s.d.Exec(ctx, "mkswap", path)
	return err
}

func (s *Service) SetSwap(ctx context.Context, w io.Writer, in SwapInput) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.changed("setHostSwap")
	if err := s.CheckSwap(ctx, in.SizeMB); err != nil {
		return err
	}
	st := s.Swap(ctx)
	path, next := s.path(SwapPath), s.path(SwapPath+".new")
	_ = os.Remove(next)
	_, _ = fmt.Fprintf(w, "Creating %d MiB swap file on %s\n", in.SizeMB, st.Filesystem)
	if err := s.writeSwapFile(ctx, st.Filesystem, next, in.SizeMB); err != nil {
		_ = os.Remove(next)
		return err
	}
	if st.Managed {
		if err := s.memoryForSwapoff(); err != nil {
			_ = os.Remove(next)
			return err
		}
		_, _ = fmt.Fprintln(w, "Moving pages out of the old file")
		if _, err := s.d.Exec(ctx, "systemctl", "stop", SwapUnit); err != nil {
			_ = os.Remove(next)
			return err
		}
	}
	if err := os.Rename(next, path); err != nil {
		return err
	}
	unit := s.path(swapUnitDir + "/" + SwapUnit)
	if err := fsutil.WriteFileAtomic(unit, []byte(swapUnitLines), 0o644); err != nil {
		return err
	}
	if _, err := s.d.Exec(ctx, "systemctl", "daemon-reload"); err != nil {
		return err
	}
	if _, err := s.d.Exec(ctx, "systemctl", "enable", "--now", SwapUnit); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(w, "Swap file active: %d MiB\n", in.SizeMB)
	return nil
}

func (s *Service) RemoveSwap(ctx context.Context, w io.Writer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.changed("removeHostSwap")
	if !s.swapManaged() {
		return ErrSwapNone
	}
	if err := s.memoryForSwapoff(); err != nil {
		return err
	}
	_, _ = fmt.Fprintln(w, "Moving pages out of the swap file")
	if _, err := s.d.Exec(ctx, "systemctl", "disable", "--now", SwapUnit); err != nil {
		return err
	}
	if err := os.Remove(s.path(swapUnitDir + "/" + SwapUnit)); err != nil {
		return err
	}
	if _, err := s.d.Exec(ctx, "systemctl", "daemon-reload"); err != nil {
		return err
	}
	if err := os.Remove(s.path(SwapPath)); err != nil {
		return err
	}
	_, _ = fmt.Fprintln(w, "Swap file removed")
	return nil
}
