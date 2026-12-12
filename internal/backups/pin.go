package backups

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"golang.org/x/sys/unix"
)

type pinnedDir struct {
	f    *os.File
	name string
}

func pinDir(dir string) (*pinnedDir, error) {
	at := dir
	fd, err := openNoLinks(at)
	if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.EXDEV) {
		if at, err = filepath.EvalSymlinks(dir); err == nil {
			fd, err = openNoLinks(at)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", dir, err)
	}
	return &pinnedDir{f: os.NewFile(uintptr(fd), at), name: dir}, nil
}

func openNoLinks(p string) (int, error) {
	for {
		fd, err := unix.Openat2(unix.AT_FDCWD, p, &unix.OpenHow{
			Flags:   unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC,
			Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS,
		})
		if !errors.Is(err, unix.EAGAIN) && !errors.Is(err, unix.EINTR) {
			return fd, err
		}
	}
}

func (p *pinnedDir) path() string { return "/proc/self/fd/" + strconv.Itoa(int(p.f.Fd())) }

func (p *pinnedDir) Close() error { return p.f.Close() }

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
