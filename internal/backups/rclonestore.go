package backups

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/backups/rclone"
)

const (
	rcloneDirNotFound  = 3
	rcloneFileNotFound = 4
	spoolReserve       = 1 << 30
	spoolCheckEvery    = 64 << 20
)

func (v storageView) cryptRemote() rclone.Remote {
	base := v.rcloneRemote()
	return rclone.Remote{Name: base.Name + "c", Type: "crypt", Options: map[string]string{
		"remote":                    base.Name + ":" + v.cfg.Path,
		"filename_encryption":       "off",
		"directory_name_encryption": "false",
		"password":                  rclone.Obscure(v.secret.CryptPass),
		"password2":                 rclone.Obscure(v.secret.CryptSalt),
	}}
}

type rcloneStore struct {
	svc      *Service
	view     storageView
	bin, tmp string
	env      []string
	root     string

	mu     sync.Mutex
	probed bool
	stream bool
}

func (s *Service) newRcloneStore(ctx context.Context, v storageView) (*rcloneStore, error) {
	st, err := s.baseRcloneStore(ctx, v)
	if err != nil || !v.cfg.Encrypt {
		return st, err
	}
	crypt := v.cryptRemote()
	st.env = append(st.env, crypt.Env()...)
	st.root = crypt.Name + ":"
	return st, nil
}

func (s *Service) baseRcloneStore(ctx context.Context, v storageView) (*rcloneStore, error) {
	bin, err := s.deps.Tools.Ensure(ctx, CurrentRclone(), discard{}.Logf)
	if err != nil {
		return nil, err
	}
	for _, d := range []string{s.backupsDir("rclone-cache"), s.backupsDir("tmp")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	base := v.rcloneRemote()
	st := &rcloneStore{
		svc:  s,
		view: v,
		bin:  bin,
		tmp:  s.backupsDir("tmp"),
		env: append([]string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + homeDir(),
			"TMPDIR=" + s.backupsDir("tmp"),
		}, append(rclone.BaseEnv(s.backupsDir("rclone-cache"), s.rcloneConfig(v)), base.Env()...)...),
		root: rcloneRoot(v),
	}
	return st, nil
}

func rcloneRoot(v storageView) string {
	loc := v.cfg.Path
	if v.kind == KindS3 {
		loc = v.cfg.Bucket
	}
	return v.rcloneRemote().Name + ":" + strings.TrimRight(loc, "/") + "/"
}

func (r *rcloneStore) target(name string) (string, error) {
	c, err := cleanObj(name)
	if err != nil {
		return "", err
	}
	return r.root + c, nil
}

func (r *rcloneStore) command(ctx context.Context, args ...string) (*exec.Cmd, *tailBuffer) {
	cmd := exec.CommandContext(ctx, r.bin, args...)
	softCancel(cmd)
	cmd.Env = r.env
	cmd.WaitDelay = 10 * time.Second
	tail := &tailBuffer{}
	if r.svc != nil {
		tail.gen = r.svc.authGen(r.view.id)
	}
	cmd.Stderr = tail
	return cmd, tail
}

func (r *rcloneStore) fail(err error, tail *tailBuffer) error {
	if err == nil {
		return nil
	}
	if reason := rcloneReason(tail.buf.String()); reason != "" {
		return &rcloneError{code: rcloneExit(err), msg: reason}
	}
	if line := lastLine(tail.buf.String()); line != "" {
		return &rcloneError{code: rcloneExit(err), msg: line}
	}
	return &rcloneError{code: rcloneExit(err), msg: "rclone: " + err.Error()}
}

func (r *rcloneStore) begin(ctx context.Context) (context.Context, func(), error) {
	if r.svc == nil {
		return ctx, func() {}, nil
	}
	ctx, release, err := r.svc.hold(ctx, r.view, 0, nil)
	if err != nil {
		return ctx, release, err
	}
	if err := r.svc.ensureState(ctx, r.view); err != nil {
		release()
		return ctx, func() {}, err
	}
	return ctx, release, nil
}

func (r *rcloneStore) after(ctx context.Context, tail *tailBuffer, err error) {
	if r.svc != nil {
		r.svc.afterProcess(ctx, r.view, tail, err != nil)
	}
}

func (r *rcloneStore) run(ctx context.Context, stdin io.Reader, args ...string) ([]byte, error) {
	ctx, release, err := r.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	cmd, tail := r.command(ctx, args...)
	cmd.Stdin = stdin
	out, err := cmd.Output()
	r.after(ctx, tail, err)
	return out, r.fail(err, tail)
}

func (r *rcloneStore) streams(ctx context.Context) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.probed {
		return r.stream
	}
	out, err := r.run(ctx, nil, "backend", "features", r.root)
	if err != nil {
		return false
	}
	var f struct {
		Features map[string]bool `json:"Features"`
	}
	_ = json.Unmarshal(out, &f)
	r.stream, r.probed = f.Features["PutStream"], true
	return r.stream
}

type watchedReader struct {
	r   io.Reader
	err error
}

func (w *watchedReader) Read(p []byte) (int, error) {
	n, err := w.r.Read(p)
	if err != nil && err != io.EOF {
		w.err = err
	}
	return n, err
}

