package backups

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/jobs"
)

const JobForeignRestore = "backups.foreign_restore"

var ErrRequestGone = errors.New("the panel restarted before this restore ran; start it again")

type foreignTarget struct {
	roots     []string
	instances map[string]string
}

type BackupForeignSource struct {
	Keys     string `json:"keys" minLength:"1" maxLength:"262144" doc:"Text of the recovery keys file of the other server"`
	Access   string `json:"access,omitempty" maxLength:"1048576" doc:"Its storage access text, needed for S3, SFTP, REST and rclone storages"`
	Source   string `json:"source" minLength:"1" maxLength:"64" doc:"id of a source from inspectPanelRestore"`
	Snapshot string `json:"snapshot" minLength:"8" maxLength:"64" doc:"Snapshot id from inspectPanelRestore"`
}

type BackupForeignFilesInput struct {
	BackupForeignSource
	Item string `json:"item" minLength:"1" maxLength:"600" doc:"Key of a folder or volume item"`
	Path string `json:"path,omitempty" maxLength:"4096" doc:"Folder inside the item, relative to it; empty for its top"`
}

type BackupForeignRestoreInput struct {
	BackupForeignSource
	Items     []string            `json:"items" minItems:"1" maxItems:"100" doc:"Item keys from getForeignBackupContents"`
	Mode      string              `json:"mode" enum:"original,copy,directory" doc:"As for restoreBackup; in place, folders go back only inside the sites, apps and stacks folders of this server"`
	Target    string              `json:"target,omitempty" maxLength:"1024" doc:"directory mode: absolute path; default <data>/backups/restores/<job>"`
	Subpaths  map[string][]string `json:"subpaths,omitempty" maxProperties:"100" doc:"As for restoreBackup"`
	Instances map[string]string   `json:"instances,omitempty" maxProperties:"100" doc:"Database items (by key): id of the PostgreSQL instance on this server that gets the database"`
}

type ForeignRestoreParams struct {
	Request   string              `json:"request"`
	Set       string              `json:"set"`
	Storage   string              `json:"storage,omitempty"`
	Snapshot  string              `json:"snapshot"`
	Mode      string              `json:"mode"`
	Items     []string            `json:"items"`
	Target    string              `json:"target,omitempty"`
	Subpaths  map[string][]string `json:"subpaths,omitempty"`
	Instances map[string]string   `json:"instances,omitempty"`
}

func (f *foreignTarget) blocker(it BackupItem, src BackupSource, pi BackupRestorePlanItem) string {
	switch {
	case it.Kind == SourcePanel:
		return "the panel of another server comes back with Replace this panel on the restore page"
	case pi.Action == "files":
		return ""
	case it.Kind == SourceVolume && cmp.Or(src.Runtime, "docker") != "docker":
		return "volumes of a rootless runtime come back only as files: restore them into a folder"
	case it.Kind == SourceVolume && !volumeRe.MatchString(pi.Target):
		return "Docker refuses the volume name " + pi.Target
	case it.Kind == SourcePath && !f.inPlace(it.Paths[0], pi.Paths):
		return "folders of another server go back in place only inside " + strings.Join(f.roots, ", ") + " (a whole one with chosen paths only): restore a copy or into a folder"
	}
	return ""
}

func (f *foreignTarget) inPlace(p string, picks []string) bool {
	return slices.ContainsFunc(f.roots, func(r string) bool {
		return fsutil.Within(r, p) && (filepath.Clean(r) != p || len(picks) > 0)
	})
}

func (s *Service) fenced(t target, it BackupItem, pin *pinnedDir) error {
	if !t.foreign || it.Kind != SourcePath {
		return nil
	}
	real, err := os.Readlink(pin.path())
	if err != nil {
		return err
	}
	if outsideRoots(s.deps.ForeignRoots, real) {
		return escapeErr(s.deps.ForeignRoots, pin.name, real)
	}
	return nil
}

func (s *Service) makeRoot(t target, it BackupItem, p string) error {
	if !t.foreign || it.Kind != SourcePath {
		return nil
	}
	for _, r := range s.deps.ForeignRoots {
		r = filepath.Clean(r)
		if r == p || !fsutil.Within(r, p) {
			continue
		}
		if _, err := os.Lstat(r); !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return fsutil.MkdirUnder(filepath.Dir(r), r, 0o755)
	}
	return nil
}

func foreignEscape(roots []string, spots []spot) error {
	for _, sp := range spots {
		dir := filepath.Dir(filepath.Clean(sp.live))
		real, err := realOf(dir)
		if err != nil {
			return err
		}
		if outsideRoots(roots, real) {
			return escapeErr(roots, dir, real)
		}
	}
	return nil
}

