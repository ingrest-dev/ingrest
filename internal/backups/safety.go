package backups

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/randutil"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	JobSafetyRestore  = "backups.safety_restore"
	safetySet         = "safety"
	safetyTag         = "ingrest-safety"
	safetySetting     = "backups.safety_password"
	safetyKeepWithin  = "14d"
	safetyKeepLast    = "3"
	safetyRestoreMode = "new"
)

var (
	reasonRe     = regexp.MustCompile(`[^A-Za-z0-9_.:@/-]+`)
	volumeNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
)

type SafetyVolume struct {
	Runtime string `json:"runtime"`
	Name    string `json:"name"`
}

type SafetySnapshot struct {
	ID      string         `json:"id"`
	ShortID string         `json:"short_id"`
	Time    time.Time      `json:"time"`
	Reason  string         `json:"reason" doc:"What the snapshot was taken for, e.g. update:nginx or stack:crm"`
	Volumes []SafetyVolume `json:"volumes"`
	Paths   []string       `json:"paths,omitempty" doc:"Folders and files a snapshot taken before a restore holds"`
	Added   int64          `json:"added"`
	Total   int64          `json:"total"`
}

type SafetyOverview struct {
	Snapshots []SafetySnapshot `json:"snapshots"`
	Size      int64            `json:"size" doc:"Bytes the local safety repository takes"`
	Path      string           `json:"path"`
	Keep      string           `json:"keep" doc:"Retention: snapshots of the last 14 days plus the last 3 per volume set"`
}

type SafetyRestoreInput struct {
	Item   string `json:"item,omitempty" maxLength:"4200" doc:"Item of the snapshot: volume:<runtime>/<name> or path:<absolute path>; wins over volume"`
	Volume string `json:"volume,omitempty" minLength:"3" maxLength:"300" doc:"runtime/name of a volume in the snapshot"`
	Mode   string `json:"mode" enum:"new,original" doc:"new: into a new volume, a folder into <data>/backups/restores/<job>; original: over the existing volume (its containers are stopped meanwhile) or folder"`
	Name   string `json:"name,omitempty" maxLength:"128" doc:"new mode of a volume: volume name; default <name>-restored-<snapshot>"`
}

type SafetyParams struct {
	Snapshot string             `json:"snapshot"`
	Input    SafetyRestoreInput `json:"input"`
}

type writerLog struct{ w io.Writer }

func (l writerLog) Logf(format string, args ...any) { fmt.Fprintf(l.w, format+"\n", args...) }
func (l writerLog) Write(p []byte) (int, error)     { return l.w.Write(p) }

func asLogger(w io.Writer) Logger {
	if l, ok := w.(Logger); ok {
		return l
	}
	return writerLog{w}
}

