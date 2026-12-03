package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	JobRecover = "postgres.recover"

	opMajorUpgrade  = "major_upgrade"
	opMajorRollback = "major_rollback"
	opPitrRestore   = "pitr_restore"
	opPitrNew       = "pitr_new"
	opDbSwap        = "db_swap"

	phaseMoving  = "moving"
	phaseSwapped = "swapped"
)

type pgIntent struct {
	Op       string `json:"op"`
	Phase    string `json:"phase"`
	Keep     string `json:"keep,omitempty"`
	Incoming string `json:"incoming,omitempty"`
	Return   bool   `json:"return,omitempty"`
	Database string `json:"database,omitempty"`
}

func intentOf(r db.PgInstance) (*pgIntent, error) {
	if r.Intent == "" {
		return nil, nil
	}
	var in pgIntent
	if err := json.Unmarshal([]byte(r.Intent), &in); err != nil {
		return nil, fmt.Errorf("the recorded operation of %s is unreadable: %w", r.Name, err)
	}
	return &in, nil
}

func (s *Service) saveIntent(ctx context.Context, id string, in *pgIntent) error {
	raw := ""
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		raw = string(b)
	}
	return s.deps.Store.Q.SetPgIntent(context.WithoutCancel(ctx), db.SetPgIntentParams{Intent: raw, ID: id})
}

func (in *pgIntent) volumes() []string {
	var out []string
	if in.Keep != "" {
		out = append(out, in.Keep)
	}
	if in.Incoming != "" {
		out = append(out, in.Incoming)
	}
	return out
}

type dataSwap struct {
	s        *Service
	cli      *client.Client
	id       string
	in       pgIntent
	main     string
	keep     string
	incoming string
}

func (s *Service) newSwap(ctx context.Context, cli *client.Client, r db.PgInstance, in pgIntent) (*dataSwap, error) {
	w := &dataSwap{s: s, cli: cli, id: r.ID, in: in}
	var err error
	if w.main, err = volumePath(ctx, cli, ContainerName(r.Name)); err != nil {
		return nil, err
	}
	if w.keep, err = volumePath(ctx, cli, in.Keep); err != nil {
		return nil, err
	}
	if in.Incoming != "" {
		if w.incoming, err = volumePath(ctx, cli, in.Incoming); err != nil {
			return nil, err
		}
	}
	return w, nil
}

func (w *dataSwap) phase(ctx context.Context, phase string) error {
	w.in.Phase = phase
	return w.s.saveIntent(ctx, w.id, &w.in)
}

func (w *dataSwap) stash(ctx context.Context) error {
	if err := w.s.move(w.main, w.keep); err != nil {
		return err
	}
	return w.phase(ctx, phaseSwapped)
}

func (w *dataSwap) bringIn() error {
	return w.s.move(w.incoming, w.main)
}

func emptyDir(dir string) (bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, err
	}
	return len(entries) == 0, nil
}

func (w *dataSwap) revert(ctx context.Context) error {
	if w.in.Phase == phaseSwapped {
		empty, err := emptyDir(w.keep)
		if err != nil {
			return err
		}
		if empty {
			return fmt.Errorf("volume %s is empty", w.in.Keep)
		}
		if w.in.Return {
			err = w.s.move(w.main, w.incoming)
		} else {
			err = w.s.clear(w.main)
		}
		if err != nil {
			return err
		}
		if err := w.phase(ctx, phaseMoving); err != nil {
			return err
		}
	}
	if err := w.s.move(w.keep, w.main); err != nil {
		return err
	}
	empty, err := emptyDir(w.keep)
	if err != nil {
		return err
	}
	if !empty {
		return fmt.Errorf("volume %s still holds data", w.in.Keep)
	}
	return nil
}

func (s *Service) undoSwap(ctx context.Context, cli *client.Client, w *dataSwap, name string, r db.PgInstance, log Logger, starting string) error {
	if err := w.undo(ctx, cli, name, log); err != nil {
		return err
	}
	log.Logf("%s", starting)
	return s.createContainer(ctx, cli, r, log)
}

func (w *dataSwap) undo(ctx context.Context, cli *client.Client, name string, log Logger) error {
	_, _ = cli.ContainerRemove(ctx, name, client.ContainerRemoveOptions{Force: true})
	if err := w.revert(ctx); err != nil {
		log.Logf("Rollback: %v", err)
		return stranded(w.in, err)
	}
	return w.done(ctx)
}

