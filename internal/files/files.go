package files

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	maxScan      = 100000
	DefaultPage  = 100
	maxItemCount = 1000
	maxRead      = 2 << 20
	tailRead     = 256 << 10
	MaxWrite     = 8 << 20
	maxSearch    = 500
	searchBudget = 200000
)

type FileEntry struct {
	Name    string    `json:"name"`
	Path    string    `json:"path"`
	Type    string    `json:"type" enum:"file,dir,symlink,other"`
	Size    int64     `json:"size"`
	Items   *int      `json:"items,omitempty" doc:"Directory entry count, capped at 1000"`
	Mode    string    `json:"mode" example:"drwxr-xr-x"`
	Perm    string    `json:"perm" example:"0755"`
	Owner   string    `json:"owner"`
	Group   string    `json:"group"`
	UID     int       `json:"uid"`
	GID     int       `json:"gid"`
	ModTime time.Time `json:"mtime"`
	Link    string    `json:"link,omitempty" doc:"Symlink target"`
	LinkDir bool      `json:"link_dir,omitempty" doc:"The symlink points to a directory"`
	Tag     string    `json:"tag,omitempty" enum:"ingrest,protected,secrets"`
	Usage   *DirUsage `json:"usage,omitempty" doc:"Last computed size of a directory, from computeDirUsage; kept in memory until the panel restarts"`
}

type FileListing struct {
	Path      string      `json:"path"`
	Zone      Zone        `json:"zone" enum:"free,sudo,readonly,protected"`
	Entries   []FileEntry `json:"entries"`
	Total     int         `json:"total" doc:"Entries matching q in the directory, across all pages"`
	Offset    int         `json:"offset"`
	Limit     int         `json:"limit"`
	Truncated bool        `json:"truncated" doc:"The directory holds more than 100000 entries; only the first ones were sorted and paged"`
}

type ListOptions struct {
	Query  string
	Offset int
	Limit  int
}

type FileContent struct {
	Path      string    `json:"path"`
	Content   string    `json:"content"`
	Size      int64     `json:"size"`
	Mode      string    `json:"mode"`
	Owner     string    `json:"owner"`
	Group     string    `json:"group"`
	ModTime   time.Time `json:"mtime"`
	Hash      string    `json:"hash,omitempty" doc:"sha256 of the content; pass it back as base when saving"`
	Binary    bool      `json:"binary"`
	Truncated bool      `json:"truncated" doc:"Only the end of a large file is returned; the file is read-only in the editor"`
	Zone      Zone      `json:"zone" enum:"free,sudo,readonly,protected"`
}

type FilePlace struct {
	ID     string `json:"id" enum:"sites,stacks,apps,edge,weblogs,logs,volumes,data,root"`
	Path   string `json:"path"`
	Exists bool   `json:"exists"`
	Zone   Zone   `json:"zone" enum:"free,sudo,readonly,protected"`
}

type Paths struct {
	Data   string
	Config string
	Edge   string
	Run    string
	Conf   string
	Logs   string
	Sites  string
	Stacks string
	Apps   string
}

type Service struct {
	policy  Policy
	places  []FilePlace
	volumes func(ctx context.Context) string
	trash   string
	upload  string
	now     func() time.Time
	usage   usageCacheMap

	fetchGuard func(netip.AddrPort) error
	fetchIdle  time.Duration
}

func NewService(p Paths) *Service {
	return &Service{
		policy: Policy{
			Free:      []string{p.Sites},
			ReadOnly:  []string{"/var/log", "/proc", "/sys", "/dev"},
			Sensitive: []string{"/proc", "/sys", "/dev"},
			Fixed:     []string{p.Sites, p.Stacks, p.Apps},
			Protected: []string{p.Data, p.Config, p.Edge, p.Run},
			Viewable:  []string{p.Conf, p.Logs},
			EdgeConf:  p.Conf,
		},
		places: []FilePlace{
			{ID: "sites", Path: p.Sites},
			{ID: "stacks", Path: p.Stacks},
			{ID: "apps", Path: p.Apps},
			{ID: "edge", Path: p.Conf},
			{ID: "weblogs", Path: p.Logs},
			{ID: "logs", Path: "/var/log"},
			{ID: "volumes", Path: "/var/lib/docker/volumes"},
			{ID: "data", Path: p.Data},
			{ID: "root", Path: "/"},
		},
		trash:  filepath.Join(p.Data, "trash"),
		upload: filepath.Join(p.Data, "uploads"),
		now:    time.Now,
	}
}