func (s *Service) safetyPassword(ctx context.Context) (string, error) {
	s.safetyKeyMu.Lock()
	defer s.safetyKeyMu.Unlock()
	raw, err := s.deps.Store.Q.GetSetting(ctx, safetySetting)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if raw != "" {
		sealed, err := base64.StdEncoding.DecodeString(raw)
		if err != nil {
			return "", err
		}
		pw, err := s.deps.Box.Open(sealed, safetySetting)
		return string(pw), err
	}
	if _, err := os.Stat(filepath.Join(s.safetyPath(), "config")); err == nil {
		return "", ErrSafetyKey
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	pw := randutil.Token(32)
	sealed, err := s.deps.Box.Seal([]byte(pw), safetySetting)
	if err != nil {
		return "", err
	}
	if err := s.deps.Store.Q.SetSetting(ctx, db.SetSettingParams{Key: safetySetting, Value: base64.StdEncoding.EncodeToString(sealed), UpdatedAt: store.Now()}); err != nil {
		return "", err
	}
	return pw, nil
}

func (s *Service) safetyPath() string { return s.backupsDir("safety") }

func (s *Service) safetyTarget(ctx context.Context) (target, error) {
	pw, err := s.safetyPassword(ctx)
	if err != nil {
		return target{}, err
	}
	v := storageView{id: safetySet, name: "safety", kind: KindLocal, cfg: storageConfig{Path: s.safetyPath()}}
	r, err := s.repoAt(v, "", pw)
	if err != nil {
		return target{}, err
	}
	return target{view: v, repo: r}, nil
}

func (s *Service) SnapshotVolumes(ctx context.Context, out io.Writer, reason, runtime string, names []string) error {
	return s.snapshotWhere(ctx, asLogger(out), reason, names, func(v containers.VolumeItem) bool {
		return v.Runtime == runtime && slices.Contains(names, v.Name)
	})
}

func (s *Service) SnapshotStack(ctx context.Context, out io.Writer, runtime, project string, volumes []string) error {
	return s.snapshotWhere(ctx, asLogger(out), "stack:"+project, nil, stackVolume(runtime, project, volumes))
}

func stackVolume(runtime, project string, volumes []string) func(containers.VolumeItem) bool {
	return func(v containers.VolumeItem) bool {
		return v.Runtime == runtime && (v.Stack == project || slices.Contains(volumes, v.Name))
	}
}

func (s *Service) snapshotWhere(ctx context.Context, log Logger, reason string, want []string, match func(containers.VolumeItem) bool) error {
	if s.deps.Containers == nil {
		return errors.New("no container runtime")
	}
	all, err := s.deps.Containers.ListVolumes(ctx)
	if err != nil {
		return err
	}
	job := safetyJob{reason: reason}
	var names []string
	for _, v := range all {
		if !match(v) || v.Mountpoint == "" {
			continue
		}
		job.add(BackupSource{Kind: SourceVolume, Runtime: v.Runtime, Volume: v.Name}, v.Name, v.Mountpoint)
		names = append(names, v.Name)
		for _, c := range v.Containers {
			if c.State == "running" {
				job.running = append(job.running, c.ID)
			}
		}
	}
	missing := slices.DeleteFunc(slices.Clone(want), func(n string) bool { return slices.Contains(names, n) })
	if len(missing) > 0 {
		return fmt.Errorf("no safety snapshot: volume(s) %s not found or not readable", strings.Join(missing, ", "))
	}
	if len(job.paths) == 0 {
		log.Logf("No volumes to snapshot")
		return nil
	}
	log.Logf("Snapshotting volume(s) %s into the local safety repository", strings.Join(names, ", "))
	_, err = s.safetyBackup(ctx, log, job)
	return err
}

type safetyJob struct {
	reason  string
	sources []BackupSource
	items   []BackupItem
	tags    []string
	paths   []string
	running []string
	pinned  bool
}

func (j *safetyJob) add(src BackupSource, label, path string) {
	j.sources = append(j.sources, src)
	j.items = append(j.items, BackupItem{Key: sourceKey(src), Kind: src.Kind, Label: label, Paths: []string{path}})
	if src.Kind == SourceVolume {
		j.tags = append(j.tags, "--tag", "vol:"+src.Runtime+"/"+src.Volume)
	}
	j.paths = append(j.paths, path)
}

func (s *Service) safetyBackup(ctx context.Context, log Logger, job safetyJob) (string, error) {
	s.safetyMu.Lock()
	defer s.safetyMu.Unlock()
	t, err := s.safetyTarget(ctx)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(s.safetyPath(), 0o700); err != nil {
		return "", err
	}
	if _, err := s.ensureRepo(ctx, t.repo, log, false); err != nil {
		return "", err
	}
	dir := s.backupsDir("stage", safetySet)
	if err := os.RemoveAll(dir); err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	m := manifest{Set: safetySet, Created: time.Now().UTC(), Sources: job.sources, Items: job.items}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), raw, 0o600); err != nil {
		return "", err
	}
	args := []string{"backup", "--json", "--tag", safetyTag, "--tag", "for:" + strings.Trim(reasonRe.ReplaceAllString(job.reason, "-"), "-"), "--host", "ingrest"}
	args = append(args, job.tags...)
	args = append(append(args, dir), job.paths...)
	slices.Sort(job.running)
	pw := &progressWriter{log: log, last: -5}
	unpause, _ := s.pause(ctx, log, slices.Compact(job.running))
	err = s.restic(ctx, t.repo.backing(job.paths), pw, log, args...)
	unpause()
	if err != nil {
		return "", fmt.Errorf("safety snapshot: %w", err)
	}
	log.Logf("Safety snapshot %s: %s processed, %s added", short8(pw.summary.SnapshotID), fsutil.HumanBytes(pw.summary.TotalBytes), fsutil.HumanBytes(pw.summary.DataAdded))
	if !job.pinned {
		if err := s.restic(ctx, t.repo, io.Discard, log, "forget", "--prune", "--tag", safetyTag, "--group-by", "paths", "--keep-within", safetyKeepWithin, "--keep-last", safetyKeepLast); err != nil {
			log.Logf("warning: safety retention: %v", err)
		}
	}
	return short8(pw.summary.SnapshotID), nil
}

