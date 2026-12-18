package cron

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ingrest-dev/ingrest/internal/envvars"
	"github.com/ingrest-dev/ingrest/internal/osuser"
)

const tailSize = 64 << 10

var varRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

func itoa(n int) string { return strconv.Itoa(n) }

func logErr(msg string, err error) { slog.Error(msg, "err", err) }

func expand(s string, env []envvars.Entry) string {
	return varRe.ReplaceAllStringFunc(s, func(m string) string {
		key := m[2 : len(m)-1]
		for _, e := range env {
			if e.Key == key {
				return e.Value
			}
		}
		return m
	})
}

func (s *Service) dispatch(ctx context.Context, sp CronSpec, env []envvars.Entry, out io.Writer) (int, error) {
	switch sp.Kind {
	case "shell":
		return runShell(ctx, sp, env, out)
	case "container":
		if s.deps.Containers == nil {
			return -1, errors.New("container runtime is not available")
		}
		vars := make([]string, 0, len(env))
		for _, e := range env {
			vars = append(vars, e.Key+"="+e.Value)
		}
		return s.deps.Containers.RunCommand(ctx, sp.Runtime, sp.Container, sp.User, []string{"/bin/sh", "-c", sp.Command}, vars, out)
	case "http":
		return runHTTP(ctx, sp, env, out)
	case "backup":
		if s.deps.Backups == nil {
			return -1, errors.New("backups are not available")
		}
		if err := s.deps.Backups.RunAndWait(ctx, sp.BackupSet, "cron", out); err != nil {
			return -1, err
		}
		return 0, nil
	case "ai":
		if s.deps.AIReport == nil {
			return -1, errors.New("AI reports are not available")
		}
		if err := s.deps.AIReport.Run(ctx, sp, out); err != nil {
			return -1, err
		}
		return 0, nil
	case "cleanup":
		if s.deps.Cleanup == nil {
			return -1, errors.New("cleanup is not available")
		}
		if err := s.deps.Cleanup(ctx, sp.Tasks, out); err != nil {
			return -1, err
		}
		return 0, nil
	}
	return -1, fmt.Errorf("unknown kind %q", sp.Kind)
}

func runShell(ctx context.Context, sp CronSpec, env []envvars.Entry, out io.Writer) (int, error) {
	name := sp.User
	if name == "" {
		name = "root"
	}
	u, err := osuser.Lookup(name)
	if err != nil {
		return -1, fmt.Errorf("user %s: %w", name, err)
	}
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", sp.Command)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if int(u.UID) != os.Getuid() {
		cred := u.Credential()
		cred.Groups = u.Groups()
		cmd.SysProcAttr.Credential = cred
	}
	cmd.Dir = sp.Dir
	if cmd.Dir == "" {
		cmd.Dir = u.Home
		if st, err := os.Stat(cmd.Dir); err != nil || !st.IsDir() {
			cmd.Dir = "/"
		}
	}
	cmd.Env = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "HOME=" + u.Home, "USER=" + u.Name, "LOGNAME=" + u.Name, "SHELL=/bin/sh", "LANG=C.UTF-8"}
	for _, e := range env {
		cmd.Env = append(cmd.Env, e.Key+"="+e.Value)
	}
	cmd.Stdout, cmd.Stderr = out, out
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = 5 * time.Second
	err = cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	if err != nil {
		return -1, err
	}
	return 0, nil
}

func httpClient(sp CronSpec) *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		first := via[0].URL
		if first.Scheme == "https" && req.URL.Scheme != "https" {
			return errors.New("refused a redirect from https to http")
		}
		if req.URL.Host != first.Host {
			if req.Body != nil && req.Body != http.NoBody {
				return errors.New("refused to resend the request body to another host")
			}
			for _, h := range sp.Headers {
				req.Header.Del(h.Name)
			}
		}
		return nil
	}}
}

func runHTTP(ctx context.Context, sp CronSpec, env []envvars.Entry, out io.Writer) (int, error) {
	var body io.Reader
	if sp.Body != "" {
		body = strings.NewReader(expand(sp.Body, env))
	}
	req, err := http.NewRequestWithContext(ctx, sp.Method, expand(sp.URL, env), body)
	if err != nil {
		return -1, err
	}
	req.Header.Set("User-Agent", "ingrest-cron")
	for _, h := range sp.Headers {
		req.Header.Set(h.Name, expand(h.Value, env))
	}
	fmt.Fprintf(out, "%s %s\n", req.Method, req.URL.Redacted())
	start := time.Now()
	resp, err := httpClient(sp).Do(req)
	if err != nil {
		return -1, err
	}
	defer resp.Body.Close()
	fmt.Fprintf(out, "%s %s in %s\n\n", resp.Proto, resp.Status, time.Since(start).Round(time.Millisecond))
	var b bytes.Buffer
	_, _ = io.Copy(&b, io.LimitReader(resp.Body, tailSize))
	_, _ = out.Write(b.Bytes())
	ok := resp.StatusCode >= 200 && resp.StatusCode < 300
	if sp.Expect != 0 {
		ok = resp.StatusCode == sp.Expect
	}
	if !ok {
		return 0, fmt.Errorf("unexpected status %d", resp.StatusCode)
	}
	return 0, nil
}