func (s *Service) Zone(path string) Zone { return s.policy.zone(path) }

func (s *Service) SetVolumes(f func(ctx context.Context) string) { s.volumes = f }

func (s *Service) Places(ctx context.Context) []FilePlace {
	out := make([]FilePlace, 0, len(s.places))
	for _, p := range s.places {
		if p.ID == "volumes" && s.volumes != nil {
			if dir := s.volumes(ctx); dir != "" {
				p.Path = dir
			}
		}
		st, err := os.Stat(p.Path)
		p.Exists = err == nil && st.IsDir()
		p.Zone = s.policy.zone(p.Path)
		if p.Exists || p.ID != "volumes" {
			out = append(out, p)
		}
	}
	return out
}

func (s *Service) checkRead(path string, sudo, panel bool) error {
	switch s.policy.zone(path) {
	case ZoneProtected:
		if !panel {
			return ErrProtected
		}
		if !sudo {
			return ErrSudo
		}
	case ZoneSudo:
		if !sudo {
			return ErrSudo
		}
	}
	if !sudo && (s.policy.sensitive(path) || secretPath(path) || s.policy.edgeSecret(path)) {
		return ErrSudo
	}
	return nil
}

func (s *Service) NeedsSudo(path string) bool {
	p, err := clean("path", path)
	return err == nil && errors.Is(s.checkRead(resolved(p), false, true), ErrSudo)
}

func (s *Service) checkWrite(path string, sudo bool) error {
	switch s.policy.zone(path) {
	case ZoneProtected:
		return ErrProtected
	case ZoneReadOnly:
		return ErrReadOnly
	case ZoneSudo:
		if !sudo {
			return ErrSudo
		}
	}
	if !sudo && secretPath(path) {
		return ErrSudo
	}
	return nil
}

func (s *Service) checkTarget(typed, real string, sudo bool, confirmed ...string) error {
	if err := s.checkWrite(real, sudo); err != nil {
		return err
	}
	return s.checkLink(typed, real, confirmed...)
}

func (s *Service) checkLink(typed, real string, confirmed ...string) error {
	if s.policy.zone(typed) != ZoneFree || slices.Contains(confirmed, real) {
		return nil
	}
	for _, dir := range s.policy.Free {
		if !fsutil.Within(dir, typed) {
			continue
		}
		top := location(topOf(dir, typed))
		if fsutil.Within(top, real) || fsutil.Within(linkedTop(resolved(dir), top), real) {
			return nil
		}
	}
	return &LinkedError{Real: []string{real}}
}

func linkedTop(dir, top string) string {
	to, err := os.Readlink(top)
	if err != nil {
		return top
	}
	if !filepath.IsAbs(to) {
		to = filepath.Join(filepath.Dir(top), to)
	}
	return resolved(topOf(dir, filepath.Clean(to)))
}

func topOf(dir, p string) string {
	if !fsutil.Within(dir, p) {
		return p
	}
	rel, err := filepath.Rel(dir, p)
	if err != nil {
		return p
	}
	first, _, _ := strings.Cut(rel, "/")
	return filepath.Join(dir, first)
}

