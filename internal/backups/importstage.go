package backups

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store"
)

const JobMigrateImport = "migrate.import"

type ImportStage struct {
	ID      string
	Report  PanelRestoreReport
	Config  *config.Config
	Key     []byte
	db      string
	tree    string
	release sync.Once
	unlock  func()
}

func (s *Service) ImportStage() (_ *ImportStage, err error) {
	if !s.panelRestore.tree.TryRLock() {
		return nil, ErrRestoreQueued
	}
	defer func() {
		if err != nil {
			s.panelRestore.tree.RUnlock()
		}
	}()
	st, err := s.loadStage()
	if err != nil {
		return nil, err
	}
	if st.Report.Purpose != PurposeImport {
		return nil, ErrStageReplace
	}
	tree := s.panelRestoreDir("tree")
	if err := stagedPlain(tree, st.Database, false); err != nil {
		return nil, err
	}
	if err := stagedPlain(tree, s.deps.ConfigPath, false); err != nil {
		return nil, err
	}
	cfg, err := config.Load(filepath.Join(tree, s.deps.ConfigPath))
	if err != nil {
		return nil, fmt.Errorf("the panel config in the backup: %w", err)
	}
	key, err := s.stagedKey()
	if err != nil {
		return nil, fmt.Errorf("the master key in the backup: %w", err)
	}
	rep := st.Report
	rep.Stage = st.ID
	return &ImportStage{ID: st.ID, Report: rep, Config: cfg, Key: key, db: filepath.Join(tree, st.Database), tree: tree, unlock: s.panelRestore.tree.RUnlock}, nil
}

func (st *ImportStage) Close() { st.release.Do(st.unlock) }

func (st *ImportStage) Open(ctx context.Context) (*store.Store, error) {
	return store.Open(ctx, st.db)
}

func (st *ImportStage) ReadFile(p string, limit int64) ([]byte, error) {
	if !filepath.IsAbs(p) {
		return nil, fmt.Errorf("%s is not an absolute path", p)
	}
	if err := stagedPlain(st.tree, p, false); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(st.tree)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	f, err := root.OpenFile(strings.TrimPrefix(filepath.Clean(p), "/"), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil, errors.Join(err, fmt.Errorf("%s is not a plain file", p))
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err == nil && int64(len(b)) > limit {
		err = fmt.Errorf("%s is larger than %d bytes", p, limit)
	}
	return b, err
}

func (s *Service) SubmitStaged(ctx context.Context, stage string, spec jobs.Spec) (*jobs.Job, error) {
	s.panelRestore.gate.Lock()
	defer s.panelRestore.gate.Unlock()
	st, err := s.loadStage()
	if err != nil {
		return nil, err
	}
	if st.ID != stage {
		return nil, ErrStageChanged
	}
	if st.Report.Purpose != PurposeImport {
		return nil, ErrStageReplace
	}
	if err := s.panelRestoreQueued(ctx); err != nil {
		return nil, err
	}
	spec.LockKey = panelRestoreLock
	return s.deps.Runner.Submit(ctx, spec)
}
