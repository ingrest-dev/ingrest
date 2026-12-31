package backups

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/klauspost/compress/zstd"
	"golang.org/x/sys/unix"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	archiveLayout   = "20060102T150405Z"
	archiveManifest = "manifest.json"
	cacheTagSig     = "Signature: 8a477f597d28d172789f06886806bc55"
)

var archiveSnapRe = regexp.MustCompile(`^\d{8}T\d{6}Z$`)

func validSnapshot(format, id string) bool {
	if format == FormatArchive {
		return archiveSnapRe.MatchString(id)
	}
	return snapshotRe.MatchString(id)
}

func snapDir(setID, snap string) string { return setID + "/" + snap + "/" }

type archiveSnap struct {
	ID       string
	Time     time.Time
	Size     int64
	Files    int
	Complete bool
	Objects  []string
}

func listArchive(ctx context.Context, st objStore, setID string) ([]archiveSnap, error) {
	objs, err := st.List(ctx, setID+"/")
	if err != nil {
		return nil, err
	}
	return groupArchive(objs, setID), nil
}

func groupArchive(objs []objInfo, setID string) []archiveSnap {
	by := map[string]*archiveSnap{}
	for _, o := range objs {
		rest, ok := strings.CutPrefix(o.Name, setID+"/")
		if !ok {
			continue
		}
		id, file, ok := strings.Cut(rest, "/")
		if !ok || !archiveSnapRe.MatchString(id) {
			continue
		}
		sn := by[id]
		if sn == nil {
			t, _ := time.Parse(archiveLayout, id)
			sn = &archiveSnap{ID: id, Time: t}
			by[id] = sn
		}
		sn.Objects = append(sn.Objects, o.Name)
		sn.Size += o.Size
		if file == archiveManifest {
			sn.Complete = true
		} else {
			sn.Files++
		}
	}
	out := make([]archiveSnap, 0, len(by))
	for _, sn := range by {
		out = append(out, *sn)
	}
	slices.SortFunc(out, func(a, b archiveSnap) int { return b.Time.Compare(a.Time) })
	return out
}

func readArchiveManifest(ctx context.Context, st objStore, setID, snap string, key *manifestKey) (*manifest, error) {
	rc, err := st.Open(ctx, snapDir(setID, snap)+archiveManifest)
	if errors.Is(err, errObjNotFound) {
		return nil, invalid("snapshot", "no such snapshot")
	}
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, maxManifest+1))
	if err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	if len(data) > maxManifest {
		return nil, fmt.Errorf("%w: manifest: larger than %d MiB", ErrDamaged, maxManifest>>20)
	}
	m, err := parseManifest(data, key)
	if err != nil {
		return nil, err
	}
	if err := m.check(); err != nil {
		return nil, err
	}
	if m.Items == nil {
		m.Items = []BackupItem{}
	}
	for i := range m.Items {
		m.Items[i].relabel(!m.unsigned, nil)
		m.Items[i].Outside = false
	}
	return m, nil
}

func (s *Service) archiveManifest(ctx context.Context, st objStore, setID, snap string) (*manifest, error) {
	m, err := readArchiveManifest(ctx, st, setID, snap, newManifestKey(s.deps.Box))
	if err != nil {
		return nil, err
	}
	return m, m.belongs(setID, snap)
}

func (s *Service) markItems(ctx context.Context, setID string, m *manifest) error {
	set, err := s.setRow(ctx, setID)
	if err != nil {
		return err
	}
	sp, err := setSpec(set)
	if err != nil {
		return err
	}
	rows, err := s.deps.Store.Q.ListPgInstances(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	instances := map[string]string{}
	for _, r := range rows {
		instances[r.ID] = r.Name
	}
	for i := range m.Items {
		it := &m.Items[i]
		if m.unsigned {
			it.relabel(false, instances)
		}
		_, ok := findSource(sp.Sources, it.Key)
		it.Outside = !ok
	}
	return nil
}

type excluder []string

func (e excluder) match(p string) bool {
	for _, pat := range e {
		pat = strings.TrimSuffix(pat, "/")
		switch {
		case strings.HasPrefix(pat, "/"):
			if ok, _ := path.Match(pat, p); ok {
				return true
			}
		case strings.Contains(pat, "/"):
			parts := strings.Split(strings.TrimPrefix(p, "/"), "/")
			for i := range parts {
				if ok, _ := path.Match(pat, strings.Join(parts[i:], "/")); ok {
					return true
				}
			}
		default:
			if ok, _ := path.Match(pat, path.Base(p)); ok {
				return true
			}
		}
	}
	return false
}

type tarStats struct {
	files   int64
	bytes   int64
	changed []string
	skipped []string
}

type tarSource struct {
	src  string
	name string
}

type fileID struct{ dev, ino uint64 }

func idOf(fi fs.FileInfo) (fileID, bool) {
	sys, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fileID{}, false
	}
	return fileID{dev: sys.Dev, ino: sys.Ino}, true
}

type hiddenFiles struct {
	key    fileID
	secret []byte
	paths  map[fileID]string
	live   map[fileID]bool
	names  map[string]bool
	hits   int
	left   []string
	own    []string
	roots  []string
	empty  []string
}

func (h *hiddenFiles) skip(tree sourceTree, p string, info fs.FileInfo, root bool) (bool, error) {
	if h == nil {
		return false, nil
	}
	id, ok := idOf(info)
	if !ok {
		return false, nil
	}
	whole := &h.roots
	switch {
	case info.Mode().IsRegular() && (id == h.key || tree.holds(p, info, h.secret)):
		h.hits++
	case h.live[id] || h.names[p] || root && h.insideLive(p):
		h.own, whole = append(h.own, p), &h.empty
	case h.paths[id] != "":
		h.left = append(h.left, p)
	default:
		return false, nil
	}
	if root {
		*whole = append(*whole, p)
	}
	if info.IsDir() {
		return true, filepath.SkipDir
	}
	return true, nil
}

func (h *hiddenFiles) insideLive(p string) bool {
	real, err := filepath.EvalSymlinks(filepath.Dir(p))
	if err != nil {
		return false
	}
	for d := real; ; d = filepath.Dir(d) {
		if fi, err := os.Stat(d); err == nil {
			if id, ok := idOf(fi); ok && h.live[id] {
				return true
			}
		}
		if d == filepath.Dir(d) {
			return false
		}
	}
}