func (s *Service) List(path string, o ListOptions) (*FileListing, error) {
	p, err := clean("path", path)
	if err != nil {
		return nil, err
	}
	dir := resolved(p)
	st, err := os.Stat(dir)
	if err != nil {
		return nil, notExist(err)
	}
	if !st.IsDir() {
		return nil, ErrNotDir
	}
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	des, err := f.ReadDir(maxScan + 1)
	f.Close()
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if o.Limit <= 0 {
		o.Limit = DefaultPage
	}
	o.Offset = max(o.Offset, 0)
	out := &FileListing{Path: p, Zone: s.policy.zone(dir), Entries: []FileEntry{}, Offset: o.Offset, Limit: o.Limit}
	if len(des) > maxScan {
		des, out.Truncated = des[:maxScan], true
	}
	type item struct {
		name string
		dir  bool
	}
	q := strings.ToLower(o.Query)
	items := make([]item, 0, len(des))
	for _, d := range des {
		if q != "" && !strings.Contains(strings.ToLower(d.Name()), q) {
			continue
		}
		isDir := d.IsDir()
		if d.Type()&fs.ModeSymlink != 0 {
			if t, err := os.Stat(filepath.Join(dir, d.Name())); err == nil && t.IsDir() {
				isDir = true
			}
		}
		items = append(items, item{d.Name(), isDir})
	}
	slices.SortFunc(items, func(a, b item) int {
		if a.dir != b.dir {
			if a.dir {
				return -1
			}
			return 1
		}
		return cmp.Compare(strings.ToLower(a.name), strings.ToLower(b.name))
	})
	out.Total = len(items)
	ids := newIDs()
	for _, it := range items[min(o.Offset, len(items)):min(o.Offset+o.Limit, len(items))] {
		real := filepath.Join(dir, it.name)
		e, err := s.entry(real, ids)
		if err != nil {
			continue
		}
		e.Path = filepath.Join(p, it.name)
		if e.Type == "dir" {
			e.Usage = s.cachedUsage(real, e.Path)
		}
		out.Entries = append(out.Entries, *e)
	}
	return out, nil
}

func (s *Service) Stat(path string) (*FileEntry, error) {
	p, err := clean("path", path)
	if err != nil {
		return nil, err
	}
	e, err := s.entry(location(p), newIDs())
	if err != nil {
		return nil, err
	}
	e.Path = p
	return e, nil
}

func (s *Service) entry(path string, ids *idNames) (*FileEntry, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, notExist(err)
	}
	e := &FileEntry{
		Name:    filepath.Base(path),
		Path:    path,
		Size:    st.Size(),
		Mode:    modeString(st.Mode()),
		Perm:    permString(st.Mode()),
		ModTime: st.ModTime().UTC(),
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		e.Owner, e.Group = ids.user(sys.Uid), ids.group(sys.Gid)
		e.UID, e.GID = int(sys.Uid), int(sys.Gid)
	}
	switch {
	case st.Mode().IsDir():
		e.Type, e.Size = "dir", 0
		if s.policy.zone(path) != ZoneProtected && !fsutil.Within("/proc", path) && !fsutil.Within("/sys", path) {
			e.Items = countItems(path)
		}
	case st.Mode()&fs.ModeSymlink != 0:
		e.Type = "symlink"
		e.Link, _ = os.Readlink(path)
		if t, err := os.Stat(path); err == nil && t.IsDir() {
			e.LinkDir = true
		}
	case st.Mode().IsRegular():
		e.Type = "file"
	default:
		e.Type = "other"
	}
	switch {
	case s.policy.managed(path):
		e.Tag = "ingrest"
	case s.policy.zone(path) == ZoneProtected && e.Type == "dir" && !s.policy.protectedParent(path):
		e.Tag = "protected"
	case e.Type == "file" && (e.Name == ".env" || strings.HasPrefix(e.Name, ".env.")):
		e.Tag = "secrets"
	}
	return e, nil
}

func (p Policy) protectedParent(path string) bool {
	for _, v := range p.Protected {
		if fsutil.Within(v, filepath.Dir(path)) {
			return true
		}
	}
	return false
}

func countItems(dir string) *int {
	f, err := os.Open(dir)
	if err != nil {
		return nil
	}
	defer f.Close()
	names, _ := f.Readdirnames(maxItemCount)
	n := len(names)
	return &n
}