func realOf(p string) (string, error) {
	p, rest := filepath.Clean(p), ""
	for p != "/" {
		_, err := os.Lstat(p)
		if err == nil {
			break
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		p, rest = filepath.Dir(p), filepath.Join(filepath.Base(p), rest)
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", err
	}
	return filepath.Join(real, rest), nil
}

func outsideRoots(roots []string, real string) bool {
	return !slices.ContainsFunc(roots, func(r string) bool {
		rr, err := realOf(r)
		return err == nil && fsutil.Within(rr, real)
	})
}

func escapeErr(roots []string, p, real string) error {
	return fmt.Errorf("%s leads to %s: folders of another server go back only inside %s; restore a copy or into a folder", p, real, strings.Join(roots, ", "))
}

func untrustedXattr(name string) bool { return strings.HasPrefix(name, "security.") }

func untrustedMode(m fs.FileMode) fs.FileMode { return m &^ (fs.ModeSetuid | fs.ModeSetgid) }

func untrustTree(dir string, log Logger) error {
	r, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	var errs []error
	err = walkRoot(r, func(n string, d fs.DirEntry, err error) error {
		if err != nil {
			errs = append(errs, err)
			return nil
		}
		t := d.Type()
		if t&(fs.ModeDevice|fs.ModeCharDevice) != 0 {
			if err := r.Remove(n); err != nil {
				errs = append(errs, err)
			} else {
				log.Logf("Skipped the device file %s", n)
			}
			return nil
		}
		if !t.IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			errs = append(errs, err)
			return nil
		}
		if m := info.Mode(); untrustedMode(m) != m {
			if err := r.Chmod(n, m&(fs.ModePerm|fs.ModeSticky)); err != nil {
				errs = append(errs, err)
			}
		}
		return nil
	})
	return errors.Join(append(errs, err)...)
}

func (s *Service) foreignSource(keys, access, source string) (*restoreInputs, *restoreSource, error) {
	in, err := s.restoreInputs(keys, access)
	if err != nil {
		return nil, nil, err
	}
	i := slices.IndexFunc(in.sources, func(r *restoreSource) bool { return r.view.ID == source })
	if i < 0 {
		in.Close()
		return nil, nil, invalid("source", "no repository with this id in the keys")
	}
	src := in.sources[i]
	if src.repo == nil {
		in.Close()
		return nil, nil, invalid("source", "%s", src.view.Problem)
	}
	return in, src, nil
}

func (s *Service) openForeign(ctx context.Context, in BackupForeignSource) (*restoreInputs, target, *manifest, string, error) {
	ri, src, err := s.foreignSource(in.Keys, in.Access, in.Source)
	if err != nil {
		return nil, target{}, nil, "", err
	}
	t := foreignTargetOf(src)
	snap, _, m, err := s.foreignSnapshot(ctx, discard{}, src.repo, in.Snapshot)
	if err != nil {
		ri.Close()
		return nil, t, nil, "", storageErr(t.view, err)
	}
	return ri, t, m, snap.ID, nil
}

func foreignTargetOf(src *restoreSource) target {
	return target{view: storageView{id: src.view.ID, name: cmp.Or(src.view.Storage, src.view.Set), kind: src.view.Kind}, repo: src.repo, foreign: true}
}

func (s *Service) foreignSnapshot(ctx context.Context, log Logger, r *repo, snapshot string) (resticSnapshot, string, *manifest, error) {
	if snapshot == "latest" || !snapshotRe.MatchString(snapshot) {
		return resticSnapshot{}, "", nil, invalid("snapshot", "not a snapshot id")
	}
	var snaps []resticSnapshot
	if err := s.resticJSON(ctx, r, &snaps, "snapshots", snapshot); err != nil {
		if strings.Contains(err.Error(), "no matching ID") || s.snapshotAbsent(ctx, r, snapshot) {
			return resticSnapshot{}, "", nil, invalid("snapshot", "no such snapshot")
		}
		return resticSnapshot{}, "", nil, err
	}
	if len(snaps) != 1 {
		return resticSnapshot{}, "", nil, invalid("snapshot", "no such snapshot")
	}
	snap := snaps[0]
	i := slices.IndexFunc(snap.Paths, stagePath)
	if i < 0 {
		return snap, "", nil, invalid("snapshot", "not an Ingrest snapshot")
	}
	stage := snap.Paths[i]
	var buf bytes.Buffer
	if err := s.restic(ctx, r, &buf, log, "dump", snap.ID, filepath.Join(stage, "manifest.json")); err != nil {
		return snap, stage, nil, err
	}
	var m manifest
	if err := json.Unmarshal(buf.Bytes(), &m); err != nil {
		return snap, stage, nil, damaged("manifest", err)
	}
	if err := m.check(); err != nil {
		return snap, stage, nil, err
	}
	if m.Items == nil {
		m.Items = []BackupItem{}
	}
	return snap, stage, &m, nil
}

