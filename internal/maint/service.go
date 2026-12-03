package maint

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"path/filepath"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/files"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	settingsKey = "maint.settings"
	rotationKey = "maint.rotation"
)

type Containers interface {
	DiskUsage(ctx context.Context) ([]containers.DiskUsageItem, error)
	PrunePreview(ctx context.Context, opts containers.PruneOptions) ([]containers.PruneCategory, error)
	Prune(ctx context.Context, keys []string, opts containers.PruneOptions) (containers.PruneResult, error)
	LogFiles(ctx context.Context) ([]containers.ContainerLogFile, error)
	TruncateLog(ctx context.Context, runtime, id string) (int64, error)
}

type Trash interface {
	Trash() ([]files.TrashItem, error)
	EmptyTrash() (int, error)
}

type Deps struct {
	Store      *store.Store
	Containers Containers
	Trash      Trash
	Reopen     func(ctx context.Context) error
	Backups    func(ctx context.Context) []string
	Host       Host
	BuildKit   func(ctx context.Context) (int64, error)
	PruneBK    func(ctx context.Context) (int64, error)
	LogDir     string
	DataDir    string
	Recordings string
	TrashDir   string
	OnChange   func(op, target string)
	Now        func() time.Time
	FillDays   func(ctx context.Context) map[string]float64
}

type Service struct {
	d        Deps
	mu       sync.Mutex
	cleaning sync.Mutex
	cacheMu  sync.Mutex
	settings *MaintSettings
	lastMu   sync.Mutex
	last     *time.Time
}

func NewService(d Deps) *Service {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Host == nil {
		d.Host = OSHost{}
	}
	return &Service{d: d}
}

func (s *Service) Settings(ctx context.Context) (MaintSettings, error) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	if s.settings != nil {
		return *s.settings, nil
	}
	st, err := StoredSettings(ctx, s.d.Store.Q)
	if err != nil {
		return st, err
	}
	s.settings = &st
	return st, nil
}

func (s *Service) cacheSettings(st MaintSettings) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	s.settings = &st
}

func StoredSettings(ctx context.Context, q *db.Queries) (MaintSettings, error) {
	out := DefaultSettings()
	_, err := store.LoadJSON(ctx, q, settingsKey, &out)
	return out, err
}

func (s *Service) SaveSettings(ctx context.Context, in MaintSettings) error {
	if err := in.Validate(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, err := s.Settings(ctx)
	if err != nil {
		return err
	}
	if prev.Journal != in.Journal {
		if err := s.d.Host.WriteJournalConf(ctx, journalConf(in.Journal)); err != nil {
			return err
		}
	}
	if err := store.SaveJSON(ctx, s.d.Store.Q, settingsKey, in); err != nil {
		s.dropSettings()
		return err
	}
	s.cacheSettings(in)
	applyContainerLimits(in.Containers)
	if prev.Web != in.Web && s.d.LogDir != "" {
		for _, name := range s.webLogs() {
			if err := trimRotated(filepath.Join(s.d.LogDir, name), in.Web); err != nil {
				slog.Warn("trim rotated logs", "log", name, "err", err)
			}
		}
	}
	s.changed("updateMaintSettings", "")
	return nil
}

func applyContainerLimits(c ContainerLogSettings) {
	engine.SetLogLimits(engine.LogLimits{Driver: c.Driver, MaxSize: c.MaxSize, MaxFile: c.MaxFile})
}

func (s *Service) changed(op, target string) {
	if s.d.OnChange != nil {
		s.d.OnChange(op, target)
	}
}

func (s *Service) Init(ctx context.Context) {
	if err := s.sizeForDisk(ctx); err != nil {
		slog.Error("size log rotation for the disk", "err", err)
	}
	st, err := s.Settings(ctx)
	if err != nil {
		slog.Error("load maintenance settings", "err", err)
	}
	applyContainerLimits(st.Containers)
}

func (s *Service) sizeForDisk(ctx context.Context) error {
	total := s.d.Host.ManagedDisk(s.d.DataDir)
	if total <= 0 {
		return nil
	}
	_, err := s.d.Store.Q.GetSetting(ctx, settingsKey)
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	return s.SaveSettings(ctx, SettingsForDisk(total))
}

func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(rotateCheck)
	defer t.Stop()
	for {
		s.guardDisk()
		s.rotateDue(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *Service) dropSettings() {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	s.settings = nil
}

func (s *Service) lastRotation(ctx context.Context) time.Time {
	s.lastMu.Lock()
	defer s.lastMu.Unlock()
	if s.last != nil {
		return *s.last
	}
	var t time.Time
	if _, err := store.LoadJSON(ctx, s.d.Store.Q, rotationKey, &t); err != nil && !errors.Is(err, store.ErrDamaged) {
		return time.Time{}
	}
	s.last = &t
	return t
}

func (s *Service) setLastRotation(ctx context.Context, t time.Time) {
	t = t.UTC()
	s.lastMu.Lock()
	defer s.lastMu.Unlock()
	s.last = &t
	if err := store.SaveJSON(ctx, s.d.Store.Q, rotationKey, t); err != nil {
		slog.Error("save rotation time", "err", err)
	}
}
