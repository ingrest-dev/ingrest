package backups

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type PanelRestore struct {
	Restic   string
	Repo     string
	Snapshot string
	Target   string
	Env      []string
	Rclone   string
	Options  []string
	Out      io.Writer
}

type PanelRestored struct {
	Snapshot string
	SetID    string
	Set      string
	Paths    []string
	Database string
	Other    []string
}

func (o PanelRestore) run(ctx context.Context, stdout io.Writer, args ...string) error {
	base := []string{"-r", o.Repo}
	if o.Rclone != "" {
		base = append(base, "-o", "rclone.program="+o.Rclone)
	}
	for _, opt := range o.Options {
		base = append(base, "-o", opt)
	}
	cmd := exec.CommandContext(ctx, o.Restic, append(base, args...)...)
	cmd.Env = o.Env
	var stderr bytes.Buffer
	cmd.Stdout = stdout
	cmd.Stderr = io.MultiWriter(&stderr, o.Out)
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return &ResticError{Code: ee.ExitCode(), Stderr: stderr.String()}
		}
		return err
	}
	return nil
}

var stageMarker = string(filepath.Separator) + filepath.Join("backups", "stage") + string(filepath.Separator)

func stagePath(p string) bool { return strings.Contains(p, stageMarker) }

func stageData(p string) (string, error) {
	i := strings.LastIndex(p, stageMarker)
	if i <= 0 {
		return "", fmt.Errorf("unexpected staging path %s", p)
	}
	return p[:i], nil
}

func (o PanelRestore) manifest(ctx context.Context, snap resticSnapshot) (*manifest, string, error) {
	quiet := o
	quiet.Out = io.Discard
	for _, p := range snap.Paths {
		if !stagePath(p) {
			continue
		}
		file := filepath.Join(p, "manifest.json")
		var out bytes.Buffer
		if err := quiet.run(ctx, &out, "dump", "--no-lock", snap.ID, file); err != nil {
			continue
		}
		var m manifest
		if err := json.Unmarshal(out.Bytes(), &m); err != nil {
			return nil, "", fmt.Errorf("manifest of %s: %w", snap.ShortID, err)
		}
		if err := m.check(); err != nil {
			return nil, "", fmt.Errorf("manifest of %s: %w", snap.ShortID, err)
		}
		return &m, p, nil
	}
	return nil, "", errors.New("not an Ingrest snapshot")
}

func RestorePanel(ctx context.Context, o PanelRestore) (*PanelRestored, error) {
	if o.Out == nil {
		o.Out = io.Discard
	}
	if o.Target == "" {
		o.Target = "/"
	}
	var out bytes.Buffer
	args := []string{"snapshots", "--json", "--no-lock", "--tag", "ingrest"}
	if o.Snapshot != "" && o.Snapshot != "latest" {
		args = append(args, o.Snapshot)
	}
	if err := o.run(ctx, &out, args...); err != nil {
		return nil, err
	}
	var snaps []resticSnapshot
	if err := json.Unmarshal(out.Bytes(), &snaps); err != nil {
		return nil, err
	}
	slices.SortFunc(snaps, func(a, b resticSnapshot) int { return b.Time.Compare(a.Time) })
	for i, snap := range snaps {
		if i >= 20 {
			break
		}
		m, stage, err := o.manifest(ctx, snap)
		if err != nil {
			continue
		}
		idx := slices.IndexFunc(m.Items, func(it BackupItem) bool { return it.Kind == SourcePanel })
		if idx < 0 {
			continue
		}
		return o.restore(ctx, snap, m.Set, stage, m.Items[idx])
	}
	return nil, errors.New("no snapshot with the panel was found in the repository")
}

func (o PanelRestore) restore(ctx context.Context, snap resticSnapshot, set, stage string, it BackupItem) (*PanelRestored, error) {
	dbFile := filepath.Join(stage, "panel", "ingrest.db")
	data, err := stageData(stage)
	if err != nil {
		return nil, err
	}
	if err := o.run(ctx, o.Out, "restore", snap.ID, "--target", o.Target, "--include", dbFile); err != nil {
		o.dropStage(stage, data)
		return nil, err
	}
	src := filepath.Join(o.Target, dbFile)
	if err := store.CheckChain(ctx, src); err != nil {
		o.dropStage(stage, data)
		return nil, fmt.Errorf("the panel database in the backup: %w", err)
	}
	paths := slices.DeleteFunc(slices.Clone(it.Paths), func(p string) bool { return p == dbFile })
	if len(paths) > 0 {
		args := []string{"restore", snap.ID, "--target", o.Target}
		for _, p := range paths {
			args = append(args, "--include", p)
		}
		if err := o.run(ctx, o.Out, args...); err != nil {
			o.dropStage(stage, data)
			return nil, err
		}
	}
	dst := filepath.Join(o.Target, data, "ingrest.db")
	undo, kept, err := setAside(dst)
	if err != nil {
		o.dropStage(stage, data)
		return nil, err
	}
	if err := os.Rename(src, dst); err != nil {
		undo()
		o.dropStage(stage, data)
		return nil, err
	}
	if kept > 0 {
		_, _ = fmt.Fprintf(o.Out, "The replaced database is kept as %s\n", dst+preRestore)
	}
	o.dropStage(stage, data)
	setID := filepath.Base(stage)
	if err := markRestored(ctx, dst, setID, short8(snap.ID), snap.Time); err != nil {
		return nil, fmt.Errorf("update the restored database: %w", err)
	}
	other := slices.DeleteFunc(slices.Clone(snap.Paths), func(p string) bool { return p == stage || slices.Contains(it.Paths, p) })
	return &PanelRestored{Snapshot: snap.ShortID, SetID: setID, Set: set, Paths: paths, Database: dst, Other: other}, nil
}