func (s *Service) Read(path string, sudo, panel bool) (*FileContent, error) {
	p, err := clean("path", path)
	if err != nil {
		return nil, err
	}
	real := resolved(p)
	if err := s.checkRead(real, sudo, panel); err != nil {
		return nil, err
	}
	if real == "/" {
		return nil, ErrIsDir
	}
	r, name, err := openParent(real)
	if err != nil {
		return nil, err
	}
	defer closeRoot(r)
	st, err := r.Lstat(name)
	if err != nil {
		return nil, notExist(err)
	}
	if st.IsDir() {
		return nil, ErrIsDir
	}
	out := s.contentOf(p, real, st)
	if !st.Mode().IsRegular() {
		out.Binary = true
		return out, nil
	}
	f, st, err := openRegularAt(r, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var data []byte
	if st.Size() > maxRead {
		buf := make([]byte, tailRead)
		n, err := f.ReadAt(buf, st.Size()-tailRead)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		data = buf[:n]
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			data = data[i+1:]
		}
		out.Truncated = true
	} else {
		data, err = io.ReadAll(io.LimitReader(f, maxRead+1))
		if err != nil {
			return nil, err
		}
		out.Hash = textx.SHA256Hex(data)
	}
	out.setContent(data)
	return out, nil
}

func (s *Service) contentOf(p, real string, st fs.FileInfo) *FileContent {
	out := &FileContent{Path: p, Size: st.Size(), Mode: modeString(st.Mode()), ModTime: st.ModTime().UTC(), Zone: s.policy.zone(real)}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		ids := newIDs()
		out.Owner, out.Group = ids.user(sys.Uid), ids.group(sys.Gid)
	}
	return out
}

func (c *FileContent) setContent(data []byte) {
	if isBinary(data) {
		c.Binary, c.Hash = true, ""
		return
	}
	c.Content = string(data)
}

func (s *Service) written(r *os.Root, name, p, real, content string) (*FileContent, error) {
	st, err := r.Lstat(name)
	if err != nil {
		return nil, notExist(err)
	}
	out := s.contentOf(p, real, st)
	data := []byte(content)
	if len(data) > maxRead {
		data = data[len(data)-tailRead:]
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			data = data[i+1:]
		}
		out.Truncated = true
	} else {
		out.Hash = textx.SHA256Hex(data)
	}
	out.setContent(data)
	return out, nil
}

func isBinary(b []byte) bool {
	head := b[:min(len(b), 8000)]
	if bytes.IndexByte(head, 0) >= 0 {
		return true
	}
	cut := len(head) < len(b)
	for range 4 {
		if utf8.Valid(head) {
			return false
		}
		if !cut || len(head) == 0 {
			return true
		}
		head = head[:len(head)-1]
	}
	return true
}

func (s *Service) Write(path, content, base string, create, sudo bool, confirmed ...string) (*FileContent, error) {
	p, err := clean("path", path)
	if err != nil {
		return nil, err
	}
	if len(content) > MaxWrite {
		return nil, ErrTooLarge
	}
	real := resolved(p)
	if base != "" {
		confirmed = append(confirmed, real)
	}
	if err := s.checkTarget(p, real, sudo, confirmed...); err != nil {
		return nil, err
	}
	if real == "/" {
		return nil, ErrIsDir
	}
	r, name, err := openParent(real)
	if err != nil {
		return nil, err
	}
	defer closeRoot(r)
	st, err := r.Lstat(name)
	switch {
	case err == nil && create:
		return nil, ErrExists
	case err == nil && st.IsDir():
		return nil, ErrIsDir
	case err == nil && !st.Mode().IsRegular():
		return nil, ErrBinary
	case errors.Is(err, os.ErrNotExist) && !create:
		return nil, ErrNotFound
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return nil, err
	}
	mode := os.FileMode(0o644)
	var uid, gid int
	if err == nil {
		if base != "" {
			if st.Size() > maxRead {
				return nil, ErrConflict
			}
			f, _, err := openRegularAt(r, name)
			if err != nil {
				return nil, err
			}
			cur, err := io.ReadAll(io.LimitReader(f, maxRead+1))
			f.Close()
			if err != nil {
				return nil, err
			}
			sum := sha256.Sum256(cur)
			if hex.EncodeToString(sum[:]) != base {
				return nil, ErrConflict
			}
		}
		mode = st.Mode().Perm()
		uid, gid = ownerOf(st)
	} else {
		if err := validName("path", name); err != nil {
			return nil, err
		}
		pst, err := r.Stat(".")
		if err != nil {
			return nil, notExist(err)
		}
		uid, gid = ownerOf(pst)
	}
	if err := writeAtomicAt(r, name, []byte(content), mode); err != nil {
		return nil, err
	}
	if uid >= 0 {
		_ = r.Lchown(name, uid, gid)
	}
	return s.written(r, name, p, real, content)
}

