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

func (s *Service) restoreLeaf(ctx context.Context, log Logger, t target, snapshot string, it BackupItem, sp spot) error {
	p := filepath.Clean(sp.live)
	unchanged := func(err error) error { return fmt.Errorf("%w; %w", err, errUnchanged) }
	if err := s.makeRoot(t, it, p); err != nil {
		return unchanged(err)
	}
	base := filepath.Dir(p)
	for base != "/" {
		if _, err := os.Lstat(base); !errors.Is(err, fs.ErrNotExist) {
			break
		}
		base = filepath.Dir(base)
	}
	if err := foreignLinkIn(base); err != nil {
		return unchanged(err)
	}
	pin, root, err := pinRoot(base)
	if err != nil {
		return unchanged(err)
	}
	defer func() { _ = pin.Close() }()
	defer func() { _ = root.Close() }()
	if err := s.fenced(t, it, pin); err != nil {
		return unchanged(err)
	}
	rel, err := filepath.Rel(base, p)
	if err != nil {
		return unchanged(err)
	}
	rel = filepath.ToSlash(rel)
	if t.obj == nil {
		n, err := s.snapshotNode(ctx, t, snapshot, sp.snap)
		if err != nil {
			return unchanged(err)
		}
		return pin.named(s.resticNodeInto(ctx, log, t, snapshot, n, sp.snap, root, rel))
	}
	r, err := openItem(ctx, t.obj, t.set, snapshot, it)
	if err != nil {
		return unchanged(err)
	}
	defer r.Close()
	var allow []string
	if it.Kind == SourcePath {
		allow = []string{stripRoot(it.Paths[0])}
	}
	started := false
	picked := map[string]bool{}
	strip := strings.Trim(strings.TrimSuffix(sp.tar, rel), "/")
	err = extractIn(ctx, r, root, extractOpts{strip: strip, allow: allow, pick: []string{rel}, picked: picked, keep: keyChain(s.deps.MasterKey), log: log, before: func() error {
		started = true
		return nil
	}})
	switch {
	case err != nil && !started:
		return unchanged(fmt.Errorf("read %s: %w", it.Label, err))
	case err != nil:
		return pin.named(err)
	case !picked[rel]:
		return unchanged(fmt.Errorf("%s is not in the snapshot: %w", sp.live, errNotInSnapshot))
	}
	return nil
}

func (s *Service) resticInto(ctx context.Context, log Logger, t target, snapshot, src string, root *os.Root, rel string) error {
	n, err := s.snapshotNode(ctx, t, snapshot, src)
	if err != nil {
		return err
	}
	return s.resticNodeInto(ctx, log, t, snapshot, n, src, root, rel)
}

func (s *Service) resticNodeInto(ctx context.Context, log Logger, t target, snapshot string, n lsNode, src string, root *os.Root, rel string) error {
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
			if err := extractIn(ctx, br, sub, extractOpts{log: log, untrusted: t.foreign}); err != nil {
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
	if t.foreign {
		mode = untrustedMode(mode)
	}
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
