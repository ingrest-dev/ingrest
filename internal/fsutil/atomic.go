package fsutil

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	return WriteFileOwned(path, data, perm, -1, -1)
}

func WriteFileOwned(path string, data []byte, perm os.FileMode, uid, gid int) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if uid >= 0 || gid >= 0 {
		if err := f.Chown(uid, gid); err != nil {
			return errors.Join(err, f.Close())
		}
	}
	if err := WriteSynced(f, data, perm); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func WriteSynced(f *os.File, data []byte, perm os.FileMode) error {
	err := f.Chmod(perm)
	if err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

func WriteIfChanged(path string, data []byte, perm os.FileMode) (bool, error) {
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, data) {
		return false, nil
	}
	return true, WriteFileAtomic(path, data, perm)
}

func SyncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

func EnsureDirIn(root *os.Root, name string, mode os.FileMode, gid int) error {
	if fi, err := root.Lstat(name); err == nil && !fi.IsDir() {
		if err := root.Remove(name); err != nil {
			return err
		}
	}
	if err := root.MkdirAll(name, mode); err != nil {
		return err
	}
	if fi, err := root.Lstat(name); err != nil {
		return err
	} else if !fi.IsDir() {
		return fmt.Errorf("%s: not a directory", filepath.Join(root.Name(), name))
	}
	if err := root.Chmod(name, mode); err != nil {
		return err
	}
	if gid >= 0 {
		return root.Lchown(name, 0, gid)
	}
	return nil
}

func WriteIfChangedIn(root *os.Root, name string, data []byte, perm os.FileMode) (bool, error) {
	if old, err := root.ReadFile(name); err == nil && bytes.Equal(old, data) {
		return false, nil
	}
	tmp := filepath.Join(filepath.Dir(name), "."+filepath.Base(name)+"."+rand.Text())
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return true, err
	}
	defer func() { _ = root.Remove(tmp) }()
	if err := WriteSynced(f, data, perm); err != nil {
		return true, err
	}
	return true, root.Rename(tmp, name)
}