func (w *dataSwap) done(ctx context.Context) error {
	if err := w.s.saveIntent(ctx, w.id, nil); err != nil {
		return err
	}
	bg := context.WithoutCancel(ctx)
	_, _ = w.cli.VolumeRemove(bg, w.in.Keep, client.VolumeRemoveOptions{Force: true})
	if w.in.Incoming != "" && !w.in.Return {
		_, _ = w.cli.VolumeRemove(bg, w.in.Incoming, client.VolumeRemoveOptions{Force: true})
	}
	return nil
}

func stranded(in pgIntent, cause error) error {
	return fmt.Errorf("the data could not be put back (%w); nothing was deleted, the instance stays stopped; volumes: %s", cause, strings.Join(in.volumes(), ", "))
}

const ownedRemoveWait = 5 * time.Minute

func removeOwned(ctx context.Context, cli *client.Client, name, id string) error {
	ctx, cancel := context.WithTimeout(ctx, ownedRemoveWait)
	defer cancel()
	res, err := cli.VolumeInspect(ctx, name, client.VolumeInspectOptions{})
	if cerrdefs.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if owner := res.Volume.Labels[labelPG]; owner != id {
		return fmt.Errorf("volume %s does not belong to this instance", name)
	}
	if _, err := cli.VolumeRemove(ctx, name, client.VolumeRemoveOptions{Force: true}); err != nil && !cerrdefs.IsNotFound(err) {
		return err
	}
	return nil
}

func (s *Service) removeHelpers(ctx context.Context, cli *client.Client, r db.PgInstance) {
	list, err := cli.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: make(client.Filters).Add("label", labelPG+"="+r.ID, labelComp+"=postgres-tool")})
	if err != nil {
		return
	}
	for _, c := range list.Items {
		_, _ = cli.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
	}
}

func readVolumeFile(volume, name string, limit int64) ([]byte, error) {
	root, err := os.OpenRoot(volume)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if fi, err := f.Stat(); err != nil {
		return nil, err
	} else if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", filepath.Base(name))
	}
	return io.ReadAll(io.LimitReader(f, limit))
}

func dataMajor(path string, major int) (int, error) {
	raw, err := readVolumeFile(path, filepath.Join(pgdataRel(major), "PG_VERSION"), 16)
	if err != nil {
		return 0, err
	}
	first, _, _ := strings.Cut(strings.TrimSpace(string(raw)), ".")
	n, err := strconv.Atoi(first)
	if err != nil {
		return 0, errors.New("PG_VERSION holds no version number")
	}
	return n, nil
}

func (s *Service) requireData(ctx context.Context, cli *client.Client, r db.PgInstance) error {
	path, err := volumePath(ctx, cli, ContainerName(r.Name))
	if err != nil {
		return err
	}
	major, err := dataMajor(path, int(r.Major))
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("volume %s holds no PostgreSQL %d cluster; a new container would initialize an empty server, restore the instance from a backup", ContainerName(r.Name), r.Major)
	}
	if err != nil {
		return fmt.Errorf("volume %s: %w", ContainerName(r.Name), err)
	}
	if major != int(r.Major) {
		return fmt.Errorf("volume %s holds PostgreSQL %d data, the instance is recorded as %d", ContainerName(r.Name), major, r.Major)
	}
	return nil
}

func (s *Service) settle(ctx context.Context, log Logger, r db.PgInstance) (db.PgInstance, error) {
	in, err := intentOf(r)
	if err != nil || in == nil {
		return r, err
	}
	if in.Op == opDbSwap {
		if err := s.finishDbSwap(ctx, r, in); err != nil {
			log.Logf("warning: connections to %s stay refused until the server answers: %v", in.Database, err)
			return r, nil
		}
		r.Intent = ""
		return r, nil
	}
	cli, err := s.client(ctx, r)
	if err != nil {
		return r, err
	}
	name := ContainerName(r.Name)
	log.Logf("Finishing the interrupted %s of %s", strings.ReplaceAll(in.Op, "_", " "), r.Name)
	s.removeHelpers(ctx, cli, r)
	if _, err := cli.ContainerRemove(ctx, name, client.ContainerRemoveOptions{Force: true}); err != nil && !cerrdefs.IsNotFound(err) {
		return r, err
	}
	if in.Op == opPitrNew {
		_, _ = cli.NetworkRemove(ctx, name, client.NetworkRemoveOptions{})
		if _, err := cli.VolumeRemove(ctx, name, client.VolumeRemoveOptions{Force: true}); err != nil && !cerrdefs.IsNotFound(err) {
			return r, err
		}
		if _, err := s.Forget(ctx, r.ID); err != nil {
			return r, err
		}
		s.changed("deletePgInstance", r.Name)
		return r, ErrNotFound
	}
	w, err := s.newSwap(ctx, cli, r, *in)
	if err != nil {
		return r, stranded(*in, err)
	}
	if err := w.revert(ctx); err != nil {
		return r, stranded(w.in, err)
	}
	if err := w.done(ctx); err != nil {
		return r, err
	}
	r.Intent = ""
	if err := s.requireData(ctx, cli, r); err != nil {
		return r, err
	}
	if err := s.createContainer(ctx, cli, r, log); err != nil {
		return r, err
	}
	log.Logf("%s is back on its previous data", r.Name)
	s.changed("recoverPgInstance", r.Name)
	return r, nil
}

