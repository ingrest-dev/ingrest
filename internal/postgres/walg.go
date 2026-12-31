package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ingrest-dev/ingrest/internal/components"
	"github.com/ingrest-dev/ingrest/internal/crash"
	"github.com/ingrest-dev/ingrest/internal/upstream"

	"github.com/ingrest-dev/ingrest/internal/tools"
)

const walgVersion = "3.0.10"

func WalGSpec(version string, sums map[string]string) tools.Spec {
	return tools.Spec{
		Name:    "wal-g",
		Size:    61 << 20,
		Version: version,
		URL: func(arch string) string {
			return upstream.WalG + "/v" + version + "/wal-g-pg-20.04-" + walgArch(arch) + ".tar.gz"
		},
		Members: map[string]string{"amd64": "wal-g-pg-20.04-amd64", "arm64": "wal-g-pg-20.04-aarch64"},
		Sums:    sums,
		Checksums: func(arch string) string {
			return upstream.WalG + "/v" + version + "/wal-g-pg-20.04-" + walgArch(arch) + ".tar.gz.sha256"
		},
	}
}

var WalG = WalGSpec(walgVersion, tools.Sums("wal-g", walgVersion))

func CurrentWalG() tools.Spec {
	pin := components.ToolPin(WalG.Name, components.Tool{Version: WalG.Version, SHA256: WalG.Sums})
	if pin.Version == WalG.Version {
		return WalG
	}
	return WalGSpec(pin.Version, pin.SHA256)
}

func walgArch(arch string) string {
	if arch == "arm64" {
		return "aarch64"
	}
	return arch
}

const (
	pitrMount     = "/pitr"
	rpcTimeout    = 600
	pgUID         = 70
	pgOSUser      = "postgres"
	pgSocketMount = "/var/run/postgresql"
	walgScript    = "walg"
	queueDir      = "q"
	rpcInterval   = 200 * time.Millisecond
	maxWALFile    = 1 << 30
)

var (
	errWALMissing = errors.New("not found")
	walMissingRe  = regexp.MustCompile(`Archive '[^']+' does not exist`)
)

const fetchAttempts = 3

var segmentRe = regexp.MustCompile(`^[0-9A-F]{24}$`)

var walNameRe = regexp.MustCompile(`^([0-9A-F]{24}(\.partial|\.[0-9A-F]{8}\.backup)?|[0-9A-F]{8}\.history)$`)

var rpcScript = `#!/bin/sh
q=` + pitrMount + `/` + queueDir + `
f=$3
case "$f" in */*|.*|"") exit 2 ;; esac
case "$1" in
push)
	rm -f "$q/$f.ok" "$q/$f.err"
	cp "$2" "$q/.$f" || exit 1
	mv "$q/.$f" "$q/$f" || exit 1
	: > "$q/$f.push" || exit 1
	;;
fetch)
	rm -f "$q/$f" "$q/$f.ok" "$q/$f.err"
	: > "$q/$f.fetch" || exit 1
	;;
*)
	exit 2
	;;
esac
i=0
while [ $i -lt ` + strconv.Itoa(rpcTimeout*10) + ` ]; do
	if [ -f "$q/$f.ok" ]; then
		rm -f "$q/$f.ok"
		if [ "$1" = fetch ]; then
			mv "$q/$f" "$2" || exit 1
		fi
		exit 0
	fi
	if [ -f "$q/$f.err" ]; then
		cat "$q/$f.err" >&2
		code=1
		if [ "$1" = fetch ]; then
			IFS= read -r line < "$q/$f.err" || true
			case "$line" in
			"not found"*) ;;
			*) code=126 ;;
			esac
		fi
		rm -f "$q/$f.err"
		exit $code
	fi
	sleep 0.1
	i=$((i+1))
done
rm -f "$q/$f.push" "$q/$f.fetch" "$q/$f"
echo "ingrest did not answer" >&2
[ "$1" = fetch ] && exit 126
exit 1
`

