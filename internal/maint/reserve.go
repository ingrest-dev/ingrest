package maint

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"syscall"

	"github.com/ingrest-dev/ingrest/internal/mounts"
)

const (
	reserveName    = "disk-reserve"
	reserveSize    = 64 << 20
	reserveRelease = 32 << 20
	reserveRestore = 1 << 30
)

func (s *Service) guardDisk() {
	if s.d.DataDir == "" {
		return
	}
	u, err := mounts.StatPath(context.Background(), s.d.DataDir)
	if err != nil {
		return
	}
	free := u.Total - u.Used
	path := filepath.Join(s.d.DataDir, reserveName)
	_, err = os.Stat(path)
	held := err == nil
	switch {
	case held && free < reserveRelease:
		if err := os.Remove(path); err != nil {
			slog.Error("release disk reserve", "err", err)
			return
		}
		slog.Error("the disk is full: released the panel's disk reserve", "free_mb", free>>20, "reserve_mb", reserveSize>>20)
		s.changed("releaseDiskReserve", "")
	case !held && errors.Is(err, fs.ErrNotExist) && free > reserveRestore:
		if err := writeReserve(path); err != nil {
			slog.Warn("create disk reserve", "err", err)
		}
	}
}

func writeReserve(path string) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	err = syscall.Fallocate(int(f.Fd()), 0, 0, reserveSize)
	if err = errors.Join(err, f.Close()); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}