func (s *Service) ForeignContents(ctx context.Context, in BackupForeignSource) ([]BackupItem, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	ri, _, m, _, err := s.openForeign(ctx, in)
	if err != nil {
		return nil, err
	}
	ri.Close()
	return m.Items, nil
}

func (s *Service) ForeignFiles(ctx context.Context, in BackupForeignFilesInput) (*BackupFileList, error) {
	if in.Path != "" {
		if err := validSub("path", in.Path); err != nil {
			return nil, err
		}
	}
	ri, t, m, snap, err := s.openForeign(ctx, in.BackupForeignSource)
	if err != nil {
		return nil, err
	}
	defer ri.Close()
	return s.itemFiles(ctx, t, "", snap, m, in.Item, in.Path)
}

func (s *Service) prepareForeign(in BackupForeignRestoreInput) (BackupRestoreInput, error) {
	rin := BackupRestoreInput{Snapshot: in.Snapshot, Items: slices.Clone(in.Items), Mode: in.Mode, Target: in.Target, Subpaths: in.Subpaths}
	if err := s.prepareItems(&rin); err != nil {
		return rin, err
	}
	inst := map[string]string{}
	for key, name := range in.Instances {
		if !strings.HasPrefix(key, SourcePG+":") || !slices.Contains(rin.Items, key) {
			return rin, invalid("instances", "%s is not a chosen database", key)
		}
		if name == "" || len(name) > 64 {
			return rin, invalid("instances", "no instance id for %s", key)
		}
		inst[key] = name
	}
	rin.foreign = &foreignTarget{roots: s.deps.ForeignRoots, instances: inst}
	return rin, nil
}

func (s *Service) PlanForeignRestore(ctx context.Context, in BackupForeignRestoreInput) (*BackupRestorePlan, error) {
	rin, err := s.prepareForeign(in)
	if err != nil {
		return nil, err
	}
	ri, t, m, snap, err := s.openForeign(ctx, in.BackupForeignSource)
	if err != nil {
		return nil, err
	}
	defer ri.Close()
	rin.Snapshot = snap
	items, err := pickItems(m, rin.Items)
	if err != nil {
		return nil, err
	}
	return s.planRestore(ctx, t, m, items, rin, false), nil
}

func (s *Service) StartForeignRestore(ctx context.Context, in BackupForeignRestoreInput, actor string) (string, error) {
	rin, err := s.prepareForeign(in)
	if err != nil {
		return "", err
	}
	ri, src, err := s.foreignSource(in.Keys, in.Access, in.Source)
	if err != nil {
		return "", err
	}
	return s.submitRequest(ctx, &stageRequest{in: ri, src: src, snapshot: in.Snapshot, restore: &rin}, func(id string) (*jobs.Job, error) {
		return s.deps.Runner.Submit(ctx, jobs.Spec{Kind: JobForeignRestore, Target: src.view.Set, LockKey: "foreign-restore:" + src.view.ID, Actor: actor, Params: ForeignRestoreParams{
			Request: id, Set: src.view.Set, Storage: src.view.Storage, Snapshot: in.Snapshot, Mode: rin.Mode, Items: rin.Items,
			Target: rin.Target, Subpaths: rin.Subpaths, Instances: rin.foreign.instances,
		}})
	})
}

func (s *Service) submitRequest(ctx context.Context, req *stageRequest, submit func(id string) (*jobs.Job, error)) (string, error) {
	id := uuid.Must(uuid.NewV7()).String()
	s.panelRestore.mu.Lock()
	if s.panelRestore.reqs == nil {
		s.panelRestore.reqs = map[string]*stageRequest{}
	}
	s.panelRestore.reqs[id] = req
	s.panelRestore.mu.Unlock()
	j, err := submit(id)
	if err != nil {
		if r := s.takeStageRequest(id); r != nil {
			r.in.Close()
		}
		return "", err
	}
	go s.dropStageRequest(context.WithoutCancel(ctx), id, j.ID, restoreStagePoll)
	return j.ID, nil
}

