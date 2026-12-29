package backups

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/mounts"
	"github.com/ingrest-dev/ingrest/internal/store"

	"golang.org/x/sys/unix"
)

type pinnedDir struct {
	f      *os.File
	name   string
	stable bool
}

var stableDir = func(st *unix.Stat_t) bool { return st.Uid == 0 && st.Mode&0o022 == 0 }

var rootOwned = func(uid uint32) bool { return uid == 0 }

var errForeignLink = errors.New("a symlink owned by another user is on the way")

func pinDir(dir string) (*pinnedDir, error) {
	if !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("%s is not an absolute path", dir)
	}
	cur, err := unix.Open("/", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*pinnedDir, error) {
		_ = unix.Close(cur)
		return nil, fmt.Errorf("open %s: %w", dir, err)
	}
	todo := strings.Split(filepath.Clean(dir), "/")
	stable, hops := true, 0
	for len(todo) > 0 {
		name := todo[0]
		todo = todo[1:]
		if name == "" || name == "." {
			continue
		}
		var st unix.Stat_t
		if err := unix.Fstat(cur, &st); err != nil {
			return fail(err)
		}
		stable = stable && stableDir(&st)
		next, err := unix.Openat(cur, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return fail(err)
		}
		if err := unix.Fstat(next, &st); err != nil {
			_ = unix.Close(next)
			return fail(err)
		}
		if st.Mode&unix.S_IFMT != unix.S_IFLNK {
			_ = unix.Close(cur)
			cur = next
			continue
		}
		hops++
		target, err := rootLink(next, &st, hops)
		_ = unix.Close(next)
		if err != nil {
			return fail(err)
		}
		todo = append(strings.Split(target, "/"), todo...)
		if strings.HasPrefix(target, "/") {
			root, err := unix.Open("/", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
			if err != nil {
				return fail(err)
			}
			_ = unix.Close(cur)
			cur = root
		}
	}
	var st unix.Stat_t
	if err := unix.Fstat(cur, &st); err != nil {
		return fail(err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return fail(unix.ENOTDIR)
	}
	return &pinnedDir{f: os.NewFile(uintptr(cur), dir), name: dir, stable: stable && stableDir(&st)}, nil
}

func rootLink(fd int, st *unix.Stat_t, hops int) (string, error) {
	if !rootOwned(st.Uid) {
		return "", errForeignLink
	}
	if hops > 40 {
		return "", unix.ELOOP
	}
	buf := make([]byte, unix.PathMax)
	n, err := unix.Readlinkat(fd, "", buf)
	if err != nil {
		return "", err
	}
	return string(buf[:n]), nil
}

func pinRoot(dir string) (*pinnedDir, *os.Root, error) {
	pin, err := pinDir(dir)
	if err != nil {
		return nil, nil, err
	}
	root, err := os.OpenRoot(pin.path())
	if err != nil {
		err = pin.named(err)
		_ = pin.Close()
		return nil, nil, err
	}
	return pin, root, nil
}

func (p *pinnedDir) path() string { return "/proc/self/fd/" + strconv.Itoa(int(p.f.Fd())) }

func (p *pinnedDir) Close() error { return p.f.Close() }

func (p *pinnedDir) fd() int { return int(p.f.Fd()) }

func (p *pinnedDir) stageParent() (*pinnedDir, bool) {
	real, err := os.Readlink(p.path())
	if err != nil || !filepath.IsAbs(real) || filepath.Dir(real) == real {
		return nil, false
	}
	parent, err := pinDir(filepath.Dir(real))
	if err != nil {
		return nil, false
	}
	var dir, entry unix.Stat_t
	if !parent.stable || unix.Fstat(p.fd(), &dir) != nil ||
		unix.Fstatat(parent.fd(), filepath.Base(real), &entry, unix.AT_SYMLINK_NOFOLLOW) != nil ||
		entry.Dev != dir.Dev || entry.Ino != dir.Ino || !sameMount(p.fd(), parent.fd()) {
		_ = parent.Close()
		return nil, false
	}
	return parent, true
}

func sameMount(a, b int) bool {
	var x, y unix.Statx_t
	flags := unix.AT_EMPTY_PATH | unix.AT_SYMLINK_NOFOLLOW
	if unix.Statx(a, "", flags, unix.STATX_MNT_ID, &x) != nil || unix.Statx(b, "", flags, unix.STATX_MNT_ID, &y) != nil {
		return false
	}
	return x.Mask&y.Mask&unix.STATX_MNT_ID != 0 && x.Mnt_id == y.Mnt_id && x.Dev_major == y.Dev_major && x.Dev_minor == y.Dev_minor
}

func (p *pinnedDir) named(err error) error {
	if err == nil || !strings.Contains(err.Error(), p.path()) {
		return err
	}
	return &pinnedErr{err: err, from: p.path(), to: p.name}
}

type pinnedErr struct {
	err      error
	from, to string
}

func (e *pinnedErr) Error() string {
	msg, out := e.err.Error(), ""
	for {
		i := strings.Index(msg, e.from)
		if i < 0 {
			return out + msg
		}
		end := i + len(e.from)
		if end < len(msg) && msg[end] >= '0' && msg[end] <= '9' {
			out, msg = out+msg[:end], msg[end:]
			continue
		}
		out, msg = out+msg[:i]+e.to, msg[end:]
	}
}

func (e *pinnedErr) Unwrap() error { return e.err }

func (s *Service) restoreInto(ctx context.Context, log Logger, t target, snapshot, src string, pin *pinnedDir, clear bool, keep keepSet) error {
	top, err := s.snapshotNode(ctx, t, snapshot, src)
	if err == nil && top.Type != "dir" {
		err = fmt.Errorf("%s is not a folder in the snapshot", src)
	}
	if err != nil {
		return fmt.Errorf("read %s: %w; %w", src, err, errUnchanged)
	}
	target := pin.path()
	var kept []string
	if clear {
		if kept, err = keptPaths(target, keep); err != nil {
			return fmt.Errorf("%w; %w", pin.named(err), errUnchanged)
		}
	}
	size, err := s.treeSize(ctx, t, snapshot, src, kept)
	if err != nil {
		log.Logf("warning: size of %s in the snapshot: %v; restoring in place", src, err)
	} else {
		if parent, ok := pin.stageParent(); ok {
			defer func() { _ = parent.Close() }()
			if s.stageFits(log, size, src, parent) {
				return pin.named(s.stagedRestore(ctx, log, t, snapshot, src, pin, parent, top, clear, keep))
			}
		}
		if clear {
			if err := s.roomInPlace(size, src, pin, keep); err != nil {
				return err
			}
		}
	}
	return pin.named(s.resticTree(ctx, log, t, snapshot, src, func(br *bufio.Reader) error {
		if clear {
			if err := clearDir(target, keep); err != nil {
				return err
			}
		}
		if err := extractWith(ctx, br, target, extractOpts{keep: keep, log: log, untrusted: t.foreign}); err != nil {
			return err
		}
		return top.applyUnlessKept(pin, keep)
	}))
}

func keptPaths(dir string, keep keepSet) ([]string, error) {
	if len(keep) == 0 {
		return nil, nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return keptUnder(root, ".", keep)
}

func keptUnder(root *os.Root, dir string, keep keepSet) ([]string, error) {
	ents, err := fs.ReadDir(root.FS(), dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		fi, err := e.Info()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, err
		}
		id, ok := idOf(fi)
		if !ok || !keep.has(id) {
			continue
		}
		name := filepath.Join(dir, e.Name())
		if keep[id] || !fi.IsDir() {
			out = append(out, name)
			continue
		}
		more, err := keptUnder(root, name, keep)
		if err != nil {
			return nil, err
		}
		out = append(out, more...)
	}
	return out, nil
}

const (
	stageHeadroom = 64 << 20
	stageBlock    = 4096
)

func (s *Service) roomInPlace(c sizeCount, src string, pin *pinnedDir, keep keepSet) error {
	free, ok := s.room(pin.fd())
	if !ok || c.data <= free {
		return nil
	}
	root, err := os.OpenRoot(pin.path())
	if err != nil {
		return fmt.Errorf("%w; %w", err, errUnchanged)
	}
	defer func() { _ = root.Close() }()
	have := free
	err = walkRoot(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		if id, ok := idOf(fi); ok && keep.has(id) {
			if d.IsDir() && keep[id] {
				return fs.SkipDir
			}
			return nil
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			have += st.Blocks * 512
		}
		return nil
	})
	if err != nil || c.data <= have {
		return nil
	}
	return fmt.Errorf("%s needs %s and only %s would be free once the current files are gone: free up space or restore into a folder on a larger disk; %w", src, fsutil.HumanBytes(c.data), fsutil.HumanBytes(have), errUnchanged)
}

