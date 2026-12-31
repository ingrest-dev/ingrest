package backups

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/components"
	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/textx"
	"github.com/ingrest-dev/ingrest/internal/upstream"

	"golang.org/x/crypto/ssh"

	"github.com/ingrest-dev/ingrest/internal/backups/devlink"
	"github.com/ingrest-dev/ingrest/internal/backups/rclone"
	"github.com/ingrest-dev/ingrest/internal/tools"
)

const (
	rcloneVersion = "1.76.1"
	resticVersion = "0.20.0"
)

func RcloneSpec(version string, sums map[string]string) tools.Spec {
	return tools.Spec{
		Name:    "rclone",
		Size:    120 << 20,
		Version: version,
		URL: func(arch string) string {
			return upstream.Rclone + "/v" + version + "/rclone-v" + version + "-linux-" + arch + ".zip"
		},
		Format: tools.Zip,
		Members: map[string]string{
			"amd64": "rclone-v" + version + "-linux-amd64/rclone",
			"arm64": "rclone-v" + version + "-linux-arm64/rclone",
		},
		Sums: sums,
		Checksums: func(string) string {
			return upstream.Rclone + "/v" + version + "/SHA256SUMS"
		},
	}
}

func ResticSpec(version string, sums map[string]string) tools.Spec {
	return tools.Spec{
		Name:    "restic",
		Size:    31 << 20,
		Version: version,
		URL: func(arch string) string {
			return upstream.Restic + "/v" + version + "/restic_" + version + "_linux_" + arch + ".bz2"
		},
		Format: tools.Bzip2,
		Sums:   sums,
		Checksums: func(string) string {
			return upstream.Restic + "/v" + version + "/SHA256SUMS"
		},
	}
}

var (
	Rclone = RcloneSpec(rcloneVersion, tools.Sums("rclone", rcloneVersion))
	Restic = ResticSpec(resticVersion, tools.Sums("restic", resticVersion))
)

func CurrentRclone() tools.Spec { return current(Rclone, RcloneSpec) }

func CurrentRestic() tools.Spec { return current(Restic, ResticSpec) }

func current(floor tools.Spec, build func(string, map[string]string) tools.Spec) tools.Spec {
	pin := components.ToolPin(floor.Name, components.Tool{Version: floor.Version, SHA256: floor.Sums})
	if pin.Version == floor.Version {
		return floor
	}
	return build(pin.Version, pin.SHA256)
}

const (
	exitNoRepo     = 10
	exitLocked     = 11
	exitBadPass    = 12
	exitIncomplete = 3
	probePrefix    = "probe-"
)

type ResticError struct {
	Code   int
	Stderr string
}

func (e *ResticError) Error() string {
	msg := strings.TrimSpace(e.Stderr)
	if i := strings.LastIndex(msg, "Fatal: "); i >= 0 {
		msg = msg[i+len("Fatal: "):]
	}
	if reason := rcloneReason(e.Stderr); reason != "" && strings.Contains(msg, "rclone") {
		msg = "rclone: " + reason
	}
	if msg == "" {
		msg = "restic exited with status " + strconv.Itoa(e.Code)
	}
	return textx.Tail(msg, 2000)
}

var rcloneLogRe = regexp.MustCompile(`^(?:rclone: )?\d{4}/\d\d/\d\d \d\d:\d\d:\d\d (?:CRITICAL|ERROR) ?: (.+)$`)

func rcloneReason(stderr string) string {
	lines := strings.Split(stderr, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if m := rcloneLogRe.FindStringSubmatch(strings.TrimSpace(lines[i])); m != nil {
			return m[1]
		}
	}
	return ""
}

func exitCode(err error) int {
	var re *ResticError
	if errors.As(err, &re) {
		return re.Code
	}
	return -1
}

type repo struct {
	view     storageView
	url      string
	env      []string
	args     []string
	rclone   bool
	probe    bool
	readOnly bool
	sources  []string
	device   *liveDevice
}

func (r *repo) backing(sources []string) *repo {
	c := *r
	c.sources = sources
	return &c
}

func (r *repo) head() []string {
	if r.readOnly {
		return []string{"-r", r.url, "--no-lock"}
	}
	return []string{"-r", r.url}
}

type Logger interface {
	Logf(format string, args ...any)
	Write(p []byte) (int, error)
}

type discard struct{}

func (discard) Logf(string, ...any)         {}
func (discard) Write(p []byte) (int, error) { return len(p), nil }