type WalgStorage struct {
	ID      string
	Name    string
	Kind    string
	Prefix  string
	Env     []string
	Stage   *WalgStage
	Stop    func()
	History bool
}

type WalgStage struct {
	Dir      string
	Remote   string
	PushedAt *time.Time
	Error    string
	Pending  int
	Size     int64
	Bound    bool
	Pull     func(ctx context.Context, log Logger) error
}

type walg struct {
	bin string
	env []string
}

func (s *Service) pitrDir(id string) string {
	return filepath.Join(s.deps.Data, "postgres", id, "pitr")
}

func (s *Service) ensurePitrDir(id string) (string, error) {
	dir := s.pitrDir(id)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	if fi, err := root.Lstat(queueDir); err == nil && !fi.IsDir() {
		if err := root.Remove(queueDir); err != nil {
			return "", err
		}
	}
	if err := root.Mkdir(queueDir, 0o750); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	if err := s.writeOwnedAt(root, walgScript, strings.NewReader(rpcScript), 0o600, pgUID, pgUID); err != nil {
		return "", err
	}
	if err := s.chownAt(root, queueDir, pgUID, pgUID); err != nil {
		return "", err
	}
	if err := s.chownDir(dir, 0, 0); err != nil {
		return "", err
	}
	if err := os.Chmod(dir, 0o711); err != nil { //nolint:gosec
		return "", err
	}
	return dir, nil
}

func (s *Service) queue(id string) (*os.Root, error) {
	dir, err := os.OpenRoot(s.pitrDir(id))
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	return dir.OpenRoot(queueDir)
}

func (s *Service) walTmpBase() string { return filepath.Join(s.deps.Data, "postgres", "tmp") }

func (s *Service) walTmp(prefix string) (string, error) {
	base := s.walTmpBase()
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", err
	}
	return os.MkdirTemp(base, prefix)
}

func (s *Service) walgBin(ctx context.Context, log Logger) (string, error) {
	if s.deps.Tools == nil {
		return "", errors.New("tool downloads are not configured")
	}
	logf := func(string, ...any) {}
	if log != nil {
		logf = log.Logf
	}
	return s.deps.Tools.Ensure(ctx, CurrentWalG(), logf)
}

func (w *walg) cmd(ctx context.Context, args ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, w.bin, args...)
	c.Env = w.env
	c.WaitDelay = 10 * time.Second
	return c
}

func (w *walg) run(ctx context.Context, out io.Writer, args ...string) error {
	c := w.cmd(ctx, args...)
	var tail bytes.Buffer
	if out == nil {
		out = io.Discard
	}
	c.Stdout = out
	c.Stderr = io.MultiWriter(out, &tail)
	if err := c.Run(); err != nil {
		if msg := walgError(tail.String()); msg != "" {
			return fmt.Errorf("wal-g %s: %s", args[0], msg)
		}
		return fmt.Errorf("wal-g %s: %w", args[0], err)
	}
	return nil
}

func walgError(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := lines[i]
		if _, rest, ok := strings.Cut(l, "ERROR: "); ok {
			if f := strings.Fields(rest); len(f) > 2 {
				return strings.Join(f[2:], " ")
			}
			return rest
		}
	}
	if len(lines) > 0 {
		return lines[len(lines)-1]
	}
	return ""
}

type walgBackup struct {
	Name       string    `json:"backup_name"`
	WAL        string    `json:"wal_file_name"`
	Start      time.Time `json:"start_time"`
	Finish     time.Time `json:"finish_time"`
	Size       int64     `json:"uncompressed_size"`
	Compressed int64     `json:"compressed_size"`
	Permanent  bool      `json:"is_permanent"`
	PgVersion  int       `json:"pg_version"`
}