func (r *rcloneStore) Put(ctx context.Context, name string, src io.Reader) error {
	target, err := r.target(name)
	if err != nil {
		return err
	}
	ctx, release, err := r.begin(ctx)
	if err != nil {
		return err
	}
	defer release()
	if !r.streams(ctx) {
		return r.spoolPut(ctx, target, src)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd, tail := r.command(ctx, "rcat", target)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	in := &watchedReader{r: src}
	_, cerr := io.Copy(stdin, in)
	if in.err != nil {
		cancel()
		_ = cmd.Wait()
		r.drop(ctx, target)
		return in.err
	}
	_ = stdin.Close()
	werr := cmd.Wait()
	r.after(ctx, tail, werr)
	if werr := r.fail(werr, tail); werr != nil {
		r.drop(ctx, target)
		return werr
	}
	return cerr
}

func (r *rcloneStore) drop(ctx context.Context, target string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	_, _ = r.run(ctx, nil, "deletefile", target)
}

func (r *rcloneStore) spoolPut(ctx context.Context, target string, src io.Reader) error {
	f, err := os.CreateTemp(r.tmp, "upload-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = io.Copy(&reserveWriter{w: f, dir: r.tmp}, src)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if _, err := r.run(ctx, nil, "copyto", f.Name(), target); err != nil {
		r.drop(ctx, target)
		return err
	}
	return nil
}

type reserveWriter struct {
	w     io.Writer
	dir   string
	since int64
}

func (w *reserveWriter) Write(p []byte) (int, error) {
	if w.since += int64(len(p)); w.since >= spoolCheckEvery {
		w.since = 0
		if free, err := freeBytes(w.dir); err == nil && free < spoolReserve {
			return 0, fmt.Errorf("this storage takes whole files: staging the upload in %s would leave less than 1 GiB free", w.dir)
		}
	}
	return w.w.Write(p)
}

func (r *rcloneStore) Open(ctx context.Context, name string) (io.ReadCloser, error) {
	target, err := r.target(name)
	if err != nil {
		return nil, err
	}
	ctx, release, err := r.begin(ctx)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := func() { cancel(); release() }
	cmd, tail := r.command(ctx, "cat", target)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		stop()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		stop()
		return nil, err
	}
	rd := &rcloneReader{br: bufio.NewReaderSize(stdout, 256<<10), cmd: cmd, cancel: cancel, release: release, tail: tail, store: r}
	if _, err := rd.br.Peek(1); err != nil {
		werr := rd.finish()
		code := rcloneExit(werr)
		if werr == nil || code == rcloneDirNotFound || code == rcloneFileNotFound {
			return nil, errObjNotFound
		}
		return nil, werr
	}
	return rd, nil
}

type rcloneReader struct {
	br      *bufio.Reader
	cmd     *exec.Cmd
	cancel  context.CancelFunc
	release func()
	tail    *tailBuffer
	store   *rcloneStore
	done    bool
	err     error
}

func (r *rcloneReader) finish() error {
	if !r.done {
		r.done = true
		werr := r.cmd.Wait()
		r.store.after(context.Background(), r.tail, werr)
		r.err = r.store.fail(werr, r.tail)
		r.cancel()
		r.release()
	}
	return r.err
}

func (r *rcloneReader) Read(p []byte) (int, error) {
	n, err := r.br.Read(p)
	if err == io.EOF {
		if ferr := r.finish(); ferr != nil {
			return n, ferr
		}
	}
	return n, err
}

func (r *rcloneReader) Close() error {
	if !r.done {
		r.cancel()
		r.done = true
		_ = r.cmd.Wait()
		if r.store.svc != nil {
			r.store.svc.syncState(context.Background(), r.store.view)
		}
		r.release()
	}
	return nil
}

func (r *rcloneStore) List(ctx context.Context, prefix string) ([]objInfo, error) {
	dir := strings.Trim(prefix, "/")
	out, err := r.run(ctx, nil, "lsjson", "-R", "--files-only", "--no-mimetype", "--no-modtime", "--fast-list", r.root+dir)
	if code := rcloneExit(err); code == rcloneDirNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var items []struct {
		Path string `json:"Path"`
		Size int64  `json:"Size"`
	}
	if err := json.Unmarshal(out, &items); err != nil {
		return nil, fmt.Errorf("rclone lsjson: %w", err)
	}
	res := make([]objInfo, 0, len(items))
	for _, it := range items {
		if strings.HasSuffix(it.Path, ".partial") {
			continue
		}
		name := it.Path
		if dir != "" {
			name = dir + "/" + it.Path
		}
		res = append(res, objInfo{Name: name, Size: it.Size})
	}
	return res, nil
}

func (r *rcloneStore) Remove(ctx context.Context, names []string) error {
	if len(names) == 0 {
		return nil
	}
	var list bytes.Buffer
	var dirs []string
	for _, n := range names {
		c, err := cleanObj(n)
		if err != nil {
			return err
		}
		list.WriteString(c + "\n")
		if d := path.Dir(c); d != "." && !slices.Contains(dirs, d) {
			dirs = append(dirs, d)
		}
	}
	if _, err := r.run(ctx, &list, "delete", "--files-from-raw", "-", r.root); err != nil && rcloneExit(err) != rcloneDirNotFound {
		return err
	}
	slices.SortFunc(dirs, func(a, b string) int { return len(b) - len(a) })
	for _, d := range dirs {
		_, _ = r.run(ctx, nil, "rmdirs", r.root+d)
	}
	return nil
}

func (*rcloneStore) Close() error { return nil }

type rcloneError struct {
	code int
	msg  string
}

func (e *rcloneError) Error() string { return e.msg }

func rcloneExit(err error) int {
	var re *rcloneError
	if errors.As(err, &re) {
		return re.code
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}
