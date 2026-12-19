package backups

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/fsutil"
)

const keepCopies = 3

var ErrCopyBusy = errors.New("a restore still writes into this copy")

type BackupRestoreCopy struct {
	ID       string    `json:"id" doc:"Folder name: id of the restore run or job that wrote it"`
	Path     string    `json:"path"`
	Created  time.Time `json:"created"`
	Size     int64     `json:"size"`
	Running  bool      `json:"running" doc:"A restore still writes into it"`
	SetID    string    `json:"set_id,omitempty"`
	SetName  string    `json:"set_name,omitempty"`
	Snapshot string    `json:"snapshot,omitempty"`
	Items    []string  `json:"items" doc:"What was restored into it"`
	Foreign  bool      `json:"foreign,omitempty" doc:"Restored from another server's set (set_name is that set)"`
}

type BackupRestoreCopies struct {
	Copies []BackupRestoreCopy `json:"copies" doc:"Newest first"`
	Path   string              `json:"path"`
	Keep   int                 `json:"keep" doc:"Copies kept after each restore into this folder; older ones are deleted"`
}

func (s *Service) copiesDir(parts ...string) string {
	return s.backupsDir(append([]string{"restores"}, parts...)...)
}

func copyTime(name string) (time.Time, bool) {
	u, err := uuid.Parse(name)
	if err != nil || u.Version() != 7 || u.String() != name {
		return time.Time{}, false
	}
	sec, nsec := u.Time().UnixTime()
	return time.Unix(sec, nsec).UTC(), true
}

