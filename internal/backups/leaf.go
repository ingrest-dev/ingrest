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
	if err := s.parentsIn(ctx, t, snapshot, root, rel, src); err != nil {
		return err
	}
	switch n.Type {
	case "dir":
		return s.resticTree(ctx, log, t, snapshot, src, func(br *bufio.Reader) error {
			sub, err := dirIn(root, rel)
			if err != nil {
				return err
			}
			defer func() { _ = sub.Close() }()
			if err := extractIn(ctx, br, sub, "", nil, nil, log); err != nil {
				return err
			}
			return n.applyIn(sub, ".")
		})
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

func (s *Service) parentsIn(ctx context.Context, t target, snapshot string, root *os.Root, rel, src string) error {
	parts := strings.Split(rel, "/")
	cur := ""
	for i, part := range parts[:len(parts)-1] {
		cur = path.Join(cur, part)
		err := root.Mkdir(cur, 0o700)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return err
		}
		from := src
		for range len(parts) - 1 - i {
			from = path.Dir(from)
		}
		n, err := s.snapshotNode(ctx, t, snapshot, from)
		if err != nil || n.Type != "dir" {
			n = lsNode{Mode: 0o755}
		}
		if err := n.applyIn(root, cur); err != nil {
			return err
		}
	}
	return nil
}

func dirIn(root *os.Root, name string) (*os.Root, error) {
	if fi, err := root.Lstat(name); err == nil && !fi.IsDir() {
		if err := root.Remove(name); err != nil {
			return nil, err
		}
	}
	if err := root.Mkdir(name, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	return root.OpenRoot(name)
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
	return "", fmt.Errorf("restic ls shows no link target for %s", p)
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
