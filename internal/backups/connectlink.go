package backups

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	callbackPort     = "53682"
	callbackQuestion = "config_callback"
	listenWait       = 30 * time.Second
)

var (
	listenLinkRe    = regexp.MustCompile(`http://127\.0\.0\.1:` + callbackPort + `/auth\?state=[^\s"']+`)
	rcloneListenRun = (*Service).rcloneListen
	callbackClient  = &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
)

type connectWait struct {
	cancel context.CancelFunc
	done   chan struct{}
	stdout bytes.Buffer
	stderr tailBuffer
	err    error
	state  string
	link   string
}

func (w *connectWait) exited() bool {
	select {
	case <-w.done:
		return true
	default:
		return false
	}
}

func (w *connectWait) stop() {
	w.cancel()
	<-w.done
}

func linkSignIn(providerID string) bool {
	p, ok := providerByID(providerID)
	if !ok {
		return false
	}
	switch p.redirect {
	case redirectLoopback, redirectLocalhost, redirectRclone:
		return true
	}
	return false
}

func callbackQuestionFor(link string) *BackupStorageQuestion {
	return &BackupStorageQuestion{
		Name:     callbackQuestion,
		Help:     "Open the link, sign in and allow access. The browser then opens an address on 127.0.0.1:" + callbackPort + " or localhost:" + callbackPort + " that does not load: copy that whole address from the address bar and paste it here.",
		Link:     link,
		Callback: true,
		Required: true,
	}
}

func (s *Service) rcloneListen(ctx context.Context, c *connectSession) (*connectWait, error) {
	if !s.portMu.TryLock() {
		s.dropWaits(c)
		if !s.portMu.TryLock() {
			return nil, errors.New("another connection on this server is waiting for its browser sign-in")
		}
	}
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), connectTTL)
	release := func() { cancel(); s.portMu.Unlock() }
	cmd, err := s.connectCommand(pctx, c, "config", "update", connectRemote)
	if err != nil {
		release()
		return nil, err
	}
	cmd.Env = append(cmd.Env, "RCLONE_CONTINUE=true", "RCLONE_STATE="+c.state, "RCLONE_RESULT=true")
	w := &connectWait{cancel: cancel, done: make(chan struct{})}
	cmd.Stdout = &w.stdout
	pipe, err := cmd.StderrPipe()
	if err != nil {
		release()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		release()
		return nil, err
	}
	found := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(pipe)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			line := sc.Text()
			_, _ = w.stderr.Write([]byte(line + "\n"))
			if m := listenLinkRe.FindString(line); m != "" {
				select {
				case found <- m:
				default:
				}
			}
		}
		w.err = cmd.Wait()
		release()
		close(w.done)
	}()
	timer := time.NewTimer(listenWait)
	defer timer.Stop()
	var local string
	select {
	case local = <-found:
	case <-w.done:
		return nil, fmt.Errorf("rclone could not start its sign-in page: %s", lastLine(w.stderr.buf.String()))
	case <-timer.C:
		w.stop()
		return nil, errors.New("rclone did not start its sign-in page in time")
	case <-ctx.Done():
		w.stop()
		return nil, ctx.Err()
	}
	if u, err := url.Parse(local); err == nil {
		w.state = u.Query().Get("state")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, local, nil)
	if err != nil {
		w.stop()
		return nil, err
	}
	resp, err := callbackClient.Do(req)
	if err != nil {
		w.stop()
		return nil, err
	}
	_ = resp.Body.Close()
	w.link = resp.Header.Get("Location")
	if w.state == "" || !strings.HasPrefix(w.link, "http") {
		w.stop()
		return nil, errors.New("rclone gave no sign-in page")
	}
	return w, nil
}