func plainRoom(fd int) (int64, bool) {
	var st unix.Statfs_t
	if err := unix.Fstatfs(fd, &st); err != nil || st.Bsize <= 0 || st.Type != unix.EXT4_SUPER_MAGIC && st.Type != unix.XFS_SUPER_MAGIC {
		return 0, false
	}
	return mounts.Bytes(st.Bfree * uint64(st.Bsize)), true
}

func (s *Service) stageFits(log Logger, c sizeCount, src string, parent *pinnedDir) bool {
	free, err := s.free(parent.name)
	var st unix.Statfs_t
	if err == nil {
		err = unix.Fstatfs(parent.fd(), &st)
	}
	if err != nil {
		log.Logf("warning: free space beside %s: %v; restoring in place", src, err)
		return false
	}
	if need := c.bytes + c.bytes/10 + stageHeadroom; need > free {
		log.Logf("A copy of %s needs %s, %s is free: restoring in place", src, fsutil.HumanBytes(need), fsutil.HumanBytes(free))
		return false
	}
	if need := c.nodes + c.nodes/10; st.Files > 0 && need > st.Ffree {
		log.Logf("A copy of %s needs %d inodes, %d are free: restoring in place", src, need, st.Ffree)
		return false
	}
	return true
}

func (s *Service) treeSize(ctx context.Context, t target, snapshot, src string, kept []string) (sizeCount, error) {
	c := sizeCount{src: src, kept: kept}
	if err := s.restic(ctx, t.repo, &c, discard{}, "ls", "--json", "--no-lock", "--recursive", snapshot, src); err != nil {
		return c, err
	}
	c.add(c.buf)
	return c, nil
}