func (s *Service) runForeignRestore(ctx context.Context, run *jobs.Run, p ForeignRestoreParams) (*BackupRestoreDetails, error) {
	req := s.takeStageRequest(p.Request)
	if req != nil {
		defer req.in.Close()
	}
	if req == nil || req.restore == nil {
		return nil, ErrRequestGone
	}
	in := *req.restore
	d := &BackupRestoreDetails{Mode: in.Mode, Items: in.Items, Subpaths: in.Subpaths, Target: in.Target, Results: []BackupRestoreResult{}}
	t := foreignTargetOf(req.src)
	run.Logf("Reading the contents of snapshot %s of set %s from another server", short8(in.Snapshot), p.Set)
	snap, _, m, err := s.foreignSnapshot(ctx, run, req.src.repo, in.Snapshot)
	if err != nil {
		return d, storageErr(t.view, err)
	}
	in.Snapshot = snap.ID
	res := s.restoreItems(ctx, run, t, m, in, run.ID(), run.Actor(), d)
	if ctx.Err() != nil && res.status != "succeeded" {
		res.status, res.err = "failed", "canceled"
	}
	switch res.status {
	case "failed":
		return d, errors.New(res.err)
	case "partial":
		return d, &PartialError{Msg: res.err}
	}
	return d, nil
}

type foreignSourceIn struct {
	Body BackupForeignSource
}

type foreignFilesIn struct {
	Body BackupForeignFilesInput
}

type foreignRestoreIn struct {
	Body BackupForeignRestoreInput
}

func registerForeignJobs(runner *jobs.Runner, svc *Service) {
	runner.Register(jobs.Kind{Name: JobForeignRestore, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		var p ForeignRestoreParams
		if err := run.Params(&p); err != nil {
			return nil, err
		}
		d, err := svc.runForeignRestore(ctx, run, p)
		if d == nil {
			return nil, err
		}
		return d, err
	}})
}