func (w *walg) backups(ctx context.Context) ([]walgBackup, error) {
	c := w.cmd(ctx, "backup-list", "--detail", "--json")
	var out, errb bytes.Buffer
	c.Stdout, c.Stderr = &out, &errb
	if err := c.Run(); err != nil {
		if msg := walgError(errb.String()); msg != "" {
			return nil, errors.New(msg)
		}
		return nil, err
	}
	var list []walgBackup
	if strings.TrimSpace(out.String()) == "" {
		return list, nil
	}
	if err := json.Unmarshal(out.Bytes(), &list); err != nil {
		return nil, fmt.Errorf("backup-list: %w", err)
	}
	return list, nil
}

type rpcState struct {
	poke      chan struct{}
	mu        sync.Mutex
	busy      map[string]bool
	overrides map[string]*walg
	stats     map[string]*PgArchiveStat
	fetches   map[string]int
}

func (s *Service) rpc() *rpcState {
	s.rpcOnce.Do(func() {
		s.rpcs = &rpcState{poke: make(chan struct{}, 1), busy: map[string]bool{}, overrides: map[string]*walg{}, stats: map[string]*PgArchiveStat{}, fetches: map[string]int{}}
	})
	return s.rpcs
}

func (s *Service) serveFetch(id string, w *walg) func() {
	st := s.rpc()
	st.mu.Lock()
	st.overrides[id] = w
	st.mu.Unlock()
	st.wake()
	return func() {
		st.mu.Lock()
		delete(st.overrides, id)
		st.mu.Unlock()
	}
}

func (s *Service) fetched(id string) int {
	st := s.rpc()
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.fetches[id]
}

func (s *Service) noteFetch(id string) {
	st := s.rpc()
	st.mu.Lock()
	defer st.mu.Unlock()
	st.fetches[id]++
}

func (s *Service) archiveStat(id string) *PgArchiveStat {
	st := s.rpc()
	st.mu.Lock()
	defer st.mu.Unlock()
	if v, ok := st.stats[id]; ok {
		c := *v
		return &c
	}
	return nil
}

func (st *rpcState) wake() {
	select {
	case st.poke <- struct{}{}:
	default:
	}
}

func (s *Service) pollQueues(ctx context.Context, enabled map[string]bool) []string {
	st := s.rpc()
	st.mu.Lock()
	ids := make([]string, 0, len(enabled)+len(st.overrides))
	for id := range enabled {
		ids = append(ids, id)
	}
	for id := range st.overrides {
		if !enabled[id] {
			ids = append(ids, id)
		}
	}
	st.mu.Unlock()
	for _, id := range ids {
		reqs := s.pendingRequests(id)
		if len(reqs) == 0 {
			continue
		}
		st.mu.Lock()
		if st.busy[id] {
			st.mu.Unlock()
			continue
		}
		st.busy[id] = true
		override := st.overrides[id]
		st.mu.Unlock()
		go func() {
			defer crash.Recover("postgres.walg_queue", nil)
			defer func() {
				st.mu.Lock()
				delete(st.busy, id)
				st.mu.Unlock()
				st.wake()
			}()
			s.serveQueue(ctx, id, override, reqs)
		}()
	}
	return ids
}

type rpcRequest struct {
	name string
	op   string
}

func (s *Service) pendingRequests(id string) []rpcRequest {
	q, err := s.queue(id)
	if err != nil {
		return nil
	}
	defer func() { _ = q.Close() }()
	entries, err := fs.ReadDir(q.FS(), ".")
	if err != nil {
		return nil
	}
	var out []rpcRequest
	for _, e := range entries {
		n := e.Name()
		for _, op := range []string{"push", "fetch"} {
			if name, ok := strings.CutSuffix(n, "."+op); ok && !strings.HasPrefix(name, ".") {
				out = append(out, rpcRequest{name: name, op: op})
			}
		}
	}
	return out
}

