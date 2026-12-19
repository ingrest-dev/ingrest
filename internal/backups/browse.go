package backups

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const browseLimit = 2000

type BackupFileEntry struct {
	Name  string    `json:"name"`
	Type  string    `json:"type" enum:"dir,file,symlink,other"`
	Size  int64     `json:"size"`
	Mtime time.Time `json:"mtime"`
}

type BackupFileList struct {
	Entries   []BackupFileEntry `json:"entries" doc:"Folders first, then by name"`
	Truncated bool              `json:"truncated" doc:"The folder holds more entries than one listing returns"`
	Skipped   int               `json:"skipped,omitempty" doc:"Entries whose names are not valid UTF-8: restore the whole folder to get them"`
}

func browsable(it BackupItem) bool {
	return (it.Kind == SourcePath || it.Kind == SourceVolume) && len(it.Paths) == 1
}

func validSub(field, p string) error {
	if p == "" || strings.HasPrefix(p, "/") || path.Clean(p) != p || !safeEntry(p) || !utf8.ValidString(p) {
		return invalid(field, "use a relative path inside the item, without . or .. parts")
	}
	return nil
}

func (s *Service) Files(ctx context.Context, setID, storageID, snapshot, key, sub string, at time.Time) (*BackupFileList, error) {
	if sub != "" {
		if err := validSub("path", sub); err != nil {
			return nil, err
		}
	}
	ctx, o, err := s.openSetStorage(ctx, setID, storageID, at)
	if err != nil {
		return nil, err
	}
	defer o.close()
	m, err := s.manifest(ctx, o.t, setID, snapshot)
	if err != nil {
		return nil, storageErr(o.t.view, err)
	}
	return s.itemFiles(ctx, o.t, setID, snapshot, m, key, sub)
}

func (s *Service) itemFiles(ctx context.Context, t target, setID, snapshot string, m *manifest, key, sub string) (*BackupFileList, error) {
	i := slices.IndexFunc(m.Items, func(it BackupItem) bool { return it.Key == key })
	if i < 0 {
		return nil, invalid("item", "the snapshot has no such item")
	}
	it := m.Items[i]
	if !browsable(it) {
		return nil, invalid("item", "only folders and volumes can be browsed")
	}
	var list *BackupFileList
	var err error
	if t.obj != nil {
		list, err = s.archiveFiles(ctx, t, setID, snapshot, it, sub)
	} else {
		list, err = s.resticFiles(ctx, t, snapshot, path.Join(it.Paths[0], sub))
	}
	if err != nil {
		return nil, storageErr(t.view, err)
	}
	slices.SortFunc(list.Entries, func(a, b BackupFileEntry) int {
		return cmp.Or(cmp.Compare(rankDir(a), rankDir(b)), strings.Compare(a.Name, b.Name))
	})
	return list, nil
}

func rankDir(e BackupFileEntry) int {
	if e.Type == "dir" {
		return 0
	}
	return 1
}

func (l *BackupFileList) add(e BackupFileEntry) {
	if !utf8.ValidString(e.Name) {
		l.Skipped++
		return
	}
	if len(l.Entries) >= browseLimit {
		l.Truncated = true
		return
	}
	l.Entries = append(l.Entries, e)
}

func (s *Service) resticFiles(ctx context.Context, t target, snapshot, dir string) (*BackupFileList, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var out bytes.Buffer
	if err := s.restic(ctx, t.repo, &out, discard{}, "ls", "--json", "--no-lock", snapshot, dir); err != nil {
		return nil, err
	}
	list := &BackupFileList{Entries: []BackupFileEntry{}}
	found := false
	for line := range bytes.Lines(out.Bytes()) {
		var n lsNode
		if json.Unmarshal(line, &n) != nil || n.Type == "" {
			continue
		}
		switch {
		case n.Path == dir:
			if n.Type != "dir" {
				return nil, invalid("path", "%s is not a folder in the snapshot", dir)
			}
			found = true
		case path.Dir(n.Path) == dir:
			list.add(BackupFileEntry{Name: path.Base(n.Path), Type: nodeType(n.Type), Size: n.Size, Mtime: n.Mtime})
		}
	}
	if !found {
		return nil, invalid("path", "%s is not in the snapshot", dir)
	}
	return list, nil
}

func nodeType(t string) string {
	switch t {
	case "dir", "file", "symlink":
		return t
	}
	return "other"
}

func archiveRoot(it BackupItem) string {
	if it.Kind == SourceVolume {
		return "."
	}
	return stripRoot(it.Paths[0])
}

func (s *Service) archiveFiles(ctx context.Context, t target, setID, snapshot string, it BackupItem, sub string) (*BackupFileList, error) {
	r, err := openItem(ctx, t.obj, setID, snapshot, it)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	base := archiveRoot(it)
	if sub != "" {
		base = path.Join(base, sub)
	}
	return listTar(r, base)
}

func listTar(r io.Reader, base string) (*BackupFileList, error) {
	list := &BackupFileList{Entries: []BackupFileEntry{}}
	seen := map[string]bool{}
	found := false
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		rel, ok := below(path.Clean(h.Name), base)
		if !ok {
			continue
		}
		if rel == "" {
			if h.Typeflag != tar.TypeDir {
				return nil, invalid("path", "not a folder in the snapshot")
			}
			found = true
			continue
		}
		found = true
		name, deeper, more := strings.Cut(rel, "/")
		if seen[name] {
			continue
		}
		seen[name] = true
		if more && deeper != "" {
			list.add(BackupFileEntry{Name: name, Type: "dir"})
			continue
		}
		list.add(BackupFileEntry{Name: name, Type: tarType(h.Typeflag), Size: h.Size, Mtime: h.ModTime.UTC()})
	}
	if !found {
		return nil, invalid("path", "not in the snapshot")
	}
	return list, nil
}

func below(name, base string) (string, bool) {
	if base == "." {
		if name == "." {
			return "", true
		}
		return name, !strings.HasPrefix(name, "../") && name != ".."
	}
	if name == base {
		return "", true
	}
	rest, ok := strings.CutPrefix(name, base+"/")
	return rest, ok
}

func tarType(f byte) string {
	switch f {
	case tar.TypeDir:
		return "dir"
	case tar.TypeReg, tar.TypeLink:
		return "file"
	case tar.TypeSymlink:
		return "symlink"
	}
	return "other"
}
