package files

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/klauspost/compress/zstd"
	"golang.org/x/sys/unix"
)

const maxArchiveEntries = 200000

type Reporter interface {
	Logf(format string, args ...any)
	Progress(pct int)
}

type ArchiveParams struct {
	Paths  []string `json:"paths"`
	Dest   string   `json:"dest"`
	Format string   `json:"format"`
	Sudo   bool     `json:"sudo,omitempty"`

	Confirmed []string `json:"-"`
}

type ExtractParams struct {
	Path      string `json:"path"`
	Dest      string `json:"dest"`
	Overwrite bool   `json:"overwrite"`
	Sudo      bool   `json:"sudo,omitempty"`

	Confirmed []string `json:"-"`
}

const diskReserve = 1 << 30

func freeSpace(r *os.Root) int64 {
	d, err := r.Open(".")
	if err != nil {
		return -1
	}
	defer d.Close()
	var st unix.Statfs_t
	if unix.Fstatfs(int(d.Fd()), &st) != nil {
		return -1
	}
	free := st.Bavail * uint64(max(st.Bsize, 0))
	if free > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(free)
}

func archiveFormat(name string) string {
	n := strings.ToLower(name)
	switch {
	case strings.HasSuffix(n, ".zip"):
		return "zip"
	case strings.HasSuffix(n, ".tar.gz"), strings.HasSuffix(n, ".tgz"):
		return "tar.gz"
	case strings.HasSuffix(n, ".tar.zst"), strings.HasSuffix(n, ".tzst"):
		return "tar.zst"
	case strings.HasSuffix(n, ".tar"):
		return "tar"
	}
	return ""
}

func (s *Service) PrepareArchive(p *ArchiveParams, sudo bool) error {
	if len(p.Paths) == 0 {
		return invalid("paths", "select files to archive")
	}
	for i, src := range p.Paths {
		c, err := clean("paths", src)
		if err != nil {
			return err
		}
		real := location(c)
		if err := s.checkRead(real, sudo, false); err != nil {
			return err
		}
		if _, err := os.Lstat(real); err != nil {
			return notExist(err)
		}
		p.Paths[i] = real
	}
	d, err := clean("dest", p.Dest)
	if err != nil {
		return err
	}
	dst := location(d)
	if err := validName("dest", filepath.Base(dst)); err != nil {
		return err
	}
	if archiveFormat(dst) != p.Format || p.Format == "tar" {
		return invalid("dest", "the file name must end with .%s", p.Format)
	}
	if err := s.checkTarget(d, dst, sudo, p.Confirmed...); err != nil {
		return err
	}
	if _, err := os.Lstat(dst); err == nil {
		return ErrExists
	}
	for _, src := range p.Paths {
		if fsutil.Within(src, dst) {
			return invalid("dest", "the archive cannot be created inside an archived directory")
		}
	}
	p.Dest, p.Sudo = dst, sudo
	return nil
}

func (s *Service) PrepareExtract(p *ExtractParams, sudo bool) error {
	c, err := clean("path", p.Path)
	if err != nil {
		return err
	}
	src := resolved(c)
	if err := s.checkRead(src, sudo, false); err != nil {
		return err
	}
	if archiveFormat(src) == "" {
		return invalid("path", "unsupported archive: zip, tar, tar.gz and tar.zst are supported")
	}
	f, _, err := openRegular(src)
	if errors.Is(err, ErrBinary) {
		return invalid("path", "not a regular file")
	}
	if err != nil {
		return err
	}
	f.Close()
	d, err := clean("dest", p.Dest)
	if err != nil {
		return err
	}
	dst := resolved(d)
	if err := s.checkTarget(d, dst, sudo, p.Confirmed...); err != nil {
		return err
	}
	if st, err := os.Stat(dst); err == nil && !st.IsDir() {
		return ErrNotDir
	}
	p.Path, p.Dest, p.Sudo = src, dst, sudo
	return nil
}

type counter struct {
	r io.Reader
	n atomic.Int64
}

func (c *counter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}