func (h *hiddenFiles) summary() string {
	var parts []string
	if h.hits+len(h.left) > 0 {
		parts = append(parts, "the panel master key"+pathList(h.left))
	}
	if len(h.own) > 0 {
		parts = append(parts, "the panel database, tunnel, TLS and certificate keys ("+strings.Join(h.own, ", ")+")")
	}
	return strings.Join(parts, "; ")
}

func (s *Service) keyCopies(ctx context.Context) (*hiddenFiles, error) {
	fi, err := os.Stat(s.deps.MasterKey)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("the panel master key: %w", err)
	}
	key, ok := idOf(fi)
	if !ok {
		return nil, errors.New("the panel master key: no file identity")
	}
	secret, err := os.ReadFile(s.deps.MasterKey)
	if err != nil {
		return nil, fmt.Errorf("the panel master key: %w", err)
	}
	h := &hiddenFiles{key: key, secret: secret, paths: map[fileID]string{}, live: map[fileID]bool{}, names: map[string]bool{}}
	for _, p := range s.liveSecrets() {
		h.names[p] = true
		fi, err := os.Stat(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("a panel key: %w", err)
		}
		if id, ok := idOf(fi); ok {
			h.live[id] = true
		}
	}
	dirs, err := s.keyDirs(ctx)
	if err != nil {
		return nil, err
	}
	for _, d := range dirs {
		if fi, err := os.Stat(d); err == nil {
			if id, ok := idOf(fi); ok {
				h.paths[id] = d
			}
		}
	}
	return h, nil
}

func (s *Service) keyDirs(ctx context.Context) ([]string, error) {
	rows, err := s.deps.Store.Q.ListBackupStorages(ctx, store.LocalNode)
	if err != nil {
		return nil, fmt.Errorf("list storages: %w", err)
	}
	dirs := append([]string{s.backupsDir()}, s.restoreLeftovers()...)
	for _, r := range rows {
		if v, err := s.open(r); err == nil && v.kind == KindLocal && v.cfg.Path != "" {
			dirs = append(dirs, v.cfg.Path)
		}
	}
	return dirs, nil
}

func (s *Service) liveSecrets() []string {
	db := filepath.Join(s.deps.Data, "ingrest.db")
	out := []string{db, db + "-wal", db + "-shm", db + "-journal", filepath.Join(s.deps.Data, "updates")}
	for _, p := range s.deps.Secrets {
		if p != "" {
			out = append(out, filepath.Clean(p))
		}
	}
	return out
}

func (s *Service) restoreLeftovers() []string {
	db := filepath.Join(s.deps.Data, "ingrest.db")
	out := []string{filepath.Join(s.deps.Data, "restore")}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		out = append(out, db+suffix+preRestore, db+suffix+postRestore, db+restoreNew+suffix)
	}
	for _, p := range append([]string{filepath.Dir(s.deps.MasterKey)}, s.deps.Panel...) {
		out = append(out, p+preRestore, p+postRestore, p+restoreNew)
	}
	return out
}

func writeTar(ctx context.Context, w io.Writer, sources []tarSource, excl excluder, hide *hiddenFiles, st *tarStats) error {
	tw := tar.NewWriter(w)
	for _, s := range sources {
		if err := addTree(ctx, tw, s.src, s.name, excl, hide, st); err != nil {
			return err
		}
	}
	return tw.Close()
}

func addTree(ctx context.Context, tw *tar.Writer, root, name string, excl excluder, hide *hiddenFiles, st *tarStats) error {
	top, err := os.Lstat(root)
	if err != nil {
		return err
	}
	base := root
	if !top.IsDir() {
		base = filepath.Dir(root)
	}
	r, err := os.OpenRoot(base)
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	tree := sourceTree{root: r, base: base}
	visit := func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			if p == root {
				return err
			}
			if d != nil && d.IsDir() {
				st.skipped = append(st.skipped, p+": "+err.Error())
				return filepath.SkipDir
			}
			return st.skip(p, err)
		}
		if p != root && excl.match(p) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		entry := name
		if rel != "." {
			entry = path.Join(name, filepath.ToSlash(rel))
		}
		info, err := d.Info()
		if err != nil {
			return st.skip(p, err)
		}
		if skip, err := hide.skip(tree, p, info, p == root); skip {
			return err
		}
		link := ""
		if info.Mode()&fs.ModeSymlink != 0 {
			if link, err = tree.readlink(p); err != nil {
				return st.skip(p, err)
			}
		}
		if !info.Mode().IsRegular() && !info.IsDir() && info.Mode()&fs.ModeSymlink == 0 {
			return st.skip(p, errors.New("not a file, folder or link"))
		}
		h, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		h.Name = entry
		if info.IsDir() {
			h.Name += "/"
		}
		h.Uname, h.Gname = "", ""
		if sys, ok := info.Sys().(*syscall.Stat_t); ok {
			h.Uid, h.Gid = int(sys.Uid), int(sys.Gid)
		}
		h.Format = tar.FormatPAX
		if !info.Mode().IsRegular() {
			if err := tw.WriteHeader(h); err != nil {
				return err
			}
			if info.IsDir() && tree.cacheTagged(p) {
				if err := tree.addFile(tw, filepath.Join(p, "CACHEDIR.TAG"), entry+"/CACHEDIR.TAG", st); err != nil {
					return err
				}
				return filepath.SkipDir
			}
			return nil
		}
		return tree.copyFileInto(tw, p, info, h, st)
	}
	if !top.IsDir() {
		return visit(root, fs.FileInfoToDirEntry(top), nil)
	}
	return walkRoot(r, func(fp string, d fs.DirEntry, err error) error {
		p := root
		if fp != "." {
			p = filepath.Join(root, filepath.FromSlash(fp))
		}
		return visit(p, d, err)
	})
}

func walkRoot(r *os.Root, fn fs.WalkDirFunc) error {
	info, err := r.Lstat(".")
	if err != nil {
		err = fn(".", nil, err)
	} else {
		err = walkRootDir(r, ".", fs.FileInfoToDirEntry(info), fn)
	}
	if errors.Is(err, fs.SkipDir) || errors.Is(err, fs.SkipAll) {
		return nil
	}
	return err
}