func (s *Service) finishDbSwap(ctx context.Context, r db.PgInstance, in *pgIntent) error {
	if err := s.reopenDB(ctx, r, in.Database); err != nil {
		return err
	}
	return s.saveIntent(ctx, r.ID, nil)
}

func (s *Service) retryDbSwap(ctx context.Context, r db.PgInstance) {
	in, err := intentOf(r)
	if err != nil || in == nil || in.Op != opDbSwap {
		return
	}
	release, err := s.exclusive(r.ID)
	if err != nil {
		return
	}
	defer release()
	if err := s.finishDbSwap(ctx, r, in); err != nil {
		slog.Warn("reopen database after a restore", "instance", r.Name, "database", in.Database, "err", err)
	}
}

func (s *Service) RunRecover(ctx context.Context, log Logger, id string) error {
	r, err := s.row(ctx, id)
	if err != nil {
		return err
	}
	_, err = s.settle(ctx, log, r)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

func recoverJob(r db.PgInstance) jobs.Spec {
	return jobs.Spec{Kind: JobRecover, Target: r.Name, LockKey: "pg:" + r.ID, Params: r.ID, Actor: "system"}
}

func (s *Service) recoverIntents(ctx context.Context) error {
	rows, err := s.deps.Store.Q.ListPgIntents(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	if s.runner == nil {
		return nil
	}
	var errs []error
	for _, r := range rows {
		if _, err := s.runner.Submit(ctx, recoverJob(r)); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (s *Service) Hold(ctx context.Context, log Logger, id string) (func(), error) {
	if s.runner == nil {
		return func() {}, nil
	}
	if release, ok := s.runner.TryHold("pg:" + id); ok {
		return release, nil
	}
	log.Logf("Waiting for the running job on this instance")
	return s.runner.Hold(ctx, "pg:"+id)
}

func (s *Service) exclusive(id string) (func(), error) {
	if s.runner == nil {
		return func() {}, nil
	}
	release, ok := s.runner.TryHold("pg:" + id)
	if !ok {
		return nil, ErrJobActive
	}
	return release, nil
}

func (s *Service) canceledDump(ctx context.Context, j *jobs.Job) {
	var p DumpParams
	if err := json.Unmarshal(j.Params, &p); err == nil && p.DumpID != "" {
		s.FailDump(ctx, p.DumpID)
	}
}

func (s *Service) canceledDrop(ctx context.Context, j *jobs.Job) {
	var p DropParams
	if err := json.Unmarshal(j.Params, &p); err == nil && p.DumpID != "" {
		s.FailDump(ctx, p.DumpID)
	}
}

func (s *Service) canceledRestore(ctx context.Context, j *jobs.Job) {
	var p RestoreParams
	if err := json.Unmarshal(j.Params, &p); err == nil && p.SafetyID != "" {
		s.FailDump(ctx, p.SafetyID)
	}
}

func (s *Service) canceledCreate(ctx context.Context, j *jobs.Job) {
	var id string
	if err := json.Unmarshal(j.Params, &id); err == nil && id != "" {
		_, _ = s.Forget(context.WithoutCancel(ctx), id)
	}
}

func (s *Service) canceledPitrRestore(ctx context.Context, j *jobs.Job) {
	var p PitrRestoreParams
	if err := json.Unmarshal(j.Params, &p); err == nil && p.Target != "" && p.Target != p.Source {
		_, _ = s.Forget(context.WithoutCancel(ctx), p.Target)
	}
}

func (s *Service) canceledPitrBackup(_ context.Context, j *jobs.Job) {
	var p PitrBackupParams
	if err := json.Unmarshal(j.Params, &p); err == nil {
		s.pitr.mu.Lock()
		delete(s.pitr.pending, p.ID)
		s.pitr.mu.Unlock()
	}
}