func (s *Service) backupsDir(parts ...string) string {
	return filepath.Join(append([]string{s.deps.Data, "backups"}, parts...)...)
}

func (s *Service) keyFile(storageID string) string {
	return s.backupsDir("keys", storageID)
}

func (s *Service) repoAt(st storageView, sub, password string) (*repo, error) {
	cache := s.backupsDir("cache")
	if !st.asOf.IsZero() {
		cache = s.backupsDir("cache-at")
	}
	r := &repo{view: st, env: []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + homeDir(),
		"RESTIC_CACHE_DIR=" + cache,
		"RESTIC_PROGRESS_FPS=0.2",
		"RESTIC_PASSWORD=" + password,
		"TMPDIR=" + s.backupsDir("tmp"),
	}}
	join := func(base string) string {
		if sub == "" {
			return base
		}
		return strings.TrimRight(base, "/") + "/" + sub
	}
	c, sec := st.cfg, st.secret
	switch st.kind {
	case KindLocal:
		r.url = join(c.Path)
	case KindS3:
		if !st.asOf.IsZero() {
			remote := st.rcloneRemote()
			r.url = "rclone:" + remote.Name + ":" + join(c.Bucket)
			r.env = append(append(r.env, rclone.BaseEnv(s.backupsDir("rclone-cache"), "")...), remote.Env()...)
			r.rclone, r.readOnly = true, true
			break
		}
		r.url = "s3:" + join(c.Endpoint+"/"+c.Bucket)
		r.env = append(r.env, "AWS_ACCESS_KEY_ID="+sec.AccessKey, "AWS_SECRET_ACCESS_KEY="+sec.SecretKey)
		if c.VHost {
			r.args = []string{"-o", "s3.bucket-lookup=dns"}
		}
		if c.Region != "" {
			r.env = append(r.env, "AWS_DEFAULT_REGION="+c.Region)
		}
	case KindSFTP:
		port := c.sshPort()
		r.url = "sftp://" + c.User + "@" + net.JoinHostPort(c.Host, strconv.Itoa(port)) + "/" + join(c.Path)
		if err := s.writeKey(st.id, sec.PrivateKey); err != nil {
			return nil, err
		}
		r.args = []string{"-o", "sftp.args=-i " + s.keyFile(st.id) + " -o IdentitiesOnly=yes -o BatchMode=yes -o StrictHostKeyChecking=accept-new -o UserKnownHostsFile=" + s.backupsDir("known_hosts") + " " + s.sshTimeouts()}
	case KindREST:
		r.url = "rest:" + join(c.Endpoint+"/"+c.Path)
		if c.User != "" {
			r.env = append(r.env, "RESTIC_REST_USERNAME="+c.User, "RESTIC_REST_PASSWORD="+sec.Password)
		}
	case KindRclone:
		remote := st.rcloneRemote()
		r.url = "rclone:" + remote.Name + ":" + join(c.Path)
		r.env = append(append(r.env, rclone.BaseEnv(s.backupsDir("rclone-cache"), s.rcloneConfig(st))...), remote.Env()...)
		r.rclone = true
	case KindDevice:
		live, err := s.liveDevice(st.id, sub)
		if err != nil {
			return nil, err
		}
		if !live.port.Online() {
			return nil, ErrDeviceOffline
		}
		r.url, r.device = live.port.URL(), live
	default:
		return nil, fmt.Errorf("unknown storage kind %q", st.kind)
	}
	return r, nil
}

const (
	rcloneArgs      = "serve restic --stdio --b2-hard-delete"
	rcloneProbeArgs = rcloneArgs + " --contimeout 10s --timeout 20s --low-level-retries 2 --retries 1"
)

func (s *Service) resticArgs(ctx context.Context, r *repo, log Logger) ([]string, error) {
	if !r.rclone {
		return r.args, nil
	}
	bin, err := s.deps.Tools.Ensure(ctx, CurrentRclone(), log.Logf)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(s.backupsDir("rclone-cache"), 0o700); err != nil {
		return nil, err
	}
	extra := rcloneArgs
	if r.probe {
		extra = rcloneProbeArgs
	}
	return append(slices.Clone(r.args), "-o", "rclone.program="+bin, "-o", "rclone.args="+extra), nil
}

func homeDir() string {
	if h := os.Getenv("HOME"); h != "" {
		return h
	}
	return "/root"
}

func (s *Service) writeKey(id, key string) error {
	if key == "" {
		return errors.New("the storage has no SSH key")
	}
	path := s.keyFile(id)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if cur, err := os.ReadFile(path); err == nil && string(cur) == key {
		return nil
	}
	return os.WriteFile(path, []byte(key), 0o600)
}

