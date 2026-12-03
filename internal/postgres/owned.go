package postgres

import (
	"errors"
	"io"
	"os"
	"path/filepath"
)

func (s *Service) ownedDir(dir string, mode os.FileMode, uid, gid int) error {
	if err := os.MkdirAll(dir, mode); err != nil {
		return err
	}
	if err := os.Chmod(dir, os.ModeDir|mode); err != nil {
		return err
	}
	return s.chownDir(dir, uid, gid)
}

func (s *Service) writeOwned(dir, name string, body io.Reader, mode os.FileMode, uid, gid int) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return s.writeOwnedAt(root, name, body, mode, uid, gid)
}

func (s *Service) chownAt(root *os.Root, name string, uid, gid int) error {
	f, err := root.Open(name)
	if err != nil {
		return err
	}
	return errors.Join(s.chownFile(f, uid, gid), f.Close())
}

func (s *Service) writeOwnedAt(root *os.Root, name string, body io.Reader, mode os.FileMode, uid, gid int) error {
	tmp := "." + filepath.Base(name) + ".new"
	_ = root.Remove(tmp)
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, body)
	if err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = s.chownFile(f, uid, gid)
	}
	err = errors.Join(err, f.Close())
	if err == nil {
		err = root.Rename(tmp, name)
	}
	if err != nil {
		_ = root.Remove(tmp)
	}
	return err
}
