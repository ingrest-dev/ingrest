package terminal

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"

	"github.com/ingrest-dev/ingrest/internal/sshd"
)

var ErrShell = errors.New("shell is not listed in /etc/shells")

type HostShells struct {
	Shells       []string `json:"shells" doc:"Login shells from /etc/shells that exist on the host"`
	Default      string   `json:"default" doc:"Login shell of the panel user"`
	Login        []string `json:"login_shells" doc:"Shells listed in /etc/shells that a new terminal user may get"`
	LoginDefault string   `json:"login_default" doc:"Default login shell for a new terminal user"`
	Home         string   `json:"home" doc:"Home directory the shell starts in"`
	User         string   `json:"user" doc:"User the shell runs as"`
}

type account struct {
	name, home, shell string
}

func currentAccount() account {
	uid := strconv.Itoa(os.Getuid())
	a := account{name: uid, home: "/", shell: "/bin/sh"}
	if h, err := os.UserHomeDir(); err == nil {
		a.home = h
	}
	f, err := os.Open("/etc/passwd")
	if err != nil {
		return a
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		p := strings.Split(sc.Text(), ":")
		if len(p) >= 7 && p[2] == uid {
			a.name, a.home, a.shell = p[0], p[5], p[6]
			break
		}
	}
	return a
}

func executable(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0o111 != 0
}

func usable(sh string) bool {
	return strings.HasPrefix(sh, "/") && !strings.HasSuffix(sh, "nologin") && executable(sh)
}

func realPath(sh string) string {
	if real, err := filepath.EvalSymlinks(sh); err == nil {
		return real
	}
	return sh
}

func loginShells(listed []string, prefer string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, sh := range listed {
		if !usable(sh) || sshd.NoLoginShell(sh) {
			continue
		}
		if real := realPath(sh); !seen[real] {
			seen[real] = true
			out = append(out, sh)
		}
	}
	want := realPath(prefer)
	if i := slices.IndexFunc(out, func(sh string) bool { return realPath(sh) == want }); i > 0 {
		sh := out[i]
		out = append([]string{sh}, slices.Delete(out, i, i+1)...)
	}
	return out
}

func Shells() HostShells {
	a := currentAccount()
	out := HostShells{Shells: []string{}, Home: a.home, User: a.name}
	seen := map[string]bool{}
	add := func(sh string) {
		if !usable(sh) {
			return
		}
		real := realPath(sh)
		if !seen[real] && !slices.Contains(out.Shells, sh) {
			seen[real] = true
			out.Shells = append(out.Shells, sh)
		}
	}
	add(a.shell)
	listed := []string{}
	if b, err := os.ReadFile("/etc/shells"); err == nil {
		for line := range strings.Lines(string(b)) {
			sh := strings.TrimSpace(line)
			add(sh)
			listed = append(listed, sh)
		}
	}
	out.Login = loginShells(listed, a.shell)
	if len(out.Login) > 0 {
		out.LoginDefault = out.Login[0]
	}
	add("/bin/bash")
	add("/bin/sh")
	switch {
	case slices.Contains(out.Shells, a.shell):
		out.Default = a.shell
	case len(out.Shells) > 0:
		out.Default = out.Shells[0]
	}
	return out
}

func Host(target, shell, cwd string) (Spec, error) {
	sh := Shells()
	if shell == "" {
		shell = sh.Default
	}
	if !slices.Contains(sh.Shells, shell) {
		return Spec{}, ErrShell
	}
	if cwd == "" || !filepath.IsAbs(cwd) {
		cwd = sh.Home
	}
	if fi, err := os.Stat(cwd); err != nil || !fi.IsDir() {
		cwd = sh.Home
	}
	env := []string{
		"TERM=xterm-256color", "COLORTERM=truecolor", "HOME=" + sh.Home, "USER=" + sh.User, "LOGNAME=" + sh.User, "SHELL=" + shell,
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "LANG=" + lang(),
	}
	return hostSpec(target, shell, sh.User, cwd, env, shell, "-l"), nil
}