func ownerOf(st fs.FileInfo) (int, int) {
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		return int(sys.Uid), int(sys.Gid)
	}
	return -1, -1
}

func (s *Service) Mkdir(path string, sudo bool, confirmed ...string) error {
	p, err := clean("path", path)
	if err != nil {
		return err
	}
	real := location(p)
	if err := validName("path", filepath.Base(real)); err != nil {
		return err
	}
	if err := s.checkTarget(p, real, sudo, confirmed...); err != nil {
		return err
	}
	r, name, err := openParent(real)
	if err != nil {
		return err
	}
	defer closeRoot(r)
	return mkdirAt(r, name, 0o755)
}

func (s *Service) MkdirParents(path string, sudo bool, confirmed ...string) error {
	p, err := clean("path", path)
	if err != nil {
		return err
	}
	real := ancestorReal(p)
	if real == "/" {
		return invalid("path", "top-level directories cannot be changed")
	}
	for d := real; d != "/"; d = filepath.Dir(d) {
		if _, err := os.Lstat(d); err == nil {
			break
		}
		if err := validName("path", filepath.Base(d)); err != nil {
			return err
		}
		if err := s.checkWrite(d, sudo); err != nil {
			return err
		}
		if err := s.checkTarget(p, real, sudo, confirmed...); err != nil {
			return err
		}
	}
	r, err := openDirs(filepath.Dir(real), true, 0o755)
	if err != nil {
		return err
	}
	defer closeRoot(r)
	err = mkdirAt(r, filepath.Base(real), 0o755)
	if errors.Is(err, ErrExists) {
		if st, serr := r.Lstat(filepath.Base(real)); serr == nil && st.IsDir() {
			return nil
		}
	}
	return err
}

func (s *Service) entryOp(field, path string, sudo bool, confirmed ...string) (string, error) {
	p, err := clean(field, path)
	if err != nil {
		return "", err
	}
	real := location(p)
	if strings.Count(real, "/") < 2 || real == "/" {
		return "", invalid(field, "top-level directories cannot be changed")
	}
	if s.panelDir(real) {
		return "", invalid(field, "panel directories cannot be changed")
	}
	if err := s.checkWrite(real, sudo); err != nil {
		return "", err
	}
	if _, err := os.Lstat(real); err != nil {
		return "", notExist(err)
	}
	return real, s.checkLink(filepath.Dir(p), filepath.Dir(real), confirmed...)
}

func (s *Service) Move(from, to string, overwrite, sudo bool, confirmed ...string) error {
	src, serr := s.entryOp("from", from, sudo, confirmed...)
	dst, derr := s.destination(to, sudo, confirmed...)
	if err := linked(serr, derr); err != nil {
		return err
	}
	if s.policy.holdsProtected(src) {
		return invalid("from", "this directory holds panel data")
	}
	if src == dst {
		return nil
	}
	if fsutil.Within(src, dst) {
		return invalid("to", "cannot move a directory into itself")
	}
	if overwrite {
		if err := s.replaceable(src, dst); err != nil {
			return err
		}
	}
	sr, sname, err := openParent(src)
	if err != nil {
		return err
	}
	defer closeRoot(sr)
	dr, dname, exists, err := openTarget(dst, overwrite)
	if err != nil {
		return err
	}
	defer closeRoot(dr)
	if !exists {
		return moveAt(sr, sname, dr, dname)
	}
	return moveOver(sr, sname, dr, dname)
}