func walkRootDir(r *os.Root, name string, d fs.DirEntry, fn fs.WalkDirFunc) error {
	if err := fn(name, d, nil); err != nil || !d.IsDir() {
		if errors.Is(err, fs.SkipDir) && d.IsDir() {
			err = nil
		}
		return err
	}
	ents, err := readRootDir(r, name)
	if err != nil {
		if err = fn(name, d, err); err != nil {
			if errors.Is(err, fs.SkipDir) {
				err = nil
			}
			return err
		}
	}
	for _, e := range ents {
		if err := walkRootDir(r, path.Join(name, e.Name()), e, fn); err != nil {
			if errors.Is(err, fs.SkipDir) {
				break
			}
			return err
		}
	}
	return nil
}

func readRootDir(r *os.Root, name string) ([]fs.DirEntry, error) {
	f, err := r.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	ents, err := f.ReadDir(-1)
	slices.SortFunc(ents, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return ents, err
}

func (st *tarStats) skip(p string, err error) error {
	st.skipped = append(st.skipped, p+": "+err.Error())
	return nil
}

type sourceTree struct {
	root *os.Root
	base string
}

var errSwapped = errors.New("replaced while it was read")

func (t sourceTree) open(p string, info fs.FileInfo) (*os.File, error) {
	rel, err := t.rel(p)
	if err != nil {
		return nil, err
	}
	f, err := t.root.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, err
	}
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() || !os.SameFile(fi, info) {
		f.Close()
		return nil, errSwapped
	}
	return f, nil
}

func (t sourceTree) holds(p string, info fs.FileInfo, content []byte) bool {
	if len(content) == 0 || info.Size() != int64(len(content)) {
		return false
	}
	f, err := t.open(p, info)
	if err != nil {
		return false
	}
	defer f.Close()
	got, err := io.ReadAll(io.LimitReader(f, info.Size()))
	return err == nil && bytes.Equal(got, content)
}

func (t sourceTree) rel(p string) (string, error) {
	rel, err := filepath.Rel(t.base, p)
	if err != nil || !filepath.IsLocal(rel) && rel != "." {
		return "", fmt.Errorf("%s is outside %s", p, t.base)
	}
	return rel, nil
}

func (t sourceTree) readlink(p string) (string, error) {
	rel, err := t.rel(p)
	if err != nil {
		return "", err
	}
	return t.root.Readlink(rel)
}

func (t sourceTree) cacheTagged(dir string) bool {
	rel, err := t.rel(filepath.Join(dir, "CACHEDIR.TAG"))
	if err != nil {
		return false
	}
	link, err := t.root.Lstat(rel)
	if err != nil || !link.Mode().IsRegular() {
		return false
	}
	f, err := t.root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !os.SameFile(fi, link) {
		return false
	}
	head := make([]byte, len(cacheTagSig))
	_, err = io.ReadFull(f, head)
	return err == nil && string(head) == cacheTagSig
}

func (t sourceTree) addFile(tw *tar.Writer, p, name string, st *tarStats) error {
	info, err := os.Lstat(p)
	if err != nil {
		return st.skip(p, err)
	}
	if !info.Mode().IsRegular() {
		return st.skip(p, errors.New("not a file"))
	}
	h, err := tar.FileInfoHeader(info, "")
	if err != nil {
		return err
	}
	h.Name, h.Uname, h.Gname, h.Format = name, "", "", tar.FormatPAX
	return t.copyFileInto(tw, p, info, h, st)
}

