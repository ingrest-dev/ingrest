package edge

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const socketResync = time.Minute

func WatchSockets(ctx context.Context, dir string, gid int) error {
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), "inotify")
	defer f.Close()
	poke := make(chan struct{}, 1)
	go func() {
		buf := make([]byte, 4096)
		for {
			if _, err := f.Read(buf); err != nil {
				return
			}
			select {
			case poke <- struct{}{}:
			default:
			}
		}
	}()
	tick := time.NewTicker(socketResync)
	defer tick.Stop()
	for {
		if _, err := unix.InotifyAddWatch(fd, dir, unix.IN_CREATE|unix.IN_MOVED_TO|unix.IN_ATTRIB); err != nil {
			slog.Warn("watch upstream sockets", "dir", dir, "err", err)
		}
		if err := grantSockets(dir, gid); err != nil {
			slog.Warn("upstream sockets", "dir", dir, "err", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-poke:
		case <-tick.C:
		}
	}
}

func grantSockets(dir string, gid int) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || info.Mode().Type() != fs.ModeSocket {
			continue
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			continue
		}
		path := filepath.Join(dir, e.Name())
		if int(st.Gid) != gid {
			if err := os.Lchown(path, -1, gid); err != nil {
				errs = append(errs, err)
				continue
			}
		}
		if perm := info.Mode().Perm(); perm&0o060 != 0o060 {
			if err := os.Chmod(path, perm|0o060); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func WorkerCanConnect(path string, w WorkerInfo) error {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	want := os.FileMode(0o002)
	switch {
	case w.UID == 0 || int(st.Uid) == w.UID:
		want = 0o200
	case int(st.Gid) == w.GID:
		want = 0o020
	}
	if w.UID == 0 || info.Mode().Perm()&want != 0 {
		return nil
	}
	return fmt.Errorf("%s is %s %d:%d, the web server worker %d:%d cannot connect", path, info.Mode().Perm(), st.Uid, st.Gid, w.UID, w.GID)
}
