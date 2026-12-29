package files

import (
	"cmp"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fsutil"

	"github.com/google/uuid"
)

const TrashRetention = 7 * 24 * time.Hour

var trashIDRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type TrashItem struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Path      string    `json:"path" doc:"Original location"`
	Type      string    `json:"type" enum:"file,dir,symlink,other"`
	Size      int64     `json:"size"`
	DeletedAt time.Time `json:"deleted_at"`
	ExpiresAt time.Time `json:"expires_at"`
	Actor     string    `json:"actor"`
}

func (s *Service) Delete(paths []string, permanent, sudo bool, actor string) ([]string, error) {
	reals := make([]string, 0, len(paths))
	for _, p := range paths {
		real, err := s.entryOp("paths", p, sudo)
		if err != nil {
			return nil, err
		}
		if fsutil.Within(real, s.trash) || fsutil.Within(s.trash, real) {
			return nil, invalid("paths", "use the trash operations for trashed items")
		}
		if s.policy.holdsProtected(real) {
			return nil, invalid("paths", "this directory holds panel data")
		}
		reals = append(reals, real)
	}
	ids := []string{}
	for _, real := range reals {
		if permanent {
			r, name, err := openParent(real)
			if err != nil {
				return ids, err
			}
			err = r.RemoveAll(name)
			closeRoot(r)
			if err != nil {
				return ids, err
			}
			continue
		}
		id, err := s.toTrash(real, actor)
		if err != nil {
			return ids, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func (s *Service) toTrash(real, actor string) (string, error) {
	sr, sname, err := openParent(real)
	if err != nil {
		return "", err
	}
	defer closeRoot(sr)
	st, err := sr.Lstat(sname)
	if err != nil {
		return "", notExist(err)
	}
	id := uuid.Must(uuid.NewV7()).String()
	dir := filepath.Join(s.trash, id)
	tr, err := openDirs(dir, true, 0o700)
	if err != nil {
		return "", err
	}
	defer closeRoot(tr)
	e, _ := s.entry(real, newIDs())
	item := TrashItem{ID: id, Name: sname, Path: real, Type: "file", DeletedAt: s.now().UTC(), Actor: actor}
	if e != nil {
		item.Type = e.Type
	}
	item.Size = treeSize(real, st)
	if err := writeMeta(dir, item); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	if err := moveAt(sr, sname, tr, "item"); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return id, nil
}

func treeSize(path string, st fs.FileInfo) int64 {
	if !st.IsDir() {
		return st.Size()
	}
	var n int64
	_ = filepath.WalkDir(path, func(_ string, d fs.DirEntry, err error) error {
		if err == nil {
			if info, ierr := d.Info(); ierr == nil && info.Mode().IsRegular() {
				n += info.Size()
			}
		}
		return skipUnreadable(nil)
	})
	return n
}

func writeMeta(dir string, item TrashItem) error {
	b, err := json.Marshal(item)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "meta.json"), b, 0o600)
}

func (s *Service) readMeta(id string) (*TrashItem, error) {
	if !trashIDRe.MatchString(id) {
		return nil, ErrNotFound
	}
	b, err := os.ReadFile(filepath.Join(s.trash, id, "meta.json"))
	if err != nil {
		return nil, notExist(err)
	}
	var item TrashItem
	if err := json.Unmarshal(b, &item); err != nil {
		return nil, err
	}
	item.ID = id
	item.ExpiresAt = item.DeletedAt.Add(TrashRetention)
	return &item, nil
}

func (s *Service) Trash() ([]TrashItem, error) {
	des, err := os.ReadDir(s.trash)
	if errors.Is(err, os.ErrNotExist) {
		return []TrashItem{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []TrashItem{}
	for _, d := range des {
		if item, err := s.readMeta(d.Name()); err == nil {
			out = append(out, *item)
		}
	}
	slices.SortFunc(out, func(a, b TrashItem) int { return cmp.Compare(b.ID, a.ID) })
	return out, nil
}

func (s *Service) Restore(id string, sudo bool, confirmed ...string) (*TrashItem, error) {
	item, err := s.readMeta(id)
	if err != nil {
		return nil, err
	}
	dst := location(item.Path)
	if err := s.checkTarget(item.Path, dst, sudo, confirmed...); err != nil {
		return nil, err
	}
	dr, err := openDirs(filepath.Dir(dst), true, 0o755)
	if err != nil {
		return nil, err
	}
	defer closeRoot(dr)
	name := filepath.Base(dst)
	if _, err := dr.Lstat(name); err == nil {
		return nil, ErrExists
	}
	tr, err := openDir(filepath.Join(s.trash, id))
	if err != nil {
		return nil, err
	}
	defer closeRoot(tr)
	if err := moveAt(tr, "item", dr, name); err != nil {
		return nil, err
	}
	return item, os.RemoveAll(filepath.Join(s.trash, id))
}

func (s *Service) purgeNeedsSudo(item TrashItem) bool {
	return s.policy.zone(item.Path) != ZoneFree || secretPath(item.Path)
}

func (s *Service) Purge(id string, sudo bool) error {
	item, err := s.readMeta(id)
	if err != nil {
		return err
	}
	if !sudo && s.purgeNeedsSudo(*item) {
		return ErrSudo
	}
	return os.RemoveAll(filepath.Join(s.trash, id))
}

func (s *Service) EmptyTrash() (int, error) { return s.EmptyTrashFor(true) }

func (s *Service) EmptyTrashFor(sudo bool) (int, error) {
	items, err := s.Trash()
	if err != nil {
		return 0, err
	}
	for _, item := range items {
		if !sudo && s.purgeNeedsSudo(item) {
			return 0, ErrSudo
		}
	}
	for i, item := range items {
		if err := os.RemoveAll(filepath.Join(s.trash, item.ID)); err != nil {
			return i, err
		}
	}
	return len(items), nil
}

func (s *Service) PruneTrash() {
	items, err := s.Trash()
	if err != nil {
		return
	}
	now := s.now()
	for _, item := range items {
		if now.After(item.ExpiresAt) {
			_ = os.RemoveAll(filepath.Join(s.trash, item.ID))
		}
	}
}
func (s *Service) TrashDir() string { return s.trash }