func (o PanelRestore) dropStage(stage, data string) {
	_ = os.RemoveAll(filepath.Join(o.Target, stage))
	if filepath.Clean(o.Target) == "/" {
		return
	}
	for dir := filepath.Dir(stage); len(dir) > len(data); dir = filepath.Dir(dir) {
		if os.Remove(filepath.Join(o.Target, dir)) != nil {
			return
		}
	}
}

const preRestore = ".pre-restore"

func setAside(db string) (undo func(), kept int, err error) {
	var names []string
	undo = func() {
		for _, name := range names {
			_ = os.Rename(name+preRestore, name)
		}
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(db + suffix + preRestore); err != nil && !errors.Is(err, os.ErrNotExist) {
			undo()
			return nil, 0, err
		}
		err := os.Rename(db+suffix, db+suffix+preRestore)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			undo()
			return nil, 0, err
		}
		names = append(names, db+suffix)
	}
	return undo, len(names), nil
}

func markRestored(ctx context.Context, path, setID, snapshot string, at time.Time) error {
	st, err := store.Open(ctx, path)
	if err != nil {
		return err
	}
	defer st.Close()
	now := store.Now()
	if err := st.Q.CancelOpenJobs(ctx, db.CancelOpenJobsParams{Error: "interrupted by a panel restore", FinishedAt: store.NullTime(now)}); err != nil {
		return err
	}
	if err := markRotatingRestored(ctx, st.Q); err != nil {
		return err
	}
	return st.Q.MarkRestoredBackupRuns(ctx, db.MarkRestoredBackupRunsParams{Snapshot: snapshot, FinishedAt: sql.NullTime{Time: at.UTC(), Valid: true}, SetID: setID})
}

func checkArchiveDB(ctx context.Context, st localStore, folder, snap string, it BackupItem, near string, allow []string) error {
	if err := os.MkdirAll(near, 0o700); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(near, ".restore-check-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	r, err := openItem(ctx, st, folder, snap, it)
	if err != nil {
		return err
	}
	err = extractTar(ctx, r, tmp, "", allow, asLogger(io.Discard))
	_ = r.Close()
	if err != nil {
		return err
	}
	return store.CheckChain(ctx, filepath.Join(tmp, allow[0]))
}

func RestorePanelArchive(ctx context.Context, dir, target string, out io.Writer) (*PanelRestored, error) {
	if out == nil {
		out = io.Discard
	}
	if target == "" {
		target = "/"
	}
	dir = filepath.Clean(dir)
	snap, setDir := filepath.Base(dir), filepath.Dir(dir)
	if !archiveSnapRe.MatchString(snap) {
		return nil, fmt.Errorf("%s is not a snapshot folder (<storage>/<set id>/<YYYYMMDDTHHMMSSZ>)", dir)
	}
	st := localStore{root: filepath.Dir(setDir)}
	folder := filepath.Base(setDir)
	m, err := readArchiveManifest(ctx, st, folder, snap)
	if err != nil {
		return nil, err
	}
	idx := slices.IndexFunc(m.Items, func(it BackupItem) bool { return it.Kind == SourcePanel })
	if idx < 0 {
		return nil, errors.New("the snapshot has no panel")
	}
	it := m.Items[idx]
	data, err := stageData(it.Paths[0])
	if err != nil {
		return nil, err
	}
	allow := []string{stripRoot(filepath.Join(data, "ingrest.db"))}
	for _, p := range it.Paths[1:] {
		allow = append(allow, stripRoot(p))
	}
	setID := filepath.Base(filepath.Dir(filepath.Dir(it.Paths[0])))
	_, _ = fmt.Fprintf(out, "Checking %s against its SHA-256\n", it.File)
	if _, err := checkItem(ctx, st, folder, snap, it); err != nil {
		return nil, err
	}
	dst := filepath.Join(target, data, "ingrest.db")
	if err := checkArchiveDB(ctx, st, folder, snap, it, filepath.Dir(dst), allow); err != nil {
		return nil, fmt.Errorf("the panel database in the backup: %w", err)
	}
	putBack, kept, err := setAside(dst)
	if err != nil {
		return nil, err
	}
	undo := func() {
		_ = os.Remove(dst)
		putBack()
	}
	r, err := openItem(ctx, st, folder, snap, it)
	if err != nil {
		undo()
		return nil, err
	}
	err = extractTar(ctx, r, target, "", allow, asLogger(out))
	_ = r.Close()
	if err == nil {
		_, err = os.Stat(dst)
	}
	if err != nil {
		undo()
		return nil, err
	}
	if kept > 0 {
		_, _ = fmt.Fprintf(out, "The replaced database is kept as %s\n", dst+preRestore)
	}
	at, _ := time.Parse(archiveLayout, snap)
	if err := markRestored(ctx, dst, setID, snap, at); err != nil {
		return nil, fmt.Errorf("update the restored database: %w", err)
	}
	var other []string
	for _, x := range m.Items {
		if x.Kind != SourcePanel {
			other = append(other, x.Label+" ("+x.File+")")
		}
	}
	return &PanelRestored{Snapshot: snap, SetID: setID, Set: m.Set, Paths: slices.Clone(it.Paths[1:]), Database: dst, Other: other}, nil
}
