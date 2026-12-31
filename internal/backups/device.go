package backups

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/backups/devlink"
	"github.com/ingrest-dev/ingrest/internal/cron"
	"github.com/ingrest-dev/ingrest/internal/randutil"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	DeviceKeyPrefix = "igs_"
	DeviceStale     = 7 * 24 * time.Hour

	ReasonCanceled      = "canceled"
	ReasonDeviceOffline = "device_offline"
	ReasonDeviceFull    = "device_full"

	deviceGrace  = 5 * time.Minute
	deviceWanted = 5 * time.Minute
	deviceCall   = 10 * time.Minute
	maxDevices   = 20
	deviceName   = "Computer"
)

var (
	ErrDeviceOffline = errors.New("the computer is not connected: open Ingrest Desktop on it")
	ErrDeviceKey     = errors.New("the storage key does not fit this computer")
	ErrDeviceLimit   = fmt.Errorf("at most %d computers can keep backups of one server", maxDevices)
	errDeviceFull    = errors.New("the space set aside for backups on the computer is used up")

	deviceRetry = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour, 3 * time.Hour, 6 * time.Hour}
)

type deviceGone struct{ unread bool }

func (*deviceGone) Error() string { return ErrDeviceOffline.Error() }

func (*deviceGone) Unwrap() error { return ErrDeviceOffline }

type BackupDeviceState struct {
	Platform  string `json:"platform" enum:"darwin,windows,linux"`
	Connected bool   `json:"connected"`
}

type BackupDeviceInput struct {
	Name     string         `json:"name" minLength:"1" maxLength:"64" doc:"Name of the computer; a number is added when it is taken"`
	Platform string         `json:"platform" enum:"darwin,windows,linux"`
	Sources  []BackupSource `json:"sources" minItems:"1" maxItems:"100"`
	Excludes []string       `json:"excludes,omitempty" maxItems:"64"`
	Schedule string         `json:"schedule" maxLength:"128" doc:"Five cron fields or @hourly, @daily, @weekly in the server time zone; empty: only by hand"`
}

type BackupDeviceUpdate struct {
	Name     string         `json:"name" minLength:"1" maxLength:"64"`
	Enabled  bool           `json:"enabled"`
	Sources  []BackupSource `json:"sources" minItems:"1" maxItems:"100"`
	Excludes []string       `json:"excludes" maxItems:"64"`
	Schedule string         `json:"schedule" maxLength:"128"`
}

type BackupDeviceCreated struct {
	ID         string `json:"id"`
	Repository string `json:"repository" doc:"Folder of the restic repository inside the folder the app keeps copies in"`
	StorageKey string `json:"storage_key" doc:"Goes into X-Ingrest-Storage-Key; shown only once"`
	Password   string `json:"password" doc:"Password of the restic repository; shown only once"`
}

type BackupDeviceRunning struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind" enum:"backup,check,test,restore"`
	StartedAt time.Time `json:"started_at"`
}