func (t sourceTree) copyFileInto(tw *tar.Writer, p string, info fs.FileInfo, h *tar.Header, st *tarStats) error {
	f, err := t.open(p, info)
	if err != nil {
		return st.skip(p, err)
	}
	defer f.Close()
	if err := tw.WriteHeader(h); err != nil {
		return err
	}
	n, err := io.Copy(tw, io.LimitReader(f, h.Size))
	if err != nil && !errors.Is(err, tar.ErrWriteTooLong) {
		return err
	}
	if n < h.Size {
		st.changed = append(st.changed, p)
		if _, err := io.CopyN(tw, zeros{}, h.Size-n); err != nil {
			return err
		}
	} else if fi, err := f.Stat(); err == nil && fi.Size() != h.Size {
		st.changed = append(st.changed, p)
	}
	st.files++
	st.bytes += h.Size
	return nil
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

type hashCount struct {
	h interface {
		io.Writer
		Sum([]byte) []byte
	}
	n      int64
	chunks chunkSums
}

func (c *hashCount) Write(p []byte) (int, error) {
	c.n += int64(len(p))
	_, _ = c.chunks.Write(p)
	return c.h.Write(p)
}

func zstdWriter(w io.Writer) (*zstd.Encoder, error) {
	return zstd.NewWriter(w, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithEncoderConcurrency(2))
}

func putStream(ctx context.Context, st objStore, name string, produce func(w io.Writer) error) (*hashCount, error) {
	pr, pw := io.Pipe()
	hc := &hashCount{h: sha256.New()}
	done := make(chan struct{})
	go func() {
		defer close(done)
		zw, err := zstdWriter(pw)
		if err == nil {
			err = produce(zw)
			if cerr := zw.Close(); err == nil {
				err = cerr
			}
		}
		pw.CloseWithError(err)
	}()
	err := st.Put(ctx, name, io.TeeReader(pr, hc))
	pr.CloseWithError(errors.New("upload ended"))
	<-done
	if err != nil {
		return nil, err
	}
	return hc, nil
}

func stripRoot(p string) string { return strings.TrimPrefix(filepath.ToSlash(filepath.Clean(p)), "/") }

func uniqueFile(base string, used map[string]bool) string {
	name := base
	for i := 2; used[name]; i++ {
		ext := ""
		stem := base
		for _, e := range []string{".tar.zst", ".sql.zst"} {
			if strings.HasSuffix(base, e) {
				ext, stem = e, strings.TrimSuffix(base, e)
			}
		}
		name = fmt.Sprintf("%s-%d%s", stem, i, ext)
	}
	used[name] = true
	return name
}

func archiveFileName(it BackupItem, used map[string]bool) string {
	switch it.Kind {
	case SourcePG:
		inst, db, _ := strings.Cut(it.Label, "/")
		return uniqueFile("postgres/"+downloadName(inst)+"/"+downloadName(db)+".sql.zst", used)
	case SourceVolume:
		return uniqueFile("volumes/"+downloadName(it.Label)+".tar.zst", used)
	case SourcePath:
		return uniqueFile("paths/"+downloadName(strings.ReplaceAll(stripRoot(it.Label), "/", "_"))+".tar.zst", used)
	}
	return uniqueFile("panel.tar.zst", used)
}

func (s *Service) itemTar(it BackupItem) []tarSource {
	switch it.Kind {
	case SourceVolume:
		return []tarSource{{src: it.Paths[0], name: "."}}
	case SourcePanel:
		out := []tarSource{{src: it.Paths[0], name: stripRoot(filepath.Join(s.deps.Data, "ingrest.db"))}}
		for _, p := range it.Paths[1:] {
			out = append(out, tarSource{src: p, name: stripRoot(p)})
		}
		return out
	}
	return []tarSource{{src: it.Paths[0], name: stripRoot(it.Paths[0])}}
}

func (s *Service) archiveTo(ctx context.Context, log Logger, set db.BackupSet, sp BackupSetSpec, st *staged, t target, started time.Time) (targetOutcome, error) {
	var out targetOutcome
	snap, err := freeSnapshot(ctx, t.obj, set.ID, started)
	if err != nil {
		return out, err
	}
	dir := snapDir(set.ID, snap)
	store.LogErr("record the archive repository", s.deps.Store.Q.InsertBackupRepo(ctx, db.InsertBackupRepoParams{SetID: set.ID, StorageID: t.view.id, InitializedAt: store.Now()}))
	m := manifest{Set: set.Name, Created: started.UTC(), Sources: sp.Sources, Items: slices.Clone(st.items), SetID: set.ID, Snapshot: snap, Digests: &manifestDigests{Chunk: digestChunk, Files: map[string]string{}}}
	unpause := s.pauseFor(ctx, log, st.pause, &out, t.view.name+": the archive was written with running containers: ")
	cleanup := func() {
		bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
		defer cancel()
		if objs, err := t.obj.List(bg, dir); err == nil && len(objs) > 0 {
			names := make([]string, 0, len(objs))
			for _, o := range objs {
				names = append(names, o.Name)
			}
			_ = t.obj.Remove(bg, names)
		}
	}
	used := map[string]bool{}
	var stats tarStats
	excl := excluder(sp.Excludes)
	var hide *hiddenFiles
	if !keepsKey(t.view) {
		if hide, err = s.keyCopies(ctx); err != nil {
			return out, err
		}
	}
	for i, it := range m.Items {
		file := archiveFileName(it, used)
		log.Logf("Writing %s", file)
		hc, err := putStream(ctx, t.obj, dir+file, func(w io.Writer) error {
			if it.Kind == SourcePG {
				f, err := os.Open(it.Paths[0])
				if err != nil {
					return err
				}
				defer f.Close()
				n, err := io.Copy(w, f)
				stats.files++
				stats.bytes += n
				return err
			}
			return writeTar(ctx, w, s.itemTar(it), excl, hide, &stats)
		})
		if err != nil {
			if unpause != nil {
				unpause()
			}
			cleanup()
			return out, fmt.Errorf("%s: %w", file, err)
		}
		m.Items[i].File, m.Items[i].Size, m.Items[i].SHA256 = file, hc.n, hex.EncodeToString(hc.h.Sum(nil))
		m.Digests.Files[file] = hc.chunks.encoded()
		out.sum.DataAdded += hc.n
	}
	if unpause != nil {
		unpause()
	}
	raw, err := newManifestKey(s.deps.Box).seal(m)
	if err == nil {
		err = t.obj.Put(ctx, dir+archiveManifest, bytes.NewReader(raw))
	}
	if err != nil {
		cleanup()
		return out, fmt.Errorf("manifest: %w", err)
	}
	out.sum.SnapshotID, out.sum.TotalBytes, out.sum.TotalFiles = snap, stats.bytes, stats.files
	if hide != nil && hide.hits+len(hide.left)+len(hide.own) > 0 {
		msg := t.view.name + ": left out " + hide.summary() + ": archive sets keep them only on local or encrypted rclone storages"
		log.Logf("%s", msg)
		out.warnings = append(out.warnings, msg)
		if len(hide.roots) > 0 {
			out.incomplete = append(out.incomplete, t.view.name+": nothing of "+strings.Join(hide.roots, ", ")+" was written")
		}
		if len(hide.empty) > 0 {
			out.retention = t.view.name + ": nothing of " + strings.Join(hide.empty, ", ") + " was written: take it out of the set or choose a storage that may keep panel keys"
		}
	}
	for _, p := range stats.skipped {
		out.warnings = append(out.warnings, "skipped "+p)
	}
	if len(stats.changed) > 0 {
		out.warnings = append(out.warnings, fmt.Sprintf("%d file(s) changed while they were read: %s", len(stats.changed), strings.Join(stats.changed[:min(5, len(stats.changed))], ", ")))
	}
	if len(stats.skipped) > 0 {
		out.incomplete = append(out.incomplete, fmt.Sprintf("%s: %d file(s) could not be read", t.view.name, len(stats.skipped)))
	}
	log.Logf("Snapshot %s: %s read, %s written", snap, fsutil.HumanBytes(stats.bytes), fsutil.HumanBytes(out.sum.DataAdded))
	switch {
	case len(st.missing) > 0 || len(out.incomplete) > 0:
		log.Logf("Retention skipped: the snapshot is incomplete")
	case out.retention != "" && stats.files == 0:
		log.Logf("Retention skipped: the snapshot is empty")
	default:
		log.Logf("Applying retention")
		if err := s.archiveRetention(ctx, log, t.obj, set.ID, sp.Keep, snap); err != nil {
			log.Logf("warning: retention: %v", err)
			out.retention = strings.TrimPrefix(out.retention+"\n"+t.view.name+": retention: "+err.Error(), "\n")
		}
	}
	s.archiveStats(ctx, log, set.ID, t)
	s.refreshQuota(ctx, t.view)
	s.refreshProtection(ctx, t.view, false)
	return out, nil
}

func freeSnapshot(ctx context.Context, st objStore, setID string, at time.Time) (string, error) {
	snaps, err := listArchive(ctx, st, setID)
	if err != nil {
		return "", err
	}
	at = at.UTC().Truncate(time.Second)
	for slices.ContainsFunc(snaps, func(sn archiveSnap) bool { return sn.ID == at.Format(archiveLayout) }) {
		at = at.Add(time.Second)
	}
	return at.Format(archiveLayout), nil
}

func keepByPolicy(snaps []archiveSnap, k BackupKeep) map[string]bool {
	keep := map[string]bool{}
	for _, p := range []struct {
		n   int
		key func(time.Time) string
	}{
		{k.Hourly, func(t time.Time) string { return t.Format("2006010215") }},
		{k.Daily, func(t time.Time) string { return t.Format("20060102") }},
		{k.Weekly, func(t time.Time) string { y, w := t.ISOWeek(); return fmt.Sprintf("%d-%02d", y, w) }},
		{k.Monthly, func(t time.Time) string { return t.Format("200601") }},
		{k.Yearly, func(t time.Time) string { return t.Format("2006") }},
	} {
		if p.n <= 0 {
			continue
		}
		seen := map[string]bool{}
		for _, sn := range snaps {
			key := p.key(sn.Time.Local())
			if seen[key] {
				continue
			}
			if len(seen) >= p.n {
				break
			}
			seen[key] = true
			keep[sn.ID] = true
		}
	}
	return keep
}

func (s *Service) archiveRetention(ctx context.Context, log Logger, st objStore, setID string, k BackupKeep, current string) error {
	snaps, err := listArchive(ctx, st, setID)
	if err != nil {
		return err
	}
	var complete []archiveSnap
	for _, sn := range snaps {
		if sn.Complete {
			complete = append(complete, sn)
		}
	}
	keep := keepByPolicy(complete, k)
	keep[current] = true
	var drop []string
	removed := 0
	for _, sn := range snaps {
		stale := !sn.Complete && time.Since(sn.Time) > 24*time.Hour
		if keep[sn.ID] || !sn.Complete && !stale {
			continue
		}
		drop = append(drop, sn.Objects...)
		removed++
	}
	if len(drop) == 0 {
		return nil
	}
	log.Logf("Removing %d old snapshot(s)", removed)
	return st.Remove(ctx, drop)
}

func (s *Service) archiveStats(ctx context.Context, log Logger, setID string, t target) {
	snaps, err := listArchive(ctx, t.obj, setID)
	if err != nil {
		log.Logf("warning: list snapshots: %v", err)
		return
	}
	var n, size, latest int64
	for _, sn := range snaps {
		if !sn.Complete {
			continue
		}
		if n == 0 {
			latest = sn.Size
		}
		n++
		size += sn.Size
	}
	store.LogErr("record archive stats", s.deps.Store.Q.SetBackupRepoStats(ctx, db.SetBackupRepoStatsParams{Snapshots: n, Size: size, RawSize: latest, SetID: setID, StorageID: t.view.id}))
}

func (s *Service) archiveCheck(ctx context.Context, log Logger, setID string, t target) error {
	objs, err := t.obj.List(ctx, setID+"/")
	if err != nil {
		return err
	}
	snaps := groupArchive(objs, setID)
	sizes := map[string]int64{}
	for _, o := range objs {
		sizes[o.Name] = o.Size
	}
	checked := 0
	for _, sn := range snaps {
		if !sn.Complete {
			continue
		}
		m, err := s.archiveManifest(ctx, t.obj, setID, sn.ID)
		if err != nil {
			return fmt.Errorf("snapshot %s: %w", sn.ID, err)
		}
		for _, it := range m.Items {
			got, ok := sizes[snapDir(setID, sn.ID)+it.File]
			switch {
			case !ok:
				return fmt.Errorf("snapshot %s: %s is missing", sn.ID, it.File)
			case got != it.Size:
				return fmt.Errorf("snapshot %s: %s has %d bytes, the manifest says %d", sn.ID, it.File, got, it.Size)
			}
		}
		checked++
	}
	log.Logf("Checked %d snapshot(s): every file is present with its size", checked)
	return nil
}

type readCheck struct {
	files int
	bytes int64
}

func checkItem(ctx context.Context, st objStore, setID, snap string, it BackupItem) (readCheck, error) {
	var rc readCheck
	r, err := openObject(ctx, st, setID, snap, it)
	if err != nil {
		return rc, err
	}
	defer r.Close()
	h := sha256.New()
	raw := io.TeeReader(r, h)
	zr, err := zstd.NewReader(raw, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return rc, err
	}
	defer zr.Close()
	if it.Kind == SourcePG {
		head := make([]byte, 4096)
		n, err := io.ReadFull(zr, head)
		if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
			return rc, fmt.Errorf("%s: %w", it.File, err)
		}
		if !bytes.Contains(head[:n], []byte("PostgreSQL database dump")) {
			return rc, fmt.Errorf("%s: not a pg_dump SQL file", it.File)
		}
		m, err := io.Copy(io.Discard, zr)
		if err != nil {
			return rc, fmt.Errorf("%s: %w", it.File, err)
		}
		rc.files, rc.bytes = 1, int64(n)+m
	} else {
		tr := tar.NewReader(zr)
		for {
			hd, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return rc, fmt.Errorf("%s: %w", it.File, err)
			}
			n, err := io.CopyN(io.Discard, tr, hd.Size)
			if err != nil {
				return rc, fmt.Errorf("%s: %s: %w", it.File, hd.Name, err)
			}
			rc.files++
			rc.bytes += n
		}
	}
	if _, err := io.Copy(io.Discard, zr); err != nil {
		return rc, fmt.Errorf("%s: %w", it.File, err)
	}
	if _, err := io.Copy(io.Discard, raw); err != nil {
		return rc, err
	}
	if sum := hex.EncodeToString(h.Sum(nil)); it.SHA256 != "" && sum != it.SHA256 {
		return rc, fmt.Errorf("%s: SHA-256 %s, the manifest says %s", it.File, sum, it.SHA256)
	}
	return rc, nil
}

