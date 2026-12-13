package backups

import (
	"cmp"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/hostres"
	"github.com/ingrest-dev/ingrest/internal/randutil"
	"github.com/ingrest-dev/ingrest/internal/store"
)

const (
	walMarker     = ".ingrest-stage"
	walSentinel   = "_backup_stop_sentinel.json"
	WalPushEvery  = 5 * time.Minute
	walSettle     = 30 * time.Second
	walStageRoot  = "walg-stage"
	walLedgerRoot = "walg-ledger"
)

type WalStageState struct {
	PushedAt *time.Time `json:"pushed_at,omitempty"`
	Error    string     `json:"error,omitempty"`
	Pending  int        `json:"pending"`
	Size     int64      `json:"size"`
}

type walStage struct {
	svc    *Service
	v      storageView
	sub    string
	dir    string
	ledger string
	remote string
	rel    string
	settle time.Duration
	st     *rcloneStore
}

type stagedFile struct {
	size int64
	mod  time.Time
}

func (s *Service) walStageDir(storageID, sub string) string {
	return s.backupsDir(walStageRoot, storageID, filepath.FromSlash(sub))
}

func (s *Service) walStageAt(v storageView, sub string) *walStage {
	return &walStage{
		svc:    s,
		v:      v,
		sub:    sub,
		dir:    s.walStageDir(v.id, sub),
		ledger: s.backupsDir(walLedgerRoot, v.id, strings.ReplaceAll(sub, "/", "_")+".json"),
		remote: rcloneRoot(v) + strings.Trim(sub, "/"),
		rel:    strings.Trim(sub, "/"),
		settle: cmp.Or(s.settle, walSettle),
	}
}

func (s *Service) openWalStage(ctx context.Context, v storageView, sub string) (*walStage, error) {
	st, err := s.baseRcloneStore(ctx, v)
	if err != nil {
		return nil, err
	}
	w := s.walStageAt(v, sub)
	w.st = st
	return w, nil
}

func (w *walStage) lock() func() {
	m, _ := w.svc.stageMu.LoadOrStore(w.dir, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func (w *walStage) localMarker() (string, error) {
	b, err := os.ReadFile(filepath.Join(w.dir, walMarker))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return strings.TrimSpace(string(b)), err
}

func (w *walStage) remoteMarker(ctx context.Context) (string, error) {
	rc, err := w.st.Open(ctx, w.rel+"/"+walMarker)
	if errors.Is(err, errObjNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, 4096))
	return strings.TrimSpace(string(b)), err
}

func (w *walStage) writeLocalMarker(m string) error {
	if err := os.MkdirAll(w.dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(w.dir, walMarker), []byte(m+"\n"), 0o600)
}

func (w *walStage) newMarker() string {
	return w.v.id + " " + hex.EncodeToString(randutil.Bytes(12))
}

func (w *walStage) files() (map[string]stagedFile, error) {
	out := map[string]stagedFile{}
	err := filepath.WalkDir(w.dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, _ := filepath.Rel(w.dir, p)
		rel = filepath.ToSlash(rel)
		if rel == walMarker {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		out[rel] = stagedFile{size: info.Size(), mod: info.ModTime()}
		return nil
	})
	return out, err
}

func pushed(ledger map[string]int64, rel string, f stagedFile) bool {
	old, ok := ledger[rel]
	return ok && old == f.size
}

func (w *walStage) loadLedger() (map[string]int64, error) {
	out := map[string]int64{}
	b, err := os.ReadFile(w.ledger)
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &out); err != nil {
		slog.Warn("WAL staging ledger is damaged, every file is uploaded again", "ledger", w.ledger, "err", err)
		return map[string]int64{}, nil
	}
	return out, nil
}

