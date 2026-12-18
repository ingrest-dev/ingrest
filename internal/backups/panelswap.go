package backups

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/mounts"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	restoreNew           = ".restore-new"
	postRestore          = ".post-restore"
	swapFile             = "swap.json"
	swapUnit             = "ingrest-restore"
	restoreFailedSetting = "backups.restore_failed"

	swapPrepared  = "prepared"
	swapSwapping  = "swapping"
	swapSwapped   = "swapped"
	swapConfirmed = "confirmed"
	swapUndoing   = "undoing"
	swapUndone    = "undone"
	swapFailed    = "failed"
	swapEnded     = "ended"

	phaseOut   = "out"
	phaseIn    = "in"
	phaseAside = "aside"
)

var (
	ErrUpdateRunning     = errors.New("a panel update is running; restore once it is done")
	ErrUpdateUnconfirmed = errors.New("a panel update is not confirmed yet: wait until it is, or roll it back first")
	ErrSwapBusy          = errors.New("a panel restore is already being applied")
	swapConfirmAfter     = 30 * time.Second
	swapPoll             = 2 * time.Second
	recoverWait          = 2 * time.Minute
)

type SwapJournal struct {
	State     string     `json:"state"`
	Actor     string     `json:"actor,omitempty"`
	SetID     string     `json:"set_id,omitempty"`
	Set       string     `json:"set,omitempty"`
	Snapshot  string     `json:"snapshot,omitempty"`
	At        time.Time  `json:"at"`
	Dirs      []SwapDir  `json:"dirs"`
	Database  string     `json:"database"`
	DBPhase   string     `json:"db_phase,omitempty"`
	Previous  bool       `json:"previous,omitempty"`
	Failure   string     `json:"failure,omitempty"`
	Reported  bool       `json:"reported,omitempty"`
	Confirmed *time.Time `json:"confirmed,omitempty"`
	Deadline  *time.Time `json:"deadline,omitempty"`
}

type SwapDir struct {
	Path    string `json:"path"`
	Created bool   `json:"created,omitempty"`
	Phase   string `json:"phase,omitempty"`
}

type RestoreFailure struct {
	At       time.Time `json:"at"`
	Actor    string    `json:"actor,omitempty"`
	SetID    string    `json:"set_id,omitempty"`
	Set      string    `json:"set,omitempty"`
	Snapshot string    `json:"snapshot,omitempty"`
	Error    string    `json:"error" doc:"Why the restored panel was put back"`
}

func (s *Service) RestoreFailed(ctx context.Context) *RestoreFailure {
	f, err := s.readRestoreFailed(ctx)
	if err != nil {
		slog.Error("read the failed panel restore", "err", err)
	}
	return f
}

