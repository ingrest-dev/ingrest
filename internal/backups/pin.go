package backups

import (
	"bufio"
	"context"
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
		if st.Uid != 0 || st.Mode&0o022 != 0 {
			stable = false
		}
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
	return &pinnedDir{f: os.NewFile(uintptr(cur), dir), name: dir, stable: stable}, nil
}

func (p *pinnedDir) path() string { return "/proc/self/fd/" + strconv.Itoa(int(p.f.Fd())) }

func (p *pinnedDir) Close() error { return p.f.Close() }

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

func (e *pinnedErr) Error() string { return strings.ReplaceAll(e.err.Error(), e.from, e.to) }
func (e *pinnedErr) Unwrap() error { return e.err }

func (s *Service) restoreInto(ctx context.Context, log Logger, t target, snapshot, src string, pin *pinnedDir, clear func(string) error) error {
	if pin.stable {
		args := []string{"restore", snapshot + ":" + src, "--target", pin.name}
		if clear != nil {
			args = append(args, "--delete")
		}
		return s.restic(ctx, t.repo, nil, log, args...)
	}
	top, err := s.snapshotNode(ctx, t, snapshot, src)
	if err == nil && top.Type != "dir" {
		err = fmt.Errorf("%s is not a folder in the snapshot", src)
	}
	if err != nil {
		return fmt.Errorf("read %s: %w; %w", src, err, errUnchanged)
	}
	target := pin.path()
	return pin.named(s.resticTree(ctx, log, t, snapshot, src, func(br *bufio.Reader) error {
		if clear != nil {
			if err := clear(target); err != nil {
				return err
			}
		}
		if err := extractTar(ctx, br, target, "", nil, log); err != nil {
			return err
		}
		return top.applyTo(target)
	}))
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
