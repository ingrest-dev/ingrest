package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"syscall"
	"time"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/client"
)

type ExecOptions struct {
	Cmd    []string
	Env    []string
	User   string
	Stdout io.Writer
	Stderr io.Writer
}

func ExecStream(ctx context.Context, cli *client.Client, container string, opts ExecOptions) (int, error) {
	created, err := cli.ExecCreate(ctx, container, client.ExecCreateOptions{User: opts.User, AttachStdout: true, AttachStderr: true, Env: opts.Env, Cmd: opts.Cmd})
	if err != nil {
		return 0, err
	}
	att, err := cli.ExecAttach(ctx, created.ID, client.ExecAttachOptions{})
	if err != nil {
		return 0, err
	}
	defer att.Close()
	defer context.AfterFunc(ctx, att.Close)()
	stdout, stderr := &outWriter{w: orDiscard(opts.Stdout)}, &outWriter{w: orDiscard(opts.Stderr)}
	var copyErr error
	done := make(chan struct{})
	go func() {
		_, copyErr = stdcopy.StdCopy(stdout, stderr, att.Reader)
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		if res, err := cli.ExecInspect(context.WithoutCancel(ctx), created.ID, client.ExecInspectOptions{}); err == nil && res.Running && res.PID > 0 {
			_ = syscall.Kill(-res.PID, syscall.SIGKILL)
			_ = syscall.Kill(res.PID, syscall.SIGKILL)
		}
		att.Close()
		<-done
		return 0, ctx.Err()
	}
	for range 50 {
		res, err := cli.ExecInspect(context.WithoutCancel(ctx), created.ID, client.ExecInspectOptions{})
		if err != nil {
			return 0, err
		}
		if !res.Running {
			if copyErr != nil && (stdout.failed || stderr.failed) {
				copyErr = fmt.Errorf("%w: %w", ErrOutput, copyErr)
			}
			return res.ExitCode, copyErr
		}
		time.Sleep(100 * time.Millisecond)
	}
	return 0, errors.New("command is still running")
}

var ErrOutput = errors.New("copy the command output")

type outWriter struct {
	w      io.Writer
	failed bool
}

func (o *outWriter) Write(p []byte) (int, error) {
	n, err := o.w.Write(p)
	if err != nil {
		o.failed = true
	}
	return n, err
}

func orDiscard(w io.Writer) io.Writer {
	if w == nil {
		return io.Discard
	}
	return w
}
