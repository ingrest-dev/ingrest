package backups

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
)

var errNotInSnapshot = errors.New("not in the snapshot")

func (s *Service) restoreLeaf(ctx context.Context, log Logger, t target, snapshot string, it BackupItem) error {
	p := filepath.Clean(it.Paths[0])
	base := filepath.Dir(p)
	for base != "/" {
		if _, err := os.Lstat(base); !errors.Is(err, fs.ErrNotExist) {
			break
		}
		base = filepath.Dir(base)
	}
	pin, err := pinDir(base)
	if err != nil {
		return err
	}
	defer func() { _ = pin.Close() }()
	root, err := os.OpenRoot(pin.path())
	if err != nil {
		return pin.named(err)
	}
	defer func() { _ = root.Close() }()
	rel, err := filepath.Rel(base, p)
	if err != nil {
		return err
	}
	rel = filepath.ToSlash(rel)
	if fi, err := root.Lstat(rel); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
		if err := root.Remove(rel); err != nil {
			return pin.named(err)
		}
	}
	if t.obj != nil {
		r, err := openItem(ctx, t.obj, t.set, snapshot, it)
		if err != nil {
			return err
		}
		defer r.Close()
		return pin.named(extractTar(ctx, r, pin.path(), stripRoot(base), []string{stripRoot(p)}, log))
	}
	return pin.named(s.resticInto(ctx, log, t, snapshot, p, root, rel))
}

func (s *Service) resticInto(ctx context.Context, log Logger, t target, snapshot, src string, root *os.Root, rel string) error {
	n, err := s.snapshotNode(ctx, t, snapshot, src)
	if err != nil {
		return err
	}
	if d := path.Dir(rel); d != "." {
		if err := mkdirsIn(root, d); err != nil {
			return err
		}
	}
	switch n.Type {
	case "dir":
		if fi, err := root.Lstat(rel); err == nil && !fi.IsDir() {
			if err := root.Remove(rel); err != nil {
				return err
			}
		}
		if err := root.Mkdir(rel, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		sub, err := root.OpenRoot(rel)
		if err != nil {
			return err
		}
		defer func() { _ = sub.Close() }()
		if err := s.resticTree(ctx, log, t, snapshot, src, func(br *bufio.Reader) error {
			return extractIn(ctx, br, sub, "", nil, nil, log)
		}); err != nil {
			return err
		}
		return n.applyIn(sub, ".")
	case "file", "symlink":
		tmp := path.Join(path.Dir(rel), stagePrefix+rand.Text()[:12])
		if err := s.leafInto(ctx, log, t, snapshot, n, root, tmp); err != nil {
			_ = root.Remove(tmp)
			return err
		}
		return root.Rename(tmp, rel)
	}
	return fmt.Errorf("%s is a %s in the snapshot: only files, folders and links restore", src, n.Type)
}

func (s *Service) leafInto(ctx context.Context, log Logger, t target, snapshot string, n lsNode, root *os.Root, name string) error {
	if n.Type == "symlink" {
		to, err := s.linkTarget(ctx, t, snapshot, n.Path)
		if err != nil {
			return err
		}
		if err := root.Symlink(to, name); err != nil {
			return err
		}
		if err := root.Lchown(name, n.UID, n.GID); err != nil && !noOwner(err) {
			return err
		}
		return nil
	}
	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	mode := n.perm()
	err = s.restic(ctx, t.repo, f, log, "dump", snapshot, n.Path)
	if err == nil {
		if err = f.Chown(n.UID, n.GID); noOwner(err) {
			err, mode = nil, mode&^(fs.ModeSetuid|fs.ModeSetgid)
		}
	}
	if err == nil {
		err = f.Chmod(mode)
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return root.Chtimes(name, n.Mtime, n.Mtime)
}

func (s *Service) linkTarget(ctx context.Context, t target, snapshot, p string) (string, error) {
	var out bytes.Buffer
	if err := s.restic(ctx, t.repo, &out, discard{}, "ls", "-l", "--no-lock", snapshot, p); err != nil {
		return "", err
	}
	for line := range strings.Lines(out.String()) {
		if _, to, ok := strings.Cut(strings.TrimSuffix(line, "\n"), " "+p+" -> "); ok {
			return to, nil
		}
	}
	return "", fmt.Errorf("link target of %s: %w", p, errNotInSnapshot)
}

func (n lsNode) perm() fs.FileMode {
	fm := fs.FileMode(n.Mode)
	return fm.Perm() | fm&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky)
}

func (n lsNode) applyIn(root *os.Root, name string) error {
	if err := root.Lchown(name, n.UID, n.GID); err != nil && !noOwner(err) {
		return err
	}
	return root.Chmod(name, n.perm())
}

func noOwner(err error) bool {
	return errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EPERM)
}
