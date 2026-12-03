package postgres

import (
	"math"
	"os"
	"path/filepath"
	"slices"

	"golang.org/x/sys/unix"
)

type queueWatch struct {
	f   *os.File
	fd  int
	wds map[string]uint32
}

func newQueueWatch(poke chan<- struct{}) *queueWatch {
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		return nil
	}
	w := &queueWatch{f: os.NewFile(uintptr(fd), "inotify"), fd: fd, wds: map[string]uint32{}}
	go func() {
		buf := make([]byte, 4096)
		for {
			if _, err := w.f.Read(buf); err != nil {
				return
			}
			select {
			case poke <- struct{}{}:
			default:
			}
		}
	}()
	return w
}

func (w *queueWatch) sync(ids []string, dir func(id string) string) {
	for id, wd := range w.wds {
		if !slices.Contains(ids, id) {
			_, _ = unix.InotifyRmWatch(w.fd, wd)
			delete(w.wds, id)
		}
	}
	for _, id := range ids {
		if _, ok := w.wds[id]; ok {
			continue
		}
		wd, err := unix.InotifyAddWatch(w.fd, filepath.Join(dir(id), queueDir), unix.IN_CREATE|unix.IN_MOVED_TO|unix.IN_CLOSE_WRITE|unix.IN_DONT_FOLLOW|unix.IN_ONLYDIR)
		if err == nil && wd >= 0 && wd <= math.MaxUint32 {
			w.wds[id] = uint32(wd)
		}
	}
}

func (w *queueWatch) close() {
	_ = w.f.Close()
}
