package backups

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

type pinnedDir struct {
	f      *os.File
	name   string
	stable bool
}

var stableDir = func(st *unix.Stat_t) bool { return st.Uid == 0 && st.Mode&0o022 == 0 }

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
		if hops++; st.Uid != 0 || hops > 40 {
			_ = unix.Close(next)
			if st.Uid != 0 {
				return fail(errForeignLink)
			}
			return fail(unix.ELOOP)
		}
		buf := make([]byte, unix.PathMax)
		n, err := unix.Readlinkat(next, "", buf)
		_ = unix.Close(next)
		if err != nil {
			return fail(err)
		}
		target := string(buf[:n])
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
	var dir, entry, up unix.Stat_t
	if !parent.stable || unix.Fstat(p.fd(), &dir) != nil || unix.Fstat(parent.fd(), &up) != nil ||
		unix.Fstatat(parent.fd(), filepath.Base(real), &entry, unix.AT_SYMLINK_NOFOLLOW) != nil ||
		entry.Dev != dir.Dev || entry.Ino != dir.Ino || up.Dev != dir.Dev {
		_ = parent.Close()
		return nil, false
	}
	return parent, true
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

func (s *Service) restoreInto(ctx context.Context, log Logger, t target, snapshot, src string, pin *pinnedDir, clear bool, keep map[fileID]bool) error {
	top, err := s.snapshotNode(ctx, t, snapshot, src)
	if err == nil && top.Type != "dir" {
		err = fmt.Errorf("%s is not a folder in the snapshot", src)
	}
	if err != nil {
		return fmt.Errorf("read %s: %w; %w", src, err, errUnchanged)
	}
	target := pin.path()
	if parent, ok := pin.stageParent(); ok {
		defer func() { _ = parent.Close() }()
		return pin.named(s.stagedRestore(ctx, log, t, snapshot, src, pin, parent, top, clear, keep))
	}
	return pin.named(s.resticTree(ctx, log, t, snapshot, src, func(br *bufio.Reader) error {
		if clear {
			if err := clearDir(target, keep); err != nil {
				return err
			}
		}
		if err := extractKeeping(ctx, br, target, "", nil, keep, log); err != nil {
			return err
		}
		return top.applyTo(target)
	}))
}

func (s *Service) stagedRestore(ctx context.Context, log Logger, t target, snapshot, src string, pin, parent *pinnedDir, top lsNode, clear bool, keep map[fileID]bool) error {
	name := ".ingrest-restore-" + rand.Text()[:12]
	if err := unix.Mkdirat(parent.fd(), name, 0o700); err != nil {
		return fmt.Errorf("staging folder: %w; %w", err, errUnchanged)
	}
	stage := filepath.Join(parent.name, name)
	defer func() { _ = os.RemoveAll(stage) }()
	if clear {
		if err := clearDir(pin.path(), keep); err != nil {
			return err
		}
	}
	if err := s.restic(ctx, t.repo, nil, log, "restore", snapshot+":"+src, "--target", stage, "--sparse"); err != nil {
		return err
	}
	from, err := unix.Openat(parent.fd(), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(from) }()
	if err := moveInto(from, pin.fd()); err != nil {
		return err
	}
	return top.applyTo(pin.path())
}

func moveInto(from, to int) error {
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
		var a, b unix.Stat_t
		if unix.Fstatat(from, n, &a, unix.AT_SYMLINK_NOFOLLOW) != nil || unix.Fstatat(to, n, &b, unix.AT_SYMLINK_NOFOLLOW) != nil ||
			a.Mode&unix.S_IFMT != unix.S_IFDIR || b.Mode&unix.S_IFMT != unix.S_IFDIR {
			continue
		}
		if err := moveDirs(from, to, n); err != nil {
			return err
		}
	}
	return nil
}

func renameNew(from, to int, name string) error {
	err := unix.Renameat2(from, name, to, name, unix.RENAME_NOREPLACE)
	if !errors.Is(err, unix.EINVAL) {
		return err
	}
	var st unix.Stat_t
	if err := unix.Fstatat(to, name, &st, unix.AT_SYMLINK_NOFOLLOW); !errors.Is(err, unix.ENOENT) {
		return unix.EEXIST
	}
	return unix.Renameat(from, name, to, name)
}

func moveDirs(from, to int, name string) error {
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
	return moveInto(a, b)
}

func (n lsNode) applyTo(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	fm := fs.FileMode(n.Mode)
	mode := fm.Perm() | fm&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky)
	if err := root.Lchown(".", n.UID, n.GID); err != nil && !errors.Is(err, fs.ErrPermission) {
		return err
	}
	return root.Chmod(".", mode)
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