type sizeCount struct {
	src   string
	kept  []string
	buf   []byte
	bytes int64
	data  int64
	nodes uint64
}

func (c *sizeCount) Write(p []byte) (int, error) {
	c.buf = append(c.buf, p...)
	for {
		i := bytes.IndexByte(c.buf, '\n')
		if i < 0 {
			return len(p), nil
		}
		c.add(c.buf[:i])
		c.buf = c.buf[i+1:]
	}
}

func (c *sizeCount) add(line []byte) {
	var n struct {
		StructType string `json:"struct_type"`
		Type       string `json:"type"`
		Path       string `json:"path"`
		Size       int64  `json:"size"`
	}
	if json.Unmarshal(line, &n) != nil || n.StructType != "node" {
		return
	}
	c.nodes++
	c.bytes += stageBlock
	if n.Type == "file" {
		if !slices.ContainsFunc(c.kept, func(rel string) bool { return fsutil.Within(filepath.Join(c.src, rel), n.Path) }) {
			c.data += n.Size
		}
		c.bytes += (n.Size + stageBlock - 1) / stageBlock * stageBlock
	}
}

func (s *Service) stagedRestore(ctx context.Context, log Logger, t target, snapshot, src string, pin, parent *pinnedDir, top lsNode, clear bool, keep keepSet) error {
	name := stagePrefix + rand.Text()[:12]
	stage := filepath.Join(parent.name, name)
	if err := s.noteStage(ctx, stage, true); err != nil {
		return fmt.Errorf("staging folder: %w; %w", err, errUnchanged)
	}
	defer func() {
		if err := removeIn(parent.fd(), name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("remove restore staging folder", "path", stage, "err", err)
			return
		}
		if err := s.noteStage(context.WithoutCancel(ctx), stage, false); err != nil {
			slog.Warn("untrack restore staging folder", "path", stage, "err", err)
		}
	}()
	if err := unix.Mkdirat(parent.fd(), name, 0o700); err != nil {
		return fmt.Errorf("staging folder: %w; %w", err, errUnchanged)
	}
	args := []string{"restore", snapshot + ":" + src, "--target", stage, "--sparse"}
	if t.foreign {
		args = append(args, "--exclude-xattr", "security.*")
	}
	if err := s.restic(ctx, t.repo, nil, log, args...); err != nil {
		return fmt.Errorf("%w; %w", err, errUnchanged)
	}
	from, err := unix.Openat(parent.fd(), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("%w; %w", err, errUnchanged)
	}
	defer func() { _ = unix.Close(from) }()
	if t.foreign {
		if err := untrustTree("/proc/self/fd/"+strconv.Itoa(from), log); err != nil {
			return fmt.Errorf("drop setuid bits and device files: %w; %w", err, errUnchanged)
		}
	}
	if clear {
		if err := clearDir(pin.path(), keep); err != nil {
			return err
		}
	}
	if err := moveInto(from, pin.fd(), keep, log); err != nil {
		return err
	}
	return top.applyUnlessKept(pin, keep)
}

