package backups

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/backups/rclone"
	"github.com/ingrest-dev/ingrest/internal/randutil"
)

const (
	connectTTL      = 15 * time.Minute
	connectStepTime = 2 * time.Minute
	connectMax      = 32
	connectPerOwner = 4
	connectRemote   = "igconnect"
)

var (
	ErrConnectSession = errors.New("the connection session expired or belongs to another storage; connect again")
	authorizeRe       = regexp.MustCompile(`rclone authorize "[^"\n]+"(?: "[^"\n]*")*`)
	linkRe            = regexp.MustCompile(`https://\S+`)
	rcloneConfigRun   = (*Service).rcloneConfigStep
	rcloneConnectRun  = (*Service).rcloneConnectCheck
)

type BackupStorageConnectInput struct {
	BackupStorageInput
	Storage string `json:"storage,omitempty" doc:"Id of the storage to connect again; omit for a new one"`
}

type BackupStorageConnectAnswer struct {
	Answer string `json:"answer" maxLength:"65536" doc:"Answer to the question of the last step; for a token, the output of the rclone authorize command"`
}

type BackupStorageChoice struct {
	Value string `json:"value"`
	Help  string `json:"help,omitempty"`
}

type BackupStorageQuestion struct {
	Name      string                `json:"name"`
	Help      string                `json:"help"`
	Command   string                `json:"command,omitempty" doc:"Command to run on a machine with a web browser; it holds the client secret"`
	Link      string                `json:"link,omitempty" doc:"Page to open in a browser when there is no command"`
	Type      string                `json:"type,omitempty"`
	Default   string                `json:"default,omitempty"`
	Required  bool                  `json:"required,omitempty"`
	Password  bool                  `json:"password,omitempty"`
	Exclusive bool                  `json:"exclusive,omitempty" doc:"Only one of the choices is accepted"`
	Callback  bool                  `json:"callback,omitempty" doc:"Open link, sign in, then answer with the address the browser opened on 127.0.0.1 or localhost"`
	Choices   []BackupStorageChoice `json:"choices,omitempty"`
}

type BackupStorageConnectStep struct {
	Session  string                 `json:"session"`
	Done     bool                   `json:"done"`
	Question *BackupStorageQuestion `json:"question,omitempty"`
	Error    string                 `json:"error,omitempty" doc:"Why the last answer was not accepted; the question is asked again"`
	Notice   string                 `json:"notice,omitempty" doc:"Why the sign-in by link is unavailable and the command is asked instead"`
}

type connectSession struct {
	mu       sync.Mutex
	id       string
	owner    string
	storage  string
	provider string
	options  map[string]string
	secrets  map[string]string
	dir      string
	written  map[string]string
	state    string
	question *BackupStorageQuestion
	done     bool
	keys     map[string]string
	expires  time.Time
	claimed  bool
	closed   bool
	probes   int
	wait     *connectWait
	notice   string
}

func callerKey(ctx context.Context) string {
	p := auth.PrincipalFrom(ctx)
	switch {
	case p == nil:
		return ""
	case p.TokenID != "":
		return "token:" + p.TokenID
	case p.SessionID != "":
		return "session:" + p.SessionID
	}
	return string(p.Source) + ":" + p.Actor
}

func randomID() string {
	return hex.EncodeToString(randutil.Bytes(16))
}

func (s *Service) connectDir() string { return s.backupsDir("connect") }

func (s *Service) sweepConnect() {
	now := s.now()
	s.connects.Range(func(k, v any) bool {
		c := v.(*connectSession)
		if !c.mu.TryLock() {
			return true
		}
		if now.After(c.expires) && !c.claimed && c.probes == 0 {
			c.closed = true
			s.closeConnect(c)
		}
		c.mu.Unlock()
		return true
	})
	entries, _ := os.ReadDir(s.connectDir())
	for _, e := range entries {
		if _, ok := s.connects.Load(e.Name()); !ok {
			_ = os.RemoveAll(filepath.Join(s.connectDir(), e.Name()))
		}
	}
}