func (s *Service) archiveVerify(ctx context.Context, log Logger, setID string, t target) (string, error) {
	snaps, err := listArchive(ctx, t.obj, setID)
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(snaps, func(sn archiveSnap) bool { return sn.Complete })
	if i < 0 {
		return "", errors.New("no snapshots yet")
	}
	snap := snaps[i].ID
	m, err := s.archiveManifest(ctx, t.obj, setID, snap)
	if err != nil {
		return "", err
	}
	for _, src := range m.Sources {
		key := sourceKey(src)
		if !src.Optional && !slices.ContainsFunc(m.Items, func(it BackupItem) bool { return it.Key == key }) {
			return "", fmt.Errorf("%s is not in the snapshot", key)
		}
	}
	log.Logf("Reading snapshot %s and checking every file against its SHA-256", snap)
	for _, it := range m.Items {
		rc, err := checkItem(ctx, t.obj, setID, snap, it)
		if err != nil {
			return "", err
		}
		log.Logf("%s: %d entries, %s", it.File, rc.files, fsutil.HumanBytes(rc.bytes))
	}
	log.Logf("Verified %d item(s)", len(m.Items))
	return snap, nil
}

func (s *Service) archiveSnapshots(ctx context.Context, t target, setID, storageID string) ([]BackupSnapshot, error) {
	snaps, err := listArchive(ctx, t.obj, setID)
	if err != nil {
		return nil, err
	}
	verified := ""
	if rp, err := s.deps.Store.Q.GetBackupRepo(ctx, db.GetBackupRepoParams{SetID: setID, StorageID: storageID}); err == nil {
		verified = rp.VerifiedSnapshot
	}
	out := make([]BackupSnapshot, 0, len(snaps))
	for _, sn := range snaps {
		if !sn.Complete {
			continue
		}
		out = append(out, BackupSnapshot{ID: sn.ID, ShortID: sn.ID, Time: sn.Time, StorageID: storageID, Tags: []string{}, Paths: []string{}, Added: sn.Size, Total: sn.Size, Files: int64(sn.Files), Verified: verified == sn.ID})
	}
	return out, nil
}