func registerForeign(r *api.Registry, svc *Service, runner *jobs.Runner, tag string) {
	registerForeignJobs(runner, svc)

	op := func(id, path string) api.Op {
		return api.Op{ID: id, Method: http.MethodPost, Path: path, Tag: tag, Scope: "backups:write", Sudo: true, SessionOnly: true, NoMCP: true, External: true, MaxBody: 4 << 20}
	}

	o := op("getForeignBackupContents", "/backups/foreign/contents")
	o.Summary = "Items in a snapshot of another server's set"
	o.Description = "Reads the manifest of a snapshot from a source of inspectPanelRestore, opened with the same keys and access texts for this call only."
	o.ReadOnly = true
	api.Register(r, o, func(ctx context.Context, in *foreignSourceIn) (*backupContentsOut, error) {
		if err := LocalOnly(ctx); err != nil {
			return nil, err
		}
		items, err := svc.ForeignContents(ctx, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		out := &backupContentsOut{}
		out.Body.Items = items
		return out, nil
	})

	o = op("listForeignBackupFiles", "/backups/foreign/files")
	o.Summary = "Files in a folder of another server's snapshot"
	o.Description = "As listBackupSnapshotFiles, for a source of inspectPanelRestore."
	o.ReadOnly = true
	api.Register(r, o, func(ctx context.Context, in *foreignFilesIn) (*backupFilesOut, error) {
		if err := LocalOnly(ctx); err != nil {
			return nil, err
		}
		list, err := svc.ForeignFiles(ctx, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		return &backupFilesOut{Body: *list}, nil
	})

	o = op("planForeignBackupRestore", "/backups/foreign/plan")
	o.Summary = "Preview a restore from another server's snapshot"
	o.Description = "As planBackupRestore. Databases need an instance of this server in instances; the panel item is refused (stagePanelRestore replaces the panel); in place, folders go back only inside the sites, apps and stacks folders."
	o.ReadOnly = true
	api.Register(r, o, func(ctx context.Context, in *foreignRestoreIn) (*backupRestorePlanOut, error) {
		if err := LocalOnly(ctx); err != nil {
			return nil, err
		}
		plan, err := svc.PlanForeignRestore(ctx, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		return &backupRestorePlanOut{Body: *plan}, nil
	})

	o = op("restoreForeignBackup", "/backups/foreign/restore")
	o.Summary = "Restore items of another server's snapshot (job)"
	o.Description = "As restoreBackup for a source of inspectPanelRestore; planForeignBackupRestore previews the same body and the job refuses to start on blockers. The texts stay in memory until the job starts, never in its parameters; the job result lists what was restored."
	o.Destructive, o.Status = true, http.StatusAccepted
	api.Register(r, o, func(ctx context.Context, in *foreignRestoreIn) (*api.Accepted, error) {
		if err := LocalOnly(ctx); err != nil {
			return nil, err
		}
		b := in.Body
		id, err := svc.StartForeignRestore(ctx, b, auth.ActorOf(ctx))
		if err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "snapshot", b.Snapshot)
		audit.Detail(ctx, "items", b.Items)
		if len(b.Subpaths) > 0 {
			audit.Detail(ctx, "subpaths", b.Subpaths)
		}
		audit.Detail(ctx, "mode", b.Mode)
		audit.Detail(ctx, "job", id)
		return api.NewAccepted(id, string(jobs.StatusQueued)), nil
	})
}

type ForeignKeys struct {
	s  *Service
	in *restoreInputs
}

type ForeignLatest struct {
	Source   string
	Set      string
	Storage  string
	Snapshot string
	Time     time.Time
	Paths    []string
	Items    []BackupItem
	ItemsErr string
}

type ForeignInPlace struct {
	Source    string
	Snapshot  string
	Items     []string
	Subpaths  map[string][]string
	Instances map[string]string
}

func (s *Service) OpenForeignKeys(keys, access string) (*ForeignKeys, error) {
	in, err := s.restoreInputs(keys, access)
	if err != nil {
		return nil, err
	}
	return &ForeignKeys{s: s, in: in}, nil
}

func (k *ForeignKeys) Close() { k.in.Close() }

func (s *Service) SubmitWithKeys(ctx context.Context, k *ForeignKeys, submit func(request string) (*jobs.Job, error)) (string, error) {
	return s.submitRequest(ctx, &stageRequest{in: k.in}, submit)
}

func (s *Service) TakeForeignKeys(request string) (*ForeignKeys, error) {
	req := s.takeStageRequest(request)
	if req == nil {
		return nil, ErrRequestGone
	}
	return &ForeignKeys{s: s, in: req.in}, nil
}

func (k *ForeignKeys) Latest(ctx context.Context) []ForeignLatest {
	var mu sync.Mutex
	var out []ForeignLatest
	k.s.eachSnapshots(ctx, k.in, func(src *restoreSource, snaps []resticSnapshot) {
		if len(snaps) == 0 {
			return
		}
		sn := snaps[0]
		l := ForeignLatest{Source: src.view.ID, Set: src.view.Set, Storage: src.view.Storage, Snapshot: sn.ID, Time: sn.Time}
		for _, p := range sn.Paths {
			if !stagePath(p) {
				l.Paths = append(l.Paths, p)
			}
		}
		mctx, cancel := context.WithTimeout(ctx, restoreProbe)
		if _, _, m, err := k.s.foreignSnapshot(mctx, discard{}, src.repo, sn.ID); err != nil {
			l.ItemsErr = storageErr(foreignTargetOf(src).view, err).Error()
		} else {
			l.Items = m.Items
		}
		cancel()
		mu.Lock()
		out = append(out, l)
		mu.Unlock()
	})
	slices.SortFunc(out, func(a, b ForeignLatest) int { return cmp.Compare(a.Set+a.Storage, b.Set+b.Storage) })
	return out
}

func (k *ForeignKeys) RestoreInPlace(ctx context.Context, log Logger, r ForeignInPlace, runID, actor string) (*BackupRestoreDetails, error) {
	s := k.s
	rin, err := s.prepareForeign(BackupForeignRestoreInput{BackupForeignSource: BackupForeignSource{Snapshot: r.Snapshot}, Items: r.Items, Mode: "original", Subpaths: r.Subpaths, Instances: r.Instances})
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(k.in.sources, func(x *restoreSource) bool { return x.view.ID == r.Source })
	if i < 0 || k.in.sources[i].repo == nil {
		return nil, invalid("source", "not a source in the keys")
	}
	src := k.in.sources[i]
	t := foreignTargetOf(src)
	snap, _, m, err := s.foreignSnapshot(ctx, log, src.repo, r.Snapshot)
	if err != nil {
		return nil, storageErr(t.view, err)
	}
	rin.Snapshot = snap.ID
	d := &BackupRestoreDetails{Mode: rin.Mode, Items: rin.Items, Subpaths: rin.Subpaths, Results: []BackupRestoreResult{}}
	res := s.restoreItems(ctx, log, t, m, rin, runID, actor, d)
	switch res.status {
	case "failed":
		return d, errors.New(res.err)
	case "partial":
		return d, &PartialError{Msg: res.err}
	}
	return d, nil
}