func (s *Service) closeConnect(c *connectSession) {
	s.connects.Delete(c.id)
	s.stopWait(c)
	_ = os.RemoveAll(c.dir)
}

func (s *Service) closeConnects(storage string) {
	s.connects.Range(func(k, v any) bool {
		if c := v.(*connectSession); c.storage == storage {
			c.mu.Lock()
			c.closed = true
			s.closeConnect(c)
			c.mu.Unlock()
		}
		return true
	})
}

func (s *Service) supersedeConnects(owner, storage string) {
	s.connects.Range(func(k, v any) bool {
		c := v.(*connectSession)
		if c.owner != owner || c.storage != storage || !c.mu.TryLock() {
			return true
		}
		if !c.claimed && c.probes == 0 {
			c.closed = true
			s.closeConnect(c)
		}
		c.mu.Unlock()
		return true
	})
}

func (s *Service) connectView(ctx context.Context, in BackupStorageConnectInput) (storageView, error) {
	var old *storageView
	if in.Storage != "" {
		_, v, err := s.loadStorage(ctx, in.Storage)
		if err != nil {
			return storageView{}, err
		}
		old = &v
	}
	sin := in.BackupStorageInput
	if err := normalizeStorage(&sin); err != nil {
		return storageView{}, err
	}
	cfg, sec, err := s.buildStorage(sin, old)
	if err != nil {
		return storageView{}, err
	}
	v := storageView{id: in.Storage, name: sin.Name, kind: sin.Kind, cfg: cfg, secret: sec}
	if !statefulStorage(v) {
		return storageView{}, invalid("provider", "this provider needs no connection")
	}
	return v, nil
}

func (s *Service) StartConnect(ctx context.Context, in BackupStorageConnectInput) (*BackupStorageConnectStep, error) {
	v, err := s.connectView(ctx, in)
	if err != nil {
		return nil, err
	}
	s.sweepConnect()
	owner := callerKey(ctx)
	n, mine := 0, 0
	s.connects.Range(func(_, v any) bool {
		c := v.(*connectSession)
		if c.owner == owner && c.storage == in.Storage {
			return true
		}
		n++
		if c.owner == owner {
			mine++
		}
		return true
	})
	if n >= connectMax || mine >= connectPerOwner {
		return nil, ErrBusy
	}
	s.supersedeConnects(owner, in.Storage)
	c := &connectSession{
		id: randomID(), owner: owner, storage: in.Storage, provider: v.cfg.Provider,
		options: maps.Clone(v.cfg.Options), secrets: maps.Clone(v.secret.Options), expires: s.now().Add(connectTTL),
	}
	c.dir = filepath.Join(s.connectDir(), c.id)
	c.mu.Lock()
	defer c.mu.Unlock()
	s.connects.Store(c.id, c)
	time.AfterFunc(connectTTL+time.Minute, s.sweepConnect)
	r := v.rcloneRemote()
	r.Name = connectRemote
	r.Options["config_auth_no_browser"] = "true"
	c.written = maps.Clone(r.Options)
	if err := os.MkdirAll(c.dir, 0o700); err != nil {
		s.closeConnect(c)
		return nil, err
	}
	if err := os.WriteFile(c.conf(), []byte(r.Conf()), 0o600); err != nil {
		s.closeConnect(c)
		return nil, err
	}
	step, err := s.connectStep(ctx, c, false, "")
	if err != nil {
		s.closeConnect(c)
		return nil, err
	}
	return step, nil
}

func (s *Service) AnswerConnect(ctx context.Context, id string, in BackupStorageConnectAnswer) (*BackupStorageConnectStep, error) {
	c, err := s.connectSession(ctx, id)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, ErrConnectSession
	}
	if c.done || c.claimed {
		return &BackupStorageConnectStep{Session: c.id, Done: true}, nil
	}
	if c.question == nil {
		return nil, ErrConnectSession
	}
	c.expires = s.now().Add(connectTTL)
	time.AfterFunc(connectTTL+time.Minute, s.sweepConnect)
	if c.question.Callback {
		if c.wait == nil {
			return s.relisten(ctx, c, "the sign-in page expired: open the new link")
		}
		return s.answerCallback(ctx, c, in.Answer)
	}
	c.notice = ""
	return s.connectStep(ctx, c, true, strings.TrimSpace(in.Answer))
}

