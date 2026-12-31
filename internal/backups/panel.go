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

	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type PanelRestore struct {
	Actor      string
	ForgetUndo bool
	Unsigned   bool
	NoSetName  bool
	Restic     string
	Repo       string
	Snapshot   string
	Target     string
	Env        []string
	Rclone     string
	Options    []string
	Archive    string
	Box        *secrets.Box
	Carry      CarryRevoked
	Out        io.Writer
}

type PanelRestored struct {
	Snapshot string
	SetID    string
	Set      string
	Paths    []string
	Database string
	Other    []string
	Access   PanelRestoreAccess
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
		return o.restore(ctx, snap, m.Set, stage, m.Items[idx], m.Items)
	}
	return nil, errors.New("no snapshot with the panel was found in the repository")
}

func (o PanelRestore) restore(ctx context.Context, snap resticSnapshot, set, stage string, it BackupItem, items []BackupItem) (*PanelRestored, error) {
	dbFile := filepath.Join(stage, "panel", "ingrest.db")
	data, err := stageData(stage)
	if err != nil {
		return nil, err
	}
	if err := checkSwapEnd(filepath.Join(o.Target, data), o.ForgetUndo); err != nil {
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
	setID := filepath.Base(stage)
	access := settleAccess(ctx, asLogger(o.Out), src, filepath.Join(o.Target, data, "ingrest.db"), o.Carry)
	hold := RestoreHold{SetID: setID, Set: set, Snapshot: short8(snap.ID), Taken: snap.Time.UTC(), Actor: o.Actor, Items: holdItems(items)}
	if err := markRestored(ctx, src, hold); err != nil {
		o.dropStage(stage, data)
		return nil, fmt.Errorf("update the panel database from the backup, nothing was changed: %w", err)
	}
	reopen := func() {}
	if o.ForgetUndo {
		if reopen, err = endSwap(ctx, o.Target, data); err != nil {
			o.dropStage(stage, data)
			return nil, err
		}
	}
	paths := slices.DeleteFunc(slices.Clone(it.Paths), func(p string) bool { return p == dbFile })
	if len(paths) > 0 {
		args := []string{"restore", snap.ID, "--target", o.Target}
		for _, p := range paths {
			args = append(args, "--include", p)
		}
		if err := o.run(ctx, o.Out, args...); err != nil {
			reopen()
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
	if err := moveDB(src, dst); err != nil {
		discardRestored(dst, undo)
		o.dropStage(stage, data)
		return nil, err
	}
	if kept > 0 {
		_, _ = fmt.Fprintf(o.Out, "The replaced database is kept as %s until the next panel restore\n", dst+preRestore)
	}
	if o.ForgetUndo {
		dropSwapCopies(o.Target, data)
	}
	o.dropStage(stage, data)
	other := slices.DeleteFunc(slices.Clone(snap.Paths), func(p string) bool { return p == stage || slices.Contains(it.Paths, p) })
	return &PanelRestored{Snapshot: snap.ShortID, SetID: setID, Set: set, Paths: paths, Database: dst, Other: other, Access: access}, nil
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

func moveDB(src, dst string) error {
	for _, suffix := range []string{"-wal", "-shm", ""} {
		err := os.Rename(src+suffix, dst+suffix)
		if errors.Is(err, os.ErrNotExist) && suffix != "" {
			err = os.Remove(dst + suffix)
			if errors.Is(err, os.ErrNotExist) {
				err = nil
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func discardRestored(db string, putBack func()) {
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(db + suffix)
	}
	putBack()
}

func markRestored(ctx context.Context, path string, hold RestoreHold) error {
	st, err := store.Open(ctx, path)
	if err != nil {
		return err
	}
	defer st.Close()
	now := store.Now()
	hold.At = now
	return st.Tx(ctx, func(q *db.Queries) error {
		if err := q.CancelOpenJobs(ctx, db.CancelOpenJobsParams{Error: "interrupted by a panel restore", FinishedAt: store.NullTime(now)}); err != nil {
			return err
		}
		if err := markRotatingRestored(ctx, q); err != nil {
			return err
		}
		if err := q.MarkRestoredBackupRuns(ctx, db.MarkRestoredBackupRunsParams{Snapshot: hold.Snapshot, FinishedAt: sql.NullTime{Time: hold.Taken, Valid: true}, SetID: hold.SetID}); err != nil {
			return err
		}
		if err := q.DeleteSetting(ctx, restoreFailedSetting); err != nil {
			return err
		}
		if err := errors.Join(q.DeleteAllSessions(ctx), q.DeleteAllTrustedDevices(ctx)); err != nil {
			return err
		}
		return setRestoreHold(ctx, q, hold)
	})
}

func checkArchiveDB(ctx context.Context, st localStore, folder, snap string, it BackupItem, near string, allow []string) (string, func(), error) {
	if err := os.MkdirAll(near, 0o700); err != nil {
		return "", nil, err
	}
	tmp, err := os.MkdirTemp(near, ".restore-check-")
	if err != nil {
		return "", nil, err
	}
	drop := func() { _ = os.RemoveAll(tmp) }
	r, err := openItem(ctx, st, folder, snap, it)
	if err != nil {
		drop()
		return "", nil, err
	}
	err = extractTar(ctx, r, tmp, "", allow, asLogger(io.Discard))
	_ = r.Close()
	path := filepath.Join(tmp, allow[0])
	if err == nil {
		err = store.CheckChain(ctx, path)
	}
	if err != nil {
		drop()
		return "", nil, err
	}
	return path, drop, nil
}

var ErrUnsignedArchive = errors.New("the list of this snapshot is not signed by the master key of this server: it is from another server, from an older version, or was changed")

func RestorePanelArchive(ctx context.Context, o PanelRestore) (*PanelRestored, error) {
	target, forgetUndo, out := o.Target, o.ForgetUndo, o.Out
	if out == nil {
		out = io.Discard
	}
	if target == "" {
		target = "/"
	}
	dir, err := filepath.Abs(o.Archive)
	if err != nil {
		return nil, err
	}
	snap, setDir := filepath.Base(dir), filepath.Dir(dir)
	if !archiveSnapRe.MatchString(snap) {
		return nil, fmt.Errorf("%s is not a snapshot folder (<storage>/<set id>/<YYYYMMDDTHHMMSSZ>)", dir)
	}
	st := localStore{root: filepath.Dir(setDir)}
	folder := filepath.Base(setDir)
	m, err := readArchiveManifest(ctx, st, folder, snap, newManifestKey(o.Box))
	if err != nil {
		return nil, err
	}
	set := folder
	if o.NoSetName {
		set = m.SetID
	}
	if err := m.belongs(set, snap); err != nil {
		return nil, err
	}
	if m.unsigned && o.Box != nil && !o.Unsigned {
		return nil, ErrUnsignedArchive
	}
	if m.unsigned {
		_, _ = fmt.Fprintln(out, "The list of this snapshot is not signed by the master key of this server (a new server, an older backup or a changed file): go on only if you trust the storage")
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
	if err := checkSwapEnd(filepath.Join(target, data), forgetUndo); err != nil {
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
	checked, drop, err := checkArchiveDB(ctx, st, folder, snap, it, filepath.Dir(dst), allow)
	if err != nil {
		return nil, fmt.Errorf("the panel database in the backup: %w", err)
	}
	defer drop()
	at, _ := time.Parse(archiveLayout, snap)
	hold := RestoreHold{SetID: setID, Set: m.Set, Snapshot: snap, Taken: at.UTC(), Actor: o.Actor, Items: holdItems(m.Items)}
	access := settleAccess(ctx, asLogger(out), checked, dst, o.Carry)
	if err := markRestored(ctx, checked, hold); err != nil {
		return nil, fmt.Errorf("update the panel database from the backup, nothing was changed: %w", err)
	}
	r, err := openItem(ctx, st, folder, snap, it)
	if err != nil {
		return nil, err
	}
	if forgetUndo {
		if _, err := endSwap(ctx, target, data); err != nil {
			_ = r.Close()
			return nil, err
		}
	}
	putBack, kept, err := setAside(dst)
	if err != nil {
		_ = r.Close()
		return nil, err
	}
	undo := func() { discardRestored(dst, putBack) }
	err = extractTar(ctx, r, target, "", allow, asLogger(out))
	_ = r.Close()
	if err == nil {
		err = moveDB(checked, dst)
	}
	if err != nil {
		undo()
		return nil, err
	}
	if kept > 0 {
		_, _ = fmt.Fprintf(out, "The replaced database is kept as %s until the next panel restore\n", dst+preRestore)
	}
	if forgetUndo {
		dropSwapCopies(target, data)
	}
	var other []string
	for _, x := range m.Items {
		if x.Kind != SourcePanel {
			other = append(other, x.Label+" ("+x.File+")")
		}
	}
	return &PanelRestored{Snapshot: snap, SetID: setID, Set: m.Set, Paths: slices.Clone(it.Paths[1:]), Database: dst, Other: other, Access: access}, nil
}
