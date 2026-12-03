package files

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"golang.org/x/sys/unix"
)

var ErrChanged = errors.New("the path changed while it was used")

const dirFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC

func fdErr(err error) error {
	switch {
	case errors.Is(err, unix.ENOENT):
		return ErrNotFound
	case errors.Is(err, unix.ELOOP):
		return ErrChanged
	case errors.Is(err, unix.ENOTDIR):
		return ErrNotDir
	case errors.Is(err, unix.EEXIST):
		return ErrExists
	case errors.Is(err, unix.EACCES), errors.Is(err, unix.EPERM):
		return fmt.Errorf("%w: %w", os.ErrPermission, err)
	}
	return err
}

func mkdirFD(parent int, name string, perm fs.FileMode) (int, error) {
	if err := unix.Mkdirat(parent, name, 0o700); err != nil {
		return -1, err
	}
	fd, err := unix.Openat(parent, name, dirFlags, 0)
	if err != nil {
		return -1, err
	}
	var pst unix.Stat_t
	if unix.Fstat(parent, &pst) == nil {
		_ = unix.Fchown(fd, int(pst.Uid), int(pst.Gid))
	}
	if err := unix.Fchmod(fd, unixMode(perm)); err != nil {
		_ = unix.Close(fd)
		return -1, err
	}
	return fd, nil
}

func unixMode(m fs.FileMode) uint32 {
	n := uint32(m.Perm())
	if m&fs.ModeSetuid != 0 {
		n |= unix.S_ISUID
	}
	if m&fs.ModeSetgid != 0 {
		n |= unix.S_ISGID
	}
	if m&fs.ModeSticky != 0 {
		n |= unix.S_ISVTX
	}
	return n
}

func openDirs(dir string, create bool, perm fs.FileMode) (*os.Root, error) {
	if !filepath.IsAbs(dir) {
		return nil, ErrNotFound
	}
	fd, err := unix.Open("/", dirFlags, 0)
	if err != nil {
		return nil, err
	}
	for part := range strings.SplitSeq(strings.Trim(filepath.Clean(dir), "/"), "/") {
		if part == "" {
			continue
		}
		next, err := unix.Openat(fd, part, dirFlags, 0)
		if errors.Is(err, unix.ENOENT) && create {
			next, err = mkdirFD(fd, part, perm)
			if errors.Is(err, unix.EEXIST) {
				next, err = unix.Openat(fd, part, dirFlags, 0)
			}
		}
		if errors.Is(err, unix.ENOTDIR) {
			var st unix.Stat_t
			if unix.Fstatat(fd, part, &st, unix.AT_SYMLINK_NOFOLLOW) == nil && st.Mode&unix.S_IFMT == unix.S_IFLNK {
				err = unix.ELOOP
			}
		}
		_ = unix.Close(fd)
		if err != nil {
			return nil, fdErr(err)
		}
		fd = next
	}
	defer func() { _ = unix.Close(fd) }()
	return os.OpenRoot(fmt.Sprintf("/proc/self/fd/%d", fd))
}

func openDir(dir string) (*os.Root, error) { return openDirs(dir, false, 0) }

func openParent(p string) (*os.Root, string, error) {
	r, err := openDir(filepath.Dir(p))
	if err != nil {
		return nil, "", err
	}
	return r, filepath.Base(p), nil
}

func dirFD(r *os.Root, rel string) (*os.File, string, error) {
	dir, base := path.Split(filepath.ToSlash(rel))
	dir = strings.TrimSuffix(dir, "/")
	if dir == "" {
		dir = "."
	}
	f, err := r.OpenFile(dir, os.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, "", err
	}
	return f, base, nil
}

func openNoFollow(r *os.Root, rel string, flag int, perm fs.FileMode) (*os.File, error) {
	d, base, err := dirFD(r, rel)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	fd, err := unix.Openat(int(d.Fd()), base, flag|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NOCTTY, uint32(perm.Perm()))
	if err != nil {
		return nil, fdErr(err)
	}
	return os.NewFile(uintptr(fd), rel), nil
}