func (s *Service) readRestoreFailed(ctx context.Context) (*RestoreFailure, error) {
	raw, err := s.deps.Store.Q.GetSetting(ctx, restoreFailedSetting)
	if errors.Is(err, sql.ErrNoRows) || err == nil && raw == "" {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	f := &RestoreFailure{}
	if err := json.Unmarshal([]byte(raw), f); err != nil {
		slog.Error("read the failed panel restore", "err", err)
		return &RestoreFailure{Error: "unreadable"}, nil
	}
	return f, nil
}

func (s *Service) DismissRestoreFailed(ctx context.Context) (*RestoreFailure, error) {
	f, err := s.readRestoreFailed(ctx)
	if err != nil || f == nil {
		return nil, err
	}
	return f, s.deps.Store.Q.DeleteSetting(ctx, restoreFailedSetting)
}

type swapper struct {
	data    string
	rename  func(oldpath, newpath string) error
	updates *os.File
}

func newSwapper(data string) *swapper { return &swapper{data: data, rename: os.Rename} }

func (w *swapper) dir() string      { return filepath.Join(w.data, "restore") }
func (w *swapper) journal() string  { return filepath.Join(w.dir(), swapFile) }
func (w *swapper) previous() string { return filepath.Join(w.data, "updates", "previous") }
func (w *swapper) prevPost() string {
	return filepath.Join(w.dir(), "updates-previous"+postRestore)
}

func (w *swapper) prevAside() string {
	return filepath.Join(w.dir(), "updates-previous"+preRestore)
}

func (w *swapper) lock(ctx context.Context) (func(), error) {
	if err := os.MkdirAll(w.dir(), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(w.dir(), ".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { _ = f.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			_ = f.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (w *swapper) updatesLock() (func(), error) {
	if w.updates != nil {
		return func() {}, nil
	}
	if err := os.MkdirAll(filepath.Dir(w.previous()), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(filepath.Dir(w.previous()), ".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrUpdateRunning
		}
		return nil, err
	}
	w.updates = f
	return func() {
		w.updates = nil
		_ = f.Close()
	}, nil
}

func previousConfirmed(dir string) bool {
	raw, err := os.ReadFile(filepath.Join(dir, "release.json"))
	if err != nil {
		return !exists(filepath.Join(dir, "release.json"))
	}
	var p struct {
		Confirmed bool `json:"confirmed"`
	}
	return json.Unmarshal(raw, &p) == nil && p.Confirmed
}

func (w *swapper) load() (*SwapJournal, error) {
	raw, err := os.ReadFile(w.journal())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	j := &SwapJournal{}
	if err := json.Unmarshal(raw, j); err != nil {
		return nil, fmt.Errorf("read %s: %w", w.journal(), err)
	}
	return j, nil
}

func (w *swapper) save(j *SwapJournal) error {
	raw, err := json.Marshal(j)
	if err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(w.journal(), raw, 0o600); err != nil {
		return err
	}
	return fsutil.SyncDir(w.dir())
}

func inside(dir, p string) bool {
	return strings.HasPrefix(p, dir+string(filepath.Separator))
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func PrepareSwap(ctx context.Context, data string, j SwapJournal) error {
	w := newSwapper(data)
	unlock, err := w.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if old, err := w.load(); err != nil {
		return err
	} else if old != nil && slices.Contains([]string{swapSwapping, swapSwapped, swapUndoing}, old.State) {
		return ErrSwapBusy
	} else if err := w.settlePrevious(old); err != nil {
		return err
	}
	seen := map[string]bool{}
	paths := []string{j.Database}
	for _, d := range j.Dirs {
		paths = append(paths, d.Path)
	}
	for _, d := range paths {
		if !filepath.IsAbs(d) || filepath.Clean(d) != d || d == "/" || seen[d] {
			return fmt.Errorf("swap path %q is not a clean absolute path or is listed twice", d)
		}
		seen[d] = true
	}
	for _, a := range paths {
		for _, b := range append(slices.Clone(paths), w.dir()) {
			if a != b && (inside(a, b) || inside(b, a)) {
				return fmt.Errorf("swap paths %s and %s are inside each other", a, b)
			}
		}
	}
	unlockUpdates, err := w.updatesLock()
	if err != nil {
		return err
	}
	defer unlockUpdates()
	if exists(w.previous()) && !previousConfirmed(w.previous()) {
		return ErrUpdateUnconfirmed
	}
	tab, err := mounts.Load()
	if err != nil {
		return err
	}
	for _, d := range j.Dirs {
		if tab.MountPoint(d.Path) {
			return fmt.Errorf("%s is a mount point: restore it with ingrest restore", d.Path)
		}
		if below := tab.Below(d.Path); len(below) > 0 {
			return fmt.Errorf("%s holds other mounts (%s): restore it with ingrest restore", d.Path, strings.Join(below, ", "))
		}
	}
	for i := range j.Dirs {
		j.Dirs[i].Created, j.Dirs[i].Phase = false, ""
		if fi, err := os.Lstat(j.Dirs[i].Path + restoreNew); err != nil {
			return err
		} else if !fi.IsDir() {
			return fmt.Errorf("%s is not a folder", j.Dirs[i].Path+restoreNew)
		}
	}
	if fi, err := os.Lstat(j.Database + restoreNew); err != nil {
		return err
	} else if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a file", j.Database+restoreNew)
	}
	j.State, j.DBPhase, j.Previous, j.Failure, j.Reported, j.Confirmed, j.Deadline = swapPrepared, "", false, "", false, nil, nil
	j.At = time.Now().UTC()
	return w.save(&j)
}

func (w *swapper) moveAll(src, dst string) error {
	entries, err := os.ReadDir(src)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		to := filepath.Join(dst, e.Name())
		if exists(to) {
			return fmt.Errorf("%s already exists", to)
		}
		if err := w.rename(filepath.Join(src, e.Name()), to); err != nil {
			return err
		}
	}
	return errors.Join(fsutil.SyncDir(src), fsutil.SyncDir(dst))
}

func (w *swapper) clearOld(j *SwapJournal) error {
	for _, d := range j.Dirs {
		for _, old := range []string{preRestore, postRestore} {
			if err := os.RemoveAll(d.Path + old); err != nil {
				return err
			}
		}
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		for _, old := range []string{preRestore, postRestore} {
			if err := os.Remove(j.Database + suffix + old); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return errors.Join(os.RemoveAll(w.prevAside()), os.RemoveAll(w.prevPost()))
}

func (w *swapper) swap(j *SwapJournal) error {
	if err := w.clearOld(j); err != nil {
		return err
	}
	j.State = swapSwapping
	if err := w.save(j); err != nil {
		return err
	}
	unlockUpdates, err := w.updatesLock()
	if err != nil {
		return err
	}
	defer unlockUpdates()
	if exists(w.previous()) {
		if !previousConfirmed(w.previous()) {
			return ErrUpdateUnconfirmed
		}
		j.Previous = true
		if err := w.save(j); err != nil {
			return err
		}
		if err := w.rename(w.previous(), w.prevAside()); err != nil {
			return err
		}
	}
	for i := range j.Dirs {
		d := &j.Dirs[i]
		if !exists(d.Path) {
			fi, err := os.Stat(d.Path + restoreNew)
			if err != nil {
				return err
			}
			d.Created = true
			if err := w.save(j); err != nil {
				return err
			}
			if err := os.Mkdir(d.Path, 0o700); err != nil {
				return err
			}
			if err := os.Chmod(d.Path, fi.Mode()&(fs.ModePerm|fs.ModeSetgid|fs.ModeSetuid|fs.ModeSticky)); err != nil {
				return err
			}
			if st, ok := fi.Sys().(*syscall.Stat_t); ok {
				if err := os.Lchown(d.Path, int(st.Uid), int(st.Gid)); err != nil {
					return err
				}
			}
		}
		if err := os.Mkdir(d.Path+preRestore, 0o700); err != nil {
			return err
		}
		d.Phase = phaseOut
		if err := w.save(j); err != nil {
			return err
		}
		if err := w.moveAll(d.Path, d.Path+preRestore); err != nil {
			return err
		}
		if d.Created {
			_ = os.Remove(d.Path + preRestore)
		}
		d.Phase = phaseIn
		if err := w.save(j); err != nil {
			return err
		}
		if err := w.moveAll(d.Path+restoreNew, d.Path); err != nil {
			return err
		}
		_ = os.Remove(d.Path + restoreNew)
	}
	j.DBPhase = phaseAside
	if err := w.save(j); err != nil {
		return err
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := w.rename(j.Database+suffix, j.Database+suffix+preRestore); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := fsutil.SyncDir(filepath.Dir(j.Database)); err != nil {
		return err
	}
	j.DBPhase = phaseIn
	if err := w.save(j); err != nil {
		return err
	}
	for _, suffix := range []string{"-wal", "-shm", ""} {
		err := w.rename(j.Database+restoreNew+suffix, j.Database+suffix)
		if err != nil && (suffix == "" || !errors.Is(err, os.ErrNotExist)) {
			return err
		}
	}
	if err := fsutil.SyncDir(filepath.Dir(j.Database)); err != nil {
		return err
	}
	j.State = swapSwapped
	return w.save(j)
}

func (w *swapper) undo(j *SwapJournal) error {
	j.State = swapUndoing
	if err := w.save(j); err != nil {
		return err
	}
	dbDir := filepath.Dir(j.Database)
	if j.DBPhase == phaseIn {
		aside := exists(j.Database + preRestore)
		for _, suffix := range []string{"-wal", "-shm", ""} {
			src, dst := j.Database+suffix, j.Database+restoreNew+suffix
			if !exists(src) || exists(dst) && !aside {
				continue
			}
			if exists(dst) {
				if err := w.rename(dst, fmt.Sprintf("%s.stale-%d", dst, time.Now().UnixNano())); err != nil {
					return err
				}
			}
			if err := w.rename(src, dst); err != nil {
				return err
			}
		}
		j.DBPhase = phaseAside
		if err := errors.Join(fsutil.SyncDir(dbDir), w.save(j)); err != nil {
			return err
		}
	}
	if j.DBPhase == phaseAside {
		for _, suffix := range []string{"-wal", "-shm", ""} {
			src, dst := j.Database+suffix+preRestore, j.Database+suffix
			if !exists(src) {
				continue
			}
			if exists(dst) {
				return fmt.Errorf("%s already exists", dst)
			}
			if err := w.rename(src, dst); err != nil {
				return err
			}
		}
		j.DBPhase = ""
		if err := errors.Join(fsutil.SyncDir(dbDir), w.save(j)); err != nil {
			return err
		}
	}
	for i := len(j.Dirs) - 1; i >= 0; i-- {
		d := &j.Dirs[i]
		if d.Phase == phaseIn {
			if err := os.MkdirAll(d.Path+restoreNew, 0o700); err != nil {
				return err
			}
			if err := w.moveAll(d.Path, d.Path+restoreNew); err != nil {
				return err
			}
			d.Phase = phaseOut
			if err := w.save(j); err != nil {
				return err
			}
		}
		if d.Phase == phaseOut {
			if err := w.moveAll(d.Path+preRestore, d.Path); err != nil {
				return err
			}
			if err := os.Remove(d.Path + preRestore); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			d.Phase = ""
			if err := w.save(j); err != nil {
				return err
			}
		}
		if d.Created {
			if err := os.Remove(d.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			d.Created = false
			if err := w.save(j); err != nil {
				return err
			}
		}
	}
	if j.Previous {
		unlockUpdates, err := w.updatesLock()
		switch {
		case errors.Is(err, ErrUpdateRunning):
			slog.Warn("a panel update is running: the rollback point of the update before the restore is put back once it is done", "path", w.prevAside())
		case err != nil:
			return err
		default:
			defer unlockUpdates()
			if exists(w.prevAside()) {
				if exists(w.previous()) {
					if err := os.RemoveAll(w.prevPost()); err != nil {
						return err
					}
					if err := w.rename(w.previous(), w.prevPost()); err != nil {
						return err
					}
					slog.Info("the rollback point of an update made after the restore is kept aside", "path", w.prevPost())
				}
				if err := w.rename(w.prevAside(), w.previous()); err != nil {
					return err
				}
			}
			j.Previous = false
			if err := w.save(j); err != nil {
				return err
			}
		}
	}
	j.State = swapUndone
	if err := w.save(j); err != nil {
		return err
	}
	if j.Confirmed != nil {
		return j.keepNew()
	}
	j.dropNew()
	return nil
}

func (j *SwapJournal) keepNew() error {
	for _, d := range j.Dirs {
		if err := os.RemoveAll(d.Path + postRestore); err != nil {
			return err
		}
		if err := os.Rename(d.Path+restoreNew, d.Path+postRestore); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(j.Database + suffix + postRestore); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := os.Rename(j.Database+restoreNew+suffix, j.Database+suffix+postRestore); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func (w *swapper) settlePrevious(j *SwapJournal) error {
	if j == nil || j.State != swapUndone || !j.Previous {
		return nil
	}
	unlockUpdates, err := w.updatesLock()
	if err != nil {
		return err
	}
	defer unlockUpdates()
	if exists(w.previous()) {
		slog.Info("an update after the undone panel restore replaced its rollback point", "path", w.prevAside())
	} else if exists(w.prevAside()) {
		if err := w.rename(w.prevAside(), w.previous()); err != nil {
			return err
		}
	}
	j.Previous = false
	return w.save(j)
}

func (w *swapper) settleLocked(ctx context.Context) {
	if j, err := w.load(); err != nil || j == nil || j.State != swapUndone || !j.Previous {
		return
	}
	unlock, err := w.lock(ctx)
	if err != nil {
		return
	}
	defer unlock()
	j, err := w.load()
	if err != nil {
		return
	}
	if err := w.settlePrevious(j); err != nil && !errors.Is(err, ErrUpdateRunning) {
		slog.Warn("put back the update rollback point after an undone panel restore", "err", err)
	}
}

func (j *SwapJournal) dropNew() { j.dropNewUnder("/") }

func (j *SwapJournal) dropNewUnder(root string) {
	for _, d := range j.Dirs {
		_ = os.RemoveAll(filepath.Join(root, d.Path+restoreNew))
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(filepath.Join(root, j.Database+restoreNew+suffix))
	}
}

func RecoverSwap(ctx context.Context, data string) error {
	w := newSwapper(data)
	now := time.Now()
	due := func(j *SwapJournal) bool {
		return j != nil && (j.State == swapSwapping || j.State == swapUndoing || j.State == swapSwapped && j.Deadline != nil && now.After(*j.Deadline))
	}
	j, err := w.load()
	if err != nil {
		return fmt.Errorf("%w; check the panel files against it, then move it away to start the panel", err)
	}
	if j != nil && j.State == swapPrepared {
		wait, cancel := context.WithTimeout(ctx, recoverWait)
		unlock, err := w.lock(wait)
		cancel()
		if err != nil {
			return fmt.Errorf("the panel restore helper holds %s: %w", w.journal(), err)
		}
		unlock()
		if j, err = w.load(); err != nil {
			return err
		}
	}
	if !due(j) {
		w.settleLocked(ctx)
		return nil
	}
	unlock, err := w.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if j, err = w.load(); err != nil || !due(j) {
		return err
	}
	reason := "the panel restore was interrupted before it finished"
	if j.State == swapSwapped {
		reason = "the restored panel did not run cleanly before " + j.Deadline.UTC().Format(time.RFC3339)
	}
	j.Failure = cmp.Or(j.Failure, reason)
	slog.Warn("undoing a panel restore", "state", j.State, "reason", j.Failure)
	if err := w.undo(j); err != nil {
		return fmt.Errorf("undo the interrupted panel restore (journal %s): %w; the panel tries again on every start, fix the cause or put the files back by hand", w.journal(), err)
	}
	return nil
}

func ConfirmSwap(ctx context.Context, data string) {
	w := newSwapper(data)
	if j, err := w.load(); err != nil || j == nil || j.State != swapSwapped {
		return
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(swapConfirmAfter):
	}
	for {
		done, err := w.confirm(ctx)
		if done || ctx.Err() != nil {
			return
		}
		slog.Error("confirm the panel restore, retrying", "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(confirmRetry):
		}
	}
}

var confirmRetry = 15 * time.Second

func (w *swapper) confirm(ctx context.Context) (bool, error) {
	unlock, err := w.lock(ctx)
	if err != nil {
		return false, err
	}
	defer unlock()
	j, err := w.load()
	if err != nil {
		return false, err
	}
	if j == nil || j.State != swapSwapped {
		return true, nil
	}
	now := time.Now().UTC()
	j.State, j.Confirmed = swapConfirmed, &now
	if err := w.save(j); err != nil {
		return false, err
	}
	slog.Info("panel restore confirmed", "set", j.Set, "snapshot", j.Snapshot)
	return true, nil
}

func (s *Service) ReportSwap(ctx context.Context) {
	w := newSwapper(s.deps.Data)
	w.settleLocked(ctx)
	pending := func(j *SwapJournal) bool {
		return j != nil && !j.Reported && j.Failure != "" && (j.State == swapUndone || j.State == swapFailed)
	}
	if j, err := w.load(); err != nil || !pending(j) {
		return
	}
	unlock, err := w.lock(ctx)
	if err != nil {
		return
	}
	defer unlock()
	j, err := w.load()
	if err != nil || !pending(j) {
		return
	}
	raw, err := json.Marshal(RestoreFailure{At: s.now().UTC(), Actor: j.Actor, SetID: j.SetID, Set: j.Set, Snapshot: j.Snapshot, Error: j.Failure})
	if err == nil {
		err = s.deps.Store.Q.SetSetting(ctx, db.SetSettingParams{Key: restoreFailedSetting, Value: string(raw), UpdatedAt: store.Now()})
	}
	if err != nil {
		slog.Error("record the failed panel restore", "err", err)
		return
	}
	j.Reported = true
	if err := w.save(j); err != nil {
		slog.Error("panel restore journal", "err", err)
	}
}

type SwapHost interface {
	Stop(ctx context.Context) error
	Start(ctx context.Context) error
}

func RunSwap(ctx context.Context, data string, host SwapHost, timeout time.Duration, log io.Writer) error {
	return newSwapper(data).run(ctx, host, timeout, log)
}

func (w *swapper) run(ctx context.Context, host SwapHost, timeout time.Duration, log io.Writer) error {
	j, err := w.load()
	if err != nil {
		return err
	}
	if j == nil || j.State != swapPrepared {
		return errors.New("no prepared panel restore")
	}
	lockJournal, err := w.lock(ctx)
	if err != nil {
		return err
	}
	locked := true
	unlock := func() {
		if locked {
			locked = false
			lockJournal()
		}
	}
	defer unlock()
	if j, err = w.load(); err != nil || j == nil || j.State != swapPrepared {
		return cmp.Or(err, errors.New("the prepared panel restore changed meanwhile"))
	}
	fail := func(reason string) error {
		j.State, j.Failure = swapFailed, reason
		if w.save(j) == nil {
			j.dropNew()
		}
		unlock()
		return errors.Join(errors.New(reason), host.Start(ctx))
	}
	unlockUpdates, err := w.updatesLock()
	if err != nil {
		return fail(err.Error())
	}
	defer unlockUpdates()
	if exists(w.previous()) && !previousConfirmed(w.previous()) {
		return fail(ErrUpdateUnconfirmed.Error())
	}
	fmt.Fprintln(log, "Stopping the panel")
	if err := host.Stop(ctx); err != nil {
		return fail("stop the panel: " + err.Error())
	}
	fmt.Fprintln(log, "Putting the restored panel files in place")
	deadline := time.Now().Add(timeout)
	j.Deadline = &deadline
	if err := w.swap(j); err != nil {
		j.Failure = "put the restored panel files in place: " + err.Error()
		uerr := w.undo(j)
		unlock()
		return errors.Join(err, uerr, host.Start(ctx))
	}
	deadline = time.Now().Add(timeout)
	j.Deadline = &deadline
	err = w.save(j)
	unlockUpdates()
	unlock()
	if err != nil {
		return w.revert(ctx, host, "save the restore journal: "+err.Error(), log)
	}
	fmt.Fprintln(log, "Starting the restored panel")
	if err := host.Start(ctx); err != nil {
		return w.revert(ctx, host, "start the restored panel: "+err.Error(), log)
	}
	for {
		j, err := w.load()
		if err == nil && j != nil && j.State == swapConfirmed {
			fmt.Fprintln(log, "The restored panel runs")
			return nil
		}
		if err == nil && j != nil && j.State != swapSwapped {
			return fmt.Errorf("the panel restore ended as %s", j.State)
		}
		if !time.Now().Before(deadline) {
			return w.revert(ctx, host, fmt.Sprintf("the restored panel did not run cleanly within %s", timeout), log)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(swapPoll):
		}
	}
}

func (w *swapper) revert(ctx context.Context, host SwapHost, reason string, log io.Writer) error {
	unlock, err := w.lock(ctx)
	if err != nil {
		return errors.Join(errors.New(reason), err)
	}
	j, err := w.load()
	if err != nil || j == nil || j.State == swapConfirmed {
		unlock()
		return err
	}
	if j.State != swapSwapped {
		unlock()
		return fmt.Errorf("the panel restore ended as %s", j.State)
	}
	fmt.Fprintf(log, "%s; putting the previous panel back\n", reason)
	if err := host.Stop(ctx); err != nil {
		unlock()
		return errors.Join(errors.New(reason), fmt.Errorf("stop the restored panel, it keeps running: %w", err))
	}
	j.Failure = reason
	uerr := w.undo(j)
	unlock()
	return errors.Join(errors.New(reason), uerr, host.Start(ctx))
}

func UndoSwap(ctx context.Context, data, reason string) (*SwapJournal, error) {
	return undoSwap(ctx, data, reason, false)
}

func UndoInterruptedSwap(ctx context.Context, data string) (*SwapJournal, error) {
	return undoSwap(ctx, data, "", true)
}

func undoSwap(ctx context.Context, data, reason string, helperGone bool) (*SwapJournal, error) {
	w := newSwapper(data)
	unlock, err := w.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	j, err := w.load()
	if err != nil {
		return nil, err
	}
	if j == nil {
		return nil, errors.New("no panel restore to undo")
	}
	switch j.State {
	case swapUndone, swapFailed:
		return j, fmt.Errorf("the panel restore is already %s", j.State)
	case swapEnded:
		return j, errors.New("the panel was restored with ingrest restore since: its replaced files are gone")
	case swapSwapping:
		if !helperGone {
			return j, errors.New("the restored files are being put in place; wait until the restore finishes")
		}
		j.Failure = cmp.Or(j.Failure, "the panel restore was interrupted before it finished")
		return j, w.undo(j)
	case swapPrepared:
		j.State, j.Failure = swapFailed, reason
		if err := w.save(j); err != nil {
			return j, err
		}
		j.dropNew()
		return j, nil
	}
	switch {
	case j.State == swapUndoing:
	case helperGone && j.State == swapSwapped:
		j.Failure = cmp.Or(j.Failure, "undone with ingrest restore --undo before the restored panel ran cleanly")
	default:
		j.Failure = reason
	}
	return j, w.undo(j)
}

var (
	errSwapUnfinished = errors.New("a panel restore from the Backups page is not finished; wait for it or run ingrest restore --undo")
	ErrSwapUndoable   = errors.New("the last panel restore from the Backups page can still be undone with ingrest restore --undo; pass --forget-undo to restore over it")
	errSwapPrepared   = errors.New("a panel restore from the Backups page is being prepared; drop it there, or pass --forget-undo")
	errSwapPrevious   = errors.New("the update rollback point set aside by the last panel restore is not back yet (a panel update holds it); wait for the update, or pass --forget-undo")
)

func checkSwapEnd(data string, forget bool) error {
	j, err := newSwapper(data).load()
	if err != nil || j == nil {
		return err
	}
	switch {
	case slices.Contains([]string{swapSwapping, swapSwapped, swapUndoing}, j.State):
		return errSwapUnfinished
	case forget:
	case j.State == swapConfirmed:
		return ErrSwapUndoable
	case j.State == swapPrepared:
		return errSwapPrepared
	case j.State == swapUndone && j.Previous:
		return errSwapPrevious
	}
	return nil
}

func EndSwap(ctx context.Context, data string) error {
	_, err := endSwap(ctx, "/", data)
	return err
}

func endSwap(ctx context.Context, root, data string) (reopen func(), err error) {
	w := newSwapper(filepath.Join(root, data))
	unlock, err := w.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	j, err := w.load()
	if err != nil {
		return nil, err
	}
	reopen = func() {}
	if j == nil {
		return reopen, nil
	}
	switch j.State {
	case swapSwapping, swapSwapped, swapUndoing:
		return nil, errSwapUnfinished
	case swapEnded:
		return reopen, nil
	}
	if err := w.settlePrevious(j); err != nil {
		return nil, err
	}
	old, reported := j.State, j.Reported
	j.State, j.Reported = swapEnded, true
	if err := w.save(j); err != nil {
		return nil, err
	}
	if old == swapPrepared {
		j.dropNewUnder(root)
		return reopen, nil
	}
	return func() {
		unlock, err := w.lock(context.WithoutCancel(ctx))
		if err != nil {
			return
		}
		defer unlock()
		if j, err := w.load(); err == nil && j != nil && j.State == swapEnded {
			j.State, j.Reported = old, reported
			_ = w.save(j)
		}
	}, nil
}

func dropSwapCopies(target, data string) {
	w := newSwapper(filepath.Join(target, data))
	j, err := w.load()
	if err != nil || j == nil || j.State != swapEnded {
		return
	}
	for _, d := range j.Dirs {
		_ = os.RemoveAll(filepath.Join(target, d.Path+preRestore))
		_ = os.RemoveAll(filepath.Join(target, d.Path+postRestore))
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(filepath.Join(target, j.Database+suffix+postRestore))
	}
	_ = os.RemoveAll(w.prevAside())
	_ = os.RemoveAll(w.prevPost())
}

func SwapConfigPaths(cfg string) []string {
	dir, base := filepath.Dir(cfg), filepath.Base(cfg)
	return []string{cfg, filepath.Join(dir+preRestore, base), filepath.Join(dir+restoreNew, base)}
}

func swapHelperArgs(bin, config string, timeout time.Duration) []string {
	args := []string{"--unit=" + swapUnit, "--collect", "--quiet", "--property=ExecStopPost=/usr/bin/systemctl --no-block start ingrest.service", bin, "restore", "--swap", "--config", config}
	if timeout > 0 {
		args = append(args, "--confirm-timeout", timeout.String())
	}
	return args
}

func StartSwapHelper(ctx context.Context, bin, config string, timeout time.Duration) error {
	args := swapHelperArgs(bin, config, timeout)
	if out, err := exec.CommandContext(ctx, "systemd-run", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("systemd-run: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
