package backups

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/postgres"
)

func (s *Service) PlanRestore(ctx context.Context, setID string, in BackupRestoreInput) (*BackupRestorePlan, error) {
	if err := s.PrepareRestore(ctx, setID, &in); err != nil {
		return nil, err
	}
	ctx, o, m, err := s.openSnapshot(ctx, setID, in.Storage, in.Snapshot, in.asOf())
	if err != nil {
		return nil, err
	}
	defer o.close()
	items, err := pickItems(m, in.Items)
	if err != nil {
		return nil, err
	}
	return s.planRestore(ctx, o.t, m, items, in, false), nil
}

const unsignedBlocker = "the list of this snapshot is not signed by this server (an older backup, another server or a changed file): check the targets, then restore with accept_unsigned"

func pickItems(m *manifest, keys []string) ([]BackupItem, error) {
	out := make([]BackupItem, 0, len(keys))
	for _, key := range keys {
		i := slices.IndexFunc(m.Items, func(it BackupItem) bool { return it.Key == key })
		if i < 0 {
			return nil, invalid("items", "item %s is not in the snapshot", key)
		}
		out = append(out, m.Items[i])
	}
	return out, nil
}

func snapTag(snapshot string) string {
	if archiveSnapRe.MatchString(snapshot) {
		return strings.ToLower(snapshot)
	}
	return short8(snapshot)
}

func copyDBName(database, snapshot string) string {
	suffix := "_restored_" + snapTag(snapshot)
	if len(database)+len(suffix) > 63 {
		database = strings.ToValidUTF8(database[:63-len(suffix)], "")
	}
	return database + suffix
}

func (s *Service) planRestore(ctx context.Context, t target, m *manifest, items []BackupItem, in BackupRestoreInput, atStart bool) *BackupRestorePlan {
	p := &BackupRestorePlan{Items: []BackupRestorePlanItem{}, Blockers: []string{}, Unsigned: m.unsigned}
	if m.unsigned && !in.AcceptUnsigned {
		p.Blockers = append(p.Blockers, unsignedBlocker)
	}
	if in.Mode != "original" {
		p.Dir = in.Target
		if p.Dir == "" {
			p.Dir = s.copiesDir()
		} else if why := s.targetProblem(p.Dir); why != "" {
			p.Blockers = append(p.Blockers, why)
		}
	}
	var vols map[string]volumeInfo
	var volErr error
	volumes := func() (map[string]volumeInfo, error) {
		if vols == nil && volErr == nil {
			vols, volErr = s.volumes(ctx)
		}
		return vols, volErr
	}
	for _, it := range items {
		pi := newPlanItem(it)
		src, ok := in.sourceOf(m, it.Key)
		subs := in.Subpaths[it.Key]
		pi.Paths = subs
		if it.Outside {
			pi.Notes = append(pi.Notes, "not a source of this backup set now")
		}
		files := in.Mode == "directory" || in.Mode == "copy" && (it.Kind != SourcePG && it.Kind != SourceVolume || len(subs) > 0)
		switch {
		case files:
			pi.Action, pi.Target = "files", it.Label
			if len(it.Paths) > 0 && it.Kind != SourcePanel {
				pi.Target = it.Paths[0]
			}
		case !ok && (it.Kind == SourcePG || it.Kind == SourceVolume):
			pi.Action, pi.Blocker = "new", errNoSource.Error()
		case in.foreign != nil && it.Kind == SourcePG && src.Instance == "":
			pi.Action, pi.Target, pi.Blocker = "new", src.Database, "choose a PostgreSQL instance on this server"
		case it.Kind == SourcePG:
			_ = s.planDatabase(ctx, &pi, src, in)
		case it.Kind == SourceVolume:
			v, err := volumes()
			planVolume(&pi, src, in, v, err)
		case it.Kind == SourcePath && len(it.Paths) > 0:
			s.planPath(&pi, it.Paths[0], itemSpots(it, it.Paths[0], subs))
		default:
			pi.Action, pi.Target, pi.Blocker = "replace", it.Label, "cannot be restored in place"
		}
		if pi.Blocker == "" && in.foreign != nil {
			pi.Blocker = in.foreign.blocker(it, src, pi)
		}
		if pi.Blocker == "" && in.foreign != nil && it.Kind == SourcePath && pi.Action != "files" {
			if err := foreignEscape(in.foreign.roots, itemSpots(it, it.Paths[0], subs)); err != nil {
				pi.Blocker = err.Error()
			}
		}
		if in.foreign != nil && (it.Kind == SourcePath || it.Kind == SourceVolume) {
			pi.Notes = append(pi.Notes, "setuid and setgid bits, file capabilities and device files are dropped; owner numbers and ACLs of the other server stay")
		}
		if pi.Blocker == "" && len(subs) > 0 {
			switch {
			case t.obj == nil:
				pi.Blocker = s.missingSubs(ctx, t, in.Snapshot, it, subs)
			case in.Mode == "original" && atStart:
				pi.Blocker = s.archiveMissing(ctx, t, in.Snapshot, it, subs)
			case in.Mode == "original":
				pi.Notes = append(pi.Notes, "the archive is read once more to check the chosen paths before anything changes")
			default:
				pi.Notes = append(pi.Notes, "chosen paths missing in the archive show as errors when the restore ends")
			}
		}
		if pi.Blocker == "" && len(subs) > 0 && in.Mode == "original" && pi.Action == "replace" && it.Kind == SourceVolume {
			if v, ok := vols[src.Runtime+"/"+src.Volume]; ok {
				pi.Blocker = s.spotsProblem(itemSpots(it, v.mountpoint, subs))
			}
		}
		if pi.Blocker != "" {
			p.Blockers = append(p.Blockers, it.Label+": "+pi.Blocker)
		}
		p.Items = append(p.Items, pi)
	}
	return p
}