func (s *Service) Copy(from, to string, overwrite, sudo bool, confirmed ...string) error {
	f, err := clean("from", from)
	if err != nil {
		return err
	}
	src := location(f)
	if err := s.checkRead(resolved(f), sudo, false); err != nil {
		return err
	}
	if !sudo && s.policy.holdsEdgeSecret(resolved(f)) {
		return ErrSudo
	}
	dst, err := s.destination(to, sudo, confirmed...)
	if err != nil {
		return err
	}
	if src == "/" {
		return invalid("from", "the root cannot be copied")
	}
	if fsutil.Within(src, dst) {
		return invalid("to", "cannot copy a directory into itself")
	}
	if overwrite {
		if err := s.replaceable(src, dst); err != nil {
			return err
		}
	}
	sr, sname, err := openParent(src)
	if err != nil {
		return err
	}
	defer closeRoot(sr)
	if _, err := sr.Lstat(sname); err != nil {
		return notExist(err)
	}
	dr, dname, exists, err := openTarget(dst, overwrite)
	if err != nil {
		return err
	}
	defer closeRoot(dr)
	if !exists {
		if err := copyTree(sr, sname, dr, dname); err != nil {
			_ = dr.RemoveAll(dname)
			return err
		}
		return nil
	}
	stage := tempName(dname)
	if err := copyTree(sr, sname, dr, stage); err != nil {
		_ = dr.RemoveAll(stage)
		return err
	}
	if err := swapInto(dr, stage, dname); err != nil {
		_ = dr.RemoveAll(stage)
		return err
	}
	return nil
}

func (s *Service) replaceable(src, dst string) error {
	if fsutil.Within(dst, src) || fsutil.Within(dst, resolved(src)) {
		return invalid("to", "cannot replace a directory that holds the source")
	}
	if _, err := os.Lstat(dst); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if strings.Count(dst, "/") < 2 {
		return invalid("to", "top-level directories cannot be replaced")
	}
	if s.panelDir(dst) {
		return invalid("to", "panel directories cannot be replaced")
	}
	if s.policy.holdsProtected(dst) {
		return invalid("to", "this directory holds panel data")
	}
	return nil
}

func (s *Service) panelDir(p string) bool {
	return slices.Contains(s.policy.Fixed, p) || slices.Contains(s.policy.Protected, p)
}

func (s *Service) destination(to string, sudo bool, confirmed ...string) (string, error) {
	t, err := clean("to", to)
	if err != nil {
		return "", err
	}
	dst := location(t)
	if err := validName("to", filepath.Base(dst)); err != nil {
		return "", err
	}
	if err := s.checkTarget(t, dst, sudo, confirmed...); err != nil {
		return "", err
	}
	return dst, nil
}

func openTarget(dst string, overwrite bool) (*os.Root, string, bool, error) {
	dr, dname, err := openParent(dst)
	if err != nil {
		return nil, "", false, err
	}
	_, err = dr.Lstat(dname)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return dr, dname, false, nil
	case err != nil:
		closeRoot(dr)
		return nil, "", false, err
	case !overwrite:
		closeRoot(dr)
		return nil, "", false, ErrExists
	}
	return dr, dname, true, nil
}