func openRegularAt(r *os.Root, rel string) (*os.File, fs.FileInfo, error) {
	st, err := r.Lstat(rel)
	if err != nil {
		return nil, nil, notExist(err)
	}
	if !st.Mode().IsRegular() {
		return nil, st, ErrBinary
	}
	f, err := openNoFollow(r, rel, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	fst, err := f.Stat()
	if err != nil || !os.SameFile(st, fst) {
		f.Close()
		return nil, nil, ErrChanged
	}
	return f, fst, nil
}

func openRegular(p string) (*os.File, fs.FileInfo, error) {
	r, name, err := openParent(p)
	if err != nil {
		return nil, nil, err
	}
	defer closeRoot(r)
	return openRegularAt(r, name)
}

func chmodAt(r *os.Root, rel string, mode fs.FileMode) error {
	st, err := r.Lstat(rel)
	if err != nil {
		return notExist(err)
	}
	if !st.Mode().IsRegular() && !st.IsDir() {
		return nil
	}
	f, err := openNoFollow(r, rel, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	fst, err := f.Stat()
	if err != nil || !os.SameFile(st, fst) {
		return ErrChanged
	}
	return f.Chmod(mode)
}

func mkdirAt(r *os.Root, name string, perm fs.FileMode) error {
	d, base, err := dirFD(r, name)
	if err != nil {
		return err
	}
	defer d.Close()
	fd, err := mkdirFD(int(d.Fd()), base, perm)
	if err != nil {
		return fdErr(err)
	}
	return unix.Close(fd)
}

func inheritOwnerAt(r *os.Root, name string) {
	if pst, err := r.Stat("."); err == nil {
		if uid, gid := ownerOf(pst); uid >= 0 {
			_ = r.Lchown(name, uid, gid)
		}
	}
}

func renameAt(src *os.Root, sname string, dst *os.Root, dname string) error {
	sd, sbase, err := dirFD(src, sname)
	if err != nil {
		return err
	}
	defer sd.Close()
	dd, dbase, err := dirFD(dst, dname)
	if err != nil {
		return err
	}
	defer dd.Close()
	return unix.Renameat(int(sd.Fd()), sbase, int(dd.Fd()), dbase)
}

func renameNew(r *os.Root, oldname, newname string) error {
	d, base, err := dirFD(r, newname)
	if err != nil {
		return err
	}
	defer d.Close()
	err = unix.Renameat2(int(d.Fd()), oldname, int(d.Fd()), base, unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.EEXIST) {
		return os.ErrExist
	}
	return err
}

func moveAt(src *os.Root, sname string, dst *os.Root, dname string) error {
	err := renameAt(src, sname, dst, dname)
	if !errors.Is(err, unix.EXDEV) {
		return fdErr(err)
	}
	if err := copyTree(src, sname, dst, dname); err != nil {
		_ = dst.RemoveAll(dname)
		return err
	}
	return src.RemoveAll(sname)
}

func tempName(name string) string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	if tmp := "." + name + "." + hex.EncodeToString(b); len(tmp) <= 255 {
		return tmp
	}
	return "." + hex.EncodeToString(b) + ".tmp"
}

var renameExchange = func(dir int, a, b string) error {
	return unix.Renameat2(dir, a, dir, b, unix.RENAME_EXCHANGE)
}

func swapInto(r *os.Root, stage, name string) error {
	d, base, err := dirFD(r, name)
	if err != nil {
		return err
	}
	defer d.Close()
	fd := int(d.Fd())
	err = renameExchange(fd, stage, base)
	old := stage
	if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS) {
		old = tempName(base)
		if err := unix.Renameat(fd, base, fd, old); err != nil {
			return fdErr(err)
		}
		if err = unix.Renameat(fd, stage, fd, base); err != nil {
			return errors.Join(fdErr(err), fdErr(unix.Renameat(fd, old, fd, base)))
		}
	} else if err != nil {
		return fdErr(err)
	}
	if err := r.RemoveAll(old); err != nil {
		slog.Warn("files: remove the replaced entry", "path", old, "err", err)
	}
	return nil
}

func moveOver(src *os.Root, sname string, dst *os.Root, dname string) error {
	stage := tempName(dname)
	err := renameAt(src, sname, dst, stage)
	if err == nil {
		if err := swapInto(dst, stage, dname); err != nil {
			return errors.Join(err, fdErr(renameAt(dst, stage, src, sname)))
		}
		return nil
	}
	if !errors.Is(err, unix.EXDEV) {
		return fdErr(err)
	}
	if err := copyTree(src, sname, dst, stage); err != nil {
		_ = dst.RemoveAll(stage)
		return err
	}
	if err := swapInto(dst, stage, dname); err != nil {
		_ = dst.RemoveAll(stage)
		return err
	}
	return src.RemoveAll(sname)
}

func writeAtomicAt(r *os.Root, name string, data []byte, mode fs.FileMode) error {
	tmp := tempName(name)
	f, err := openNoFollow(r, tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = r.Remove(tmp) }()
	if err := fsutil.WriteSynced(f, data, mode); err != nil {
		return err
	}
	return renameAt(r, tmp, r, name)
}

func copyTree(src *os.Root, sname string, dst *os.Root, dname string) error {
	st, err := src.Lstat(sname)
	if err != nil {
		return notExist(err)
	}
	if !st.IsDir() {
		return copyEntry(src, sname, dst, dname, st)
	}
	if err := mkdirAt(dst, dname, st.Mode()&(fs.ModePerm|fs.ModeSticky)); err != nil {
		return err
	}
	if uid, gid := ownerOf(st); uid >= 0 {
		_ = dst.Lchown(dname, uid, gid)
	}
	from, err := src.OpenRoot(sname)
	if err != nil {
		return err
	}
	defer closeRoot(from)
	to, err := dst.OpenRoot(dname)
	if err != nil {
		return err
	}
	defer closeRoot(to)
	return fs.WalkDir(from.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return copyEntry(from, rel, to, rel, info)
		}
		if err := mkdirAt(to, rel, info.Mode()&(fs.ModePerm|fs.ModeSticky)); err != nil {
			return err
		}
		if uid, gid := ownerOf(info); uid >= 0 {
			_ = to.Lchown(rel, uid, gid)
		}
		return nil
	})
}

func copyEntry(src *os.Root, sname string, dst *os.Root, dname string, st fs.FileInfo) error {
	switch {
	case st.Mode()&fs.ModeSymlink != 0:
		link, err := src.Readlink(sname)
		if err != nil {
			return err
		}
		if err := dst.Symlink(link, dname); err != nil {
			return err
		}
	case st.Mode().IsRegular():
		in, _, err := openRegularAt(src, sname)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := openNoFollow(dst, dname, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			return err
		}
		if uid, gid := ownerOf(st); uid >= 0 {
			_ = out.Chown(uid, gid)
		}
		if err := out.Chmod(st.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky)); err != nil {
			out.Close()
			return err
		}
		if err := out.Close(); err != nil {
			return err
		}
		_ = dst.Chtimes(dname, st.ModTime(), st.ModTime())
		return nil
	default:
		return nil
	}
	if uid, gid := ownerOf(st); uid >= 0 {
		_ = dst.Lchown(dname, uid, gid)
	}
	return nil
}