func newPlanItem(it BackupItem) BackupRestorePlanItem {
	return BackupRestorePlanItem{Key: it.Key, Label: it.Label, Kind: it.Kind, Keeps: "none", Notes: []string{}}
}

func (s *Service) planDatabase(ctx context.Context, pi *BackupRestorePlanItem, src BackupSource, in BackupRestoreInput) error {
	pi.Instance, pi.Target, pi.Action = src.Instance, src.Database, "new"
	if in.Mode == "copy" {
		pi.Target = copyDBName(src.Database, in.Snapshot)
	}
	f, err := s.deps.PG.RestoreFacts(ctx, src.Instance, src.Database, pi.Target)
	switch {
	case errors.Is(err, postgres.ErrNotFound):
		pi.Blocker = "the PostgreSQL instance is not on this server"
	case errors.Is(err, postgres.ErrStandby):
		pi.Blocker = err.Error()
	case err != nil:
		if in.Mode == "original" {
			pi.Action, pi.Keeps = "replace", "safety_dump"
		}
		pi.Notes = append(pi.Notes, "PostgreSQL did not answer ("+err.Error()+"): the restore waits for the instance and checks the database again")
		return err
	case in.Mode == "copy" && f.CopyExists:
		pi.Blocker = "database " + pi.Target + " already exists"
	case in.Mode == "original" && f.Exists:
		pi.Action, pi.Owner, pi.Keeps = "replace", f.Owner, "safety_dump"
	case f.Exists && f.Owner != "":
		pi.Owner = f.Owner
	case f.Role:
		pi.Owner = src.Database
	default:
		pi.Owner = f.User
		pi.Notes = append(pi.Notes, fmt.Sprintf("no role %s on this instance: %s or, if it has superuser rights, a new role without login owns the database; change the owner for the app", src.Database, f.User))
	}
	if pi.Blocker == "" && pi.Action == "new" && postgres.ValidDatabaseName(pi.Target) != nil {
		pi.Blocker = "PostgreSQL refuses the name " + pi.Target + ": use lowercase letters, digits and _"
	}
	return nil
}

func planVolume(pi *BackupRestorePlanItem, src BackupSource, in BackupRestoreInput, vols map[string]volumeInfo, err error) {
	pi.Action, pi.Target = "new", src.Volume
	if in.Mode == "copy" {
		pi.Target = restoredVolume(pi.Label, in.Snapshot)
	}
	if err != nil {
		pi.Blocker = err.Error()
		return
	}
	v, ok := vols[src.Runtime+"/"+pi.Target]
	switch {
	case in.Mode == "copy" && ok:
		pi.Blocker = "volume " + pi.Target + " already exists"
	case !ok && len(pi.Paths) > 0:
		pi.Blocker = "the volume is gone: restore it whole or as a copy"
	case !ok:
	case v.mountpoint == "":
		pi.Action, pi.Blocker = "replace", "the runtime does not report the volume folder"
	case v.system && len(v.running) > 0:
		pi.Action, pi.Blocker = "replace", "used by a running system container; restore a copy"
	default:
		pi.Action, pi.Keeps, pi.Stops = "replace", "safety_snapshot", v.names
		if err := foreignLinkIn(v.mountpoint); err != nil {
			pi.Blocker = err.Error()
		}
	}
}