func hostSpec(target, shell, user, cwd string, env []string, name string, args ...string) Spec {
	return Spec{
		Kind:   "host",
		Target: target,
		Shell:  shell,
		User:   user,
		Open: func(ctx context.Context, cols, rows uint16) (Process, error) {
			cmd := exec.CommandContext(ctx, name, args...)
			cmd.Cancel = func() error {
				signalSession(cmd.Process.Pid, syscall.SIGHUP)
				return nil
			}
			cmd.Dir = cwd
			cmd.Env = env
			f, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: cols, Rows: rows})
			if err != nil {
				return nil, err
			}
			return &hostProc{f: f, cmd: cmd}, nil
		},
	}
}

var lookPath = exec.LookPath

func switchArgs(name string) (string, []string) {
	for _, p := range []string{"runuser", "/usr/sbin/runuser", "/sbin/runuser"} {
		if path, err := lookPath(p); err == nil {
			return path, []string{"--login", "--whitelist-environment=COLORTERM,LANG", "--", name}
		}
	}
	path, err := lookPath("su")
	if err != nil {
		path = "/bin/su"
	}
	return path, []string{"-l", "--", name}
}

func HostAs(target string, a sshd.Account, start string) Spec {
	env := []string{"TERM=xterm-256color", "COLORTERM=truecolor", "LANG=" + lang(), "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"}
	cwd := a.Home
	if fi, err := os.Stat(cwd); err != nil || !fi.IsDir() {
		cwd = "/"
	}
	path, args := userCommand(a.Name, start)
	return hostSpec(target, a.Shell, a.Name, cwd, env, path, args...)
}

func userCommand(name, start string) (string, []string) {
	path, args := switchArgs(name)
	if len(start) > 1 {
		start = strings.TrimRight(start, "/")
	}
	if start != "" && filepath.IsAbs(start) && filepath.Clean(start) == start {
		args = append(args, "-c", startScript(start))
	}
	return path, args
}

func startScript(dir string) string {
	return "cd -- " + shellQuote(dir) + " 2>/dev/null; exec \"$SHELL\" -i"
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func lang() string {
	if v := os.Getenv("LANG"); v != "" {
		return v
	}
	return "C.UTF-8"
}

type hostProc struct {
	f    *os.File
	cmd  *exec.Cmd
	once sync.Once
	code int
	err  error
	done chan struct{}
	mu   sync.Mutex
}

func (p *hostProc) Read(b []byte) (int, error)  { return p.f.Read(b) }
func (p *hostProc) Write(b []byte) (int, error) { return p.f.Write(b) }

func (p *hostProc) Resize(cols, rows uint16) error {
	return pty.Setsize(p.f, &pty.Winsize{Cols: cols, Rows: rows})
}

func (p *hostProc) reap() {
	p.once.Do(func() {
		p.mu.Lock()
		p.done = make(chan struct{})
		p.mu.Unlock()
		go func() {
			err := p.cmd.Wait()
			var ee *exec.ExitError
			switch {
			case err == nil:
			case errors.As(err, &ee):
				p.code = ee.ExitCode()
			default:
				p.err = err
			}
			close(p.done)
		}()
	})
}

func (p *hostProc) Wait(ctx context.Context) (int, error) {
	p.reap()
	p.mu.Lock()
	done := p.done
	p.mu.Unlock()
	select {
	case <-done:
		return p.code, p.err
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

func (p *hostProc) Leader() int {
	if p.cmd.Process == nil {
		return 0
	}
	return p.cmd.Process.Pid
}

func (p *hostProc) Close() error {
	deadline := time.Now().Add(killAfter)
	sid := 0
	if p.cmd.Process != nil {
		sid = p.cmd.Process.Pid
		signalSession(sid, syscall.SIGHUP)
	}
	err := p.f.Close()
	p.reap()
	p.mu.Lock()
	done := p.done
	p.mu.Unlock()
	select {
	case <-done:
	case <-time.After(time.Until(deadline)):
	}
	if sid > 0 {
		reapSession(sid, deadline)
	}
	return err
}

var killAfter = 3 * time.Second