var errNotStage = errors.New("not a restore staging folder")

const (
	stagePrefix   = ".ingrest-restore-"
	stagesSetting = "backups.restore_stages"
)

func (s *Service) stages(ctx context.Context) ([]string, error) {
	var list []string
	if _, err := store.LoadJSON(ctx, s.deps.Store.Q, stagesSetting, &list); err != nil && !errors.Is(err, store.ErrDamaged) {
		return nil, err
	}
	return list, nil
}

func (s *Service) noteStage(ctx context.Context, p string, add bool) error {
	s.stagesMu.Lock()
	defer s.stagesMu.Unlock()
	list, err := s.stages(ctx)
	if err != nil {
		return err
	}
	list = slices.DeleteFunc(list, func(v string) bool { return v == p })
	if add {
		list = append(list, p)
	}
	if len(list) == 0 {
		return s.deps.Store.Q.DeleteSetting(ctx, stagesSetting)
	}
	return store.SaveJSON(ctx, s.deps.Store.Q, stagesSetting, list)
}

func (s *Service) sweepStages(ctx context.Context, list []string) {
	for _, p := range list {
		if err := removeStage(p); err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, errNotStage) {
			slog.Warn("remove restore staging folder", "path", p, "err", err)
			continue
		}
		if err := s.noteStage(ctx, p, false); err != nil {
			slog.Warn("untrack restore staging folder", "path", p, "err", err)
		}
	}
}

func removeStage(p string) error {
	base := filepath.Base(p)
	if !filepath.IsAbs(p) || !strings.HasPrefix(base, stagePrefix) || len(base) == len(stagePrefix) {
		return fmt.Errorf("%s: %w", p, errNotStage)
	}
	parent, err := pinDir(filepath.Dir(p))
	if err != nil {
		return err
	}
	defer func() { _ = parent.Close() }()
	if !parent.stable {
		return fmt.Errorf("%s is no longer a root-only folder", filepath.Dir(p))
	}
	return removeIn(parent.fd(), base)
}

func (p *pinnedDir) noMounts() error {
	real, err := os.Readlink(p.path())
	if err != nil {
		return err
	}
	tab, err := mounts.Load()
	if err != nil {
		return err
	}
	if in := tab.Below(real); len(in) > 0 {
		return fmt.Errorf("%s holds other mounts (%s): unmount them first", p.name, strings.Join(in, ", "))
	}
	return nil
}

