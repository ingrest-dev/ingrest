package containers

import (
	"context"
	"errors"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/terminal"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

var (
	ErrNotRunning = errors.New("container is not running")
	ErrNoShell    = errors.New("no shell found in the container")

	knownShells = []string{"/bin/bash", "/bin/ash", "/bin/sh", "/bin/zsh"}
	shellRe     = regexp.MustCompile(`^/[A-Za-z0-9._/-]{1,127}$`)
	userRe      = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}(:[A-Za-z0-9._-]{1,64})?$`)
)

type ExecShells struct {
	Shells  []string `json:"shells" doc:"Shells present in the container filesystem"`
	Default string   `json:"default" doc:"Preferred shell"`
	User    string   `json:"user" doc:"Default exec user from the image config"`
}

func (s *Service) Shells(ctx context.Context, id string) (ExecShells, error) {
	h, ins, err := s.find(ctx, id)
	if err != nil {
		return ExecShells{}, err
	}
	out := ExecShells{Shells: []string{}}
	if ins.Config != nil {
		out.User = ins.Config.User
	}
	for _, sh := range knownShells {
		if _, err := h.cli.ContainerStatPath(ctx, ins.ID, client.ContainerStatPathOptions{Path: sh}); err == nil {
			out.Shells = append(out.Shells, sh)
		}
	}
	if len(out.Shells) > 0 {
		out.Default = out.Shells[0]
	}
	return out, nil
}

func (s *Service) Exec(ctx context.Context, id, shell, user string) (terminal.Spec, error) {
	h, ins, err := s.find(ctx, id)
	if err != nil {
		return terminal.Spec{}, err
	}
	if privilegedSystem(ins) {
		return terminal.Spec{}, ErrNoExec
	}
	if ins.State == nil || !ins.State.Running || ins.State.Paused {
		return terminal.Spec{}, &RuntimeError{Err: ErrNotRunning}
	}
	if user != "" && !userRe.MatchString(user) {
		return terminal.Spec{}, &fielderr.Error{Field: "user", Msg: "invalid user", Err: ErrInvalid}
	}
	if shell == "" {
		sh, err := s.Shells(ctx, ins.ID)
		if err != nil {
			return terminal.Spec{}, err
		}
		if sh.Default == "" {
			return terminal.Spec{}, &RuntimeError{Err: ErrNoShell}
		}
		shell = sh.Default
	} else if !shellRe.MatchString(shell) {
		return terminal.Spec{}, &fielderr.Error{Field: "shell", Msg: "shell must be an absolute path", Err: ErrInvalid}
	}
	name := strings.TrimPrefix(ins.Name, "/")
	cid := ins.ID
	return terminal.Spec{
		Kind:   "container",
		Target: name,
		Shell:  shell,
		User:   user,
		Open: func(ctx context.Context, cols, rows uint16) (terminal.Process, error) {
			return openExec(ctx, h.cli, h.rt.Name(), cid, shell, user, cols, rows)
		},
	}, nil
}

type execProc struct {
	cli     *client.Client
	runtime string
	id      string
	resp    client.HijackedResponse
}

func openExec(ctx context.Context, cli *client.Client, runtime, cid, shell, user string, cols, rows uint16) (*execProc, error) {
	size := client.ConsoleSize{Height: uint(rows), Width: uint(cols)}
	created, err := cli.ExecCreate(ctx, cid, client.ExecCreateOptions{
		User: user, TTY: true, ConsoleSize: size, AttachStdin: true, AttachStdout: true, AttachStderr: true,
		Env: []string{"TERM=xterm-256color"}, Cmd: []string{shell},
	})
	if err != nil {
		return nil, runtimeErr(err)
	}
	att, err := cli.ExecAttach(ctx, created.ID, client.ExecAttachOptions{TTY: true, ConsoleSize: size})
	if err != nil {
		return nil, runtimeErr(err)
	}
	p := &execProc{cli: cli, runtime: runtime, id: created.ID, resp: att.HijackedResponse}
	_ = p.Resize(cols, rows)
	return p, nil
}

func (p *execProc) Read(b []byte) (int, error)  { return p.resp.Reader.Read(b) }
func (p *execProc) Write(b []byte) (int, error) { return p.resp.Conn.Write(b) }

func (p *execProc) Resize(cols, rows uint16) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := p.cli.ExecResize(ctx, p.id, client.ExecResizeOptions{Height: uint(rows), Width: uint(cols)})
	return err
}

func (p *execProc) Wait(ctx context.Context) (int, error) {
	for range 20 {
		res, err := p.cli.ExecInspect(ctx, p.id, client.ExecInspectOptions{})
		if err != nil {
			return 0, err
		}
		if !res.Running {
			return res.ExitCode, nil
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return 0, errStillRunning
}

func (p *execProc) Close() error {
	p.resp.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res, err := p.cli.ExecInspect(ctx, p.id, client.ExecInspectOptions{})
	if err == nil && res.Running && inContainer(p.runtime, res.PID, res.ContainerID) {
		_ = syscall.Kill(res.PID, syscall.SIGHUP)
	}
	return nil
}

func inContainer(runtime string, pid int, cid string) bool {
	if pid <= 1 || len(cid) < 12 {
		return false
	}
	dir := "/proc/" + strconv.Itoa(pid)
	fi, err := os.Stat(dir)
	if err != nil || !ownedBy(runtime, fi) {
		return false
	}
	b, err := os.ReadFile(dir + "/cgroup")
	return err == nil && strings.Contains(string(b), cid)
}

func (s *Service) RunCommand(ctx context.Context, runtime, id, user string, cmd, env []string, out io.Writer) (int, error) {
	h, ins, err := s.findIn(ctx, runtime, id)
	if err != nil {
		return 0, err
	}
	return s.runCommand(ctx, h, ins, user, cmd, env, out)
}

func (s *Service) runCommand(ctx context.Context, h handle, ins container.InspectResponse, user string, cmd, env []string, out io.Writer) (int, error) {
	if privilegedSystem(ins) {
		return 0, ErrNoExec
	}
	if ins.State == nil || !ins.State.Running || ins.State.Paused {
		return 0, &RuntimeError{Err: ErrNotRunning}
	}
	if user != "" && !userRe.MatchString(user) {
		return 0, &fielderr.Error{Field: "user", Msg: "invalid user", Err: ErrInvalid}
	}
	created, err := h.cli.ExecCreate(ctx, ins.ID, client.ExecCreateOptions{User: user, TTY: true, AttachStdout: true, AttachStderr: true, Env: env, Cmd: cmd})
	if err != nil {
		return 0, runtimeErr(err)
	}
	att, err := h.cli.ExecAttach(ctx, created.ID, client.ExecAttachOptions{TTY: true})
	if err != nil {
		return 0, runtimeErr(err)
	}
	defer att.Close()
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(out, att.Reader)
		close(done)
	}()
	kill := func() {
		kctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if res, err := h.cli.ExecInspect(kctx, created.ID, client.ExecInspectOptions{}); err == nil && res.Running && inContainer(h.rt.Name(), res.PID, ins.ID) {
			_ = syscall.Kill(-res.PID, syscall.SIGKILL)
			_ = syscall.Kill(res.PID, syscall.SIGKILL)
		}
	}
	tick := time.NewTicker(commandPoll)
	defer tick.Stop()
wait:
	for {
		select {
		case <-done:
			break wait
		case <-ctx.Done():
			kill()
			att.Close()
			<-done
			return -1, ctx.Err()
		case <-tick.C:
			res, err := h.cli.ExecInspect(ctx, created.ID, client.ExecInspectOptions{})
			if err != nil || res.Running {
				continue
			}
			select {
			case <-done:
			case <-time.After(commandDrain):
				att.Close()
				<-done
			}
			break wait
		}
	}
	p := &execProc{cli: h.cli, id: created.ID}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	code, err := p.Wait(wctx)
	if errors.Is(err, errStillRunning) {
		kill()
	}
	return code, err
}

const (
	maxCommandOutput = 64 << 10
	commandPoll      = 500 * time.Millisecond
	commandDrain     = 300 * time.Millisecond
)

var (
	errStillRunning = errors.New("exec still running")
	commandEnv      = []string{"TERM=dumb", "PAGER=cat", "GIT_PAGER=cat", "PSQL_PAGER=cat", "MANPAGER=cat", "SYSTEMD_PAGER=cat"}
)

type CommandResult struct {
	ExitCode  int
	Output    string
	Truncated bool
	TimedOut  bool
}

func (s *Service) Command(ctx context.Context, id, user string, cmd []string, limit time.Duration) (*CommandResult, error) {
	cctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	h, ins, err := s.find(cctx, id)
	if err != nil {
		return nil, err
	}
	tail := &textx.TailWriter{Max: maxCommandOutput}
	code, err := s.runCommand(cctx, h, ins, user, cmd, commandEnv, tail)
	timedOut := errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errStillRunning)
	if err != nil && !timedOut {
		return nil, err
	}
	if timedOut {
		code = -1
	}
	text := strings.ReplaceAll(tail.String(), "\r\n", "\n")
	return &CommandResult{ExitCode: code, Output: text, Truncated: tail.Cut(), TimedOut: timedOut}, nil
}

func commandLimit(seconds int) time.Duration {
	if seconds <= 0 {
		seconds = 30
	}
	return time.Duration(seconds) * time.Second
}