type BackupDeviceRun struct {
	ID         string     `json:"id"`
	Status     string     `json:"status" enum:"succeeded,partial,failed"`
	Error      string     `json:"error,omitempty"`
	Reason     string     `json:"reason,omitempty" enum:"canceled,device_offline,device_full" doc:"Why the run stopped, when it is one of the known cases"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Added      int64      `json:"added" doc:"Bytes added to the repository"`
	Total      int64      `json:"total" doc:"Bytes processed"`
	Warnings   []string   `json:"warnings"`
}

type BackupDevice struct {
	ID            string               `json:"id"`
	Repository    string               `json:"repository"`
	Name          string               `json:"name"`
	Platform      string               `json:"platform" enum:"darwin,windows,linux"`
	Enabled       bool                 `json:"enabled"`
	Sources       []BackupSource       `json:"sources"`
	Excludes      []string             `json:"excludes"`
	Schedule      string               `json:"schedule"`
	Connected     bool                 `json:"connected"`
	Due           bool                 `json:"due" doc:"A backup waits for the channel"`
	Wanted        bool                 `json:"wanted" doc:"Somebody reads the copies of this computer in the panel"`
	NextAt        *time.Time           `json:"next_at,omitempty"`
	Running       *BackupDeviceRunning `json:"running,omitempty"`
	LastSuccessAt *time.Time           `json:"last_success_at,omitempty"`
	LastRun       *BackupDeviceRun     `json:"last_run,omitempty"`
}

type BackupDeviceSource struct {
	Source  BackupSource `json:"source"`
	Name    string       `json:"name"`
	Note    string       `json:"note,omitempty"`
	Size    *int64       `json:"size,omitempty" doc:"Bytes, when known"`
	Default bool         `json:"default" doc:"Chosen unless the user decides otherwise"`
}

type DeviceSignal struct {
	ID     string
	Due    bool
	Wanted bool
}

type liveDevice struct {
	port   *devlink.Port
	wanted time.Time
}

type deviceHub struct {
	mu     sync.Mutex
	grace  time.Duration
	live   map[string]*liveDevice
	offers map[string]*deviceOffer
}

func (s *Service) liveDevice(id, repo string) (*liveDevice, error) {
	s.devices.mu.Lock()
	defer s.devices.mu.Unlock()
	d := s.devices.live[id]
	if d == nil {
		d = &liveDevice{}
		s.devices.live[id] = d
	}
	if d.port == nil {
		p, err := devlink.Open(context.Background(), filepath.Join(s.deps.Sockets, id+".sock"), repo)
		if err != nil {
			return nil, err
		}
		d.port = p
	}
	return d, nil
}

func (s *Service) dropDevice(id string) {
	s.devices.mu.Lock()
	d := s.devices.live[id]
	delete(s.devices.live, id)
	s.devices.mu.Unlock()
	if d != nil && d.port != nil {
		if err := d.port.Close(); err != nil {
			slog.Warn("close the backup device socket", "storage", id, "err", err)
		}
	}
}

func (s *Service) deviceOnline(id string) bool {
	s.devices.mu.Lock()
	defer s.devices.mu.Unlock()
	d := s.devices.live[id]
	return d != nil && d.port != nil && d.port.Online()
}

func (s *Service) wantDevice(v storageView) {
	if v.kind != KindDevice {
		return
	}
	wait := deviceCall
	if s.deviceOnline(v.id) {
		wait = deviceWanted
	}
	s.devices.mu.Lock()
	defer s.devices.mu.Unlock()
	d := s.devices.live[v.id]
	if d == nil {
		d = &liveDevice{}
		s.devices.live[v.id] = d
	}
	d.wanted = s.now().Add(wait)
}

func (s *Service) deviceWantedNow(id string) bool {
	s.devices.mu.Lock()
	defer s.devices.mu.Unlock()
	d := s.devices.live[id]
	return d != nil && d.wanted.After(s.now())
}

func (s *Service) deviceState(id string, c storageConfig) *BackupDeviceState {
	return &BackupDeviceState{Platform: c.Platform, Connected: s.deviceOnline(id)}
}

func (s *Service) deviceOf(ctx context.Context, sp BackupSetSpec) (db.BackupStorage, bool, error) {
	if len(sp.Storages) != 1 {
		return db.BackupStorage{}, false, nil
	}
	r, err := s.storageRow(ctx, sp.Storages[0])
	if errors.Is(err, ErrNotFound) {
		return db.BackupStorage{}, false, nil
	}
	if err != nil || r.Kind != KindDevice {
		return db.BackupStorage{}, false, err
	}
	return r, true, nil
}

func isDeviceSet(sp BackupSetSpec, storages map[string]db.BackupStorage) bool {
	return len(sp.Storages) == 1 && storages[sp.Storages[0]].Kind == KindDevice
}

func deviceSet(set db.BackupSet, storages []db.BackupStorage) bool {
	sp, err := setSpec(set)
	return err == nil && len(sp.Storages) == 1 && slices.ContainsFunc(storages, func(st db.BackupStorage) bool { return st.ID == sp.Storages[0] && st.Kind == KindDevice })
}

func (s *Service) deviceSets(ctx context.Context) (map[string]string, error) {
	out := map[string]string{}
	devices, err := s.deps.Store.Q.ListBackupStoragesOfKind(ctx, db.ListBackupStoragesOfKindParams{NodeID: store.LocalNode, Kind: KindDevice})
	if err != nil || len(devices) == 0 {
		return out, err
	}
	sets, err := s.deps.Store.Q.ListBackupSets(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	for _, set := range sets {
		if deviceSet(set, devices) {
			sp, _ := setSpec(set)
			out[set.ID] = sp.Storages[0]
		}
	}
	return out, nil
}

func (s *Service) deviceReady(ctx context.Context, set db.BackupSet) error {
	sp, err := setSpec(set)
	if err != nil {
		return err
	}
	dev, ok, err := s.deviceOf(ctx, sp)
	if err != nil || !ok || s.deviceOnline(dev.ID) {
		return err
	}
	s.wantDevice(storageView{id: dev.ID, kind: KindDevice})
	return ErrDeviceOffline
}

func deviceSpec(sp *BackupSetSpec, storage string) {
	*sp = BackupSetSpec{
		Sources: sp.Sources, Excludes: sp.Excludes, Schedule: sp.Schedule, Notify: sp.Notify,
		Storages: []string{storage}, Keep: BackupKeep{Daily: 1},
	}
}

func (s *Service) deviceNext(ctx context.Context, set db.BackupSet, sp BackupSetSpec) (time.Time, error) {
	next, after := set.CreatedAt, ""
	last, err := s.deps.Store.Q.LastAnsweredBackupRun(ctx, set.ID)
	switch {
	case err == nil:
		after = last.ID
		runs, err := cron.NextRuns(sp.Schedule, last.StartedAt.In(time.Local), 1)
		if err != nil || len(runs) == 0 {
			return time.Time{}, errors.New("no next run")
		}
		next = runs[0]
	case !errors.Is(err, sql.ErrNoRows):
		return time.Time{}, err
	}
	failed, err := s.deps.Store.Q.CountFailedBackupRuns(ctx, db.CountFailedBackupRunsParams{SetID: set.ID, ID: after})
	if err != nil || failed == 0 {
		return next, err
	}
	run, err := s.deps.Store.Q.LastBackupRunOfKind(ctx, db.LastBackupRunOfKindParams{SetID: set.ID, Kind: "backup"})
	if err != nil {
		return time.Time{}, err
	}
	if run.Reason == ReasonDeviceOffline {
		return next, nil
	}
	ended := run.StartedAt
	if run.FinishedAt.Valid {
		ended = run.FinishedAt.Time
	}
	if retry := ended.Add(deviceRetry[min(int(failed), len(deviceRetry))-1]); retry.After(next) {
		next = retry
	}
	return next, nil
}

func (s *Service) deviceDue(ctx context.Context, set db.BackupSet, sp BackupSetSpec, now time.Time) bool {
	if set.Enabled != 1 || sp.Schedule == "" {
		return false
	}
	next, err := s.deviceNext(ctx, set, sp)
	if err != nil {
		slog.Error("next backup of a computer", "set", set.Name, "err", err)
		return false
	}
	return !next.After(now)
}

func (s *Service) tickDevice(ctx context.Context, set db.BackupSet, device string, now time.Time, wait bool) {
	if wait || !s.deviceOnline(device) {
		return
	}
	sp, err := setSpec(set)
	if err != nil || !s.deviceDue(ctx, set, sp, now) {
		return
	}
	if _, _, err := s.Start(ctx, set.ID, "backup", "schedule", "", nil, false); err != nil && !errors.Is(err, ErrBusy) && !errors.Is(err, ErrDeviceOffline) && ctx.Err() == nil {
		slog.Error("start backup of a computer", "set", set.Name, "err", err)
	}
}

func (s *Service) DeviceSignals(ctx context.Context) ([]DeviceSignal, error) {
	out := []DeviceSignal{}
	devices, err := s.deviceSets(ctx)
	if err != nil {
		return nil, err
	}
	if len(devices) == 0 {
		return out, nil
	}
	sets, err := s.deps.Store.Q.ListBackupSets(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	act, err := s.deps.Store.Q.ActiveBackupRuns(ctx)
	if err != nil {
		return nil, err
	}
	held, now := s.RestoreHold(ctx) != nil, s.now()
	for _, set := range sets {
		dev, ok := devices[set.ID]
		if !ok {
			continue
		}
		sp, _ := setSpec(set)
		busy := slices.ContainsFunc(act, func(r db.BackupRun) bool { return r.SetID == set.ID })
		out = append(out, DeviceSignal{ID: dev, Due: !held && !busy && s.deviceDue(ctx, set, sp, now), Wanted: s.deviceWantedNow(dev)})
	}
	return out, nil
}

func cleanDeviceName(name string) string {
	name = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) || strings.ContainsRune(" ._:()/+-", r) {
			return r
		}
		if unicode.IsSpace(r) {
			return ' '
		}
		return -1
	}, name)), " ")
	name = strings.TrimLeft(name, " ._:()/+-")
	if r := []rune(name); len(r) > 58 {
		name = strings.TrimSpace(string(r[:58]))
	}
	if name == "" {
		return deviceName
	}
	return name
}

func (s *Service) freeDeviceName(ctx context.Context, name string) (string, error) {
	sets, err := s.deps.Store.Q.ListBackupSets(ctx, store.LocalNode)
	if err != nil {
		return "", err
	}
	sts, err := s.deps.Store.Q.ListBackupStorages(ctx, store.LocalNode)
	if err != nil {
		return "", err
	}
	used := map[string]bool{}
	for _, r := range sets {
		used[r.Name] = true
	}
	devices := 0
	for _, r := range sts {
		used[r.Name] = true
		if r.Kind == KindDevice {
			devices++
		}
	}
	if devices >= maxDevices {
		return "", ErrDeviceLimit
	}
	free := name
	for n := 2; used[free]; n++ {
		free = name + " " + itoa(n)
	}
	return free, nil
}

func (s *Service) CreateDevice(ctx context.Context, in BackupDeviceInput) (*BackupDeviceCreated, string, error) {
	storage, id := uuid.Must(uuid.NewV7()).String(), uuid.Must(uuid.NewV7()).String()
	set := BackupSetInput{Name: cleanDeviceName(in.Name), Spec: BackupSetSpec{Sources: in.Sources, Excludes: in.Excludes, Schedule: in.Schedule, Notify: true}}
	deviceSpec(&set.Spec, storage)
	if err := normalizeSet(&set); err != nil {
		return nil, "", err
	}
	s.refsMu.Lock()
	defer s.refsMu.Unlock()
	refs := set.Spec
	refs.Storages = nil
	if err := s.checkRefs(ctx, refs, storage); err != nil {
		return nil, "", err
	}
	name, err := s.freeDeviceName(ctx, set.Name)
	if err != nil {
		return nil, "", err
	}
	out := &BackupDeviceCreated{ID: storage, Repository: id, StorageKey: DeviceKeyPrefix + randutil.Token(32), Password: randutil.Token(32)}
	cfg, err := json.Marshal(storageConfig{Platform: in.Platform, KeyHash: textx.SHA256Hex([]byte(out.StorageKey))})
	if err != nil {
		return nil, "", err
	}
	spec, err := json.Marshal(set.Spec)
	if err != nil {
		return nil, "", err
	}
	pw, err := s.deps.Box.Seal([]byte(out.Password), "backup-set:"+id)
	if err != nil {
		return nil, "", err
	}
	now := store.Now()
	err = s.deps.Store.Tx(ctx, func(q *db.Queries) error {
		if err := q.InsertBackupStorage(ctx, db.InsertBackupStorageParams{ID: storage, NodeID: store.LocalNode, Name: name, Kind: KindDevice, Config: string(cfg), CreatedAt: now, UpdatedAt: now}); err != nil {
			return err
		}
		return q.InsertBackupSet(ctx, db.InsertBackupSetParams{ID: id, NodeID: store.LocalNode, Name: name, Spec: string(spec), Password: pw, Enabled: 1, CreatedAt: now, UpdatedAt: now})
	})
	if err != nil {
		return nil, "", unique(err)
	}
	return out, name, nil
}

func (s *Service) deviceRow(ctx context.Context, id, key string) (db.BackupStorage, db.BackupSet, error) {
	st, v, err := s.loadStorage(ctx, id)
	if err == nil && st.Kind != KindDevice {
		err = ErrNotFound
	}
	if err != nil {
		return st, db.BackupSet{}, err
	}
	if v.cfg.KeyHash == "" || subtle.ConstantTimeCompare([]byte(textx.SHA256Hex([]byte(key))), []byte(v.cfg.KeyHash)) != 1 {
		return st, db.BackupSet{}, ErrDeviceKey
	}
	sets, err := s.deps.Store.Q.ListBackupSets(ctx, store.LocalNode)
	if err != nil {
		return st, db.BackupSet{}, err
	}
	i := slices.IndexFunc(sets, func(set db.BackupSet) bool { return deviceSet(set, []db.BackupStorage{st}) })
	if i < 0 {
		return st, db.BackupSet{}, ErrNotFound
	}
	return st, sets[i], nil
}

func (s *Service) Device(ctx context.Context, id, key string) (*BackupDevice, error) {
	st, set, err := s.deviceRow(ctx, id, key)
	if err != nil {
		return nil, err
	}
	v, err := s.Set(ctx, set.ID)
	if err != nil {
		return nil, err
	}
	cfg, err := s.open(st)
	if err != nil {
		return nil, err
	}
	out := &BackupDevice{
		ID: st.ID, Repository: set.ID, Name: v.Name, Platform: cfg.cfg.Platform, Enabled: v.Enabled, Sources: v.Spec.Sources, Excludes: v.Spec.Excludes, Schedule: v.Spec.Schedule,
		Connected: s.deviceOnline(st.ID), Wanted: s.deviceWantedNow(st.ID), NextAt: v.NextRun,
	}
	if out.Excludes == nil {
		out.Excludes = []string{}
	}
	if v.Running != nil {
		out.Running = &BackupDeviceRunning{ID: v.Running.ID, Kind: v.Running.Kind, StartedAt: v.Running.StartedAt}
	}
	out.Due = v.NextRun != nil && v.Running == nil && !v.NextRun.After(s.now())
	if last := v.LastRun; last != nil {
		out.LastRun = &BackupDeviceRun{
			ID: last.ID, Status: last.Status, Error: last.Error, Reason: last.Reason, StartedAt: last.StartedAt, FinishedAt: last.FinishedAt, Added: last.Added, Total: last.Total, Warnings: last.Warnings,
		}
	}
	ok, err := s.deps.Store.Q.LastSucceededBackupRun(ctx, set.ID)
	if err == nil {
		out.LastSuccessAt = nullTime(ok.FinishedAt)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	return out, nil
}

func (s *Service) UpdateDevice(ctx context.Context, id, key string, in BackupDeviceUpdate) (*BackupDevice, error) {
	_, set, err := s.deviceRow(ctx, id, key)
	if err != nil {
		return nil, err
	}
	old, err := setSpec(set)
	if err != nil {
		return nil, err
	}
	spec := BackupSetSpec{Sources: in.Sources, Excludes: in.Excludes, Schedule: in.Schedule, Notify: old.Notify}
	if _, err := s.UpdateSet(ctx, set.ID, BackupSetInput{Name: cleanDeviceName(in.Name), Enabled: &in.Enabled, Spec: spec}); err != nil {
		return nil, err
	}
	return s.Device(ctx, id, key)
}

func (s *Service) RunDevice(ctx context.Context, id, key, actor string) (*BackupRun, string, error) {
	_, set, err := s.deviceRow(ctx, id, key)
	if err != nil {
		return nil, "", err
	}
	return s.Start(ctx, set.ID, "backup", "manual", actor, nil, false)
}

func (s *Service) DeleteDevice(ctx context.Context, id, key string) (string, error) {
	_, set, err := s.deviceRow(ctx, id, key)
	if err != nil {
		return "", err
	}
	return s.DeleteSet(ctx, set.ID)
}
