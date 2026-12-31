package backups

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/crash"
	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/postgres"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type RunParams struct {
	Run     string              `json:"run"`
	Set     string              `json:"set"`
	Restore *BackupRestoreInput `json:"restore,omitempty"`
	NewRepo bool                `json:"new_repo,omitempty"`
}

var jobKinds = map[string]string{"backup": JobBackup, "check": JobCheck, "test": JobTest, "restore": JobRestore}

func (s *Service) Start(ctx context.Context, setID, kind, trigger, actor string, restore *BackupRestoreInput, newRepo bool) (*BackupRun, string, error) {
	r, err := s.setRow(ctx, setID)
	if err != nil {
		return nil, "", err
	}
	if err := s.deviceReady(ctx, r); err != nil {
		return nil, "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	act, err := s.deps.Store.Q.ActiveBackupRuns(ctx)
	if err != nil {
		return nil, "", err
	}
	for _, a := range act {
		if a.SetID == setID && (a.Kind == kind || trigger == "schedule") {
			return nil, "", ErrBusy
		}
	}
	id := uuid.Must(uuid.NewV7()).String()
	now := time.Now().UTC()
	if err := s.deps.Store.Q.InsertBackupRun(ctx, db.InsertBackupRunParams{ID: id, SetID: setID, Kind: kind, Trigger: trigger, Actor: actor, Status: "running", StartedAt: now}); err != nil {
		return nil, "", err
	}
	if restore != nil {
		s.setDetails(ctx, id, &BackupRestoreDetails{Mode: restore.Mode, Items: restore.Items, Subpaths: restore.Subpaths, Target: restore.Target, Results: []BackupRestoreResult{}})
	}
	j, err := s.deps.Runner.Submit(ctx, jobs.Spec{Kind: jobKinds[kind], Target: r.Name, LockKey: "backup:" + setID, Params: RunParams{Run: id, Set: setID, Restore: restore, NewRepo: newRepo}, Actor: actor})
	if err != nil {
		s.finish(ctx, id, now, result{status: "failed", err: err.Error()})
		return nil, "", err
	}
	if err := s.deps.Store.Q.SetBackupRunJob(ctx, db.SetBackupRunJobParams{JobID: j.ID, ID: id}); err != nil {
		if cerr := s.deps.Runner.Cancel(context.WithoutCancel(ctx), j.ID); cerr != nil {
			slog.Error("cancel backup job", "job", j.ID, "err", cerr)
		}
		s.finish(ctx, id, now, result{status: "failed", err: err.Error()})
		return nil, "", err
	}
	run, err := s.deps.Store.Q.GetBackupRun(ctx, id)
	if err != nil {
		return nil, "", err
	}
	s.changed("start"+strings.ToUpper(kind[:1])+kind[1:]+"Backup", r.Name)
	return runView(run), r.Name, nil
}

type result struct {
	status   string
	snapshot string
	added    int64
	total    int64
	files    int64
	warnings []string
	err      string
	reason   string
	soft     bool
	details  *BackupRestoreDetails
}

func (s *Service) setDetails(ctx context.Context, runID string, d *BackupRestoreDetails) {
	raw, err := json.Marshal(d)
	if err == nil {
		err = s.deps.Store.Q.SetBackupRunDetails(ctx, db.SetBackupRunDetailsParams{Details: string(raw), ID: runID})
	}
	if err != nil {
		slog.Error("backup run details", "run", runID, "err", err)
	}
}

func (s *Service) restoreDetails(ctx context.Context, p RunParams) *BackupRestoreDetails {
	if p.Restore == nil {
		return nil
	}
	r, err := s.deps.Store.Q.GetBackupRun(ctx, p.Run)
	if err != nil {
		return nil
	}
	return runView(r).Restore
}

func stopReason(job context.Context) string {
	if job.Err() == nil || jobs.PanelStopping(job) {
		return ""
	}
	return ReasonCanceled
}

func failReason(err error) string {
	switch {
	case errors.Is(err, ErrDeviceOffline):
		return ReasonDeviceOffline
	case errors.Is(err, errDeviceFull):
		return ReasonDeviceFull
	}
	return ""
}

func (s *Service) finish(ctx context.Context, runID string, started time.Time, res result) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if res.warnings == nil {
		res.warnings = []string{}
	}
	w, _ := json.Marshal(res.warnings)
	now := time.Now().UTC()
	err := s.deps.Store.Q.FinishBackupRun(ctx, db.FinishBackupRunParams{
		Status: res.status, Snapshot: res.snapshot, Added: res.added, Total: res.total, Files: res.files,
		Warnings: string(w), Error: res.err, Reason: res.reason, FinishedAt: sql.NullTime{Time: now, Valid: true}, DurationMs: now.Sub(started).Milliseconds(), ID: runID,
	})
	if err != nil {
		slog.Error("finish backup run", "err", err)
	}
	if res.details != nil {
		s.setDetails(ctx, runID, res.details)
	}
	if r, err := s.deps.Store.Q.GetBackupRun(ctx, runID); err == nil {
		store.LogErr("prune old runs", s.deps.Store.Q.PruneBackupRuns(ctx, db.PruneBackupRunsParams{SetID: r.SetID, Keep: keepRuns}))
		if set, err := s.deps.Store.Q.GetBackupSet(ctx, r.SetID); err == nil {
			s.changed("finishBackupRun", set.Name)
		}
	}
}

type target struct {
	view    storageView
	repo    *repo
	obj     objStore
	set     string
	err     error
	foreign bool
}

func (t target) close() {
	if t.obj != nil {
		_ = t.obj.Close()
	}
}

func closeTargets(tgts []target) {
	for _, t := range tgts {
		t.close()
	}
}

func (s *Service) targets(ctx context.Context, set db.BackupSet, sp BackupSetSpec, only string, at time.Time) ([]target, error) {
	pw, err := s.setPassword(set)
	if err != nil {
		return nil, err
	}
	var out []target
	for _, id := range sp.Storages {
		if only != "" && id != only {
			continue
		}
		row, err := s.storageRow(ctx, id)
		if errors.Is(err, ErrNotFound) {
			out = append(out, target{view: storageView{id: id, name: id}, err: fmt.Errorf("storage %w", ErrNotFound)})
			continue
		}
		if err != nil {
			return nil, err
		}
		v, err := s.open(row)
		if err == nil {
			v, err = s.viewAt(v, at)
		}
		if err != nil {
			out = append(out, target{view: storageView{id: row.ID, name: row.Name, kind: row.Kind}, err: err})
			continue
		}
		if sp.Format == FormatArchive {
			st, err := s.objStoreFor(ctx, v)
			out = append(out, target{view: v, obj: st, set: set.ID, err: err})
			continue
		}
		if only != "" {
			s.wantDevice(v)
		}
		r, err := s.repoAt(v, set.ID, pw)
		out = append(out, target{view: v, repo: r, err: err})
	}
	if len(out) == 0 {
		return nil, errors.New("the set has no storages")
	}
	return out, nil
}

func (s *Service) targetOf(ctx context.Context, set db.BackupSet, sp BackupSetSpec, storage string, at time.Time) (target, error) {
	tgts, err := s.targets(ctx, set, sp, storage, at)
	if err != nil {
		return target{}, err
	}
	return tgts[0], tgts[0].err
}

type PartialError struct{ Msg string }

func (e *PartialError) Error() string { return "finished only in part: " + e.Msg }

func (s *Service) Handle(ctx context.Context, log Logger, p RunParams) error {
	started := time.Now().UTC()
	defer func() {
		if r := recover(); r != nil {
			s.finish(ctx, p.Run, started, result{status: "failed", err: fmt.Sprintf("internal error: %v", r)})
			panic(r)
		}
	}()
	run, err := s.deps.Store.Q.GetBackupRun(ctx, p.Run)
	if err != nil {
		s.finish(ctx, p.Run, started, result{status: "failed", err: err.Error()})
		return err
	}
	set, err := s.setRow(ctx, p.Set)
	if err != nil {
		s.finish(ctx, p.Run, started, result{status: "failed", err: "the set was deleted"})
		return err
	}
	sp, err := setSpec(set)
	if err != nil {
		s.finish(ctx, p.Run, started, result{status: "failed", err: err.Error()})
		return err
	}
	job := ctx
	ctx, release, err := s.holdIDs(ctx, sp.Storages, 0, log)
	if err != nil {
		s.finish(ctx, p.Run, started, result{status: "failed", err: "canceled", reason: stopReason(job)})
		return err
	}
	defer release()
	var res result
	switch run.Kind {
	case "backup":
		res = s.backup(ctx, log, set, sp, p.NewRepo)
	case "check":
		res = s.check(ctx, log, set, sp)
	case "test":
		res = s.testRestore(ctx, log, set, sp)
	case "restore":
		if p.Restore == nil {
			res = result{status: "failed", err: "missing restore parameters"}
		} else {
			res = s.restore(ctx, log, set, sp, run, *p.Restore)
		}
	default:
		res = result{status: "failed", err: "unknown run kind " + run.Kind}
	}
	if ctx.Err() != nil && res.status != "succeeded" {
		res.status, res.err, res.reason = "failed", "canceled", stopReason(job)
	}
	s.finish(ctx, p.Run, started, res)
	switch {
	case res.status == "failed":
		return errors.New(res.err)
	case res.status == "partial" && !res.soft:
		return &PartialError{Msg: res.err}
	}
	return nil
}