func (w *connectWait) check(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	host := ""
	if err == nil {
		host = u.Hostname()
	}
	if err != nil || u.Scheme != "http" || (host != "127.0.0.1" && host != "localhost") || u.Port() != callbackPort || (u.Path != "" && u.Path != "/") {
		return "paste the whole address from the browser's address bar: it starts with http://127.0.0.1:" + callbackPort + "/ or http://localhost:" + callbackPort + "/"
	}
	q := u.Query()
	if q.Get("state") != w.state {
		return "this address belongs to another sign-in attempt: open the link above and sign in again"
	}
	if e := q.Get("error"); e != "" {
		if d := q.Get("error_description"); d != "" {
			e += ": " + d
		}
		return "the provider refused the sign-in: " + e
	}
	if q.Get("code") == "" {
		return "the address has no sign-in code: copy it after you allow access"
	}
	return ""
}

func (s *Service) startListen(ctx context.Context, c *connectSession, notice string) (*BackupStorageConnectStep, bool, error) {
	w, err := rcloneListenRun(s, ctx, c)
	if err != nil {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		c.notice = "Sign-in by link is unavailable (" + err.Error() + "): run the command instead."
		return nil, false, nil
	}
	c.wait = w
	c.notice = ""
	c.question = callbackQuestionFor(w.link)
	return &BackupStorageConnectStep{Session: c.id, Question: c.question, Error: notice}, true, nil
}

func (s *Service) dropWaits(self *connectSession) {
	s.connects.Range(func(_, v any) bool {
		o := v.(*connectSession)
		if o == self || o.owner != self.owner || !o.mu.TryLock() {
			return true
		}
		if o.wait != nil && !o.claimed && o.probes == 0 {
			o.closed = true
			s.closeConnect(o)
		}
		o.mu.Unlock()
		return true
	})
}

func (s *Service) CancelConnect(ctx context.Context, id string) {
	c, err := s.connectSession(ctx, id)
	if err != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed && !c.claimed && c.probes == 0 {
		c.closed = true
		s.closeConnect(c)
	}
}

func (s *Service) stopWait(c *connectSession) {
	if c.wait != nil {
		c.wait.stop()
		c.wait = nil
	}
}

func (s *Service) answerCallback(ctx context.Context, c *connectSession, raw string) (*BackupStorageConnectStep, error) {
	w := c.wait
	if w.exited() {
		c.wait = nil
		return s.relisten(ctx, c, "the sign-in page expired: open the new link")
	}
	if msg := w.check(raw); msg != "" {
		return &BackupStorageConnectStep{Session: c.id, Question: c.question, Error: msg}, nil
	}
	u, _ := url.Parse(strings.TrimSpace(raw))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+callbackPort+"/?"+u.RawQuery, nil)
	if err != nil {
		return nil, err
	}
	if resp, err := callbackClient.Do(req); err == nil {
		_ = resp.Body.Close()
	}
	timer := time.NewTimer(connectStepTime)
	defer timer.Stop()
	select {
	case <-w.done:
	case <-timer.C:
		s.stopWait(c)
		return s.relisten(ctx, c, "rclone did not finish the sign-in in time")
	case <-ctx.Done():
		s.stopWait(c)
		return nil, ctx.Err()
	}
	c.wait = nil
	if w.err != nil {
		return s.relisten(ctx, c, "the sign-in failed: "+lastLine(w.stderr.buf.String()))
	}
	var q rcloneQuestion
	if err := jsonQuestion(w.stdout.Bytes(), &q); err != nil {
		return nil, err
	}
	if q.Option == nil && q.Error != "" {
		return s.relisten(ctx, c, "the sign-in failed: "+strings.TrimSpace(q.Error))
	}
	return s.connectFrom(ctx, c, &q)
}

func (s *Service) relisten(ctx context.Context, c *connectSession, why string) (*BackupStorageConnectStep, error) {
	step, ok, err := s.startListen(ctx, c, why)
	if err != nil || ok {
		return step, err
	}
	c.question = nil
	step, err = s.connectStep(ctx, c, true, "false")
	if err != nil {
		return nil, err
	}
	if step.Error == "" {
		step.Error = why
	}
	return step, nil
}