func generateKey() (string, error) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	block, err := ssh.MarshalPrivateKey(priv, "ingrest-backups")
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(block)), nil
}

func publicKey(private string) (string, error) {
	signer, err := ssh.ParsePrivateKey([]byte(private))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))) + " ingrest-backups", nil
}

type tailBuffer struct {
	buf bytes.Buffer
	gen uint64
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.buf.Write(p)
	if t.buf.Len() > 64<<10 {
		b := t.buf.Bytes()
		t.buf = *bytes.NewBuffer(append([]byte(nil), b[len(b)-32<<10:]...))
	}
	return len(p), nil
}

func (s *Service) restic(ctx context.Context, r *repo, stdout io.Writer, log Logger, args ...string) error {
	err := s.resticOnce(ctx, r, stdout, log, args...)
	if exitCode(err) != exitLocked || r.readOnly {
		return err
	}
	log.Logf("The repository is locked, removing stale locks")
	if uerr := s.resticOnce(ctx, r, nil, log, "unlock"); uerr != nil {
		return errors.Join(err, uerr)
	}
	return s.resticOnce(ctx, r, stdout, log, args...)
}

func (s *Service) resticOnce(ctx context.Context, r *repo, stdout io.Writer, log Logger, args ...string) error {
	bin, err := s.deps.Tools.Ensure(ctx, CurrentRestic(), log.Logf)
	if err != nil {
		return err
	}
	for _, d := range []string{s.backupsDir("cache"), s.backupsDir("cache-at"), s.backupsDir("tmp")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	extra, err := s.resticArgs(ctx, r, log)
	if err != nil {
		return err
	}
	if r.device != nil {
		var stop context.CancelFunc
		ctx, stop = r.device.port.Watch(ctx, s.devices.grace)
		defer stop()
	}
	ctx, release, err := s.hold(ctx, r.view, 0, log)
	if err != nil {
		return err
	}
	defer release()
	if err := s.ensureState(ctx, r.view); err != nil {
		return err
	}
	full := append(append(r.head(), extra...), args...)
	bin, full = s.guardSources(r, bin, full)
	cmd := exec.CommandContext(ctx, bin, full...)
	softCancel(cmd)
	cmd.Env = r.env
	cmd.WaitDelay = 10 * time.Second
	stderr := &tailBuffer{gen: s.authGen(r.view.id)}
	cmd.Stderr = io.MultiWriter(stderr, log)
	if stdout != nil {
		cmd.Stdout = stdout
	} else {
		cmd.Stdout = log
	}
	err = cmd.Run()
	s.afterProcess(ctx, r.view, stderr, err != nil)
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if errors.Is(context.Cause(ctx), devlink.ErrOffline) {
			return &deviceGone{unread: ee.ExitCode() == exitIncomplete || strings.Contains(stderr.buf.String(), `"message_type":"error"`)}
		}
		if r.device != nil && ee.ExitCode() != exitIncomplete && strings.Contains(stderr.buf.String(), "unexpected HTTP response (507)") {
			return errDeviceFull
		}
		if ctx.Err() != nil {
			if last := lastLine(stderr.buf.String()); last != "" {
				return fmt.Errorf("%w: %s", ctx.Err(), last)
			}
			return ctx.Err()
		}
		return &ResticError{Code: ee.ExitCode(), Stderr: stderr.buf.String()}
	}
	return err
}

func (s *Service) resticJSON(ctx context.Context, r *repo, v any, args ...string) error {
	var out bytes.Buffer
	if err := s.restic(ctx, r, &out, discard{}, append(args, "--json", "--quiet")...); err != nil {
		return err
	}
	return json.Unmarshal(out.Bytes(), v)
}