func (s *Service) shell(ctx context.Context, log Logger, label, command string) error {
	if command == "" {
		return nil
	}
	log.Logf("Running the %s command", label)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s command: %w", label, err)
	}
	return nil
}

type staged struct {
	dir      string
	paths    []string
	items    []BackupItem
	pause    []string
	warnings []string
	missing  []string
}

func (st *staged) absent(log Logger, label, why string, optional bool) {
	msg := label + ": " + why
	log.Logf("warning: %s", msg)
	st.warnings = append(st.warnings, msg)
	if !optional {
		st.missing = append(st.missing, msg)
	}
}

func (s *Service) stage(ctx context.Context, log Logger, set db.BackupSet, sp BackupSetSpec) (*staged, error) {
	dir := s.backupsDir("stage", set.ID)
	if err := os.RemoveAll(dir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	st := &staged{dir: dir}
	var volumes map[string]volumeInfo
	for _, src := range sp.Sources {
		switch src.Kind {
		case SourcePG:
			name := src.Instance
			if inst, err := s.deps.Store.Q.GetPgInstance(ctx, src.Instance); err == nil {
				name = inst.Name
			}
			dst := filepath.Join(dir, "pg", src.Instance, src.Database+".dump")
			format := "custom"
			if sp.Format == FormatArchive {
				dst, format = strings.TrimSuffix(dst, ".dump")+".sql", "plain"
			}
			log.Logf("Dumping PostgreSQL %s/%s", name, src.Database)
			if err := s.deps.PG.DumpTo(ctx, log, src.Instance, src.Database, format, sp.Format != FormatArchive, dst); err != nil {
				if ctx.Err() != nil {
					return st, ctx.Err()
				}
				st.absent(log, name+"/"+src.Database, err.Error(), false)
				continue
			}
			st.items = append(st.items, BackupItem{Key: sourceKey(src), Kind: SourcePG, Label: name + "/" + src.Database, Paths: []string{dst}})
		case SourceVolume:
			if volumes == nil {
				v, err := s.volumes(ctx)
				if err != nil {
					if ctx.Err() != nil {
						return st, ctx.Err()
					}
					volumes = map[string]volumeInfo{}
					st.absent(log, "volumes", err.Error(), false)
				} else {
					volumes = v
				}
			}
			v, ok := volumes[src.Runtime+"/"+src.Volume]
			if !ok || v.mountpoint == "" {
				st.absent(log, "volume "+src.Volume+" ("+src.Runtime+")", "not found", src.Optional)
				continue
			}
			st.paths = append(st.paths, v.mountpoint)
			st.items = append(st.items, BackupItem{Key: sourceKey(src), Kind: SourceVolume, Label: src.Volume, Paths: []string{v.mountpoint}})
			if src.Pause {
				st.pause = append(st.pause, v.running...)
			}
		case SourcePath:
			fi, err := os.Lstat(src.Path)
			if err != nil {
				st.absent(log, src.Path, "not found", src.Optional)
				continue
			}
			if fi.Mode()&os.ModeSymlink != 0 {
				st.warnings = append(st.warnings, src.Path+" is a symbolic link: only the link is stored")
			}
			st.paths = append(st.paths, src.Path)
			st.items = append(st.items, BackupItem{Key: sourceKey(src), Kind: SourcePath, Label: src.Path, Paths: []string{src.Path}})
		case SourcePanel:
			if name := s.plainArchive(ctx, sp); name != "" {
				st.absent(log, "panel", panelPlainMsg(name), false)
				continue
			}
			paths, err := s.stagePanel(ctx, log, dir)
			if err != nil {
				if ctx.Err() != nil {
					return st, ctx.Err()
				}
				st.absent(log, "panel", err.Error(), false)
				continue
			}
			st.paths = append(st.paths, paths...)
			st.items = append(st.items, BackupItem{Key: SourcePanel, Kind: SourcePanel, Label: panelLabel, Paths: append([]string{filepath.Join(dir, "panel", "ingrest.db")}, paths...)})
		}
	}
	slices.Sort(st.pause)
	st.pause = slices.Compact(st.pause)
	m := manifest{Set: set.Name, Created: time.Now().UTC(), Items: st.items, Sources: sp.Sources}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return st, err
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), raw, 0o600); err != nil {
		return st, err
	}
	st.paths = append([]string{dir}, st.paths...)
	return st, nil
}

func (s *Service) stagePanel(ctx context.Context, log Logger, dir string) ([]string, error) {
	log.Logf("Snapshotting the panel database")
	dbFile := filepath.Join(dir, "panel", "ingrest.db")
	if err := os.MkdirAll(filepath.Dir(dbFile), 0o700); err != nil {
		return nil, err
	}
	if err := s.dbCopy(ctx, dbFile); err != nil {
		return nil, err
	}
	paths := []string{}
	for _, p := range s.deps.Panel {
		if _, err := os.Stat(p); err == nil {
			paths = append(paths, p)
		}
	}
	return paths, nil
}

type volumeInfo struct {
	mountpoint string
	running    []string
	names      []string
	system     bool
}

func (s *Service) volumes(ctx context.Context) (map[string]volumeInfo, error) {
	out := map[string]volumeInfo{}
	if s.deps.Containers == nil {
		return nil, errors.New("no container runtime")
	}
	items, err := s.deps.Containers.ListVolumes(ctx)
	if err != nil {
		return nil, err
	}
	for _, v := range items {
		info := volumeInfo{mountpoint: v.Mountpoint, system: v.System}
		for _, c := range v.Containers {
			if c.State == "running" {
				info.running = append(info.running, c.ID)
				info.names = append(info.names, cmp.Or(c.Name, short(c.ID)))
			}
		}
		out[v.Runtime+"/"+v.Name] = info
	}
	return out, nil
}

func (s *Service) pauseFor(ctx context.Context, log Logger, ids []string, out *targetOutcome, note string) func() {
	if len(ids) == 0 || s.deps.Containers == nil {
		return nil
	}
	unpause, warns := s.pause(ctx, log, ids)
	out.warnings = append(out.warnings, warns...)
	if len(warns) > 0 {
		out.incomplete = append(out.incomplete, note+strings.Join(warns, "; "))
	}
	return unpause
}

func (s *Service) pause(ctx context.Context, log Logger, ids []string) (func(), []string) {
	if len(ids) == 0 {
		return func() {}, nil
	}
	if err := s.notePaused(ctx, ids, nil); err != nil {
		return func() {}, []string{"containers were not paused: " + err.Error()}
	}
	var paused, failed, warns []string
	for _, id := range ids {
		if _, err := s.deps.Containers.Action(ctx, id, "pause"); err != nil {
			log.Logf("warning: pause %s: %v", short(id), err)
			warns = append(warns, "pause "+short(id)+": "+err.Error())
			failed = append(failed, id)
			continue
		}
		paused = append(paused, id)
	}
	if len(failed) > 0 {
		if err := s.notePaused(context.WithoutCancel(ctx), nil, failed); err != nil {
			log.Logf("warning: paused containers record: %v", err)
		}
	}
	if len(paused) > 0 {
		log.Logf("Paused %d container(s)", len(paused))
	}
	return func() {
		uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		var resumed []string
		for _, id := range paused {
			if _, err := s.deps.Containers.Action(uctx, id, "unpause"); err != nil {
				log.Logf("warning: unpause %s: %v", short(id), err)
				continue
			}
			resumed = append(resumed, id)
		}
		if err := s.notePaused(uctx, nil, resumed); err != nil {
			log.Logf("warning: paused containers record: %v", err)
		}
		if len(resumed) > 0 {
			log.Logf("Resumed %d container(s)", len(resumed))
		}
	}, warns
}

