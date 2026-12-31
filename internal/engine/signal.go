package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	"golang.org/x/sys/unix"
)

const idLen = 64

var procDir = "/proc"

var ErrUnknownProcess = errors.New("cannot tell that the process belongs to the container")

func SignalProcess(ctx context.Context, rt Runtime, id, signal string) error {
	sig := unix.SignalNum("SIG" + signal)
	if sig == 0 {
		return fmt.Errorf("unknown signal %s", signal)
	}
	api, err := APIOf(rt)
	if err != nil {
		return err
	}
	res, err := api.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		return err
	}
	st := res.Container.State
	if st != nil && st.Restarting {
		return nil
	}
	if st == nil || !st.Running || st.Pid <= 1 {
		return fmt.Errorf("container %s is not running", id)
	}
	p, err := os.FindProcess(st.Pid)
	if err != nil {
		return err
	}
	defer func() { _ = p.Release() }()
	uid := 0
	if rt.User() != "" {
		uid = SocketOwner(rt.Socket())
	}
	if !hostProcess(res.Container.HostConfig) || !inContainer(st.Pid, uid, res.Container.ID) {
		return fmt.Errorf("%w: pid %d", ErrUnknownProcess, st.Pid)
	}
	return p.Signal(sig)
}

func hostProcess(hc *container.HostConfig) bool {
	return hc != nil && (strings.HasSuffix(hc.Runtime, "-runc") || strings.HasPrefix(hc.Runtime, "nvidia") || slices.Contains([]string{"", "runc", "io.containerd.runc.v2", "crun", "youki"}, hc.Runtime))
}

func inContainer(pid, uid int, id string) bool {
	dir := filepath.Join(procDir, fmt.Sprint(pid))
	group, err := os.ReadFile(filepath.Join(dir, "cgroup"))
	if err != nil || len(id) != idLen || !strings.Contains(string(group), id) {
		return false
	}
	if uid == 0 {
		return true
	}
	status, err := os.ReadFile(filepath.Join(dir, "status"))
	if err != nil || !strings.Contains(string(group), fmt.Sprintf("/user-%d.slice/", uid)) {
		return false
	}
	for line := range strings.Lines(string(status)) {
		if ids, ok := strings.CutPrefix(line, "Uid:"); ok {
			f := strings.Fields(ids)
			return len(f) == 4 && !slices.Contains(f, "0")
		}
	}
	return false
}
