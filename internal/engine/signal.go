package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/moby/moby/client"
	"golang.org/x/sys/unix"
)

const idLen = 64

var procDir = "/proc"

func SignalProcess(ctx context.Context, rt Runtime, id, signal string) error {
	sig := unix.SignalNum("SIG" + signal)
	if sig == 0 {
		return fmt.Errorf("unknown signal %s", signal)
	}
	if p := ownProcess(ctx, rt, id); p != nil {
		defer func() { _ = p.Release() }()
		return p.Signal(sig)
	}
	return rt.SignalContainer(ctx, id, signal)
}

func ownProcess(ctx context.Context, rt Runtime, id string) *os.Process {
	api, err := APIOf(rt)
	if err != nil {
		return nil
	}
	res, err := api.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil || res.Container.State == nil || !res.Container.State.Running || res.Container.State.Paused || res.Container.State.Pid <= 1 {
		return nil
	}
	pid := res.Container.State.Pid
	p, err := os.FindProcess(pid)
	if err != nil {
		return nil
	}
	uid := 0
	if rt.User() != "" {
		uid = SocketOwner(rt.Socket())
	}
	if !inContainer(pid, uid, res.Container.ID) {
		_ = p.Release()
		return nil
	}
	return p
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