func openItem(ctx context.Context, st objStore, setID, snap string, it BackupItem) (io.ReadCloser, error) {
	r, err := openObject(ctx, st, setID, snap, it)
	if err != nil {
		return nil, err
	}
	zr, err := zstd.NewReader(r, zstd.WithDecoderConcurrency(1))
	if err != nil {
		r.Close()
		return nil, err
	}
	return struct {
		io.Reader
		io.Closer
	}{zr, closers{zr.IOReadCloser(), r}}, nil
}

func mkdirsIn(root *os.Root, dir string) error {
	cur := ""
	for part := range strings.SplitSeq(dir, "/") {
		cur = path.Join(cur, part)
		err := root.Mkdir(cur, 0o755)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return err
		}
		if err := root.Chmod(cur, 0o755); err != nil {
			return err
		}
	}
	return nil
}

type closers []io.Closer

func (c closers) Close() error {
	var errs []error
	for _, x := range c {
		errs = append(errs, x.Close())
	}
	return errors.Join(errs...)
}

func extractTar(ctx context.Context, r io.Reader, rootDir, strip string, allow []string, log Logger) error {
	return extractKeeping(ctx, r, rootDir, strip, allow, nil, log)
}

func extractKeeping(ctx context.Context, r io.Reader, rootDir, strip string, allow []string, keep keepSet, log Logger) error {
	return extractWith(ctx, r, rootDir, extractOpts{strip: strip, allow: allow, keep: keep, log: log})
}

type extractOpts struct {
	strip  string
	allow  []string
	pick   []string
	picked map[string]bool
	keep   keepSet
	before func() error
	enter  func(pick string) error
	log    Logger

	untrusted bool
}

func (o *extractOpts) pickOf(name string) (string, bool) {
	for _, p := range o.pick {
		if name == p || strings.HasPrefix(name, p+"/") {
			return p, true
		}
	}
	return "", false
}

func (o *extractOpts) skip(root *os.Root, name string, dir bool) bool {
	if o.pick == nil {
		return false
	}
	if p, ok := o.pickOf(name); ok {
		if o.picked != nil {
			o.picked[p] = true
		}
		return false
	}
	if !dir || name == "" || !slices.ContainsFunc(o.pick, func(p string) bool { return strings.HasPrefix(p, name+"/") }) {
		return true
	}
	_, err := root.Lstat(name)
	return !errors.Is(err, fs.ErrNotExist)
}