func (s *Service) copyNames() ([]string, error) {
	list, err := os.ReadDir(s.copiesDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range list {
		if _, ok := copyTime(e.Name()); ok && e.Type().IsDir() {
			names = append(names, e.Name())
		}
	}
	slices.Sort(names)
	return names, nil
}

func (s *Service) copyBusy(ctx context.Context, id string) bool {
	if r, err := s.deps.Store.Q.GetBackupRun(ctx, id); err == nil {
		return r.Status == "running"
	}
	if s.deps.Runner == nil {
		return false
	}
	j, err := s.deps.Runner.Get(ctx, id)
	return err == nil && !j.Done()
}

func (s *Service) RestoreCopies(ctx context.Context) (*BackupRestoreCopies, error) {
	out := &BackupRestoreCopies{Copies: []BackupRestoreCopy{}, Path: s.copiesDir(), Keep: keepCopies}
	names, err := s.copyNames()
	if err != nil {
		return nil, err
	}
	for _, id := range slices.Backward(names) {
		created, _ := copyTime(id)
		c := BackupRestoreCopy{ID: id, Path: s.copiesDir(id), Created: created, Running: s.copyBusy(ctx, id), Items: []string{}}
		if !c.Running {
			c.Size = s.copySize(c.Path, id)
		}
		s.describeCopy(ctx, &c)
		out.Copies = append(out.Copies, c)
	}
	s.sizesMu.Lock()
	for id := range s.copySizes {
		if !slices.Contains(names, id) {
			delete(s.copySizes, id)
		}
	}
	s.sizesMu.Unlock()
	return out, nil
}

type copySize struct {
	mod  time.Time
	size int64
}

func (s *Service) copySize(dir, id string) int64 {
	fi, err := os.Stat(dir)
	if err != nil {
		return 0
	}
	s.sizesMu.Lock()
	c, ok := s.copySizes[id]
	s.sizesMu.Unlock()
	if ok && c.mod.Equal(fi.ModTime()) {
		return c.size
	}
	size := fsutil.DirSize(dir)
	s.sizesMu.Lock()
	if s.copySizes == nil {
		s.copySizes = map[string]copySize{}
	}
	s.copySizes[id] = copySize{mod: fi.ModTime(), size: size}
	s.sizesMu.Unlock()
	return size
}

func (s *Service) describeCopy(ctx context.Context, c *BackupRestoreCopy) {
	if r, err := s.deps.Store.Q.GetBackupRun(ctx, c.ID); err == nil {
		c.SetID, c.Snapshot = r.SetID, r.Snapshot
		if set, err := s.setRow(ctx, r.SetID); err == nil {
			c.SetName = set.Name
		}
		if d := runView(r).Restore; d != nil {
			for _, res := range d.Results {
				if res.Action == "files" {
					c.Items = append(c.Items, res.Label)
				}
			}
			if len(c.Items) == 0 && len(d.Results) == 0 {
				c.Items = append(c.Items, d.Items...)
			}
		}
		return
	}
	if s.deps.Runner == nil {
		return
	}
	j, err := s.deps.Runner.Get(ctx, c.ID)
	if err != nil {
		return
	}
	switch j.Kind {
	case JobSafetyRestore:
		var p SafetyParams
		if json.Unmarshal(j.Params, &p) == nil {
			c.Snapshot = short8(p.Snapshot)
			c.Items = append(c.Items, j.Target)
		}
	case JobForeignRestore:
		var p ForeignRestoreParams
		if json.Unmarshal(j.Params, &p) != nil {
			return
		}
		c.SetName, c.Snapshot, c.Foreign = p.Set, short8(p.Snapshot), true
		var d BackupRestoreDetails
		if json.Unmarshal(j.Result, &d) == nil {
			for _, res := range d.Results {
				if res.Action == "files" {
					c.Items = append(c.Items, res.Label)
				}
			}
		}
		if len(c.Items) == 0 {
			c.Items = append(c.Items, p.Items...)
		}
	}
}

func (s *Service) DeleteRestoreCopy(ctx context.Context, id string) error {
	s.copiesMu.Lock()
	defer s.copiesMu.Unlock()
	if _, ok := copyTime(id); !ok {
		return ErrNotFound
	}
	fi, err := os.Lstat(s.copiesDir(id))
	if errors.Is(err, os.ErrNotExist) || err == nil && !fi.IsDir() {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if s.copyBusy(ctx, id) {
		return ErrCopyBusy
	}
	return s.removeCopy(id)
}

func (s *Service) removeCopy(id string) error {
	pin, err := pinDir(s.copiesDir(id))
	if err != nil {
		return err
	}
	err = pin.noMounts()
	_ = pin.Close()
	if err != nil {
		return err
	}
	return os.RemoveAll(s.copiesDir(id))
}

func (s *Service) rotateCopies(ctx context.Context, log Logger, current string) {
	s.copiesMu.Lock()
	defer s.copiesMu.Unlock()
	names, err := s.copyNames()
	if err != nil {
		log.Logf("warning: read restore copies: %v", err)
		return
	}
	var gone []string
	for i := range names {
		id := names[len(names)-1-i]
		if i < keepCopies || id == current || s.copyBusy(ctx, id) {
			continue
		}
		if err := s.removeCopy(id); err != nil {
			log.Logf("warning: delete the older restore copy %s: %v", id, err)
			continue
		}
		gone = append(gone, id)
	}
	if len(gone) > 0 {
		log.Logf("Deleted older restore copies, the %d newest are kept: %s", keepCopies, strings.Join(gone, ", "))
	}
}

type restoreCopiesOut struct {
	Body BackupRestoreCopies
}

type restoreCopyIn struct {
	ID string `path:"id" maxLength:"36"`
}

func registerCopies(r *api.Registry, svc *Service, tag string) {
	api.Register(r, api.Op{
		ID: "listBackupRestoreCopies", Method: http.MethodGet, Path: "/backups/restore-copies", Tag: tag, Scope: "backups:read", ReadOnly: true,
		Summary:     "Restore copies in <data>/backups/restores",
		Description: "Folders that restores into a copy wrote, newest first. After each such restore only the 3 newest are kept; folders chosen as a restore target are never listed or deleted.",
	}, func(ctx context.Context, _ *struct{}) (*restoreCopiesOut, error) {
		out, err := svc.RestoreCopies(ctx)
		if err != nil {
			return nil, apiErr(err)
		}
		return &restoreCopiesOut{Body: *out}, nil
	})

	api.Register(r, api.Op{
		ID: "deleteBackupRestoreCopy", Method: http.MethodDelete, Path: "/backups/restore-copies/{id}", Tag: tag, Scope: "backups:write", Sudo: true, Destructive: true,
		Summary:     "Delete a restore copy",
		Description: "409 while a restore still writes into it.",
	}, func(ctx context.Context, in *restoreCopyIn) (*struct{}, error) {
		err := svc.DeleteRestoreCopy(ctx, in.ID)
		if errors.Is(err, ErrCopyBusy) {
			return nil, api.Conflict("copy_busy", err.Error())
		}
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, in.ID)
		svc.changed("deleteBackupRestoreCopy", in.ID)
		return nil, nil
	})
}
