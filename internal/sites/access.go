package sites

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/ingrest-dev/ingrest/internal/edge"
)

const accessScanLimit = 5000

type FilesAccess struct {
	Worker  edge.WorkerInfo `json:"worker"`
	Roots   []string        `json:"roots" doc:"Folders the site serves files from"`
	Checked int             `json:"checked" doc:"Entries checked; at most 5000 per root"`
	Path    string          `json:"path,omitempty" doc:"First entry the workers cannot read"`
	Reason  string          `json:"reason,omitempty" enum:"traverse,read,missing" doc:"traverse: a parent folder lacks x; read: the entry lacks r (or x for folders); missing: the root does not exist"`
}

func (s *Service) FilesAccess(ctx context.Context, id string) (*FilesAccess, error) {
	site, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	r := Renderer{Paths: s.edge.Paths()}
	out := &FilesAccess{Worker: s.edge.Worker(), Roots: r.fileRoots(*site)}
	groups := workerGroups(out.Worker.UID, out.Worker.GID)
	for _, root := range out.Roots {
		path, reason, n := checkAccess(root, out.Worker.UID, groups)
		out.Checked += n
		if reason != "" {
			out.Path, out.Reason = path, reason
			break
		}
	}
	return out, nil
}

func (r Renderer) fileRoots(s Site) []string {
	var roots []string
	add := func(rel string) {
		if root := r.root(s, rel); !slices.Contains(roots, root) {
			roots = append(roots, root)
		}
	}
	if s.Type == TypeStatic || (s.Type == TypeProxy && s.Spec.Root != "") {
		add("")
	}
	dir := filepath.Join(r.Paths.Sites, s.Name) + "/"
	for _, l := range rawLocations(s.Spec.Raw) {
		root := arg(find(l.Block, "root"))
		if rel, ok := strings.CutPrefix(root, dir); ok && rel != "" && filepath.IsLocal(rel) && !strings.Contains(rel, "$") {
			add(filepath.Clean(rel))
		}
	}
	return roots
}

func workerGroups(uid, gid int) []int {
	groups := []int{gid}
	u, err := user.LookupId(strconv.Itoa(uid))
	if err != nil {
		return groups
	}
	ids, err := u.GroupIds()
	if err != nil {
		return groups
	}
	for _, id := range ids {
		if n, err := strconv.Atoi(id); err == nil && !slices.Contains(groups, n) {
			groups = append(groups, n)
		}
	}
	return groups
}

func canAccess(st *syscall.Stat_t, uid int, groups []int, need uint32) bool {
	mode := st.Mode & 0o777
	switch {
	case int(st.Uid) == uid:
		return mode>>6&need == need
	case slices.Contains(groups, int(st.Gid)):
		return mode>>3&need == need
	}
	return mode&need == need
}

func checkAccess(root string, uid int, groups []int) (string, string, int) {
	if uid == 0 {
		return "", "", 0
	}
	for dir := filepath.Dir(root); ; dir = filepath.Dir(dir) {
		var st syscall.Stat_t
		if err := syscall.Stat(dir, &st); err == nil && !canAccess(&st, uid, groups, 1) {
			return dir, "traverse", 0
		}
		if dir == "/" {
			break
		}
	}
	if _, err := os.Stat(root); errors.Is(err, fs.ErrNotExist) {
		return root, "missing", 0
	}
	n := 0
	var bad, reason string
	stop := errors.New("stop")
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return skipUnreadable(d)
		}
		if n++; n > accessScanLimit {
			return stop
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		info, ierr := d.Info()
		st, ok := statOf(info, ierr)
		if !ok {
			return nil
		}
		need := uint32(4)
		if d.IsDir() {
			need = 5
		}
		if !canAccess(st, uid, groups, need) {
			bad, reason = path, "read"
			return stop
		}
		return nil
	})
	return bad, reason, min(n, accessScanLimit)
}

func skipUnreadable(d fs.DirEntry) error {
	if d != nil && d.IsDir() {
		return fs.SkipDir
	}
	return nil
}

func statOf(info fs.FileInfo, err error) (*syscall.Stat_t, bool) {
	if err != nil {
		return nil, false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return st, ok
}