func extractWith(ctx context.Context, r io.Reader, rootDir string, o extractOpts) error {
	if err := os.MkdirAll(rootDir, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return extractIn(ctx, r, root, o)
}

func extractIn(ctx context.Context, r io.Reader, root *os.Root, o extractOpts) error {
	strip, allow, keep, log := o.strip, o.allow, o.keep, o.log
	begun := o.before == nil
	begin := func() error {
		if begun {
			return nil
		}
		begun = true
		return o.before()
	}
	tr := tar.NewReader(r)
	type dirTime struct {
		name string
		t    time.Time
	}
	var dirs []dirTime
	links := map[string]bool{}
	made := map[string]bool{}
	entered := map[string]bool{}
	var held []string
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		name := strings.TrimSuffix(path.Clean(h.Name), "/")
		if !underAny(name, allow) {
			return fmt.Errorf("entry %q is outside the item", h.Name)
		}
		if strip != "" {
			rest, ok := strings.CutPrefix(name, strip)
			if !ok || rest != "" && !strings.HasPrefix(rest, "/") {
				continue
			}
			name = strings.TrimPrefix(rest, "/")
		}
		if name == "." {
			name = ""
		}
		if o.skip(root, name, h.Typeflag == tar.TypeDir) {
			continue
		}
		if name == "" {
			if h.Typeflag != tar.TypeDir {
				return fmt.Errorf("%s is not a folder in the archive", h.Name)
			}
			if err := begin(); err != nil {
				return err
			}
			if kept, _ := keptIn(root, ".", keep); !kept {
				_ = root.Lchown(".", h.Uid, h.Gid)
				_ = root.Chmod(".", h.FileInfo().Mode().Perm())
				setXattrs(root, ".", h.PAXRecords, log, o.untrusted)
				dirs = append(dirs, dirTime{".", h.ModTime})
			}
			continue
		}
		if !safeEntry(name) {
			return fmt.Errorf("unsafe entry %q in the archive", h.Name)
		}
		if viaLink(links, path.Dir(name)) || links[name] && h.Typeflag == tar.TypeDir {
			return fmt.Errorf("entry %q goes through a link in the archive", h.Name)
		}
		if err := begin(); err != nil {
			return err
		}
		if p, ok := o.pickOf(name); ok && o.enter != nil && !entered[p] {
			entered[p] = true
			if err := o.enter(p); err != nil {
				return err
			}
		}
		if len(held) > 0 && underAny(name, held) {
			continue
		}
		if d := path.Dir(name); d != "." && !made[d] {
			if err := mkdirsIn(root, d); err != nil {
				return err
			}
			made[d] = true
		}
		if kept, whole := keptIn(root, name, keep); kept {
			if whole {
				held = append(held, name)
			}
			if log != nil && (whole || h.Typeflag != tar.TypeDir) {
				log.Logf("Kept the live %s", name)
			}
			continue
		}
		fm := h.FileInfo().Mode()
		mode := fm.Perm() | fm&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky)
		if o.untrusted && h.Typeflag == tar.TypeReg {
			mode = untrustedMode(mode)
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if fi, err := root.Lstat(name); err == nil && !fi.IsDir() {
				if err := root.Remove(name); err != nil {
					return err
				}
			}
			if err := root.Mkdir(name, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
				return err
			}
			dirs = append(dirs, dirTime{name, h.ModTime})
		case tar.TypeSymlink:
			_ = root.RemoveAll(name)
			if err := root.Symlink(h.Linkname, name); err != nil {
				return err
			}
			links[name] = true
		case tar.TypeReg:
			_ = root.Remove(name)
			delete(links, name)
			f, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC|os.O_EXCL, 0o600)
			if err != nil {
				return err
			}
			_, err = io.CopyN(f, tr, h.Size)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
			_ = root.Chtimes(name, h.ModTime, h.ModTime)
		default:
			if log != nil {
				log.Logf("warning: skipped %s: unsupported entry type", h.Name)
			}
			continue
		}
		if err := root.Lchown(name, h.Uid, h.Gid); err != nil {
			if !errors.Is(err, fs.ErrPermission) && !errors.Is(err, syscall.EPERM) {
				return err
			}
			mode &^= fs.ModeSetuid | fs.ModeSetgid
		}
		if h.Typeflag != tar.TypeSymlink {
			_ = root.Chmod(name, mode)
			setXattrs(root, name, h.PAXRecords, log, o.untrusted)
		}
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		if viaLink(links, dirs[i].name) {
			continue
		}
		if fi, err := root.Lstat(dirs[i].name); err == nil && fi.IsDir() {
			_ = root.Chtimes(dirs[i].name, dirs[i].t, dirs[i].t)
		}
	}
	return nil
}

func keptIn(root *os.Root, name string, keep keepSet) (kept, whole bool) {
	if len(keep) == 0 {
		return false, false
	}
	fi, err := root.Lstat(name)
	if err != nil {
		return false, false
	}
	id, ok := idOf(fi)
	if !ok {
		return false, false
	}
	whole, kept = keep[id]
	return kept, whole
}

const xattrPAX = "SCHILY.xattr."

func setXattrs(root *os.Root, name string, pax map[string]string, log Logger, untrusted bool) {
	var attrs []string
	for k := range pax {
		if a, ok := strings.CutPrefix(k, xattrPAX); ok && (!untrusted || !untrustedXattr(a)) {
			attrs = append(attrs, a)
		}
	}
	if len(attrs) == 0 {
		return
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return
	}
	defer f.Close()
	slices.Sort(attrs)
	for _, a := range attrs {
		if err := unix.Fsetxattr(int(f.Fd()), a, []byte(pax[xattrPAX+a]), 0); err != nil && log != nil {
			log.Logf("warning: %s: extended attribute %s: %v", name, a, err)
		}
	}
}

func viaLink(links map[string]bool, name string) bool {
	for d := name; d != "."; d = path.Dir(d) {
		if links[d] {
			return true
		}
	}
	return false
}

var errUnchanged = errors.New("nothing was changed")

func underAny(name string, roots []string) bool {
	if roots == nil {
		return true
	}
	return slices.ContainsFunc(roots, func(r string) bool { return name == r || strings.HasPrefix(name, r+"/") })
}