func (s *Service) Safety(ctx context.Context) (*SafetyOverview, error) {
	out := &SafetyOverview{Snapshots: []SafetySnapshot{}, Path: s.safetyPath(), Keep: "14d + last " + safetyKeepLast}
	if _, err := os.Stat(filepath.Join(s.safetyPath(), "config")); err != nil {
		return out, nil
	}
	t, err := s.safetyTarget(ctx)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	var snaps []resticSnapshot
	if err := s.resticJSON(ctx, t.repo, &snaps, "snapshots", "--no-lock", "--tag", safetyTag); err != nil {
		return nil, err
	}
	stage := s.backupsDir("stage", safetySet)
	for i := len(snaps) - 1; i >= 0; i-- {
		sn := snaps[i]
		v := SafetySnapshot{ID: sn.ID, ShortID: sn.ShortID, Time: sn.Time, Volumes: []SafetyVolume{}}
		for _, tag := range sn.Tags {
			switch {
			case strings.HasPrefix(tag, "for:"):
				v.Reason = strings.TrimPrefix(tag, "for:")
			case strings.HasPrefix(tag, "vol:"):
				rt, name, _ := strings.Cut(strings.TrimPrefix(tag, "vol:"), "/")
				v.Volumes = append(v.Volumes, SafetyVolume{Runtime: rt, Name: name})
			}
		}
		if len(v.Volumes) == 0 {
			v.Paths = slices.DeleteFunc(slices.Clone(sn.Paths), func(p string) bool { return p == stage })
		}
		if sn.Summary != nil {
			v.Added, v.Total = sn.Summary.DataAdded, sn.Summary.TotalBytes
		}
		out.Snapshots = append(out.Snapshots, v)
	}
	out.Size = fsutil.DirSize(s.safetyPath())
	return out, nil
}

func (s *Service) safetySnapshot(ctx context.Context, id string) (target, *manifest, error) {
	if !snapshotRe.MatchString(id) {
		return target{}, nil, invalid("snapshot", "invalid snapshot id")
	}
	t, err := s.safetyTarget(ctx)
	if err != nil {
		return target{}, nil, err
	}
	m, err := s.manifest(ctx, t, safetySet, id)
	if err != nil {
		var fe *fielderr.Error
		if errors.As(err, &fe) && fe.Field == "snapshot" {
			return t, nil, ErrNotFound
		}
		return t, nil, err
	}
	return t, m, nil
}

func safetyItem(m *manifest, in *SafetyRestoreInput) (BackupItem, error) {
	key, field := in.Item, "item"
	if key == "" {
		key, field = "volume:"+in.Volume, "volume"
	}
	i := slices.IndexFunc(m.Items, func(it BackupItem) bool { return it.Key == key })
	if i < 0 || m.Items[i].Kind != SourceVolume && m.Items[i].Kind != SourcePath || len(m.Items[i].Paths) == 0 {
		return BackupItem{}, invalid(field, "the snapshot has no %s", strings.TrimPrefix(strings.TrimPrefix(key, "volume:"), "path:"))
	}
	return m.Items[i], nil
}