func (s *Service) connectSession(ctx context.Context, id string) (*connectSession, error) {
	s.sweepConnect()
	v, ok := s.connects.Load(id)
	if !ok {
		return nil, ErrConnectSession
	}
	c := v.(*connectSession)
	if c.owner != callerKey(ctx) {
		return nil, ErrConnectSession
	}
	return c, nil
}

func (c *connectSession) conf() string { return filepath.Join(c.dir, "rclone.conf") }

type rcloneQuestion struct {
	State  string
	Option *struct {
		Name       string
		Help       string
		Type       string
		DefaultStr string
		Required   bool
		IsPassword bool
		Exclusive  bool
		Examples   []struct{ Value, Help string }
	}
	Error string
}

func autoAnswer(name string) (string, bool) {
	switch name {
	case "config_is_local", "config_fs_advanced":
		return "false", true
	}
	return "", false
}

func (s *Service) connectStep(ctx context.Context, c *connectSession, cont bool, answer string) (*BackupStorageConnectStep, error) {
	return s.connectLoop(ctx, c, cont, answer, nil)
}

func (s *Service) connectFrom(ctx context.Context, c *connectSession, first *rcloneQuestion) (*BackupStorageConnectStep, error) {
	return s.connectLoop(ctx, c, false, "", first)
}

func (s *Service) connectLoop(ctx context.Context, c *connectSession, cont bool, answer string, first *rcloneQuestion) (*BackupStorageConnectStep, error) {
	fromUser := cont
	asked, advanced := c.state, false
	defer func() {
		if !advanced {
			c.state = asked
		}
	}()
	for range 16 {
		var q rcloneQuestion
		var err error
		if first != nil {
			q, first = *first, nil
		} else {
			q, err = rcloneConfigRun(s, ctx, c, cont, answer)
		}
		if err != nil && fromUser && c.question != nil && ctx.Err() == nil {
			return &BackupStorageConnectStep{Session: c.id, Question: c.question, Error: strings.TrimPrefix(err.Error(), "rclone config: ")}, nil
		}
		if err != nil {
			return nil, err
		}
		fromUser = false
		if q.State == "" && q.Error == "" {
			if err := rcloneConnectRun(s, ctx, c); err != nil {
				return nil, err
			}
			keys, err := connectKeys(c)
			if err != nil {
				return nil, err
			}
			if err := callbackOptions(c, keys); err != nil {
				return nil, err
			}
			c.done, c.keys, c.question, advanced = true, keys, nil, true
			return &BackupStorageConnectStep{Session: c.id, Done: true}, nil
		}
		if q.Option == nil {
			if q.Error == "" || c.question == nil {
				return nil, fmt.Errorf("rclone stopped without a question: %s", q.Error)
			}
			return &BackupStorageConnectStep{Session: c.id, Question: c.question, Error: strings.TrimSpace(q.Error)}, nil
		}
		c.state = q.State
		if q.Option.Name == "config_is_local" && linkSignIn(c.provider) {
			step, ok, err := s.startListen(ctx, c, "")
			if err != nil {
				return nil, err
			}
			if ok {
				advanced = true
				return step, nil
			}
		}
		if v, ok := autoAnswer(q.Option.Name); ok {
			cont, answer = true, v
			continue
		}
		if !strings.HasPrefix(q.Option.Name, "config_") {
			return nil, fmt.Errorf("rclone asked for option %q, which the panel does not set during a connection", q.Option.Name)
		}
		c.question, advanced = questionOf(q), true
		return &BackupStorageConnectStep{Session: c.id, Question: c.question, Error: strings.TrimSpace(q.Error), Notice: c.notice}, nil
	}
	return nil, errors.New("rclone asked too many questions")
}