func safeEntry(name string) bool {
	if name == "" || strings.ContainsRune(name, 0) {
		return false
	}
	for part := range strings.SplitSeq(name, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func pathList(dirs []string) string {
	if len(dirs) == 0 {
		return ""
	}
	return " and what holds copies of it (" + strings.Join(dirs, ", ") + ")"
}

type keepSet map[fileID]bool

func (k keepSet) has(id fileID) bool {
	_, ok := k[id]
	return ok
}

func (k keepSet) add(more keepSet) {
	for id, whole := range more {
		k[id] = k[id] || whole
	}
}

func (s *Service) keepLive(ctx context.Context, t target, lives ...string) (keepSet, error) {
	keep := keyChain(s.deps.MasterKey)
	paths, err := s.keyDirs(ctx)
	if err != nil {
		return nil, err
	}
	if t.obj != nil && !keepsKey(t.view) {
		paths = append(paths, s.liveSecrets()...)
	}
	if keep == nil {
		keep = keepSet{}
	}
	for _, p := range paths {
		if !slices.ContainsFunc(lives, func(live string) bool { return fsutil.Within(resolved(p), resolved(live)) }) {
			keep.add(keyChain(p))
		}
	}
	return keep, nil
}

func keyChain(key string) keepSet {
	real, err := filepath.EvalSymlinks(key)
	if err != nil {
		return nil
	}
	out := keepSet{}
	for d := real; ; d = filepath.Dir(d) {
		if fi, err := os.Stat(d); err == nil {
			if id, ok := idOf(fi); ok {
				out[id] = d == real
			}
		}
		if d == filepath.Dir(d) {
			return out
		}
	}
}

func clearDir(dir string, keep keepSet) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return clearIn(root, ".", keep)
}

func clearIn(root *os.Root, dir string, keep keepSet) error {
	f, err := root.Open(dir)
	if err != nil {
		return err
	}
	ents, err := f.ReadDir(-1)
	_ = f.Close()
	if err != nil {
		return err
	}
	for _, e := range ents {
		name := path.Join(dir, e.Name())
		if fi, err := root.Lstat(name); err == nil && fi.Mode()&fs.ModeSymlink == 0 {
			if id, ok := idOf(fi); ok && keep.has(id) {
				if fi.IsDir() && !keep[id] {
					if err := clearIn(root, name, keep); err != nil {
						return err
					}
				}
				continue
			}
		}
		if err := root.RemoveAll(name); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) extractItem(ctx context.Context, log Logger, t target, setID, snap string, it BackupItem, rootDir string, allow []string) error {
	r, err := openItem(ctx, t.obj, setID, snap, it)
	if err != nil {
		return err
	}
	defer r.Close()
	return extractTar(ctx, r, rootDir, "", allow, log)
}

func (s *Service) itemToFile(ctx context.Context, t target, setID, snap string, it BackupItem, dst string) error {
	r, err := openItem(ctx, t.obj, setID, snap, it)
	if err != nil {
		return err
	}
	defer r.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	return errors.Join(err, f.Close())
}

func (s *Service) archiveIntoDir(ctx context.Context, log Logger, t target, setID, snap string, items []BackupItem, subs map[string][]string, root *os.Root) error {
	var missing []string
	for _, it := range items {
		log.Logf("Extracting %s", it.File)
		lost, err := s.archiveItemIn(ctx, log, t, setID, snap, it, subs[it.Key], root)
		if err != nil {
			return fmt.Errorf("%s: %w", it.Label, err)
		}
		if len(lost) > 0 {
			missing = append(missing, it.Label+": "+strings.Join(lost, ", "))
		}
	}
	return notInSnapshot(missing)
}

func notInSnapshot(missing []string) error {
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("%w: %s", errNotInSnapshot, strings.Join(missing, "; "))
}

func itemLayout(it BackupItem) string {
	switch it.Kind {
	case SourcePG:
		return strings.TrimSuffix(it.File, ".zst")
	case SourceVolume:
		return "volumes/" + downloadName(it.Label)
	case SourcePanel:
		return ""
	}
	return stripRoot(it.Paths[0])
}

func filesTarget(archive bool, dir string, it BackupItem) string {
	switch {
	case archive:
		return filepath.Join(dir, filepath.FromSlash(itemLayout(it)))
	case it.Kind == SourcePanel || len(it.Paths) == 0:
		return dir
	}
	return filepath.Join(dir, stripRoot(it.Paths[0]))
}

func (s *Service) archiveItemIn(ctx context.Context, log Logger, t target, setID, snap string, it BackupItem, subs []string, root *os.Root) ([]string, error) {
	r, err := openItem(ctx, t.obj, setID, snap, it)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	if it.Kind == SourcePG {
		name := itemLayout(it)
		if err := root.MkdirAll(path.Dir(name), 0o700); err != nil {
			return nil, err
		}
		f, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return nil, err
		}
		_, err = io.Copy(f, r)
		return nil, errors.Join(err, f.Close())
	}
	sub := root
	if it.Kind == SourceVolume {
		name := itemLayout(it)
		if err := root.MkdirAll(name, 0o700); err != nil {
			return nil, err
		}
		if sub, err = root.OpenRoot(name); err != nil {
			return nil, err
		}
		defer func() { _ = sub.Close() }()
	}
	o := extractOpts{log: log}
	if len(subs) > 0 {
		o.picked = map[string]bool{}
		for _, p := range subs {
			o.pick = append(o.pick, itemSpot(it, "").sub(p).tar)
		}
	}
	if err := extractIn(ctx, r, sub, o); err != nil {
		return nil, err
	}
	var missing []string
	for i, p := range o.pick {
		if !o.picked[p] {
			missing = append(missing, subs[i])
		}
	}
	return missing, nil
}

func (s *Service) archiveSubDownload(set db.BackupSet, sp BackupSetSpec, storageID, snapshot string, it BackupItem, sub string, at time.Time) *Download {
	root := downloadName(path.Base(sub))
	return &Download{Name: root + "-" + snapshot + ".tar.gz", run: func(ctx context.Context, w io.Writer) error {
		ctx, release, err := s.holdIDs(ctx, []string{storageID}, 0, nil)
		if err != nil {
			return err
		}
		defer release()
		t, err := s.targetOf(ctx, set, sp, storageID, at)
		defer t.close()
		if err != nil {
			return err
		}
		r, err := openItem(ctx, t.obj, set.ID, snapshot, it)
		if err != nil {
			return err
		}
		defer r.Close()
		zw := gzip.NewWriter(w)
		tw := tar.NewWriter(zw)
		matched, err := copyTarUnder(tar.NewReader(r), tw, itemSpot(it, "").sub(sub).tar, root)
		if err == nil && !matched {
			err = fmt.Errorf("%s is not in the snapshot: %w", sub, errNotInSnapshot)
		}
		return errors.Join(err, tw.Close(), zw.Close())
	}}
}

func (s *Service) archiveDownload(set db.BackupSet, sp BackupSetSpec, storageID, snapshot string, it BackupItem, at time.Time) *Download {
	base := path.Base(it.File)
	ext := ".tar.zst"
	if strings.HasSuffix(base, ".sql.zst") {
		ext = ".sql.zst"
	}
	label := it.Label
	if it.Kind == SourcePath {
		label = path.Base(label)
	}
	name := downloadName(strings.ReplaceAll(label, "/", "-")) + "-" + snapshot + ext
	return &Download{Name: name, File: true, Size: it.Size, run: func(ctx context.Context, w io.Writer) error {
		ctx, release, err := s.holdIDs(ctx, []string{storageID}, 0, nil)
		if err != nil {
			return err
		}
		defer release()
		t, err := s.targetOf(ctx, set, sp, storageID, at)
		defer t.close()
		if err != nil {
			return err
		}
		r, err := openObject(ctx, t.obj, set.ID, snapshot, it)
		if err != nil {
			return err
		}
		defer r.Close()
		_, err = io.Copy(w, r)
		return err
	}}
}