func (s *Service) PrepareSafetyRestore(ctx context.Context, id string, in *SafetyRestoreInput) (target, lock string, err error) {
	_, m, err := s.safetySnapshot(ctx, id)
	if err != nil {
		return "", "", err
	}
	it, err := safetyItem(m, in)
	if err != nil {
		return "", "", err
	}
	in.Item = it.Key
	if it.Kind == SourcePath {
		in.Volume, in.Name = "", ""
		return it.Paths[0], "safety-restore:" + it.Key, nil
	}
	in.Volume = strings.TrimPrefix(it.Key, "volume:")
	if in.Mode == safetyRestoreMode {
		if in.Name == "" {
			_, name, _ := strings.Cut(in.Volume, "/")
			in.Name = restoredVolume(name, id)
		}
		if !volumeNameRe.MatchString(in.Name) {
			return "", "", invalid("name", "use letters, digits, '.', '_' or '-'")
		}
	} else {
		in.Name = ""
	}
	return in.Volume, it.Key, nil
}

func (s *Service) RunSafetyRestore(ctx context.Context, log Logger, jobID string, p SafetyParams) (*BackupRestoreResult, error) {
	t, m, err := s.safetySnapshot(ctx, p.Snapshot)
	if err != nil {
		return nil, err
	}
	in := p.Input
	it, err := safetyItem(m, &in)
	if err != nil {
		return nil, err
	}
	res := &BackupRestoreResult{Key: it.Key, Label: it.Label, Kind: it.Kind, Action: "replace", Target: it.Paths[0]}
	switch {
	case it.Kind == SourceVolume && in.Mode == safetyRestoreMode:
		res.Action, res.Target = "new", in.Name
		err = s.restoreNewVolume(ctx, log, t, p.Snapshot, it, m, in.Name)
	case it.Kind == SourceVolume:
		res.Target = strings.TrimPrefix(it.Key, "volume:")
		var warns []string
		warns, res.Safety, err = s.restoreVolume(ctx, log, t, p.Snapshot, it, m, nil)
		for _, w := range warns {
			log.Logf("warning: %s", w)
		}
	case in.Mode == safetyRestoreMode:
		dir := s.copiesDir(jobID)
		res.Action, res.Target = "files", filesTarget(false, dir, it)
		if out := s.restoreDir(ctx, log, t, p.Snapshot, []BackupItem{it}, nil, dir); out.status == "failed" {
			err = errors.New(out.err)
		}
		s.rotateCopies(ctx, log, jobID)
	default:
		var release func()
		if release, err = s.holdRestore(ctx, log, it); err != nil {
			break
		}
		res.Safety, err = s.restorePath(ctx, log, t, p.Snapshot, it, nil)
		release()
	}
	if err != nil {
		res.Error = err.Error()
	}
	return res, err
}

func (s *Service) DeleteSafety(ctx context.Context, id string) error {
	if _, _, err := s.safetySnapshot(ctx, id); err != nil && !errors.Is(err, ErrDamaged) {
		return err
	}
	s.safetyMu.Lock()
	defer s.safetyMu.Unlock()
	t, err := s.safetyTarget(ctx)
	if err != nil {
		return err
	}
	return s.restic(ctx, t.repo, io.Discard, discard{}, "forget", "--prune", id)
}

func (s *Service) restoreNewVolume(ctx context.Context, log Logger, t target, snapshot string, it BackupItem, m *manifest, name string) error {
	src, ok := findSource(m.Sources, it.Key)
	if !ok {
		return errNoSource
	}
	if s.deps.Containers == nil {
		return errors.New("no container runtime")
	}
	log.Logf("Creating volume %s (%s)", name, src.Runtime)
	v, err := s.deps.Containers.CreateVolume(ctx, src.Runtime, name)
	if err != nil {
		return err
	}
	if v.Mountpoint == "" {
		bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		_, _ = s.deps.Containers.RemoveVolume(bg, src.Runtime, name)
		return errors.New("the runtime did not report the volume mountpoint")
	}
	log.Logf("Restoring %s into %s", src.Volume, v.Mountpoint)
	var rerr error
	if pin, err := pinDir(v.Mountpoint); err != nil {
		rerr = err
	} else {
		defer func() { _ = pin.Close() }()
		if err := pin.noMounts(); err != nil {
			rerr = err
		} else if t.obj != nil {
			rerr = pin.named(s.extractItem(ctx, log, t, t.set, snapshot, it, pin.path(), nil))
		} else {
			rerr = s.restoreInto(ctx, log, t, snapshot, it.Paths[0], pin, false, nil)
		}
	}
	if err := rerr; err != nil {
		bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		if _, rerr := s.deps.Containers.RemoveVolume(bg, src.Runtime, name); rerr != nil {
			log.Logf("warning: remove the partial volume %s: %v", name, rerr)
		}
		return err
	}
	log.Logf("Restored into the new volume %s", name)
	return nil
}