func questionOf(q rcloneQuestion) *BackupStorageQuestion {
	o := q.Option
	out := &BackupStorageQuestion{
		Name: o.Name, Help: strings.TrimSpace(o.Help), Type: o.Type, Default: o.DefaultStr,
		Required: o.Required, Password: o.IsPassword, Exclusive: o.Exclusive,
		Command: authorizeRe.FindString(o.Help),
	}
	if out.Command == "" {
		out.Link = linkRe.FindString(o.Help)
	}
	for _, e := range o.Examples {
		out.Choices = append(out.Choices, BackupStorageChoice{Value: e.Value, Help: e.Help})
	}
	return out
}

func (s *Service) connectCommand(ctx context.Context, c *connectSession, args ...string) (*exec.Cmd, error) {
	bin, err := s.deps.Tools.Ensure(ctx, CurrentRclone(), discard{}.Logf)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = c.dir
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + homeDir(),
		"TMPDIR=" + c.dir,
		"RCLONE_CONFIG=" + c.conf(),
		"RCLONE_CACHE_DIR=" + filepath.Join(c.dir, "cache"),
		"RCLONE_NON_INTERACTIVE=true",
	}
	softCancel(cmd)
	cmd.WaitDelay = 10 * time.Second
	return cmd, nil
}

func (s *Service) rcloneConnectCheck(ctx context.Context, c *connectSession) error {
	ctx, cancel := context.WithTimeout(ctx, connectStepTime)
	defer cancel()
	cmd, err := s.connectCommand(ctx, c, "lsjson", "--max-depth", "1", "--dirs-only", "--contimeout", "10s", "--retries", "1", "--low-level-retries", "2", connectRemote+":")
	if err != nil {
		return err
	}
	var stderr tailBuffer
	cmd.Stdout, cmd.Stderr = io.Discard, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(lastLine(stderr.buf.String()))
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("the account did not answer: %s", msg)
	}
	return nil
}

func (s *Service) rcloneConfigStep(ctx context.Context, c *connectSession, cont bool, answer string) (rcloneQuestion, error) {
	var q rcloneQuestion
	ctx, cancel := context.WithTimeout(ctx, connectStepTime)
	defer cancel()
	cmd, err := s.connectCommand(ctx, c, "config", "update", connectRemote)
	if err != nil {
		return q, err
	}
	if cont {
		cmd.Env = append(cmd.Env, "RCLONE_CONTINUE=true", "RCLONE_STATE="+c.state, "RCLONE_RESULT="+answer)
	}
	var stdout bytes.Buffer
	var stderr tailBuffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(lastLine(stderr.buf.String()))
		if msg == "" {
			msg = err.Error()
		}
		return q, fmt.Errorf("rclone config: %s", msg)
	}
	return q, jsonQuestion(stdout.Bytes(), &q)
}

func jsonQuestion(out []byte, q *rcloneQuestion) error {
	if err := json.Unmarshal(out, q); err != nil {
		return fmt.Errorf("rclone config: unexpected output: %w", err)
	}
	return nil
}

func callbackOptions(c *connectSession, keys map[string]string) error {
	p, _ := providerByID(c.provider)
	for _, f := range p.fields {
		v, ok := keys[f.name]
		switch {
		case !ok:
		case f.secret && v != c.secrets[f.name]:
			return invalid("connect", "the account answered with another %s: set it in the storage settings and connect again", f.name)
		case !f.secret && v != c.options[f.name]:
			return invalid("connect", "the account answered with %s %q: set it in the storage settings and connect again", f.name, v)
		}
	}
	return nil
}

func connectKeys(c *connectSession) (map[string]string, error) {
	got, err := readSection(c.conf(), connectRemote)
	if err != nil {
		return nil, err
	}
	keys := map[string]string{}
	for k, v := range got {
		if k == "type" || v == "" || c.written[k] == v {
			continue
		}
		keys[k] = v
	}
	if len(keys) == 0 {
		return nil, errors.New("rclone finished without a sign-in")
	}
	return keys, nil
}