func moveInto(from, to int, keep keepSet, log Logger) error {
	f, err := os.Open("/proc/self/fd/" + strconv.Itoa(from))
	if err != nil {
		return err
	}
	names, err := f.Readdirnames(-1)
	_ = f.Close()
	if err != nil {
		return err
	}
	for _, n := range names {
		err := renameNew(from, to, n)
		if err == nil {
			continue
		}
		if !errors.Is(err, unix.EEXIST) {
			return fmt.Errorf("move %s: %w", n, err)
		}
		if err := moveOver(from, to, n, keep, log); err != nil {
			return err
		}
	}
	return nil
}

func moveOver(from, to int, n string, keep keepSet, log Logger) error {
	var a, b unix.Stat_t
	if err := unix.Fstatat(from, n, &a, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if err := unix.Fstatat(to, n, &b, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	aDir, bDir := a.Mode&unix.S_IFMT == unix.S_IFDIR, b.Mode&unix.S_IFMT == unix.S_IFDIR
	id := fileID{dev: b.Dev, ino: b.Ino}
	switch {
	case aDir && bDir && !keep[id]:
		return moveDirs(from, to, n, keep, log)
	case keep.has(id):
		if log != nil {
			log.Logf("Kept the live %s", n)
		}
		return nil
	case aDir || bDir:
		if err := removeIn(to, n); err != nil {
			return err
		}
	}
	if err := unix.Renameat(from, n, to, n); err != nil {
		return fmt.Errorf("move %s: %w", n, err)
	}
	return nil
}

var renameat2 = unix.Renameat2

func renameNew(from, to int, name string) error {
	err := renameat2(from, name, to, name, unix.RENAME_NOREPLACE)
	if !errors.Is(err, unix.EINVAL) && !errors.Is(err, unix.ENOSYS) && !errors.Is(err, unix.EPERM) {
		return err
	}
	var st unix.Stat_t
	if err := unix.Fstatat(to, name, &st, unix.AT_SYMLINK_NOFOLLOW); !errors.Is(err, unix.ENOENT) {
		return unix.EEXIST
	}
	return unix.Renameat(from, name, to, name)
}

func removeIn(dir int, name string) error {
	root, err := os.OpenRoot("/proc/self/fd/" + strconv.Itoa(dir))
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return root.RemoveAll(name)
}

func moveDirs(from, to int, name string, keep keepSet, log Logger) error {
	flags := unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	a, err := unix.Openat(from, name, flags, 0)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(a) }()
	b, err := unix.Openat(to, name, flags, 0)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(b) }()
	return moveInto(a, b, keep, log)
}

func (n lsNode) applyUnlessKept(pin *pinnedDir, keep keepSet) error {
	var st unix.Stat_t
	if err := unix.Fstat(pin.fd(), &st); err != nil || keep.has(fileID{dev: st.Dev, ino: st.Ino}) {
		return err
	}
	return n.applyTo(pin.path())
}

func (n lsNode) applyTo(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return n.applyIn(root, ".")
}

func (s *Service) resticTree(ctx context.Context, log Logger, t target, snapshot, src string, into func(*bufio.Reader) error) error {
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := s.restic(ctx, t.repo, pw, log, "dump", "--archive", "tar", snapshot+":"+src, "/")
		pw.CloseWithError(err)
		done <- err
	}()
	br := bufio.NewReaderSize(pr, 1<<16)
	_, err := br.Peek(1)
	if err != nil {
		err = fmt.Errorf("read %s: %w; %w", src, err, errUnchanged)
	} else {
		err = into(br)
	}
	if err == nil {
		_, err = io.Copy(io.Discard, br)
	}
	pr.CloseWithError(errors.New("restore ended"))
	if rerr := <-done; err == nil {
		err = rerr
	}
	return err
}
