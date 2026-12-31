package engine

import (
	"context"
	"fmt"
	"os"

	"github.com/moby/moby/client"
	"golang.org/x/sys/unix"
)

func SignalProcess(ctx context.Context, rt Runtime, id, signal string) error {
	sig := unix.SignalNum("SIG" + signal)
	if sig == 0 {
		return fmt.Errorf("unknown signal %s", signal)
	}
	api, err := APIOf(rt)
	if err != nil {
		return err
	}
	pid, err := mainPID(ctx, api, id)
	if err != nil {
		return err
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	defer func() { _ = p.Release() }()
	if again, err := mainPID(ctx, api, id); err != nil {
		return err
	} else if again != pid {
		return fmt.Errorf("container %s restarted while the signal was sent", id)
	}
	return p.Signal(sig)
}

func mainPID(ctx context.Context, api *client.Client, id string) (int, error) {
	res, err := api.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		return 0, err
	}
	if st := res.Container.State; st != nil && st.Running && st.Pid > 1 {
		return st.Pid, nil
	}
	return 0, fmt.Errorf("container %s is not running", id)
}