type safetyOut struct {
	Body SafetyOverview
}

type safetyIDIn struct {
	Snapshot string `path:"snapshot" maxLength:"64"`
}

type safetyRestoreIn struct {
	Snapshot string `path:"snapshot" maxLength:"64"`
	Body     SafetyRestoreInput
}

func registerSafety(r *api.Registry, svc *Service, runner *jobs.Runner, tag string) {
	runner.Register(jobs.Kind{Name: JobSafetyRestore, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		var p SafetyParams
		if err := run.Params(&p); err != nil {
			return nil, err
		}
		return svc.RunSafetyRestore(ctx, run, run.ID(), p)
	}})

	api.Register(r, api.Op{
		ID: "getSafetySnapshots", Method: http.MethodGet, Path: "/backups/safety", Tag: tag, Scope: "backups:read", ReadOnly: true,
		Summary:     "Snapshots taken before image updates, stack applies and restores",
		Description: "A local restic repository in <data>/backups/safety; snapshots of the last 14 days and the last 3 per volume set are kept.",
	}, func(ctx context.Context, _ *struct{}) (*safetyOut, error) {
		ov, err := svc.Safety(ctx)
		if err != nil {
			return nil, apiErr(err)
		}
		return &safetyOut{Body: *ov}, nil
	})

	api.Register(r, api.Op{
		ID: "restoreSafetySnapshot", Method: http.MethodPost, Path: "/backups/safety/{snapshot}/restore", Tag: tag, Scope: "backups:write", Sudo: true, Destructive: true, Status: http.StatusAccepted,
		Summary:     "Restore a volume or folder from a safety snapshot (job)",
		Description: "new: a volume into a new volume that a container or stack can then use, a folder into <data>/backups/restores/<job> (the 3 newest copies are kept); original: over the existing volume with its containers stopped, or over the folder after a safety snapshot of it. The job result lists the target and that safety snapshot.",
	}, func(ctx context.Context, in *safetyRestoreIn) (*api.Accepted, error) {
		body := in.Body
		target, lock, err := svc.PrepareSafetyRestore(ctx, in.Snapshot, &body)
		if err != nil {
			return nil, apiErr(err)
		}
		j, err := runner.Submit(ctx, jobs.Spec{Kind: JobSafetyRestore, Target: target, LockKey: lock, Params: SafetyParams{Snapshot: in.Snapshot, Input: body}, Actor: auth.ActorOf(ctx)})
		if err != nil {
			return nil, err
		}
		audit.SetTarget(ctx, target)
		audit.Detail(ctx, "snapshot", in.Snapshot)
		audit.Detail(ctx, "item", body.Item)
		audit.Detail(ctx, "mode", body.Mode)
		audit.Detail(ctx, "job", j.ID)
		return api.NewAccepted(j.ID, string(jobs.StatusQueued)), nil
	})

	api.Register(r, api.Op{
		ID: "deleteSafetySnapshot", Method: http.MethodDelete, Path: "/backups/safety/{snapshot}", Tag: tag, Scope: "backups:write", Sudo: true, Destructive: true,
		Summary: "Forget a safety snapshot and prune its data",
	}, func(ctx context.Context, in *safetyIDIn) (*struct{}, error) {
		if err := svc.DeleteSafety(ctx, in.Snapshot); err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, in.Snapshot)
		svc.changed("deleteSafetySnapshot", in.Snapshot)
		return nil, nil
	})
}