func (w *walStage) saveLedger(l map[string]int64) error {
	if err := os.MkdirAll(filepath.Dir(w.ledger), 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(w.ledger, b, 0o600)
}

func (w *walStage) Pull(ctx context.Context, log Logger) error {
	defer w.lock()()
	local, err := w.localMarker()
	if err != nil {
		return err
	}
	remote, err := w.remoteMarker(ctx)
	if err != nil {
		return fmt.Errorf("%s: %w", w.v.name, err)
	}
	switch {
	case local != "" && (remote == "" || remote == local):
		return nil
	case local != "":
		return fmt.Errorf("%s: the PITR folder %s belongs to another staging copy (%s); turn PITR to a new storage path", w.v.name, w.sub, remote)
	case remote == "":
		if err := w.saveLedger(map[string]int64{}); err != nil {
			return err
		}
		return w.writeLocalMarker(w.newMarker())
	}
	if err := os.MkdirAll(w.dir, 0o700); err != nil {
		return err
	}
	objs, err := w.st.List(ctx, w.rel)
	if err != nil {
		return fmt.Errorf("%s: %w", w.v.name, err)
	}
	ledger := map[string]int64{}
	var size int64
	for _, o := range objs {
		if rel := strings.TrimPrefix(o.Name, w.rel+"/"); rel != walMarker {
			ledger[rel] = o.Size
			size += o.Size
		}
	}
	if err := hostres.CheckFree(w.dir, "PITR files from "+w.v.name, size); err != nil {
		return err
	}
	log.Logf("Downloading %s of WAL-G files from %s", fsutil.HumanBytes(size), w.v.name)
	if _, err := w.st.run(ctx, nil, "copy", w.remote, w.dir, "--exclude", "/"+walMarker); err != nil {
		return fmt.Errorf("download from %s: %w", w.v.name, err)
	}
	if err := w.saveLedger(ledger); err != nil {
		return err
	}
	log.Logf("Downloaded %d file(s)", len(ledger))
	return w.writeLocalMarker(remote)
}

func (w *walStage) Push(ctx context.Context) (WalStageState, error) {
	defer w.lock()()
	state := WalStageState{}
	local, err := w.localMarker()
	if err != nil {
		return state, err
	}
	files, err := w.files()
	if err != nil {
		return state, err
	}
	for _, f := range files {
		state.Size += f.size
	}
	state.Pending = len(files)
	if local == "" {
		if len(files) == 0 {
			return state, nil
		}
		return state, errors.New("the staging folder is not bound to the storage: turn PITR off and on again")
	}
	remote, err := w.remoteMarker(ctx)
	if err != nil {
		return state, err
	}
	if remote != "" && remote != local {
		return state, fmt.Errorf("the PITR folder %s on %s belongs to another staging copy", w.sub, w.v.name)
	}
	ledger, err := w.loadLedger()
	if err != nil {
		return state, err
	}
	if remote == "" {
		ledger = map[string]int64{}
		if err := w.st.Put(ctx, w.rel+"/"+walMarker, strings.NewReader(local+"\n")); err != nil {
			return state, err
		}
	}
	var first, last, busy []string
	changed := 0
	now := w.svc.now()
	for rel, f := range files {
		if pushed(ledger, rel, f) {
			continue
		}
		changed++
		switch {
		case now.Sub(f.mod) < w.settle && f.mod.Sub(now) < w.settle:
			busy = append(busy, rel)
		case strings.HasSuffix(rel, walSentinel):
			last = append(last, rel)
		default:
			first = append(first, rel)
		}
	}
	last = slices.DeleteFunc(last, func(sentinel string) bool {
		dir := strings.TrimSuffix(sentinel, walSentinel) + "/"
		return slices.ContainsFunc(busy, func(rel string) bool { return strings.HasPrefix(rel, dir) })
	})
	state.Pending = changed
	for _, batch := range [][]string{first, last} {
		if len(batch) == 0 {
			continue
		}
		slices.Sort(batch)
		if _, err := w.st.run(ctx, strings.NewReader(strings.Join(batch, "\n")+"\n"), "copy", w.dir, w.remote, "--files-from-raw", "-", "--no-traverse"); err != nil {
			return state, err
		}
		for _, rel := range batch {
			ledger[rel] = files[rel].size
		}
		state.Pending -= len(batch)
		if err := w.saveLedger(ledger); err != nil {
			return state, err
		}
	}
	var gone []string
	for rel := range ledger {
		if _, ok := files[rel]; !ok {
			gone = append(gone, rel)
		}
	}
	if len(gone) > 0 && len(files) > 0 {
		slices.Sort(gone)
		if _, err := w.st.run(ctx, strings.NewReader(strings.Join(gone, "\n")+"\n"), "delete", "--files-from-raw", "-", w.remote); err != nil && rcloneExit(err) != rcloneDirNotFound {
			return state, err
		}
		for _, rel := range gone {
			delete(ledger, rel)
		}
		if err := w.saveLedger(ledger); err != nil {
			return state, err
		}
	}
	pushed := w.svc.now().UTC()
	state.PushedAt = &pushed
	return state, nil
}

func (s *Service) PushWalStages(ctx context.Context, _ bool) error {
	root := s.backupsDir(walStageRoot)
	ids, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	live, lerr := s.liveStages(ctx)
	if lerr != nil {
		errs = append(errs, lerr)
	}
	for _, id := range ids {
		if !id.IsDir() {
			continue
		}
		_, v, err := s.loadStorage(ctx, id.Name())
		if err != nil || v.kind != KindRclone {
			continue
		}
		sctx, release, herr := s.hold(ctx, v, interactiveWait, nil)
		if herr != nil {
			continue
		}
		s.pushStorage(sctx, v, root, id.Name(), live, lerr, &errs)
		release()
	}
	return errors.Join(errs...)
}

func (s *Service) pushStorage(ctx context.Context, v storageView, root, dirName string, live map[string]bool, lerr error, errs *[]error) {
	subs, _ := filepath.Glob(filepath.Join(root, dirName, "pitr", "*"))
	states := map[string]WalStageState{}
	st, serr := s.baseRcloneStore(ctx, v)
	for _, dir := range subs {
		sub := "pitr/" + filepath.Base(dir)
		ws := s.walStageAt(v, sub)
		ws.st = st
		if serr != nil {
			state := WalStageState{Error: serr.Error()}
			files, ferr := ws.files()
			ledger, gerr := ws.loadLedger()
			if ferr == nil && gerr == nil {
				for rel, f := range files {
					state.Size += f.size
					if !pushed(ledger, rel, f) {
						state.Pending++
					}
				}
			}
			states[sub] = state
			*errs = append(*errs, fmt.Errorf("%s %s: %w", v.name, sub, serr))
			continue
		}
		state, err := ws.Push(ctx)
		if err != nil {
			state.Error = err.Error()
			*errs = append(*errs, fmt.Errorf("%s %s: %w", v.name, sub, err))
		}
		if err == nil && state.Pending == 0 && lerr == nil && !live[v.id+"/"+sub] && ws.dropIfDead(ctx) {
			continue
		}
		states[sub] = state
	}
	s.saveStageStates(ctx, v.id, states)
}

func (s *Service) liveStages(ctx context.Context) (map[string]bool, error) {
	live := map[string]bool{}
	if s.deps.PG == nil {
		return live, nil
	}
	keys, err := s.deps.PG.PitrKeys(ctx)
	if err != nil {
		return nil, err
	}
	for _, k := range keys {
		if !k.Deleted {
			live[k.StorageID+"/"+k.Sub] = true
			if k.Requested != "" {
				live[k.Requested+"/"+k.Sub] = true
			}
		}
	}
	return live, nil
}

func (w *walStage) dropIfDead(ctx context.Context) bool {
	defer w.lock()()
	live, err := w.svc.liveStages(ctx)
	if err != nil || live[w.v.id+"/"+w.sub] {
		return false
	}
	_ = os.RemoveAll(w.dir)
	_ = os.Remove(w.ledger)
	return true
}

func (s *Service) saveStageStates(ctx context.Context, id string, states map[string]WalStageState) {
	store.LogErr("record the staging status", s.updateStatus(ctx, id, func(st *storageStatus) {
		for sub, n := range states {
			if old, ok := st.Stages[sub]; ok && n.PushedAt == nil {
				n.PushedAt = old.PushedAt
			}
			states[sub] = n
		}
		if len(states) == 0 {
			states = nil
		}
		st.Stages = states
	}))
}