func (s *Service) pausedIDs(ctx context.Context) ([]string, error) {
	raw, err := s.deps.Store.Q.GetSetting(ctx, pausedSetting)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &ids); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

func (s *Service) notePaused(ctx context.Context, add, remove []string) error {
	s.pausedMu.Lock()
	defer s.pausedMu.Unlock()
	ids, err := s.pausedIDs(ctx)
	if err != nil {
		return err
	}
	ids = slices.DeleteFunc(ids, func(id string) bool { return slices.Contains(remove, id) })
	ids = append(ids, add...)
	slices.Sort(ids)
	return store.SaveJSON(ctx, s.deps.Store.Q, pausedSetting, slices.Compact(ids))
}

func (s *Service) resumePaused(ctx context.Context) {
	ids, err := s.pausedIDs(ctx)
	if err != nil {
		slog.Error("read paused containers", "err", err)
		return
	}
	if len(ids) == 0 || s.deps.Containers == nil {
		return
	}
	var resumed []string
	for _, id := range ids {
		if _, err := s.deps.Containers.Action(ctx, id, "unpause"); err != nil {
			slog.Warn("resume a container paused by an interrupted backup", "container", short(id), "err", err)
			continue
		}
		resumed = append(resumed, id)
	}
	if err := s.notePaused(ctx, nil, resumed); err != nil {
		slog.Error("update paused containers", "err", err)
	}
}