func (s *Service) Archive(ctx context.Context, rep Reporter, p ArchiveParams) error {
	pr, name, err := openParent(p.Dest)
	if err != nil {
		return err
	}
	defer closeRoot(pr)
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	tmpName := "." + hex.EncodeToString(b) + ".part"
	tmp, err := openNoFollow(pr, tmpName, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = pr.Remove(tmpName) }()
	var total int64
	for _, src := range p.Paths {
		if st, err := os.Lstat(src); err == nil {
			total += treeSize(src, st)
		}
	}
	var done int64
	add := func(n int64) {
		done += n
		if total > 0 {
			rep.Progress(int(min(99, done*100/total)))
		}
	}
	var werr error
	var skipped int
	switch p.Format {
	case "zip":
		zw := zip.NewWriter(tmp)
		skipped, werr = s.walkSources(ctx, p.Paths, p.Sudo, func(name string, root *os.Root, rel string, info fs.FileInfo) error {
			return zipEntry(zw, name, root, rel, info, add)
		})
		werr = errors.Join(werr, zw.Close())
	default:
		var cw io.WriteCloser
		if p.Format == "tar.zst" {
			cw, err = zstd.NewWriter(tmp)
			if err != nil {
				tmp.Close()
				return err
			}
		} else {
			cw = gzip.NewWriter(tmp)
		}
		tw := tar.NewWriter(cw)
		skipped, werr = s.walkSources(ctx, p.Paths, p.Sudo, func(name string, root *os.Root, rel string, info fs.FileInfo) error {
			return tarEntry(tw, name, root, rel, info, add)
		})
		werr = errors.Join(werr, tw.Close(), cw.Close())
	}
	if werr != nil {
		tmp.Close()
		return werr
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := renameAt(pr, tmpName, pr, name); err != nil {
		return err
	}
	inheritOwnerAt(pr, name)
	if skipped > 0 {
		rep.Logf("Skipped %d secret entries (.env files and folders, edge auth and shield files): archiving them needs sudo", skipped)
	}
	rep.Logf("Created %s (%s)", p.Dest, fsutil.HumanBytes(done))
	return nil
}

func (s *Service) walkSources(ctx context.Context, srcs []string, sudo bool, fn func(name string, root *os.Root, rel string, info fs.FileInfo) error) (int, error) {
	n, skipped := 0, 0
	for _, src := range srcs {
		base, start := filepath.Dir(src), filepath.Base(src)
		if src == "/" {
			base, start = "/", "."
		}
		root, err := openDir(base)
		if err != nil {
			return skipped, err
		}
		if st, lerr := root.Lstat(start); lerr == nil && !st.IsDir() {
			if !sudo && (secretName(st.Name()) || s.policy.edgeSecret(src)) {
				skipped++
			} else {
				err = fn(filepath.ToSlash(start), root, start, st)
			}
			closeRoot(root)
			if err != nil {
				return skipped, err
			}
			continue
		}
		err = fs.WalkDir(root.FS(), start, func(rel string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			full := filepath.Join(base, rel)
			if d.IsDir() && rel != start && s.skipTree(full) {
				return fs.SkipDir
			}
			if !sudo && rel != start && (secretName(d.Name()) || s.policy.edgeSecret(full)) {
				skipped++
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			n++
			if n > maxArchiveEntries {
				return fmt.Errorf("more than %d entries", maxArchiveEntries)
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			return fn(filepath.ToSlash(rel), root, rel, info)
		})
		closeRoot(root)
		if err != nil {
			return skipped, err
		}
	}
	return skipped, nil
}

func (s *Service) skipTree(p string) bool {
	return s.policy.zone(p) == ZoneProtected || fsutil.Within("/proc", p) || fsutil.Within("/sys", p) || fsutil.Within("/dev", p)
}

func zipEntry(zw *zip.Writer, name string, root *os.Root, rel string, info fs.FileInfo, add func(int64)) error {
	h, err := zip.FileInfoHeader(info)
	if err != nil {
		return err
	}
	h.Name = name
	switch {
	case info.IsDir():
		h.Name += "/"
		_, err := zw.CreateHeader(h)
		return err
	case info.Mode()&fs.ModeSymlink != 0:
		link, err := root.Readlink(rel)
		if err != nil {
			return err
		}
		w, err := zw.CreateHeader(h)
		if err != nil {
			return err
		}
		_, err = io.WriteString(w, link)
		return err
	case !info.Mode().IsRegular():
		return nil
	}
	h.Method = zip.Deflate
	w, err := zw.CreateHeader(h)
	if err != nil {
		return err
	}
	return copyFrom(w, root, rel, add)
}

func tarEntry(tw *tar.Writer, name string, root *os.Root, rel string, info fs.FileInfo, add func(int64)) error {
	var link string
	if info.Mode()&fs.ModeSymlink != 0 {
		l, err := root.Readlink(rel)
		if err != nil {
			return err
		}
		link = l
	} else if !info.IsDir() && !info.Mode().IsRegular() {
		return nil
	}
	h, err := tar.FileInfoHeader(info, link)
	if err != nil {
		return err
	}
	h.Name = name
	if info.IsDir() {
		h.Name += "/"
	}
	h.Format = tar.FormatPAX
	if err := tw.WriteHeader(h); err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	return copyFrom(tw, root, rel, add)
}

func copyFrom(w io.Writer, root *os.Root, rel string, add func(int64)) error {
	f, st, err := openRegularAt(root, rel)
	if err != nil {
		return err
	}
	defer f.Close()
	n, err := io.Copy(w, io.LimitReader(f, st.Size()))
	add(n)
	return err
}

func (s *Service) Extract(ctx context.Context, rep Reporter, p ExtractParams) error {
	root, err := openDirs(p.Dest, true, 0o755)
	if err != nil {
		return err
	}
	defer closeRoot(root)
	dst, err := root.Stat(".")
	if err != nil {
		return err
	}
	uid, gid := ownerOf(dst)
	x := newExtractor(ctx, root, rep, p.Overwrite, uid, gid, s.writableUnder(p.Dest, p.Sudo))
	f, st, err := openRegular(p.Path)
	if err != nil {
		return err
	}
	defer f.Close()
	format := archiveFormat(p.Path)
	if format == "zip" {
		err = x.zip(f, st.Size())
	} else {
		c := &counter{r: f}
		stop := make(chan struct{})
		go func() {
			t := time.NewTicker(time.Second)
			defer t.Stop()
			for {
				select {
				case <-stop:
					return
				case <-t.C:
					if st.Size() > 0 {
						rep.Progress(int(min(99, c.n.Load()*100/st.Size())))
					}
				}
			}
		}()
		err = x.tar(c, format)
		close(stop)
	}
	if err = errors.Join(err, x.checkLinks()); err != nil {
		return err
	}
	rep.Logf("Extracted %d entries into %s (%s)", x.count, p.Dest, fsutil.HumanBytes(x.bytes))
	if x.skipped > 0 {
		rep.Logf("Skipped %d entries (existing files, unsafe paths or links)", x.skipped)
	}
	return nil
}

type nopReporter struct{}

func (nopReporter) Logf(string, ...any) {}

func (nopReporter) Progress(int) {}

func (s *Service) writableUnder(dest string, sudo bool) func(string) bool {
	return func(name string) bool {
		return s.checkWrite(filepath.Join(dest, filepath.FromSlash(name)), sudo) == nil
	}
}

func (s *Service) extractBundle(ctx context.Context, src string, root *os.Root, dest string, overwrite, sudo bool) (int, int, error) {
	st, err := root.Stat(".")
	if err != nil {
		return 0, 0, notExist(err)
	}
	uid, gid := ownerOf(st)
	f, err := os.Open(src)
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()
	x := newExtractor(ctx, root, nopReporter{}, overwrite, uid, gid, s.writableUnder(dest, sudo))
	if err := errors.Join(x.tar(f, "tar"), x.checkLinks()); err != nil {
		return 0, 0, err
	}
	return x.count - x.skipped, x.skipped, nil
}

type extractor struct {
	allow     func(string) bool
	ctx       context.Context
	root      *os.Root
	rep       Reporter
	overwrite bool
	uid, gid  int
	count     int
	skipped   int
	bytes     int64
	room      int64
	links     []string
	made      map[uint64]bool
}

var errNoSpace = errors.New("not enough free disk space to extract the archive")

func newExtractor(ctx context.Context, root *os.Root, rep Reporter, overwrite bool, uid, gid int, allow func(string) bool) *extractor {
	room := int64(-1)
	if free := freeSpace(root); free >= 0 {
		room = max(free-diskReserve, 0)
	}
	return &extractor{ctx: ctx, root: root, rep: rep, overwrite: overwrite, uid: uid, gid: gid, allow: allow, room: room, made: map[uint64]bool{}}
}

func (x *extractor) name(raw string) (string, bool) {
	n := path.Clean(strings.TrimLeft(filepath.ToSlash(raw), "/"))
	if n == "." || !filepath.IsLocal(n) {
		x.skipped++
		x.rep.Logf("skip unsafe path %q", raw)
		return "", false
	}
	x.count++
	if x.count > maxArchiveEntries {
		return "", false
	}
	if x.allow != nil && !x.allow(n) {
		x.skipped++
		x.rep.Logf("skip protected path %q", raw)
		return "", false
	}
	return n, true
}

func (x *extractor) mkdirAll(name string, perm fs.FileMode) error {
	cur := ""
	for part := range strings.SplitSeq(name, "/") {
		cur = path.Join(cur, part)
		err := x.root.Mkdir(cur, perm)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return err
		}
		if err := chmodAt(x.root, cur, perm); err != nil {
			return err
		}
		x.chown(cur)
	}
	return nil
}

func (x *extractor) mkdirs(name string) error {
	dir := path.Dir(name)
	if dir == "." {
		return nil
	}
	return x.mkdirAll(dir, 0o755)
}

func (x *extractor) dir(name string, mode fs.FileMode) error {
	return x.mkdirAll(name, mode.Perm()|0o700)
}

func (x *extractor) file(name string, mode fs.FileMode, r io.Reader) error {
	if err := x.mkdirs(name); err != nil {
		return err
	}
	out := name
	if x.overwrite {
		if st, err := x.root.Lstat(name); err == nil {
			if !st.Mode().IsRegular() {
				x.skipped++
				return nil
			}
			out = path.Join(path.Dir(name), tempName(path.Base(name)))
		}
	}
	f, err := openNoFollow(x.root, out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode.Perm())
	if errors.Is(err, ErrExists) {
		x.skipped++
		return nil
	}
	if err != nil {
		return err
	}
	if err := x.write(f, mode, r); err != nil {
		if out != name {
			_ = x.root.Remove(out)
		}
		return err
	}
	if out != name {
		if err := renameAt(x.root, out, x.root, name); err != nil {
			_ = x.root.Remove(out)
			return fdErr(err)
		}
	}
	x.chown(name)
	return nil
}

func (x *extractor) write(f *os.File, mode fs.FileMode, r io.Reader) error {
	if x.room >= 0 {
		r = io.LimitReader(r, x.room-x.bytes+1)
	}
	n, err := io.Copy(f, r)
	x.bytes += n
	if err == nil && x.room >= 0 && x.bytes > x.room {
		err = errNoSpace
	}
	if err == nil {
		err = f.Chmod(mode.Perm())
	}
	return errors.Join(err, f.Close())
}

func (x *extractor) symlink(name, target string) error {
	if filepath.IsAbs(target) || !filepath.IsLocal(path.Join(path.Dir(name), target)) {
		x.skipped++
		x.rep.Logf("skip link %s -> %s", name, target)
		return nil
	}
	if err := x.mkdirs(name); err != nil {
		return err
	}
	if st, err := x.root.Lstat(name); err == nil {
		if !x.overwrite || x.made[inode(st)] {
			x.skipped++
			return nil
		}
		if err := x.root.Remove(name); err != nil {
			return err
		}
	}
	if err := x.root.Symlink(target, name); err != nil {
		return err
	}
	if _, err := x.root.Stat(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return x.dropLink(name, target)
	}
	st, err := x.root.Lstat(name)
	if err != nil {
		return err
	}
	x.made[inode(st)] = true
	x.links = append(x.links, name)
	x.chown(name)
	return nil
}

func (x *extractor) dropLink(name, target string) error {
	x.skipped++
	x.rep.Logf("skip link %s -> %s", name, target)
	return x.root.Remove(name)
}

func (x *extractor) checkLinks() error {
	var errs []error
	for _, name := range x.links {
		target, err := x.root.Readlink(name)
		if err != nil {
			continue
		}
		_, err = x.root.Stat(name)
		if err == nil || errors.Is(err, fs.ErrNotExist) && !climbsBack(target) {
			continue
		}
		errs = append(errs, x.dropLink(name, target))
	}
	return errors.Join(errs...)
}

func climbsBack(target string) bool {
	below := false
	for part := range strings.SplitSeq(target, "/") {
		switch part {
		case "", ".":
		case "..":
			if below {
				return true
			}
		default:
			below = true
		}
	}
	return false
}

func inode(st fs.FileInfo) uint64 {
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		return sys.Ino
	}
	return 0
}

func (x *extractor) chown(name string) {
	if x.uid >= 0 {
		_ = x.root.Lchown(name, x.uid, x.gid)
	}
}

func (x *extractor) zip(f *os.File, size int64) error {
	zr, err := zip.NewReader(f, size)
	if err != nil {
		return err
	}
	for i, zf := range zr.File {
		if x.ctx.Err() != nil {
			return x.ctx.Err()
		}
		x.rep.Progress(min(99, i*100/max(1, len(zr.File))))
		name, ok := x.name(zf.Name)
		if !ok {
			if x.count > maxArchiveEntries {
				return fmt.Errorf("more than %d entries", maxArchiveEntries)
			}
			continue
		}
		mode := zf.Mode()
		switch {
		case mode.IsDir():
			err = x.dir(name, mode)
		case mode&fs.ModeSymlink != 0:
			var b []byte
			if b, err = readZip(zf, 4096); err == nil {
				err = x.symlink(name, string(b))
			}
		case mode.IsRegular() || mode.Type() == 0:
			var rc io.ReadCloser
			if rc, err = zf.Open(); err == nil {
				err = x.file(name, mode|0o600, rc)
				rc.Close()
			}
		default:
			x.skipped++
		}
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}

func readZip(zf *zip.File, limit int64) ([]byte, error) {
	rc, err := zf.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, limit))
}