func (s *Service) planPath(pi *BackupRestorePlanItem, root string, spots []spot) {
	pi.Action, pi.Target = "new", root
	if pi.Blocker = s.spotsProblem(spots); pi.Blocker != "" {
		return
	}
	for _, sp := range spots {
		if _, err := os.Lstat(sp.live); err == nil {
			pi.Action, pi.Keeps = "replace", "safety_snapshot"
		}
	}
}

func (s *Service) spotsProblem(spots []spot) string {
	for _, sp := range spots {
		if err := sp.linkOnTheWay(); err != nil {
			return err.Error()
		}
	}
	for _, sp := range spots {
		if why := s.spotProblem(sp.live); why != "" {
			return why
		}
	}
	return ""
}

func (s *Service) spotProblem(p string) string {
	if err := foreignLinkIn(p); err != nil {
		return err.Error()
	}
	if s.holdsKey(p) {
		return p + ": " + errKeptKey.Error()
	}
	fi, err := os.Lstat(p)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return ""
	case err != nil:
		return err.Error()
	case !fi.IsDir():
		return ""
	}
	pin, err := pinDir(p)
	if err != nil {
		return err.Error()
	}
	defer func() { _ = pin.Close() }()
	if err := pin.noMounts(); err != nil {
		return err.Error()
	}
	return ""
}

func (s *Service) missingSubs(ctx context.Context, t target, snapshot string, it BackupItem, subs []string) string {
	root := itemSpot(it, "")
	paths := make([]string, 0, len(subs))
	for _, sub := range subs {
		paths = append(paths, root.sub(sub).snap)
	}
	found, err := s.snapshotNodes(ctx, t, snapshot, paths)
	if err != nil {
		return "read the snapshot: " + err.Error()
	}
	var missing []string
	for i, p := range paths {
		if _, ok := found[p]; !ok {
			missing = append(missing, subs[i])
		}
	}
	if len(missing) > 0 {
		return "not in the snapshot: " + strings.Join(missing, ", ")
	}
	return ""
}

func (s *Service) archiveMissing(ctx context.Context, t target, snapshot string, it BackupItem, subs []string) string {
	r, err := openItem(ctx, t.obj, t.set, snapshot, it)
	if err != nil {
		return "read the snapshot: " + err.Error()
	}
	defer r.Close()
	root := itemSpot(it, "")
	left := make(map[string]bool, len(subs))
	for _, sub := range subs {
		left[root.sub(sub).tar] = true
	}
	tr := tar.NewReader(r)
	for len(left) > 0 {
		if err := ctx.Err(); err != nil {
			return "read the snapshot: " + err.Error()
		}
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "read the snapshot: " + err.Error()
		}
		for p := strings.TrimSuffix(path.Clean(h.Name), "/"); p != "." && p != "/" && p != ""; p = path.Dir(p) {
			delete(left, p)
		}
	}
	var missing []string
	for _, sub := range subs {
		if left[root.sub(sub).tar] {
			missing = append(missing, sub)
		}
	}
	if len(missing) > 0 {
		return "not in the snapshot: " + strings.Join(missing, ", ")
	}
	return ""
}

func (s *Service) targetProblem(dir string) string {
	if dir == "/" {
		return "choose an empty folder"
	}
	if err := foreignLinkIn(dir); err != nil {
		return err.Error()
	}
	own := s.backupsDir()
	if fsutil.Within(own, dir) || fsutil.Within(resolved(own), resolved(dir)) {
		return "the folder belongs to the panel backups; choose another one"
	}
	if ents, err := os.ReadDir(dir); err == nil && len(ents) > 0 {
		return "the folder is not empty"
	}
	return ""
}

func resolved(p string) string {
	for cur := filepath.Clean(p); ; cur = filepath.Dir(cur) {
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			rel, err := filepath.Rel(cur, p)
			if err != nil {
				return p
			}
			return filepath.Join(real, rel)
		}
		if cur == "/" || cur == "." {
			return p
		}
	}
}

func planFor(p *BackupRestorePlan, key string) BackupRestorePlanItem {
	i := slices.IndexFunc(p.Items, func(pi BackupRestorePlanItem) bool { return pi.Key == key })
	if i < 0 {
		return BackupRestorePlanItem{Key: key}
	}
	return p.Items[i]
}