func (s *Service) Chmod(paths []string, mode, dirMode string, recursive, sudo bool, confirmed ...string) error {
	fm, err := parseMode("mode", mode)
	if err != nil {
		return err
	}
	dm := fm
	if dirMode != "" {
		if dm, err = parseMode("dir_mode", dirMode); err != nil {
			return err
		}
	}
	if (fm|dm)&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 && !sudo {
		return ErrSudo
	}
	reals, err := s.entryOps(paths, sudo, confirmed...)
	if err != nil {
		return err
	}
	apply := func(root *os.Root, rel string, d fs.DirEntry) error {
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			return nil
		case d.IsDir():
			return chmodAt(root, rel, dm)
		default:
			return chmodAt(root, rel, fm)
		}
	}
	nested := func(root *os.Root, rel string, d fs.DirEntry) error {
		if rel != "." && secretName(d.Name()) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		return apply(root, rel, d)
	}
	for _, real := range reals {
		if st, err := os.Lstat(real); !recursive || err != nil || !st.IsDir() {
			r, name, err := openParent(real)
			if err != nil {
				return err
			}
			st, err := r.Lstat(name)
			if err == nil {
				err = apply(r, name, fs.FileInfoToDirEntry(st))
			}
			closeRoot(r)
			if err != nil {
				return notExist(err)
			}
			continue
		}
		if err := s.walkRoot(real, nested); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) entryOps(paths []string, sudo bool, confirmed ...string) ([]string, error) {
	reals, errs := make([]string, len(paths)), make([]error, len(paths))
	for i, p := range paths {
		reals[i], errs[i] = s.entryOp("paths", p, sudo, confirmed...)
	}
	return reals, linked(errs...)
}

func (s *Service) walkRoot(dir string, fn func(root *os.Root, rel string, d fs.DirEntry) error) error {
	pr, name, err := openParent(dir)
	if err != nil {
		return err
	}
	defer closeRoot(pr)
	st, err := pr.Lstat(name)
	if err != nil {
		return notExist(err)
	}
	if !st.IsDir() {
		return fn(pr, name, fs.FileInfoToDirEntry(st))
	}
	root, err := openDir(dir)
	if err != nil {
		return err
	}
	defer closeRoot(root)
	return fs.WalkDir(root.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && rel != "." {
			if z := s.policy.zone(filepath.Join(dir, rel)); z == ZoneProtected || z == ZoneReadOnly {
				return fs.SkipDir
			}
		}
		return fn(root, rel, d)
	})
}

func closeRoot(r *os.Root) { _ = r.Close() }

func parseMode(field, s string) (os.FileMode, error) {
	n, err := strconv.ParseUint(s, 8, 32)
	if err != nil || n > 0o7777 {
		return 0, invalid(field, "must be an octal mode such as 0644")
	}
	m := os.FileMode(n & 0o777)
	if n&0o4000 != 0 {
		m |= os.ModeSetuid
	}
	if n&0o2000 != 0 {
		m |= os.ModeSetgid
	}
	if n&0o1000 != 0 {
		m |= os.ModeSticky
	}
	return m, nil
}

func (s *Service) Chown(paths []string, owner, group string, recursive, sudo bool, confirmed ...string) error {
	uid, gid := -1, -1
	if owner != "" {
		id, err := lookupID("owner", owner, func(n string) (string, error) {
			u, err := user.Lookup(n)
			if err != nil {
				return "", err
			}
			return u.Uid, nil
		})
		if err != nil {
			return err
		}
		uid = id
	}
	if group != "" {
		id, err := lookupID("group", group, func(n string) (string, error) {
			g, err := user.LookupGroup(n)
			if err != nil {
				return "", err
			}
			return g.Gid, nil
		})
		if err != nil {
			return err
		}
		gid = id
	}
	if uid < 0 && gid < 0 {
		return invalid("owner", "set an owner or a group")
	}
	if !sudo {
		return ErrSudo
	}
	reals, err := s.entryOps(paths, sudo, confirmed...)
	if err != nil {
		return err
	}
	for _, real := range reals {
		if !recursive {
			r, name, err := openParent(real)
			if err != nil {
				return err
			}
			err = r.Lchown(name, uid, gid)
			closeRoot(r)
			if err != nil {
				return notExist(err)
			}
			continue
		}
		if err := s.walkRoot(real, func(root *os.Root, rel string, _ fs.DirEntry) error {
			return root.Lchown(rel, uid, gid)
		}); err != nil {
			return err
		}
	}
	return nil
}