func short(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

func (s *Service) backup(ctx context.Context, log Logger, set db.BackupSet, sp BackupSetSpec, newRepo bool) result {
	started := s.now()
	tgts, err := s.targets(ctx, set, sp, "", time.Time{})
	if err != nil {
		return result{status: "failed", err: err.Error()}
	}
	defer closeTargets(tgts)
	var keys []string
	for _, src := range sp.Sources {
		if src.Kind == SourceVolume || src.Kind == SourcePath {
			keys = append(keys, sourceKey(src))
		}
	}
	release, err := s.holdItems(ctx, log, keys...)
	if err != nil {
		return result{status: "failed", err: err.Error()}
	}
	defer release()
	if err := s.shell(ctx, log, "pre", sp.PreCommand); err != nil {
		return result{status: "failed", err: err.Error()}
	}
	defer func() {
		if err := s.shell(context.WithoutCancel(ctx), log, "post", sp.PostCommand); err != nil {
			log.Logf("warning: %v", err)
		}
	}()
	st, err := s.stage(ctx, log, set, sp)
	if st != nil {
		defer os.RemoveAll(st.dir)
	}
	if err != nil {
		return result{status: "failed", err: err.Error()}
	}
	if len(st.items) == 0 {
		return result{status: "failed", warnings: st.warnings, err: "no source could be read: " + strings.Join(st.missing, "; ")}
	}
	res := result{warnings: st.warnings}
	errs := slices.Clone(st.missing)
	var retention []string
	ok, reason := 0, ""
	for _, t := range tgts {
		log.Logf("== %s", t.view.name)
		if t.err != nil {
			log.Logf("error: %v", t.err)
			errs, reason = append(errs, t.view.name+": "+t.err.Error()), failReason(t.err)
			continue
		}
		var out targetOutcome
		if sp.Format == FormatArchive {
			out, err = s.archiveTo(ctx, log, set, sp, st, t, started)
		} else {
			out, err = s.backupTo(ctx, log, set, sp, st, t, newRepo)
		}
		res.warnings = append(res.warnings, out.warnings...)
		if err != nil {
			log.Logf("error: %s: %v", t.view.name, err)
			errs, reason = append(errs, t.view.name+": "+err.Error()), failReason(err)
			continue
		}
		ok++
		errs = append(errs, out.incomplete...)
		if out.retention != "" {
			retention = append(retention, out.retention)
		}
		if res.snapshot == "" {
			sum := out.sum
			res.snapshot, res.added, res.total, res.files = short8(sum.SnapshotID), sum.DataAdded, sum.TotalBytes, sum.TotalFiles
			if sp.Format == FormatArchive {
				res.snapshot = sum.SnapshotID
			}
		}
	}
	all := append(slices.Clone(errs), retention...)
	res.err = strings.Join(all, "\n")
	switch {
	case ok == 0:
		res.status, res.reason = "failed", reason
	case len(errs) > 0:
		res.status = "partial"
	case len(retention) > 0:
		res.status, res.soft = "partial", true
	default:
		res.status = "succeeded"
	}
	return res
}

func short8(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

type targetOutcome struct {
	sum        backupSummary
	warnings   []string
	incomplete []string
	retention  string
}

func lasting(err error) bool {
	return exitCode(err) == exitBadPass || errors.Is(err, errRepoLost) || errors.Is(err, ErrDeviceOffline) || errors.Is(err, errDeviceFull)
}

func (s *Service) backupTo(ctx context.Context, log Logger, set db.BackupSet, sp BackupSetSpec, st *staged, t target, newRepo bool) (targetOutcome, error) {
	var out targetOutcome
	key := "backup." + set.ID + "." + t.view.id
	held := int64(0)
	if rec, err := s.deps.Store.Q.GetBackupRepo(ctx, db.GetBackupRepoParams{SetID: set.ID, StorageID: t.view.id}); err == nil && !newRepo {
		held = rec.Snapshots
	}
	var saved map[string]bool
	attempt := func() error {
		out = targetOutcome{}
		created, err := s.ensureRepo(ctx, t.repo, log, held > 0)
		if errors.Is(err, errRepoLost) {
			s.deps.Drift.Set(drift.Item{Key: key, Code: "backup_repo", Args: []string{set.Name + " / " + t.view.name}, Link: "/backups"})
			return lostRepo(fmt.Sprintf("the repository at %s is missing although it held %d snapshots (an unmounted disk, a deleted bucket or directory?); restore it, or run the backup with a new repository", t.repo.url, held))
		}
		if err != nil {
			return err
		}
		if created && newRepo {
			log.Logf("Created a new repository on request; the previous snapshots are gone")
		}
		s.deps.Drift.Clear(key)
		store.LogErr("record the repository", s.deps.Store.Q.InsertBackupRepo(ctx, db.InsertBackupRepoParams{SetID: set.ID, StorageID: t.view.id, InitializedAt: store.Now()}))
		args := []string{"backup", "--json", "--tag", "ingrest", "--tag", "set:" + set.ID, "--host", "ingrest", "--exclude-caches"}
		for _, e := range sp.Excludes {
			args = append(args, "--exclude", e)
		}
		pw := &progressWriter{log: log, last: -5, under: st.dir + "/"}
		if t.view.kind == KindDevice {
			pw.saved = map[string]bool{}
			args = append(args, "--verbose=2")
		}
		args = append(args, st.paths...)
		unpause := s.pauseFor(ctx, log, st.pause, &out, t.view.name+": the snapshot was taken with running containers: ")
		err = s.restic(ctx, t.repo.backing(st.paths), pw, log, args...)
		if unpause != nil {
			unpause()
		}
		out.warnings = append(out.warnings, pw.warnings...)
		if err != nil && (exitCode(err) != exitIncomplete || pw.summary.SnapshotID == "") {
			return err
		}
		out.sum, saved = pw.summary, pw.saved
		if exitCode(err) == exitIncomplete {
			out.incomplete = append(out.incomplete, t.view.name+": some files could not be read")
		}
		log.Logf("Snapshot %s: %s processed, %s added", short8(out.sum.SnapshotID), fsutil.HumanBytes(out.sum.TotalBytes), fsutil.HumanBytes(out.sum.DataAdded))
		return nil
	}
	var err error
	for i := 0; ; i++ {
		if err = attempt(); err == nil || ctx.Err() != nil || i >= len(s.delay) || lasting(err) {
			break
		}
		log.Logf("Attempt %d failed: %v; retrying in %s", i+1, err, s.delay[i])
		select {
		case <-ctx.Done():
			return out, ctx.Err()
		case <-time.After(s.delay[i]):
		}
	}
	if err != nil {
		return out, err
	}
	if lost, err := s.stagedLost(ctx, t, out.sum.SnapshotID, st, saved); err != nil {
		out.incomplete = append(out.incomplete, t.view.name+": cannot list the snapshot: "+err.Error())
	} else if len(lost) > 0 {
		out.incomplete = append(out.incomplete, t.view.name+": excluded from the snapshot: "+strings.Join(lost, ", "))
	}
	switch {
	case t.view.kind == KindDevice:
		log.Logf("Old copies are removed by the app on the computer")
	case len(st.missing) > 0 || len(out.incomplete) > 0:
		log.Logf("Retention skipped: the snapshot is incomplete")
	default:
		log.Logf("Applying retention")
		fargs := append([]string{"forget", "--prune", "--tag", "set:" + set.ID, "--group-by", "tags"}, keepArgs(sp.Keep)...)
		if err := s.restic(ctx, t.repo, nil, log, fargs...); err != nil {
			log.Logf("warning: retention: %v", err)
			out.retention = t.view.name + ": retention: " + err.Error()
		}
	}
	s.refreshStats(ctx, log, set.ID, t)
	s.refreshQuota(ctx, t.view)
	s.refreshProtection(ctx, t.view, false)
	return out, nil
}

func (s *Service) stagedLost(ctx context.Context, t target, snapshot string, st *staged, saved map[string]bool) ([]string, error) {
	var files []string
	err := filepath.WalkDir(st.dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			files = append(files, p)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	if saved != nil {
		return slices.DeleteFunc(files, func(p string) bool { return saved[p] }), nil
	}
	var out bytes.Buffer
	if err := s.restic(ctx, t.repo, &out, discard{}, "ls", "--json", "--no-lock", "--recursive", snapshot, st.dir); err != nil {
		return nil, err
	}
	stored := map[string]bool{}
	for line := range bytes.Lines(out.Bytes()) {
		var n struct {
			Path string `json:"path"`
		}
		if json.Unmarshal(line, &n) == nil && n.Path != "" {
			stored[n.Path] = true
		}
	}
	return slices.DeleteFunc(files, func(p string) bool { return stored[p] }), nil
}

func (s *Service) refreshStats(ctx context.Context, log Logger, setID string, t target) {
	var snaps []resticSnapshot
	if err := s.resticJSON(ctx, t.repo, &snaps, "snapshots", "--no-lock"); err != nil {
		log.Logf("warning: list snapshots: %v", err)
		store.LogErr("record the new snapshot", s.deps.Store.Q.AddBackupRepoSnapshot(ctx, db.AddBackupRepoSnapshotParams{SetID: setID, StorageID: t.view.id}))
		return
	}
	var raw, latest resticStats
	if err := s.resticJSON(ctx, t.repo, &raw, "stats", "--mode", "raw-data", "--no-lock"); err != nil {
		log.Logf("warning: stats: %v", err)
	}
	if len(snaps) > 0 {
		_ = s.resticJSON(ctx, t.repo, &latest, "stats", "--mode", "restore-size", "--no-lock", "latest")
	}
	store.LogErr("record repository stats", s.deps.Store.Q.SetBackupRepoStats(ctx, db.SetBackupRepoStatsParams{Snapshots: int64(len(snaps)), Size: raw.TotalSize, RawSize: latest.TotalSize, SetID: setID, StorageID: t.view.id}))
}

func (s *Service) check(ctx context.Context, log Logger, set db.BackupSet, sp BackupSetSpec) result {
	tgts, err := s.targets(ctx, set, sp, "", time.Time{})
	if err != nil {
		return result{status: "failed", err: err.Error()}
	}
	defer closeTargets(tgts)
	var errs []string
	for _, t := range tgts {
		log.Logf("== %s", t.view.name)
		if t.err != nil {
			errs = append(errs, t.view.name+": "+t.err.Error())
			continue
		}
		store.LogErr("record the repository", s.deps.Store.Q.InsertBackupRepo(ctx, db.InsertBackupRepoParams{SetID: set.ID, StorageID: t.view.id, InitializedAt: store.Now()}))
		var err error
		if sp.Format == FormatArchive {
			err = s.archiveCheck(ctx, log, set.ID, t)
		} else {
			err = s.restic(ctx, t.repo, nil, log, "check", "--read-data-subset=5%")
		}
		msg := ""
		if err != nil {
			msg = err.Error()
			errs = append(errs, t.view.name+": "+msg)
		}
		store.LogErr("record the repository check", s.deps.Store.Q.SetBackupRepoCheck(ctx, db.SetBackupRepoCheckParams{CheckedAt: sql.NullTime{Time: store.Now(), Valid: true}, CheckError: msg, SetID: set.ID, StorageID: t.view.id}))
	}
	return outcome(len(tgts), errs)
}

func outcome(n int, errs []string) result {
	res := result{status: "succeeded", err: strings.Join(errs, "\n")}
	switch {
	case len(errs) == n:
		res.status = "failed"
	case len(errs) > 0:
		res.status = "partial"
	}
	return res
}

func (s *Service) testRestore(ctx context.Context, log Logger, set db.BackupSet, sp BackupSetSpec) result {
	tgts, err := s.targets(ctx, set, sp, "", time.Time{})
	if err != nil {
		return result{status: "failed", err: err.Error()}
	}
	defer closeTargets(tgts)
	var errs []string
	res := result{}
	for _, t := range tgts {
		log.Logf("== %s", t.view.name)
		if t.err != nil {
			errs = append(errs, t.view.name+": "+t.err.Error())
			continue
		}
		verify := s.verify
		if sp.Format == FormatArchive {
			verify = s.archiveVerify
		}
		snap, err := verify(ctx, log, set.ID, t)
		if err != nil {
			errs = append(errs, t.view.name+": "+err.Error())
			log.Logf("error: %v", err)
			continue
		}
		if res.snapshot == "" {
			res.snapshot = snap
		}
		store.LogErr("record the verified snapshot", s.deps.Store.Q.SetBackupRepoVerified(ctx, db.SetBackupRepoVerifiedParams{VerifiedSnapshot: snap, VerifiedAt: sql.NullTime{Time: store.Now(), Valid: true}, SetID: set.ID, StorageID: t.view.id}))
	}
	out := outcome(len(tgts), errs)
	out.snapshot = res.snapshot
	return out
}

func (s *Service) verify(ctx context.Context, log Logger, setID string, t target) (string, error) {
	var snaps []resticSnapshot
	if err := s.resticJSON(ctx, t.repo, &snaps, "snapshots", "--no-lock", "--tag", "set:"+setID); err != nil {
		return "", err
	}
	if len(snaps) == 0 {
		return "", errors.New("no snapshots yet")
	}
	snap := slices.MaxFunc(snaps, func(a, b resticSnapshot) int { return a.Time.Compare(b.Time) })
	dir := s.backupsDir("verify", setID)
	_ = os.RemoveAll(dir)
	defer os.RemoveAll(dir)
	var size resticStats
	if err := s.resticJSON(ctx, t.repo, &size, "stats", "--mode", "restore-size", "--no-lock", snap.ID); err != nil {
		log.Logf("warning: size of the snapshot: %v", err)
	} else if free, err := s.free(existingParent(dir)); err == nil && size.TotalSize+size.TotalSize/10 > free {
		return "", fmt.Errorf("not enough disk space for a test restore: %s needed, %s free", fsutil.HumanBytes(size.TotalSize), fsutil.HumanBytes(free))
	}
	log.Logf("Restoring snapshot %s into a temporary directory with --verify", snap.ShortID)
	if err := s.restic(ctx, t.repo, nil, log, "restore", snap.ID, "--target", dir, "--verify"); err != nil {
		return "", err
	}
	var m manifest
	raw, err := os.ReadFile(filepath.Join(dir, s.backupsDir("stage", setID), "manifest.json"))
	if err == nil {
		err = json.Unmarshal(raw, &m)
	}
	if err != nil {
		return "", fmt.Errorf("manifest: %w", err)
	}
	for _, src := range m.Sources {
		key := sourceKey(src)
		if !src.Optional && !slices.ContainsFunc(m.Items, func(it BackupItem) bool { return it.Key == key }) {
			return "", fmt.Errorf("%s is not in the snapshot", key)
		}
	}
	for _, it := range m.Items {
		for _, p := range it.Paths {
			if _, err := os.Lstat(filepath.Join(dir, p)); err != nil {
				return "", fmt.Errorf("%s is missing from the restored snapshot", p)
			}
		}
		if it.Kind == SourcePG {
			if err := s.verifyDump(ctx, log, m.Sources, it, filepath.Join(dir, it.Paths[0])); err != nil {
				return "", err
			}
		}
	}
	log.Logf("Verified %d item(s)", len(m.Items))
	return snap.ShortID, nil
}

func (s *Service) verifyDump(ctx context.Context, log Logger, sources []BackupSource, it BackupItem, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	head := make([]byte, 5)
	_, err = io.ReadFull(f, head)
	_ = f.Close()
	if err != nil || string(head) != "PGDMP" {
		return fmt.Errorf("%s: not a pg_dump archive", it.Label)
	}
	src, ok := findSource(sources, it.Key)
	if !ok || s.deps.PG == nil {
		return nil
	}
	err = s.deps.PG.CheckDump(ctx, log, src.Instance, path)
	var te *postgres.ToolError
	if errors.As(err, &te) {
		return fmt.Errorf("%s: %w", it.Label, err)
	}
	if err != nil {
		log.Logf("warning: %s: pg_restore -l was not run: %v", it.Label, err)
	}
	return nil
}

type openSet struct {
	set     db.BackupSet
	sp      BackupSetSpec
	t       target
	release func()
}

func (o openSet) close() {
	o.t.close()
	o.release()
}

func (s *Service) openSetStorage(ctx context.Context, setID, storageID string, at time.Time) (context.Context, openSet, error) {
	var o openSet
	set, err := s.setRow(ctx, setID)
	if err != nil {
		return ctx, o, err
	}
	sp, err := setSpec(set)
	if err != nil {
		return ctx, o, err
	}
	if !slices.Contains(sp.Storages, storageID) {
		return ctx, o, invalid("storage", "the set does not use this storage")
	}
	ctx, release, err := s.holdIDs(ctx, []string{storageID}, interactiveWait, nil)
	if err != nil {
		return ctx, o, err
	}
	t, err := s.targetOf(ctx, set, sp, storageID, at)
	if err != nil {
		t.close()
		release()
		return ctx, o, storageErr(t.view, err)
	}
	return ctx, openSet{set: set, sp: sp, t: t, release: release}, nil
}

func (s *Service) openSnapshot(ctx context.Context, setID, storageID, snapshot string, at time.Time) (context.Context, openSet, *manifest, error) {
	ctx, o, err := s.openSetStorage(ctx, setID, storageID, at)
	if err != nil {
		return ctx, o, nil, err
	}
	m, err := s.manifest(ctx, o.t, setID, snapshot)
	if err != nil {
		o.close()
		return ctx, openSet{}, nil, storageErr(o.t.view, err)
	}
	return ctx, o, m, nil
}

func (s *Service) Snapshots(ctx context.Context, setID, storageID string, at time.Time) ([]BackupSnapshot, error) {
	ctx, o, err := s.openSetStorage(ctx, setID, storageID, at)
	if err != nil {
		return nil, err
	}
	defer o.close()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if o.sp.Format == FormatArchive {
		out, err := s.archiveSnapshots(ctx, o.t, setID, storageID)
		return out, storageErr(o.t.view, err)
	}
	var snaps []resticSnapshot
	if err := s.resticJSON(ctx, o.t.repo, &snaps, "snapshots", "--no-lock", "--tag", "set:"+setID); err != nil {
		if exitCode(err) == exitNoRepo {
			return []BackupSnapshot{}, nil
		}
		return nil, storageErr(o.t.view, err)
	}
	verified := ""
	if rp, err := s.deps.Store.Q.GetBackupRepo(ctx, db.GetBackupRepoParams{SetID: setID, StorageID: storageID}); err == nil {
		verified = rp.VerifiedSnapshot
	}
	out := make([]BackupSnapshot, 0, len(snaps))
	for i := len(snaps) - 1; i >= 0; i-- {
		sn := snaps[i]
		v := BackupSnapshot{ID: sn.ID, ShortID: sn.ShortID, Time: sn.Time, StorageID: storageID, Tags: sn.Tags, Paths: sn.Paths, Verified: verified != "" && strings.HasPrefix(sn.ID, verified)}
		if sn.Summary != nil {
			v.Added, v.Total, v.Files = sn.Summary.DataAdded, sn.Summary.TotalBytes, sn.Summary.TotalFiles
		}
		if v.Tags == nil {
			v.Tags = []string{}
		}
		out = append(out, v)
	}
	return out, nil
}

func (s *Service) Contents(ctx context.Context, setID, storageID, snapshot string, at time.Time) ([]BackupItem, bool, error) {
	_, o, m, err := s.openSnapshot(ctx, setID, storageID, snapshot, at)
	if err != nil {
		return nil, false, err
	}
	o.close()
	return m.Items, m.unsigned, nil
}

func (s *Service) manifest(ctx context.Context, t target, setID, snapshot string) (*manifest, error) {
	if t.obj != nil {
		if !archiveSnapRe.MatchString(snapshot) {
			return nil, invalid("snapshot", "invalid snapshot id")
		}
		ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		m, err := s.archiveManifest(ctx, t.obj, setID, snapshot)
		if err != nil {
			return nil, err
		}
		return m, s.markItems(ctx, setID, m)
	}
	if !snapshotRe.MatchString(snapshot) {
		return nil, invalid("snapshot", "invalid snapshot id")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var out bytes.Buffer
	if err := s.restic(ctx, t.repo, &out, discard{}, "dump", "--no-lock", snapshot, filepath.Join(s.backupsDir("stage", setID), "manifest.json")); err != nil {
		if exitCode(err) == exitNoRepo || strings.Contains(err.Error(), "no matching ID") || s.snapshotGone(ctx, t.repo, setID, snapshot) {
			return nil, invalid("snapshot", "no such snapshot")
		}
		return nil, err
	}
	var m manifest
	if err := json.Unmarshal(out.Bytes(), &m); err != nil {
		return nil, damaged("manifest", err)
	}
	if err := m.check(); err != nil {
		return nil, err
	}
	if m.Items == nil {
		m.Items = []BackupItem{}
	}
	return &m, nil
}

func (s *Service) snapshotGone(ctx context.Context, r *repo, setID, snapshot string) bool {
	tag := "set:" + setID
	if setID == safetySet {
		tag = safetyTag
	}
	return s.snapshotAbsent(ctx, r, snapshot, "--tag", tag)
}

func (s *Service) snapshotAbsent(ctx context.Context, r *repo, snapshot string, filter ...string) bool {
	var snaps []resticSnapshot
	if err := s.resticJSON(ctx, r, &snaps, append([]string{"snapshots", "--no-lock"}, filter...)...); err != nil {
		return false
	}
	if snapshot == "latest" {
		return len(snaps) == 0
	}
	return !slices.ContainsFunc(snaps, func(sn resticSnapshot) bool { return strings.HasPrefix(sn.ID, snapshot) })
}

func (s *Service) PrepareRestore(ctx context.Context, setID string, in *BackupRestoreInput) error {
	set, err := s.setRow(ctx, setID)
	if err != nil {
		return err
	}
	sp, err := setSpec(set)
	if err != nil {
		return err
	}
	if !slices.Contains(sp.Storages, in.Storage) {
		return invalid("storage", "the set does not use this storage")
	}
	if !validSnapshot(sp.Format, in.Snapshot) {
		return invalid("snapshot", "invalid snapshot id")
	}
	if err := s.checkAt(ctx, in.Storage, in.asOf()); err != nil {
		return err
	}
	return s.prepareItems(in)
}

func (s *Service) prepareItems(in *BackupRestoreInput) error {
	switch in.Mode {
	case "directory":
		if in.Target != "" {
			if err := validAbs("target", in.Target); err != nil {
				return err
			}
			if why := s.targetProblem(in.Target); why != "" {
				return invalid("target", "%s", why)
			}
		}
	case "copy":
		in.Target = ""
	case "original":
		if slices.Contains(in.Items, SourcePanel) {
			return invalid("items", "the panel is restored with `ingrest restore` while the service is stopped; restore it into a directory here")
		}
	default:
		return invalid("mode", "original, copy or directory")
	}
	slices.Sort(in.Items)
	in.Items = slices.Compact(in.Items)
	subs, err := normalizeSubpaths(in.Items, in.Subpaths)
	if err != nil {
		return err
	}
	in.Subpaths = subs
	return nil
}

func (s *Service) restore(ctx context.Context, log Logger, set db.BackupSet, sp BackupSetSpec, run db.BackupRun, in BackupRestoreInput) result {
	d := &BackupRestoreDetails{Mode: in.Mode, Items: in.Items, Subpaths: in.Subpaths, Target: in.Target, Results: []BackupRestoreResult{}}
	res := s.restoreRun(ctx, log, set, sp, run, in, d)
	res.details = d
	return res
}

func (s *Service) restoreRun(ctx context.Context, log Logger, set db.BackupSet, sp BackupSetSpec, run db.BackupRun, in BackupRestoreInput, d *BackupRestoreDetails) result {
	t, err := s.targetOf(ctx, set, sp, in.Storage, in.asOf())
	defer t.close()
	if err != nil {
		return result{status: "failed", err: err.Error()}
	}
	if at := in.asOf(); !at.IsZero() {
		log.Logf("Reading storage %s as it was at %s", t.view.name, at.UTC().Format(time.RFC3339))
	}
	log.Logf("Reading the contents of snapshot %s", in.Snapshot)
	m, err := s.manifest(ctx, t, set.ID, in.Snapshot)
	if err != nil {
		return result{status: "failed", err: err.Error()}
	}
	return s.restoreItems(ctx, log, t, m, in, run.ID, run.Actor, d)
}

func (s *Service) restoreItems(ctx context.Context, log Logger, t target, m *manifest, in BackupRestoreInput, runID, actor string, d *BackupRestoreDetails) result {
	items, err := pickItems(m, in.Items)
	if err != nil {
		return result{status: "failed", err: err.Error()}
	}
	plan := s.planRestore(ctx, t, m, items, in, true)
	if len(plan.Blockers) > 0 {
		for _, b := range plan.Blockers {
			log.Logf("error: %s", b)
		}
		for _, it := range items {
			pi := planFor(plan, it.Key)
			d.Results = append(d.Results, resultOf(pi, "", cmp.Or(pi.Blocker, "not started")))
		}
		return result{status: "failed", err: "nothing was restored: " + strings.Join(plan.Blockers, "; ")}
	}
	snap := short8(in.Snapshot)
	if t.obj != nil {
		snap = in.Snapshot
	}
	dir := ""
	if in.Mode != "original" {
		dir = cmp.Or(in.Target, s.copiesDir(runID))
	}
	var files []BackupItem
	var errs, warnings []string
	stopped := ""
	for _, it := range databasesFirst(items) {
		pi := planFor(plan, it.Key)
		if pi.Action == "files" {
			files = append(files, it)
			continue
		}
		if stopped != "" {
			msg := "not started: " + stopped + " failed first"
			errs = append(errs, it.Label+": "+msg)
			d.Results = append(d.Results, resultOf(pi, "", msg))
			continue
		}
		log.Logf("== %s", it.Label)
		safety, final, warns, err := s.restoreItem(ctx, log, t, in, it, m, actor, pi)
		warnings = append(warnings, warns...)
		r := resultOf(final, safety, "")
		if err != nil {
			log.Logf("error: %v", err)
			errs = append(errs, it.Label+": "+err.Error())
			r.Error = err.Error()
			if in.Mode == "original" && it.Kind == SourcePG {
				stopped = it.Label
				log.Logf("The folders and volumes stay as they are")
			}
		}
		d.Results = append(d.Results, r)
	}
	if len(files) > 0 {
		d.Target = dir
		sub := s.restoreDir(ctx, log, t, in.Snapshot, files, in.Subpaths, dir)
		if in.Target == "" {
			s.rotateCopies(ctx, log, runID)
		}
		warnings = append(warnings, sub.warnings...)
		if sub.status == "failed" {
			errs = append(errs, sub.err)
		}
		for _, it := range files {
			r := resultOf(planFor(plan, it.Key), "", "")
			r.Target = filesTarget(t.obj != nil, dir, it)
			if sub.status == "failed" {
				r.Error = sub.err
			}
			d.Results = append(d.Results, r)
		}
	}
	out := outcome(len(items)-len(files)+min(len(files), 1), errs)
	out.snapshot, out.warnings = snap, warnings
	return out
}

func databasesFirst(items []BackupItem) []BackupItem {
	out := make([]BackupItem, 0, len(items))
	for _, db := range []bool{true, false} {
		for _, it := range items {
			if (it.Kind == SourcePG) == db {
				out = append(out, it)
			}
		}
	}
	return out
}

func resultOf(pi BackupRestorePlanItem, safety, errText string) BackupRestoreResult {
	return BackupRestoreResult{Key: pi.Key, Label: pi.Label, Kind: pi.Kind, Action: pi.Action, Target: pi.Target, Owner: pi.Owner, Instance: pi.Instance, Safety: safety, Error: errText}
}

func (s *Service) restoreItem(ctx context.Context, log Logger, t target, in BackupRestoreInput, it BackupItem, m *manifest, actor string, pi BackupRestorePlanItem) (safety string, final BackupRestorePlanItem, warnings []string, err error) {
	final = pi
	if it.Kind == SourcePG {
		return s.restorePG(ctx, log, t, in, it, m, actor, pi)
	}
	if in.Mode == "original" {
		release, err := s.holdRestore(ctx, log, it)
		if err != nil {
			return "", final, nil, err
		}
		defer release()
	}
	switch {
	case it.Kind == SourceVolume && pi.Action == "new":
		err = s.restoreNewVolume(ctx, log, t, in.Snapshot, it, m, pi.Target)
	case it.Kind == SourceVolume:
		warnings, safety, err = s.restoreVolume(ctx, log, t, in.Snapshot, it, m, in.Subpaths[it.Key])
	case it.Kind == SourcePath:
		safety, err = s.restorePath(ctx, log, t, in.Snapshot, it, in.Subpaths[it.Key])
	default:
		err = errors.New("cannot be restored in place")
	}
	return safety, final, warnings, err
}

func foreignLinkIn(dir string) error {
	cur := string(filepath.Separator)
	for _, part := range strings.Split(strings.Trim(filepath.Clean(dir), "/"), "/") {
		if part == "" {
			continue
		}
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			continue
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); !ok || !rootOwned(st.Uid) {
			return fmt.Errorf("%s is a symlink owned by another user; restore into a directory instead", cur)
		}
	}
	return nil
}

func (s *Service) itemHolds(ctx context.Context, it BackupItem) ([]string, error) {
	keys := []string{it.Key}
	if it.Kind != SourcePath || len(it.Paths) == 0 {
		return keys, nil
	}
	rows, err := s.deps.Store.Q.ListBackupSets(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		sp, err := setSpec(r)
		if err != nil {
			continue
		}
		for _, src := range sp.Sources {
			if src.Kind == SourcePath && pathsOverlap(src.Path, it.Paths[0]) {
				keys = append(keys, sourceKey(src))
			}
		}
	}
	slices.Sort(keys)
	return slices.Compact(keys), nil
}

type pathRestores struct {
	mu    sync.Mutex
	paths map[string]struct{}
	wake  chan struct{}
}

func (s *Service) holdRestore(ctx context.Context, log Logger, it BackupItem) (func(), error) {
	keys, err := s.itemHolds(ctx, it)
	if err != nil {
		return nil, err
	}
	if it.Kind != SourcePath || len(it.Paths) == 0 {
		return s.holdItems(ctx, log, keys...)
	}
	releasePath, err := s.holdPath(ctx, log, it.Paths[0])
	if err != nil {
		return nil, err
	}
	releaseKeys, err := s.holdItems(ctx, log, keys...)
	if err != nil {
		releasePath()
		return nil, err
	}
	return func() {
		releaseKeys()
		releasePath()
	}, nil
}

func (s *Service) holdPath(ctx context.Context, log Logger, p string) (func(), error) {
	p = filepath.Clean(p)
	r := &s.restoring
	waited := false
	for {
		r.mu.Lock()
		busy := ""
		for q := range r.paths {
			if pathsOverlap(p, q) {
				busy = q
				break
			}
		}
		if busy == "" {
			if r.paths == nil {
				r.paths = map[string]struct{}{}
			}
			r.paths[p] = struct{}{}
			r.mu.Unlock()
			return func() {
				r.mu.Lock()
				delete(r.paths, p)
				if r.wake != nil {
					close(r.wake)
					r.wake = nil
				}
				r.mu.Unlock()
			}, nil
		}
		if r.wake == nil {
			r.wake = make(chan struct{})
		}
		wake := r.wake
		r.mu.Unlock()
		if !waited {
			log.Logf("Waiting for another restore of %s", busy)
			waited = true
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-wake:
		}
	}
}

func pathsOverlap(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	return a == b || a == "/" || b == "/" || inside(a, b) || inside(b, a)
}

func (s *Service) holdItems(ctx context.Context, log Logger, keys ...string) (func(), error) {
	if s.deps.Runner == nil {
		return func() {}, nil
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	var held []func()
	release := func() {
		for _, r := range slices.Backward(held) {
			r()
		}
	}
	for _, k := range keys {
		r, ok := s.deps.Runner.TryHold(k)
		if !ok {
			log.Logf("Waiting for another job that uses %s", k)
			var err error
			if r, err = s.deps.Runner.Hold(ctx, k); err != nil {
				release()
				return nil, err
			}
		}
		held = append(held, r)
	}
	return release, nil
}

func restoredVolume(name, snapshot string) string {
	return name + "-restored-" + snapTag(snapshot)
}

func (s *Service) restoreDir(ctx context.Context, log Logger, t target, snapshot string, items []BackupItem, subs map[string][]string, dir string) result {
	if err := foreignLinkIn(dir); err != nil {
		return result{status: "failed", err: err.Error()}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return result{status: "failed", err: err.Error()}
	}
	log.Logf("Restoring %d item(s) into %s", len(items), dir)
	if err := s.restoreIntoDir(ctx, log, t, snapshot, items, subs, dir); err != nil {
		return result{status: "failed", err: err.Error()}
	}
	log.Logf("Restored into %s", dir)
	return result{status: "succeeded", warnings: []string{"restored into " + dir}}
}

func (s *Service) restoreIntoDir(ctx context.Context, log Logger, t target, snapshot string, items []BackupItem, subs map[string][]string, dir string) error {
	pin, root, err := pinRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = pin.Close() }()
	defer func() { _ = root.Close() }()
	if t.obj != nil {
		return pin.named(s.archiveIntoDir(ctx, log, t, t.set, snapshot, items, subs, root))
	}
	var missing []string
	for _, it := range items {
		paths, list := it.Paths, subs[it.Key]
		if len(list) > 0 {
			paths = make([]string, 0, len(list))
			for _, sub := range list {
				paths = append(paths, itemSpot(it, "").sub(sub).snap)
			}
		}
		var lost []string
		for i, p := range paths {
			err := s.resticInto(ctx, log, t, snapshot, p, root, stripRoot(p))
			switch {
			case errors.Is(err, errNotInSnapshot) && len(list) > 0:
				lost = append(lost, list[i])
			case errors.Is(err, errNotInSnapshot):
				log.Logf("warning: %s is not in the snapshot", p)
			case err != nil:
				return pin.named(err)
			}
		}
		if len(lost) > 0 {
			missing = append(missing, it.Label+": "+strings.Join(lost, ", "))
		}
	}
	return notInSnapshot(missing)
}

func (s *Service) restorePG(ctx context.Context, log Logger, t target, in BackupRestoreInput, it BackupItem, m *manifest, actor string, pi BackupRestorePlanItem) (string, BackupRestorePlanItem, []string, error) {
	src, ok := in.sourceOf(m, it.Key)
	if !ok {
		return "", pi, nil, errNoSource
	}
	snapshot := in.Snapshot
	tmp := s.backupsDir("tmp", "restore-"+uuid.Must(uuid.NewV7()).String()+".dump")
	if err := os.MkdirAll(filepath.Dir(tmp), 0o700); err != nil {
		return "", pi, nil, err
	}
	defer os.Remove(tmp)
	if t.obj != nil {
		log.Logf("Extracting %s", it.File)
		if err := s.itemToFile(ctx, t, t.set, snapshot, it, tmp); err != nil {
			return "", pi, nil, err
		}
	} else {
		f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return "", pi, nil, err
		}
		log.Logf("Extracting %s", filepath.Base(it.Paths[0]))
		err = s.restic(ctx, t.repo, f, log, "dump", snapshot, it.Paths[0])
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return "", pi, nil, err
		}
	}
	release, err := s.deps.PG.Hold(ctx, log, src.Instance)
	if err != nil {
		return "", pi, nil, err
	}
	defer release()
	pi = newPlanItem(it)
	if err := s.planDatabase(ctx, &pi, src, in); err != nil {
		return "", pi, nil, err
	}
	if pi.Blocker != "" {
		return "", pi, nil, errors.New(pi.Blocker)
	}
	for _, n := range pi.Notes {
		log.Logf("note: %s", n)
	}
	mode, owner := "new", pi.Owner
	if pi.Action == "replace" {
		mode, owner = "clean", ""
	} else {
		log.Logf("Restoring into the new database %s owned by %s", pi.Target, cmp.Or(owner, "the instance user"))
	}
	p, _, err := s.deps.PG.PrepareRestore(ctx, src.Instance, postgres.RestoreInput{Path: tmp, Database: pi.Target, Mode: mode, Owner: owner}, actor)
	var fe *fielderr.Error
	if err != nil && mode == "clean" && errors.As(err, &fe) && fe.Field == "database" {
		log.Logf("Database %s is gone: restoring it as a new database", pi.Target)
		p, _, err = s.deps.PG.PrepareRestore(ctx, src.Instance, postgres.RestoreInput{Path: tmp, Database: pi.Target, Mode: "new", Owner: pi.Owner}, actor)
	}
	if err != nil {
		return "", pi, nil, err
	}
	if err := s.deps.PG.RunRestore(ctx, log, *p); err != nil {
		return "", pi, nil, err
	}
	return p.SafetyID, pi, nil, nil
}

func (s *Service) restoreVolume(ctx context.Context, log Logger, t target, snapshot string, it BackupItem, m *manifest, subs []string) (warnings []string, saved string, err error) {
	src, ok := findSource(m.Sources, it.Key)
	if !ok {
		return nil, "", errNoSource
	}
	vols, err := s.volumes(ctx)
	if err != nil {
		return nil, "", err
	}
	v, ok := vols[src.Runtime+"/"+src.Volume]
	if !ok || v.mountpoint == "" {
		return nil, "", fmt.Errorf("volume %s does not exist; create it or restore into a directory", src.Volume)
	}
	if err := foreignLinkIn(v.mountpoint); err != nil {
		return nil, "", err
	}
	if v.system && len(v.running) > 0 {
		return nil, "", fmt.Errorf("volume %s is used by a running system container; restore it into a new volume", src.Volume)
	}
	var stopped []string
	keepStopped := false
	defer func() {
		if keepStopped {
			return
		}
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		started := 0
		for _, id := range stopped {
			if _, err := s.deps.Containers.Action(sctx, id, "start"); err != nil {
				log.Logf("warning: start %s: %v", short(id), err)
				warnings = append(warnings, "container "+short(id)+" did not start: "+err.Error())
				continue
			}
			started++
		}
		if started > 0 {
			log.Logf("Started %d container(s)", started)
		}
	}()
	for _, id := range v.running {
		if _, err := s.deps.Containers.Action(ctx, id, "stop"); err != nil {
			return nil, "", fmt.Errorf("stop %s: %w", short(id), err)
		}
		stopped = append(stopped, id)
	}
	if len(stopped) > 0 {
		log.Logf("Stopped %d container(s)", len(stopped))
	}
	job := safetyJob{reason: "restore:" + src.Volume, pinned: true}
	job.add(src, src.Volume, v.mountpoint)
	saved, err = s.safetyBackup(ctx, log, job)
	if err != nil {
		return nil, "", fmt.Errorf("nothing was restored: %w", err)
	}
	if err := s.restoreSpots(ctx, log, t, snapshot, it, itemSpots(it, v.mountpoint, subs)); err != nil {
		if errors.Is(err, errUnchanged) {
			return nil, saved, err
		}
		keepStopped = true
		log.Logf("The containers stay stopped: the volume may be half restored")
		return nil, saved, fmt.Errorf("%w; the containers stay stopped, the state before the restore is in safety snapshot %s", err, saved)
	}
	return nil, saved, nil
}

func (s *Service) restorePath(ctx context.Context, log Logger, t target, snapshot string, it BackupItem, subs []string) (string, error) {
	spots := itemSpots(it, it.Paths[0], subs)
	if t.foreign {
		if err := foreignEscape(s.deps.ForeignRoots, spots); err != nil {
			return "", err
		}
	}
	job := safetyJob{reason: "restore:" + it.Paths[0], pinned: true}
	for _, sp := range spots {
		if err := foreignLinkIn(sp.live); err != nil {
			return "", err
		}
		if _, err := os.Lstat(sp.live); err == nil {
			job.add(BackupSource{Kind: SourcePath, Path: sp.live}, sp.live, sp.live)
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	saved := ""
	if len(job.paths) > 0 {
		var err error
		if saved, err = s.safetyBackup(ctx, log, job); err != nil {
			return "", fmt.Errorf("nothing was restored: %w", err)
		}
	}
	if err := s.restoreSpots(ctx, log, t, snapshot, it, spots); err != nil {
		if saved == "" {
			return "", err
		}
		return saved, fmt.Errorf("%w; the state before the restore is in safety snapshot %s", err, saved)
	}
	return saved, nil
}

func (s *Service) restoreSpots(ctx context.Context, log Logger, t target, snapshot string, it BackupItem, spots []spot) error {
	if t.obj != nil && len(spots) > 1 {
		if fi, err := os.Lstat(spots[0].root); err == nil && fi.IsDir() {
			return s.archiveSpots(ctx, log, t, snapshot, it, spots)
		}
	}
	var errs []error
	changed := false
	for _, sp := range spots {
		if len(spots) > 1 {
			log.Logf("Restoring %s", sp.live)
		}
		err := s.restoreSpot(ctx, log, t, snapshot, it, sp)
		if err != nil {
			if len(spots) > 1 {
				err = fmt.Errorf("%s: %w", sp.live, err)
			}
			errs = append(errs, err)
		}
		if err == nil || !errors.Is(err, errUnchanged) {
			changed = true
		}
	}
	if len(errs) == 0 || !changed {
		return errors.Join(errs...)
	}
	msgs := make([]string, 0, len(errs))
	for _, err := range errs {
		msgs = append(msgs, err.Error())
	}
	return errors.New(strings.Join(msgs, "; "))
}

func (s *Service) restoreSpot(ctx context.Context, log Logger, t target, snapshot string, it BackupItem, sp spot) error {
	if err := sp.linkOnTheWay(); err != nil {
		return fmt.Errorf("%w; %w", err, errUnchanged)
	}
	if s.holdsKey(sp.live) {
		return fmt.Errorf("%s: %w; %w", sp.live, errKeptKey, errUnchanged)
	}
	fi, err := os.Lstat(sp.live)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return s.restoreLeaf(ctx, log, t, snapshot, it, sp)
	case err != nil:
		return fmt.Errorf("%w; %w", err, errUnchanged)
	case fi.IsDir():
		return s.replaceTree(ctx, log, t, snapshot, it, sp)
	}
	return s.restoreLeaf(ctx, log, t, snapshot, it, sp)
}

func (s *Service) replaceTree(ctx context.Context, log Logger, t target, snapshot string, it BackupItem, sp spot) error {
	if err := foreignLinkIn(sp.live); err != nil {
		return fmt.Errorf("%w; %w", err, errUnchanged)
	}
	pin, err := pinDir(sp.live)
	if err != nil {
		return fmt.Errorf("%w; %w", err, errUnchanged)
	}
	defer func() { _ = pin.Close() }()
	if err := s.fenced(t, it, pin); err != nil {
		return fmt.Errorf("%w; %w", err, errUnchanged)
	}
	if err := pin.noMounts(); err != nil {
		return fmt.Errorf("%w; %w", err, errUnchanged)
	}
	target := pin.path()
	keep, err := s.keepLive(ctx, t, sp.live)
	if err != nil {
		return fmt.Errorf("%w; %w", err, errUnchanged)
	}
	if t.obj == nil {
		return s.restoreInto(ctx, log, t, snapshot, sp.snap, pin, true, keep)
	}
	r, err := openItem(ctx, t.obj, t.set, snapshot, it)
	if err != nil {
		return fmt.Errorf("%w; %w", err, errUnchanged)
	}
	defer r.Close()
	cleared := false
	err = extractWith(ctx, r, target, extractOpts{strip: sp.tar, keep: keep, log: log, before: func() error {
		cleared = true
		return clearDir(target, keep)
	}})
	switch {
	case !cleared && err != nil:
		return fmt.Errorf("read %s: %w; %w", it.Label, err, errUnchanged)
	case !cleared:
		return fmt.Errorf("%s is not in the archive; %w", sp.live, errUnchanged)
	}
	return pin.named(err)
}

func (s *Service) FailStale(ctx context.Context) error {
	act, err := s.deps.Store.Q.ActiveBackupRuns(ctx)
	if err != nil {
		return err
	}
	for _, a := range act {
		if s.deps.Runner != nil && a.JobID != "" {
			if j, err := s.deps.Runner.Get(ctx, a.JobID); err == nil && j.Status == jobs.StatusQueued {
				continue
			}
		}
		s.finish(ctx, a.ID, a.StartedAt, result{status: "failed", err: "interrupted by a panel restart"})
	}
	s.resumePaused(ctx)
	s.sweepTemp()
	if list, err := s.stages(ctx); err != nil {
		slog.Warn("read restore staging folders", "err", err)
	} else if len(list) > 0 {
		go func() {
			defer crash.Recover("backups.sweepStages", nil)
			s.sweepStages(context.WithoutCancel(ctx), list)
		}()
	}
	return nil
}

func (s *Service) sweepTemp() {
	if left, err := filepath.Glob(s.backupsDir("tmp", "restore-*.dump")); err == nil {
		for _, f := range left {
			_ = os.Remove(f)
		}
	}
	stage, err := os.ReadDir(s.backupsDir("stage"))
	if err != nil {
		return
	}
	for _, e := range stage {
		_ = os.RemoveAll(s.backupsDir("stage", e.Name()))
	}
}

func (s *Service) reconcile(ctx context.Context) {
	if s.deps.Runner == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	act, err := s.deps.Store.Q.ActiveBackupRuns(ctx)
	if err != nil {
		return
	}
	for _, a := range act {
		if a.JobID == "" {
			if s.now().Sub(a.StartedAt) > time.Minute {
				s.finish(ctx, a.ID, a.StartedAt, result{status: "failed", err: "the run has no job"})
			}
			continue
		}
		j, err := s.deps.Runner.Get(ctx, a.JobID)
		if errors.Is(err, jobs.ErrNotFound) || err == nil && j.Done() {
			s.finish(ctx, a.ID, a.StartedAt, result{status: "failed", err: "the job ended without finishing the run"})
		}
	}
}

func (s *Service) Run(ctx context.Context) {
	for {
		s.tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		case <-time.After(30 * time.Second):
		}
	}
}

func (s *Service) tick(ctx context.Context) {
	s.reconcile(ctx)
	s.ReportSwap(ctx)
	s.sweepStage(ctx)
	rows, err := s.deps.Store.Q.ListBackupSets(ctx, store.LocalNode)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("list backup sets", "err", err)
		}
		return
	}
	held := s.RestoreHold(ctx) != nil
	act, _ := s.deps.Store.Q.ActiveBackupRuns(ctx)
	busy := map[string]bool{}
	for _, a := range act {
		busy[a.SetID] = true
	}
	s.sweepOffers()
	devices, err := s.deviceSets(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("list computers that keep backups", "err", err)
		}
		return
	}
	now := s.now()
	for _, r := range rows {
		if dev, ok := devices[r.ID]; ok {
			s.tickDevice(ctx, r, dev, now, held || busy[r.ID])
			continue
		}
		if r.Enabled != 1 || busy[r.ID] {
			continue
		}
		sp, err := setSpec(r)
		if err != nil {
			continue
		}
		kind := s.dueKind(ctx, r, sp, now, held)
		if kind == "" {
			continue
		}
		if _, _, err := s.Start(ctx, r.ID, kind, "schedule", "", nil, false); err != nil && !errors.Is(err, ErrBusy) && ctx.Err() == nil {
			slog.Error("start backup "+kind, "set", r.Name, "err", err)
		}
	}
}

func (s *Service) dueKind(ctx context.Context, set db.BackupSet, sp BackupSetSpec, now time.Time, held bool) string {
	if sp.Schedule != "" && !held {
		if next, err := s.nextRun(ctx, set, sp); err == nil && !next.After(now) {
			return "backup"
		}
	}
	switch {
	case sp.Check && s.due(ctx, set.ID, "check", checkEvery, now):
		return "check"
	case sp.TestRestore && s.due(ctx, set.ID, "test", testEvery, now):
		return "test"
	}
	return ""
}

func (s *Service) due(ctx context.Context, setID, kind string, every time.Duration, now time.Time) bool {
	last, err := s.deps.Store.Q.LastBackupRunOfKind(ctx, db.LastBackupRunOfKindParams{SetID: setID, Kind: kind})
	if err == nil {
		return now.Sub(last.StartedAt) >= every
	}
	b, err := s.deps.Store.Q.LastBackupRunOfKind(ctx, db.LastBackupRunOfKindParams{SetID: setID, Kind: "backup"})
	return err == nil && (b.Status == "succeeded" || b.Status == "partial")
}
