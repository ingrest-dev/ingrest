package engine

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/moby/moby/client"
	"golang.org/x/sys/unix"
)

func SignalProcess(ctx context.Context, rt Runtime, id, signal string) error {
	sig := unix.SignalNum("SIG" + signal)
	if sig == 0 {
		return fmt.Errorf("unknown signal %s", signal)
	}
	if rt.User() != "" {
		return rt.SignalContainer(ctx, id, signal)
	}
	api, err := APIOf(rt)
	if err != nil {
		return err
	}
	pid, full, err := mainPID(ctx, api, id)
	if err != nil {
		return err
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	defer func() { _ = p.Release() }()
	group, err := cgroupOf(pid)
	if err != nil {
		return err
	}
	if len(full) != idLen || !strings.Contains(group, full) {
		return fmt.Errorf("process %d does not belong to container %s", pid, id)
	}
	return p.Signal(sig)
}

const idLen = 64

var cgroupOf = func(pid int) (string, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	return string(b), err
}

func mainPID(ctx context.Context, api *client.Client, id string) (int, string, error) {
	res, err := api.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		return 0, "", err
	}
	if st := res.Container.State; st != nil && st.Running && st.Pid > 1 {
		return st.Pid, res.Container.ID, nil
	}
	return 0, "", fmt.Errorf("container %s is not running", id)
}