func lookupID(field, name string, lookup func(string) (string, error)) (int, error) {
	if n, err := strconv.Atoi(name); err == nil && n >= 0 {
		return n, nil
	}
	id, err := lookup(name)
	if err != nil {
		return 0, invalid(field, "unknown %s %q", field, name)
	}
	return strconv.Atoi(id)
}

func (s *Service) Search(ctx context.Context, root, query string, limit int) ([]FileEntry, bool, error) {
	p, err := clean("path", root)
	if err != nil {
		return nil, false, err
	}
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return nil, false, invalid("q", "enter part of a file name")
	}
	limit = min(max(limit, 1), maxSearch)
	base := resolved(p)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ids := newIDs()
	out := []FileEntry{}
	visited := 0
	truncated := false
	stop := errors.New("stop")
	err = filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return skipUnreadable(d)
		}
		visited++
		if visited > searchBudget || ctx.Err() != nil {
			truncated = true
			return stop
		}
		if d.IsDir() && path != base && s.skipTree(path) {
			return fs.SkipDir
		}
		if path == base || !strings.Contains(strings.ToLower(d.Name()), q) {
			return nil
		}
		if e, eerr := s.entry(path, ids); eerr == nil {
			rel, _ := filepath.Rel(base, path)
			e.Path = filepath.Join(p, rel)
			out = append(out, *e)
		}
		if len(out) >= limit {
			truncated = true
			return stop
		}
		return nil
	})
	if err != nil && !errors.Is(err, stop) {
		return nil, false, notExist(err)
	}
	return out, truncated, nil
}

func skipUnreadable(d fs.DirEntry) error {
	if d != nil && d.IsDir() {
		return fs.SkipDir
	}
	return nil
}

type idNames struct {
	users  map[uint32]string
	groups map[uint32]string
}

func newIDs() *idNames {
	return &idNames{users: map[uint32]string{}, groups: map[uint32]string{}}
}

func (n *idNames) user(id uint32) string {
	if v, ok := n.users[id]; ok {
		return v
	}
	v := strconv.FormatUint(uint64(id), 10)
	if u, err := user.LookupId(v); err == nil {
		v = u.Username
	}
	n.users[id] = v
	return v
}

func (n *idNames) group(id uint32) string {
	if v, ok := n.groups[id]; ok {
		return v
	}
	v := strconv.FormatUint(uint64(id), 10)
	if g, err := user.LookupGroupId(v); err == nil {
		v = g.Name
	}
	n.groups[id] = v
	return v
}

func modeString(m fs.FileMode) string {
	b := []byte("----------")
	switch {
	case m.IsDir():
		b[0] = 'd'
	case m&fs.ModeSymlink != 0:
		b[0] = 'l'
	case m&fs.ModeNamedPipe != 0:
		b[0] = 'p'
	case m&fs.ModeSocket != 0:
		b[0] = 's'
	case m&fs.ModeCharDevice != 0:
		b[0] = 'c'
	case m&fs.ModeDevice != 0:
		b[0] = 'b'
	}
	const rwx = "rwxrwxrwx"
	for i := range 9 {
		if m&(1<<uint(8-i)) != 0 {
			b[i+1] = rwx[i]
		}
	}
	special := func(i int, set bool, lower, upper byte) {
		if !set {
			return
		}
		if b[i] == '-' {
			b[i] = upper
		} else {
			b[i] = lower
		}
	}
	special(3, m&fs.ModeSetuid != 0, 's', 'S')
	special(6, m&fs.ModeSetgid != 0, 's', 'S')
	special(9, m&fs.ModeSticky != 0, 't', 'T')
	return string(b)
}

func permString(m fs.FileMode) string {
	n := uint32(m.Perm())
	if m&fs.ModeSetuid != 0 {
		n |= 0o4000
	}
	if m&fs.ModeSetgid != 0 {
		n |= 0o2000
	}
	if m&fs.ModeSticky != 0 {
		n |= 0o1000
	}
	return "0" + strconv.FormatUint(uint64(n), 8)
}