func (s *Service) serveQueue(ctx context.Context, id string, override *walg, reqs []rpcRequest) {
	q, qerr := s.queue(id)
	if qerr != nil {
		slog.Warn("wal-g queue", "instance", id, "err", qerr)
		return
	}
	defer func() { _ = q.Close() }()
	var (
		w   *walg
		err error
	)
	for _, req := range reqs {
		if !walNameRe.MatchString(req.name) {
			s.answer(q, req, fmt.Errorf("unexpected file name %q", req.name))
			continue
		}
		rctx, cancel := context.WithTimeout(ctx, s.rpcWait)
		if req.op == "fetch" && override != nil {
			s.noteFetch(id)
			s.answer(q, req, s.fetchWAL(rctx, override, q, req.name))
			cancel()
			continue
		}
		if w == nil && err == nil {
			w, err = s.instanceWalg(rctx, id, nil)
		}
		switch {
		case err != nil:
			s.answer(q, req, err)
			s.noteArchive(id, req, err)
		case req.op == "fetch":
			s.answer(q, req, s.fetchWAL(rctx, w, q, req.name))
		default:
			perr := s.pushWAL(rctx, w, q, req.name)
			s.answer(q, req, perr)
			s.noteArchive(id, req, perr)
			if perr != nil && ctx.Err() == nil {
				slog.Warn("wal-g wal-push", "instance", id, "wal", req.name, "err", perr)
			}
		}
		cancel()
	}
}

func (s *Service) pushWAL(ctx context.Context, w *walg, q *os.Root, name string) error {
	defer func() { _ = q.Remove(name) }()
	tmp, err := s.walTmp("push-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	src, err := q.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	st, err := src.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", name)
	}
	if st.Size() > maxWALFile {
		return fmt.Errorf("%s is larger than a WAL segment can be", name)
	}
	dst, err := os.OpenFile(filepath.Join(tmp, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, io.LimitReader(src, maxWALFile))
	if cerr := dst.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return w.run(ctx, nil, "wal-push", filepath.Join(tmp, name))
}

func (s *Service) fetchWAL(ctx context.Context, w *walg, q *os.Root, name string) error {
	tmp, err := s.walTmp("fetch-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	dl := filepath.Join(tmp, name)
	for i := range fetchAttempts {
		err = w.run(ctx, nil, "wal-fetch", name, dl)
		if err == nil {
			break
		}
		if walMissingRe.MatchString(err.Error()) {
			return fmt.Errorf("%w: %w", errWALMissing, err)
		}
		if i+1 < fetchAttempts {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(s.fetchBackoff):
			}
		}
	}
	if err != nil {
		return err
	}
	body, err := os.Open(dl)
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	return s.writeOwnedAt(q, name, body, 0o600, pgUID, pgUID)
}

func (s *Service) noteArchive(id string, req rpcRequest, err error) {
	if req.op != "push" {
		return
	}
	st := s.rpc()
	st.mu.Lock()
	defer st.mu.Unlock()
	v := st.stats[id]
	if v == nil {
		v = &PgArchiveStat{}
		st.stats[id] = v
	}
	now := s.now().UTC()
	if err != nil {
		v.Error, v.ErrorAt = err.Error(), &now
		return
	}
	v.Error, v.ErrorAt = "", nil
	v.Pushed++
	v.LastWAL, v.LastAt = req.name, &now
}

func (s *Service) answer(q *os.Root, req rpcRequest, err error) {
	_ = q.Remove(req.name + "." + req.op)
	if err != nil {
		_ = q.Remove(req.name)
		s.reply(q, req.name+".err", []byte(err.Error()+"\n"))
		return
	}
	s.reply(q, req.name+".ok", nil)
}

func (s *Service) reply(q *os.Root, name string, body []byte) {
	if err := s.writeOwnedAt(q, name, bytes.NewReader(body), 0o600, pgUID, pgUID); err != nil {
		slog.Warn("wal-g reply", "file", name, "err", err)
	}
}
