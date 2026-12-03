package fsutil

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

func MkdirUnder(root, dir string, perm os.FileMode) error {
	rel, err := filepath.Rel(root, dir)
	if err != nil {
		return err
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return errors.New("directory is not below root")
	}
	if err := os.MkdirAll(dir, perm); err != nil {
		return err
	}
	cur := root
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		cur = filepath.Join(cur, part)
		if err := os.Chmod(cur, perm); err != nil {
			return err
		}
	}
	return nil
}

func Within(root, p string) bool {
	if root == "" || p == "" {
		return false
	}
	root, p = filepath.Clean(root), filepath.Clean(p)
	if root == "/" {
		return filepath.IsAbs(p)
	}
	return p == root || strings.HasPrefix(p, root+"/")
}