func probeLocal(path string) error {
	p := path
	for {
		st, err := os.Stat(p)
		if err == nil {
			if !st.IsDir() {
				return fmt.Errorf("%s is not a directory", p)
			}
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		parent := filepath.Dir(p)
		if parent == p {
			return err
		}
		p = parent
	}
	if p != path {
		return nil
	}
	f, err := os.CreateTemp(path, ".ingrest-probe-*")
	if err != nil {
		return err
	}
	name := f.Name()
	f.Close()
	return os.Remove(name)
}

func (s *Service) probe(ctx context.Context, st storageView) error {
	if strings.HasPrefix(st.id, probePrefix) {
		defer os.Remove(s.keyFile(st.id))
	}
	if st.conn != nil {
		defer st.conn.removeProbe(st)
	}
	if st.kind == KindLocal {
		return probeLocal(st.cfg.Path)
	}
	if st.kind == KindDevice {
		if !s.deviceOnline(st.id) {
			return ErrDeviceOffline
		}
		return nil
	}
	r, err := s.repoAt(st, ".ingrest-probe", "probe")
	if err != nil {
		return err
	}
	r.probe = true
	if _, err := s.deps.Tools.Ensure(ctx, CurrentRestic(), discard{}.Logf); err != nil {
		return err
	}
	if r.rclone {
		if _, err := s.deps.Tools.Ensure(ctx, CurrentRclone(), discard{}.Logf); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err = s.restic(ctx, r, io.Discard, discard{}, "cat", "config", "--no-lock")
	if exitCode(err) == exitNoRepo || err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) {
		msg := strings.TrimPrefix(strings.TrimPrefix(err.Error(), context.DeadlineExceeded.Error()), ": ")
		if msg == "" {
			return errors.New("timed out after 30s")
		}
		return errors.New("timed out after 30s: " + msg)
	}
	return err
}

var errRepoLost = errors.New("repository is missing")

type lostRepo string

func (e lostRepo) Error() string        { return string(e) }
func (e lostRepo) Is(target error) bool { return target == errRepoLost }

func (s *Service) ensureRepo(ctx context.Context, r *repo, log Logger, known bool) (bool, error) {
	err := s.restic(ctx, r, io.Discard, discard{}, "cat", "config", "--no-lock")
	if err == nil {
		return false, nil
	}
	if exitCode(err) != exitNoRepo {
		return false, err
	}
	if known {
		return false, errRepoLost
	}
	log.Logf("Initializing repository %s", r.url)
	if err := s.restic(ctx, r, io.Discard, log, "init"); err != nil {
		return false, err
	}
	return true, nil
}

type backupSummary struct {
	MessageType string  `json:"message_type"`
	SnapshotID  string  `json:"snapshot_id"`
	DataAdded   int64   `json:"data_added"`
	TotalBytes  int64   `json:"total_bytes_processed"`
	TotalFiles  int64   `json:"total_files_processed"`
	PercentDone float64 `json:"percent_done"`
	BytesDone   int64   `json:"bytes_done"`
	Item        string  `json:"item"`
	During      string  `json:"during"`
	Error       *struct {
		Message string `json:"message"`
	} `json:"error"`
}

type progressWriter struct {
	log      Logger
	buf      []byte
	summary  backupSummary
	warnings []string
	last     int
	under    string
	saved    map[string]bool
}

func (p *progressWriter) Write(b []byte) (int, error) {
	p.buf = append(p.buf, b...)
	for {
		i := bytes.IndexByte(p.buf, '\n')
		if i < 0 {
			break
		}
		p.line(p.buf[:i])
		p.buf = p.buf[i+1:]
	}
	return len(b), nil
}

func (p *progressWriter) line(b []byte) {
	var m backupSummary
	if json.Unmarshal(b, &m) != nil {
		if len(bytes.TrimSpace(b)) > 0 {
			p.log.Logf("%s", b)
		}
		return
	}
	switch m.MessageType {
	case "status":
		pct := int(m.PercentDone * 100)
		if pct >= p.last+5 || (pct == 100 && p.last != 100) {
			p.last = pct
			p.log.Logf("%d%% · %s", pct, fsutil.HumanBytes(m.BytesDone))
		}
	case "error":
		msg := m.Item
		if m.Error != nil {
			msg = m.Item + ": " + m.Error.Message
		}
		if len(p.warnings) < 50 {
			p.warnings = append(p.warnings, msg)
		}
		p.log.Logf("warning: %s", msg)
	case "verbose_status":
		if p.saved != nil && strings.HasPrefix(m.Item, p.under) {
			p.saved[m.Item] = true
		}
	case "summary":
		p.summary = m
	}
}

type resticSnapshot struct {
	ID      string    `json:"id"`
	ShortID string    `json:"short_id"`
	Time    time.Time `json:"time"`
	Paths   []string  `json:"paths"`
	Tags    []string  `json:"tags"`
	Summary *struct {
		DataAdded  int64 `json:"data_added"`
		TotalBytes int64 `json:"total_bytes_processed"`
		TotalFiles int64 `json:"total_files_processed"`
	} `json:"summary"`
}

type resticStats struct {
	TotalSize int64 `json:"total_size"`
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return textx.Cut(strings.TrimSpace(lines[len(lines)-1]), 300)
}