func (s *Service) finishedConnect(ctx context.Context, id, storage string, v storageView, save bool) (*connectSession, func(), error) {
	c, err := s.connectSession(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.claimed, c.closed:
		return nil, nil, ErrConnectSession
	case !c.done:
		return nil, nil, invalid("connect", "finish the connection first")
	case c.probes > 0 && (save || serialStorage(v)):
		return nil, nil, invalid("connect", "a test of this connection is still running")
	}
	p, _ := providerByID(v.cfg.Provider)
	if c.storage != storage || c.provider != v.cfg.Provider || locationChanged(p, c.options, v.cfg.Options) || !maps.Equal(c.secrets, v.secret.Options) {
		return nil, nil, invalid("connect", "the settings changed after the connection; connect again")
	}
	if save {
		c.claimed = true
		return c, func() { c.mu.Lock(); c.claimed = false; c.mu.Unlock() }, nil
	}
	c.probes++
	return c, func() { c.mu.Lock(); c.probes--; c.mu.Unlock() }, nil
}

func (c *connectSession) probeFile(v storageView) string {
	return filepath.Join(c.dir, "probe-"+rclone.RemoteName(v.id)+".conf")
}

func (c *connectSession) writeFor(v storageView) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return writeState(c.probeFile(v), rclone.RemoteName(v.id), storageState{Keys: c.keys})
}

func (c *connectSession) readBack(v storageView) {
	c.mu.Lock()
	defer c.mu.Unlock()
	keys, err := readSection(c.probeFile(v), rclone.RemoteName(v.id))
	if err == nil && len(keys) > 0 {
		c.keys = keys
	}
}

func (c *connectSession) removeProbe(v storageView) {
	c.mu.Lock()
	defer c.mu.Unlock()
	removeState(c.probeFile(v))
}

func (c *connectSession) snapshot() map[string]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return maps.Clone(c.keys)
}

func accountChanged(old, next storageView) bool {
	p, _ := providerByID(next.cfg.Provider)
	return locationChanged(p, old.cfg.Options, next.cfg.Options) || !maps.Equal(old.secret.Options, next.secret.Options)
}

func (s *Service) connectFor(ctx context.Context, in BackupStorageInput, storage string, v storageView, needed, save bool) (*connectSession, func(), error) {
	none := func() {}
	if !statefulStorage(v) {
		if in.Connect != "" {
			return nil, none, invalid("connect", "this provider needs no connection")
		}
		return nil, none, nil
	}
	if in.Connect == "" {
		if needed {
			return nil, none, invalid("connect", "connect the storage to its account first: startBackupStorageConnect, in the panel or over REST")
		}
		return nil, none, nil
	}
	c, release, err := s.finishedConnect(ctx, in.Connect, storage, v, save)
	if err != nil {
		return nil, none, err
	}
	return c, release, nil
}

func (s *Service) applyConnect(ctx context.Context, v storageView, c *connectSession) error {
	if err := s.saveConnect(ctx, v, c); err != nil {
		return err
	}
	return s.connected(ctx, v)
}

func (s *Service) saveConnect(ctx context.Context, v storageView, c *connectSession) error {
	defer s.closeConnect(c)
	mu := s.stateLock(v.id)
	mu.Lock()
	defer mu.Unlock()
	return s.saveState(context.WithoutCancel(ctx), v.id, storageState{Epoch: newEpoch(), Keys: c.snapshot(), At: s.now().UTC()})
}

func (s *Service) connected(ctx context.Context, v storageView) error {
	s.authMu.Lock()
	defer s.authMu.Unlock()
	s.bumpAuthGen(v.id)
	s.authBad.Store(v.id, false)
	return s.updateStatus(context.WithoutCancel(ctx), v.id, func(st *storageStatus) { st.Auth = nil })
}