func (x *extractor) tar(r io.Reader, format string) error {
	switch format {
	case "tar.gz":
		gz, err := gzip.NewReader(r)
		if err != nil {
			return err
		}
		defer func() { _ = gz.Close() }()
		r = gz
	case "tar.zst":
		zr, err := zstd.NewReader(r)
		if err != nil {
			return err
		}
		defer zr.Close()
		r = zr
	}
	tr := tar.NewReader(r)
	for {
		if x.ctx.Err() != nil {
			return x.ctx.Err()
		}
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		name, ok := x.name(h.Name)
		if !ok {
			if x.count > maxArchiveEntries {
				return fmt.Errorf("more than %d entries", maxArchiveEntries)
			}
			continue
		}
		mode := h.FileInfo().Mode()
		switch h.Typeflag {
		case tar.TypeDir:
			err = x.dir(name, mode)
		case tar.TypeReg:
			err = x.file(name, mode, tr)
		case tar.TypeSymlink:
			err = x.symlink(name, h.Linkname)
		default:
			x.skipped++
		}
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
}

func (s *Service) PrepareDownload(p string, sudo, panel bool) (string, fs.FileInfo, *os.File, error) {
	c, err := clean("path", p)
	if err != nil {
		return "", nil, nil, err
	}
	real := resolved(c)
	if err := s.checkRead(real, sudo, panel); err != nil {
		return "", nil, nil, err
	}
	if real == "/" {
		st, err := os.Lstat(real)
		return real, st, nil, err
	}
	r, name, err := openParent(real)
	if err != nil {
		return "", nil, nil, err
	}
	defer closeRoot(r)
	st, err := r.Lstat(name)
	if err != nil {
		return "", nil, nil, notExist(err)
	}
	if st.IsDir() {
		if s.policy.zone(real) == ZoneProtected {
			return "", nil, nil, ErrProtected
		}
		return real, st, nil, nil
	}
	f, st, err := openRegularAt(r, name)
	if errors.Is(err, ErrBinary) {
		return "", nil, nil, invalid("path", "not a regular file")
	}
	if err != nil {
		return "", nil, nil, err
	}
	return real, st, f, nil
}

func (s *Service) WriteTarGz(ctx context.Context, w io.Writer, dir string, sudo bool) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	_, err := s.walkSources(ctx, []string{dir}, sudo, func(name string, root *os.Root, rel string, info fs.FileInfo) error {
		return tarEntry(tw, name, root, rel, info, func(int64) {})
	})
	return errors.Join(err, tw.Close(), gz.Close())
}
