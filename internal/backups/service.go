package backups

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fsutil"

	"github.com/ingrest-dev/ingrest/internal/mounts"

	"github.com/ingrest-dev/ingrest/internal/drift"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/cron"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/postgres"
	"github.com/ingrest-dev/ingrest/internal/randutil"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/tools"
)

type Postgres interface {
	Hold(ctx context.Context, log postgres.Logger, id string) (func(), error)
	DumpTo(ctx context.Context, log postgres.Logger, id, database, format string, raw bool, dst string) error
	PrepareRestore(ctx context.Context, id string, in postgres.RestoreInput, actor string) (*postgres.RestoreParams, string, error)
	RunRestore(ctx context.Context, log postgres.Logger, p postgres.RestoreParams) error
	PitrKeys(ctx context.Context) ([]postgres.PitrKey, error)
	CheckDump(ctx context.Context, log postgres.Logger, id, path string) error
	RestoreFacts(ctx context.Context, id, database, copyName string) (postgres.RestoreFacts, error)
}

type Containers interface {
	ListVolumes(ctx context.Context) ([]containers.VolumeItem, error)
	Action(ctx context.Context, id, action string) (*containers.ContainerSummary, error)
	CreateVolume(ctx context.Context, kind, name string) (containers.VolumeItem, error)
	RemoveVolume(ctx context.Context, kind, name string) (containers.VolumeItem, error)
}

type Databases interface {
	List(ctx context.Context) ([]postgres.PgInstance, error)
	Databases(ctx context.Context, id string) ([]postgres.PgDatabase, error)
}

type Deps struct {
	Databases    Databases
	Sockets      string
	Store        *store.Store
	Box          *secrets.Box
	Tools        *tools.Tools
	Runner       *jobs.Runner
	PG           Postgres
	Containers   Containers
	Data         string
	Panel        []string
	MasterKey    string
	Secrets      []string
	ConfigPath   string
	ForeignRoots []string
	Lockouts     func(ctx context.Context, db string, allowIPs []string, ports []int, edge bool, listen *BackupListen) ([]PanelRestoreLockout, error)
	StartSwap    func(ctx context.Context) error
	CarryRevoked CarryRevoked
	EntryNext    func(key []byte, entryPath string) (*http.Cookie, error)
	OnChange     func(op, target string)
	Drift        *drift.Board
}

type Service struct {
	deps     Deps
	mu       sync.Mutex
	refsMu   sync.Mutex
	now      func() time.Time
	free     func(path string) (int64, error)
	room     func(fd int) (int64, bool)
	dbCopy   func(ctx context.Context, dst string) error
	wake     chan struct{}
	delay    []time.Duration
	sshWait  time.Duration
	settle   time.Duration
	homes    sync.Map
	stageMu  sync.Map
	statusMu sync.Mutex
	sems     sync.Map
	usedAt   sync.Map
	stateMu  sync.Map
	authBad  sync.Map
	authMu   sync.Mutex
	connGen  sync.Map
	connects sync.Map
	portMu   sync.Mutex

	safetyMu    sync.Mutex
	safetyKeyMu sync.Mutex
	copiesMu    sync.Mutex
	restoring   pathRestores
	sizesMu     sync.Mutex
	copySizes   map[string]copySize
	pausedMu    sync.Mutex
	stagesMu    sync.Mutex

	devices      deviceHub
	exports      exportRegistry
	panelRestore panelRestoreState
}

func NewService(deps Deps) *Service {
	return &Service{deps: deps, devices: deviceHub{grace: deviceGrace, live: map[string]*liveDevice{}, offers: map[string]*deviceOffer{}}, now: time.Now, free: freeBytes, room: plainRoom, dbCopy: deps.Store.Backup, wake: make(chan struct{}, 1), delay: []time.Duration{15 * time.Second, time.Minute}}
}

func (s *Service) SetWaits(retry, ssh, walSettle time.Duration) {
	if retry > 0 {
		for i := range s.delay {
			s.delay[i] = retry
		}
	}
	if ssh > 0 {
		s.sshWait = ssh
	}
	if walSettle > 0 {
		s.settle = walSettle
	}
}

func (s *Service) sshTimeouts() string {
	connect, alive := 20, 30
	if n := int(s.sshWait.Seconds()); n > 0 {
		connect, alive = n, n
	}
	return "-o ConnectTimeout=" + strconv.Itoa(connect) + " -o ServerAliveInterval=" + strconv.Itoa(alive)
}

const (
	keysSetting   = "backups.keys_exported_at"
	pausedSetting = "backups.paused"
)

func (s *Service) changed(op, target string) {
	if s.deps.OnChange != nil {
		s.deps.OnChange(op, target)
	}
}

func (s *Service) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

type storageView struct {
	id     string
	name   string
	kind   string
	cfg    storageConfig
	secret storageSecret
	conn   *connectSession
	asOf   time.Time
}

func (s *Service) storageRow(ctx context.Context, id string) (db.BackupStorage, error) {
	r, err := s.deps.Store.Q.GetBackupStorage(ctx, id)
	return store.LocalRow(r, r.NodeID, err, ErrNotFound)
}

func (s *Service) loadStorage(ctx context.Context, id string) (db.BackupStorage, storageView, error) {
	r, err := s.storageRow(ctx, id)
	if err != nil {
		return r, storageView{}, err
	}
	v, err := s.open(r)
	return r, v, err
}

func (s *Service) open(r db.BackupStorage) (storageView, error) {
	v := storageView{id: r.ID, name: r.Name, kind: r.Kind}
	if err := json.Unmarshal([]byte(r.Config), &v.cfg); err != nil {
		return v, err
	}
	if len(r.Secret) > 0 {
		raw, err := s.deps.Box.Open(r.Secret, "backup-storage:"+r.ID)
		if err != nil {
			return v, err
		}
		if err := json.Unmarshal(raw, &v.secret); err != nil {
			return v, err
		}
	}
	return v, nil
}

func (s *Service) setRow(ctx context.Context, id string) (db.BackupSet, error) {
	r, err := s.deps.Store.Q.GetBackupSet(ctx, id)
	return store.LocalRow(r, r.NodeID, err, ErrNotFound)
}

func setSpec(r db.BackupSet) (BackupSetSpec, error) {
	var sp BackupSetSpec
	err := json.Unmarshal([]byte(r.Spec), &sp)
	return sp, err
}

func (s *Service) setPassword(r db.BackupSet) (string, error) {
	raw, err := s.deps.Box.Open(r.Password, "backup-set:"+r.ID)
	return string(raw), err
}

func storageURL(v storageView) string {
	c := v.cfg
	switch v.kind {
	case KindLocal:
		return c.Path
	case KindS3:
		return strings.TrimPrefix(strings.TrimPrefix(c.Endpoint, "https://"), "http://") + "/" + c.Bucket
	case KindSFTP:
		u := "sftp://" + c.User + "@" + c.Host
		if c.sshPort() != sftpPort {
			u += ":" + itoa(c.Port)
		}
		return u + "/" + strings.TrimPrefix(c.Path, "/")
	case KindREST:
		return strings.TrimRight(c.Endpoint+"/"+c.Path, "/")
	case KindRclone:
		where := c.Options["url"]
		if u, err := url.Parse(where); err == nil && u.Host != "" {
			where = u.Host + strings.TrimRight(u.Path, "/")
		}
		for _, k := range []string{"host", "account", "auth", "user", "username"} {
			if where == "" {
				where = c.Options[k]
			}
		}
		if where == "" {
			return c.Path
		}
		return where + " · " + c.Path
	}
	return ""
}

func itoa(n int) string { return strconv.Itoa(n) }

func maskKey(k string) string {
	if len(k) <= 6 {
		return strings.Repeat("•", len(k))
	}
	return k[:4] + "…" + k[len(k)-2:]
}

func freeBytes(path string) (int64, error) {
	u, err := mounts.StatPath(context.Background(), path)
	return mounts.Bytes(u.Free), err
}

func device(path string) (uint64, bool) {
	st, err := os.Stat(path)
	if err != nil {
		return 0, false
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return sys.Dev, true
}

func (s *Service) storageView(r db.BackupStorage, repos []db.BackupRepo, sets []db.BackupSet) BackupStorage {
	out := BackupStorage{ID: r.ID, Name: r.Name, Kind: r.Kind, CheckError: r.CheckError, CreatedAt: r.CreatedAt}
	if r.CheckedAt.Valid {
		t := r.CheckedAt.Time
		out.CheckedAt = &t
	}
	v, err := s.open(r)
	if err != nil {
		out.CheckError = "cannot decrypt the storage settings: " + err.Error()
	}
	c := v.cfg
	out.Path, out.Endpoint, out.Bucket, out.Region, out.Host, out.Port, out.User = c.Path, c.Endpoint, c.Bucket, c.Region, c.Host, c.Port, c.User
	out.VirtualHost = c.VHost
	out.URL = storageURL(v)
	out.Provider = c.Provider
	if out.Provider == "" {
		out.Provider = defaultProvider(r.Kind)
	}
	out.Features = featuresOf(r.Kind, out.Provider)
	if r.Kind == KindRclone {
		out.Backend, out.Encrypt = c.Backend, c.Encrypt
		out.Options = map[string]string{}
		p, _ := providerByID(c.Provider)
		for k, val := range c.Options {
			if _, fixed := p.fixed[k]; !fixed {
				out.Options[k] = val
			}
		}
		out.SecretOptions = slices.Sorted(maps.Keys(v.secret.Options))
	}
	out.HasSecret = len(r.Secret) > 0
	if v.secret.AccessKey != "" {
		out.AccessKey = maskKey(v.secret.AccessKey)
	}
	if v.secret.PrivateKey != "" {
		out.PublicKey, _ = publicKey(v.secret.PrivateKey)
	}
	for _, rp := range repos {
		if rp.StorageID == r.ID {
			out.Size += rp.Size
			out.RawSize += rp.RawSize
		}
	}
	for _, set := range sets {
		if sp, err := setSpec(set); err == nil && slices.Contains(sp.Storages, r.ID) {
			out.Sets++
		}
	}
	if r.Kind == KindLocal {
		if u, err := mounts.StatPath(context.Background(), existingParent(c.Path)); err == nil {
			free, total := mounts.Bytes(u.Free), mounts.Bytes(u.Total)
			out.Free, out.Total = &free, &total
		}
		a, ok1 := device(c.Path)
		b, ok2 := device(s.deps.Data)
		out.SameDisk = ok1 && ok2 && a == b
	}
	if r.Kind == KindDevice {
		out.Device = s.deviceState(r.ID, c)
	}
	if r.Kind == KindRclone {
		st := parseStatus(r)
		out.Quota, out.Auth = st.Quota, st.Auth
	}
	out.Protected = c.Protected
	if c.Protected {
		out.Protection = parseStatus(r).Protection
	}
	return out
}

func existingParent(p string) string {
	for {
		if _, err := os.Stat(p); err == nil {
			return p
		}
		parent := filepath.Dir(p)
		if parent == p {
			return p
		}
		p = parent
	}
}

func (s *Service) Storages(ctx context.Context) ([]BackupStorage, error) {
	rows, err := s.deps.Store.Q.ListBackupStorages(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	repos, err := s.deps.Store.Q.ListBackupRepos(ctx)
	if err != nil {
		return nil, err
	}
	sets, err := s.deps.Store.Q.ListBackupSets(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	out := make([]BackupStorage, 0, len(rows))
	for _, r := range rows {
		out = append(out, s.storageView(r, repos, sets))
	}
	return out, nil
}

func (s *Service) Storage(ctx context.Context, id string) (*BackupStorage, error) {
	r, err := s.storageRow(ctx, id)
	if err != nil {
		return nil, err
	}
	repos, err := s.deps.Store.Q.ListBackupRepos(ctx)
	if err != nil {
		return nil, err
	}
	sets, err := s.deps.Store.Q.ListBackupSets(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	v := s.storageView(r, repos, sets)
	return &v, nil
}

func unique(err error) error {
	if store.IsUniqueViolation(err) {
		return invalid("name", "the name is already used")
	}
	return err
}

func pick(in *string, cur string) string {
	if in == nil {
		return cur
	}
	return strings.TrimSpace(*in)
}

func (s *Service) buildStorage(in BackupStorageInput, old *storageView) (storageConfig, storageSecret, error) {
	cfg := storageConfig{}
	sec := storageSecret{}
	if old != nil {
		sec = old.secret
		if in.Kind != old.kind {
			return cfg, sec, invalid("kind", "the kind of a storage cannot be changed")
		}
	}
	cfg.Provider = in.Provider
	switch {
	case cfg.Provider != "":
	case old != nil && old.cfg.Provider != "":
		cfg.Provider = old.cfg.Provider
	default:
		cfg.Provider = defaultProvider(in.Kind)
	}
	switch {
	case in.Protected != nil:
		cfg.Protected = *in.Protected
	case old != nil:
		cfg.Protected = old.cfg.Protected
	}
	if cfg.Protected && !featuresOf(in.Kind, cfg.Provider).Protection {
		return cfg, sec, invalid("protected", "this storage cannot be protected: it has no bucket versioning or its keys cannot be limited")
	}
	switch in.Kind {
	case KindLocal:
		cfg.Path = in.Path
	case KindRclone:
		return s.buildRclone(in, old)
	case KindS3:
		cfg.Endpoint, cfg.Bucket, cfg.Region = in.Endpoint, in.Bucket, in.Region
		switch {
		case in.VirtualHost != nil:
			cfg.VHost = *in.VirtualHost
		case old != nil:
			cfg.VHost = old.cfg.VHost
		}
		if old != nil && old.cfg.Endpoint != cfg.Endpoint {
			sec.AccessKey, sec.SecretKey = "", ""
		}
		sec.AccessKey, sec.SecretKey = pick(in.AccessKey, sec.AccessKey), pick(in.SecretKey, sec.SecretKey)
		if sec.AccessKey == "" {
			return cfg, sec, invalid("access_key", "enter the access key")
		}
		if sec.SecretKey == "" {
			return cfg, sec, invalid("secret_key", "enter the secret key")
		}
	case KindSFTP:
		cfg.Host, cfg.Port, cfg.User, cfg.Path = in.Host, in.Port, in.User, in.Path
		if in.PrivateKey != nil {
			sec.PrivateKey = strings.TrimSpace(*in.PrivateKey)
			if sec.PrivateKey != "" {
				sec.PrivateKey += "\n"
			}
		}
		if sec.PrivateKey == "" {
			k, err := generateKey()
			if err != nil {
				return cfg, sec, err
			}
			sec.PrivateKey = k
		}
		if _, err := publicKey(sec.PrivateKey); err != nil {
			return cfg, sec, invalid("private_key", "an unencrypted OpenSSH or PEM private key is required")
		}
	case KindREST:
		cfg.Endpoint, cfg.Path, cfg.User = in.Endpoint, in.Path, in.User
		if old != nil && (old.cfg.Endpoint != cfg.Endpoint || old.cfg.User != cfg.User) {
			sec.Password = ""
		}
		sec.Password = pick(in.Password, sec.Password)
		if cfg.User != "" && sec.Password == "" {
			return cfg, sec, invalid("password", "enter the password")
		}
	}
	return cfg, sec, nil
}

func (s *Service) sealStorage(id string, cfg storageConfig, sec storageSecret) (string, []byte, error) {
	c, err := json.Marshal(cfg)
	if err != nil {
		return "", nil, err
	}
	var sealed []byte
	if !sec.isZero() {
		raw, err := json.Marshal(sec)
		if err != nil {
			return "", nil, err
		}
		if sealed, err = s.deps.Box.Seal(raw, "backup-storage:"+id); err != nil {
			return "", nil, err
		}
	}
	return string(c), sealed, nil
}

func (s *Service) CreateStorage(ctx context.Context, in BackupStorageInput) (*BackupStorage, error) {
	if err := normalizeStorage(&in); err != nil {
		return nil, err
	}
	cfg, sec, err := s.buildStorage(in, nil)
	if err != nil {
		return nil, err
	}
	conn, unclaim, err := s.connectFor(ctx, in, "", storageView{kind: in.Kind, cfg: cfg, secret: sec}, true, true)
	if err != nil {
		return nil, err
	}
	id := uuid.Must(uuid.NewV7()).String()
	c, sealed, err := s.sealStorage(id, cfg, sec)
	if err != nil {
		unclaim()
		return nil, err
	}
	now := store.Now()
	if err := s.deps.Store.Q.InsertBackupStorage(ctx, db.InsertBackupStorageParams{ID: id, NodeID: store.LocalNode, Name: in.Name, Kind: in.Kind, Config: c, Secret: sealed, CreatedAt: now, UpdatedAt: now}); err != nil {
		unclaim()
		return nil, unique(err)
	}
	if conn != nil {
		if err := s.applyConnect(ctx, storageView{id: id, name: in.Name, kind: in.Kind, cfg: cfg, secret: sec}, conn); err != nil {
			if derr := s.deps.Store.Q.DeleteBackupStorage(context.WithoutCancel(ctx), id); derr != nil {
				return nil, errors.Join(err, derr)
			}
			s.forgetStorage(id)
			return nil, err
		}
	}
	s.refreshProtection(ctx, storageView{id: id, name: in.Name, kind: in.Kind, cfg: cfg, secret: sec}, true)
	return s.Storage(ctx, id)
}

func (s *Service) UpdateStorage(ctx context.Context, id string, in BackupStorageInput) (*BackupStorage, error) {
	r, old, err := s.loadStorage(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := normalizeStorage(&in); err != nil {
		return nil, err
	}
	cfg, sec, err := s.buildStorage(in, &old)
	if err != nil {
		return nil, err
	}
	if !sameLocation(old.cfg, cfg) {
		if n, err := s.deps.Store.Q.CountPgPitrByStorage(ctx, id); err != nil {
			return nil, err
		} else if n > 0 {
			return nil, invalid("path", "PostgreSQL point-in-time recovery keeps its WAL and base backups here; turn it to another storage before moving this one")
		}
	}
	next := storageView{id: id, name: in.Name, kind: in.Kind, cfg: cfg, secret: sec}
	conn, unclaim, err := s.connectFor(ctx, in, id, next, accountChanged(old, next), true)
	if err != nil {
		return nil, err
	}
	c, sealed, err := s.sealStorage(id, cfg, sec)
	if err != nil {
		unclaim()
		return nil, err
	}
	if err := s.deps.Store.Q.UpdateBackupStorage(ctx, db.UpdateBackupStorageParams{Name: in.Name, Config: c, Secret: sealed, UpdatedAt: store.Now(), ID: id}); err != nil {
		unclaim()
		return nil, unique(err)
	}
	if conn != nil {
		if err := s.saveConnect(ctx, next, conn); err != nil {
			if rerr := s.deps.Store.Q.UpdateBackupStorage(context.WithoutCancel(ctx), db.UpdateBackupStorageParams{Name: r.Name, Config: r.Config, Secret: r.Secret, UpdatedAt: r.UpdatedAt, ID: id}); rerr != nil {
				return nil, errors.Join(err, rerr)
			}
			return nil, err
		}
		if err := s.connected(ctx, next); err != nil {
			return nil, err
		}
	}
	if parseStatus(r).Quota != nil && accountMoved(old.cfg, cfg) {
		if err := s.updateStatus(ctx, id, func(st *storageStatus) { st.Quota = nil }); err != nil {
			return nil, err
		}
	}
	if !cfg.Protected && (old.cfg.Protected || parseStatus(r).Protection != nil) {
		if err := s.updateStatus(ctx, id, func(st *storageStatus) { st.Protection = nil }); err != nil {
			return nil, err
		}
	}
	s.refreshProtection(ctx, next, true)
	return s.Storage(ctx, id)
}

func sameLocation(a, b storageConfig) bool {
	p, _ := providerByID(b.Provider)
	return a.Path == b.Path && a.Endpoint == b.Endpoint && a.Bucket == b.Bucket && a.Host == b.Host && a.Port == b.Port &&
		a.User == b.User && a.Backend == b.Backend && a.Encrypt == b.Encrypt && a.Provider == b.Provider && !locationChanged(p, a.Options, b.Options)
}

func (s *Service) HoldRefs() func() {
	s.refsMu.Lock()
	return s.refsMu.Unlock
}

func (s *Service) DeleteStorage(ctx context.Context, id string) (string, error) {
	s.refsMu.Lock()
	defer s.refsMu.Unlock()
	r, err := s.storageRow(ctx, id)
	if err != nil {
		return "", err
	}
	sets, err := s.deps.Store.Q.ListBackupSets(ctx, store.LocalNode)
	if err != nil {
		return "", err
	}
	for _, set := range sets {
		if sp, err := setSpec(set); err == nil && slices.Contains(sp.Storages, id) {
			return "", ErrInUse
		}
	}
	if n, err := s.deps.Store.Q.CountPgPitrByStorage(ctx, id); err != nil {
		return "", err
	} else if n > 0 {
		return "", ErrInUse
	}
	release := func() {}
	if v, err := s.open(r); err == nil {
		if _, release, err = s.hold(ctx, v, interactiveWait, nil); err != nil {
			return "", err
		}
	}
	err = s.deps.Store.Tx(ctx, func(q *db.Queries) error {
		for _, set := range sets {
			if err := q.DeleteBackupRepo(ctx, db.DeleteBackupRepoParams{SetID: set.ID, StorageID: id}); err != nil {
				return err
			}
		}
		return q.DeleteBackupStorage(ctx, id)
	})
	release()
	if err != nil {
		return "", err
	}
	_ = os.Remove(s.keyFile(id))
	s.closeConnects(id)
	s.forgetStorage(id)
	return r.Name, nil
}

func (s *Service) CheckStorage(ctx context.Context, id string) (*BackupStorage, error) {
	_, v, err := s.loadStorage(ctx, id)
	if err != nil {
		return nil, err
	}
	ctx, release, err := s.hold(ctx, v, interactiveWait, nil)
	if err != nil {
		return nil, err
	}
	defer release()
	msg := ""
	if err := s.probe(ctx, v); err != nil {
		msg = err.Error()
	} else {
		s.refreshQuota(ctx, v)
		s.refreshProtection(ctx, v, true)
	}
	if err := s.deps.Store.Q.SetBackupStorageCheck(ctx, db.SetBackupStorageCheckParams{CheckedAt: sql.NullTime{Time: store.Now(), Valid: true}, CheckError: msg, ID: id}); err != nil {
		return nil, err
	}
	return s.Storage(ctx, id)
}

func (s *Service) TestStorage(ctx context.Context, in BackupStorageInput) (*BackupStorageProtection, error) {
	if err := normalizeStorage(&in); err != nil {
		return nil, err
	}
	cfg, sec, err := s.buildStorage(in, nil)
	if err != nil {
		return nil, err
	}
	v := storageView{id: probePrefix + uuid.Must(uuid.NewV7()).String(), kind: in.Kind, cfg: cfg, secret: sec}
	defer func() {
		s.sems.Delete(v.id)
		s.connGen.Delete(v.id)
	}()
	conn, unprobe, err := s.connectFor(ctx, in, "", v, true, false)
	if err != nil {
		return nil, err
	}
	defer unprobe()
	v.conn = conn
	return s.probeProtected(ctx, v)
}

func (s *Service) probeProtected(ctx context.Context, v storageView) (*BackupStorageProtection, error) {
	if err := s.probe(ctx, v); err != nil {
		return nil, err
	}
	return s.checkProtection(ctx, v), nil
}

func (s *Service) TestStoredStorage(ctx context.Context, id string, in BackupStorageInput) (*BackupStorageProtection, error) {
	_, old, err := s.loadStorage(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := normalizeStorage(&in); err != nil {
		return nil, err
	}
	cfg, sec, err := s.buildStorage(in, &old)
	if err != nil {
		return nil, err
	}
	v := storageView{id: id, name: old.name, kind: in.Kind, cfg: cfg, secret: sec}
	conn, unprobe, err := s.connectFor(ctx, in, id, v, accountChanged(old, v), false)
	if err != nil {
		return nil, err
	}
	defer unprobe()
	v.conn = conn
	ctx, release, err := s.hold(ctx, old, interactiveWait, nil)
	if err != nil {
		return nil, err
	}
	defer release()
	return s.probeProtected(ctx, v)
}

func runView(r db.BackupRun) *BackupRun {
	out := &BackupRun{
		ID: r.ID, SetID: r.SetID, Kind: r.Kind, Trigger: r.Trigger, Actor: r.Actor, Status: r.Status, JobID: r.JobID, Snapshot: r.Snapshot,
		Added: r.Added, Total: r.Total, Files: r.Files, Error: r.Error, Reason: r.Reason, StartedAt: r.StartedAt, Duration: float64(r.DurationMs) / 1000, Warnings: []string{},
	}
	if r.Warnings != "" {
		_ = json.Unmarshal([]byte(r.Warnings), &out.Warnings)
	}
	if r.Details != "" {
		var d BackupRestoreDetails
		if json.Unmarshal([]byte(r.Details), &d) == nil {
			if d.Results == nil {
				d.Results = []BackupRestoreResult{}
			}
			out.Restore = &d
		}
	}
	if r.FinishedAt.Valid {
		t := r.FinishedAt.Time
		out.FinishedAt = &t
	}
	return out
}

func nullTime(t sql.NullTime) *time.Time {
	if !t.Valid {
		return nil
	}
	v := t.Time
	return &v
}

func (s *Service) setView(ctx context.Context, r db.BackupSet, storages map[string]db.BackupStorage, active map[string]db.BackupRun, held bool) BackupSet {
	sp, _ := setSpec(r)
	if sp.Sources == nil {
		sp.Sources = []BackupSource{}
	}
	if sp.Storages == nil {
		sp.Storages = []string{}
	}
	out := BackupSet{ID: r.ID, Name: r.Name, Enabled: r.Enabled == 1, Spec: sp, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, Repos: []BackupRepo{}}
	if last, err := s.deps.Store.Q.LastBackupRunOfKind(ctx, db.LastBackupRunOfKindParams{SetID: r.ID, Kind: "backup"}); err == nil {
		out.LastRun = runView(last)
	}
	if a, ok := active[r.ID]; ok {
		out.Running = runView(a)
	}
	if out.Enabled && sp.Schedule != "" && !held {
		next, err := s.nextRun(ctx, r, sp)
		if isDeviceSet(sp, storages) {
			next, err = s.deviceNext(ctx, r, sp)
		}
		if err == nil {
			out.NextRun = &next
		}
	}
	repos, _ := s.deps.Store.Q.ListBackupReposBySet(ctx, r.ID)
	for _, id := range sp.Storages {
		st := storages[id]
		rp := BackupRepo{StorageID: id, StorageName: st.Name, StorageKind: st.Kind, History: st.Kind == KindS3 && protectedRow(st)}
		for _, x := range repos {
			if x.StorageID == id {
				rp.Snapshots, rp.Size, rp.RawSize, rp.CheckError, rp.VerifiedSnapshot = int(x.Snapshots), x.Size, x.RawSize, x.CheckError, x.VerifiedSnapshot
				rp.CheckedAt, rp.VerifiedAt = nullTime(x.CheckedAt), nullTime(x.VerifiedAt)
			}
		}
		out.Repos = append(out.Repos, rp)
	}
	return out
}

func (s *Service) nextRun(ctx context.Context, r db.BackupSet, sp BackupSetSpec) (time.Time, error) {
	base := r.CreatedAt
	if last, err := s.deps.Store.Q.LastBackupRun(ctx, r.ID); err == nil && last.StartedAt.After(base) {
		base = last.StartedAt
	}
	runs, err := cron.NextRuns(sp.Schedule, base.In(time.Local), 1)
	if err != nil || len(runs) == 0 {
		return time.Time{}, errors.New("no next run")
	}
	return runs[0], nil
}

func (s *Service) maps(ctx context.Context) (map[string]db.BackupStorage, map[string]db.BackupRun, error) {
	sts, err := s.deps.Store.Q.ListBackupStorages(ctx, store.LocalNode)
	if err != nil {
		return nil, nil, err
	}
	storages := map[string]db.BackupStorage{}
	for _, st := range sts {
		storages[st.ID] = st
	}
	act, err := s.deps.Store.Q.ActiveBackupRuns(ctx)
	if err != nil {
		return nil, nil, err
	}
	active := map[string]db.BackupRun{}
	for _, a := range act {
		if _, ok := active[a.SetID]; !ok {
			active[a.SetID] = a
		}
	}
	return storages, active, nil
}

func (s *Service) Sets(ctx context.Context) ([]BackupSet, error) {
	rows, err := s.deps.Store.Q.ListBackupSets(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	storages, active, err := s.maps(ctx)
	if err != nil {
		return nil, err
	}
	held := s.RestoreHold(ctx) != nil
	out := make([]BackupSet, 0, len(rows))
	for _, r := range rows {
		out = append(out, s.setView(ctx, r, storages, active, held))
	}
	return out, nil
}

func (s *Service) Set(ctx context.Context, id string) (*BackupSet, error) {
	r, err := s.setRow(ctx, id)
	if err != nil {
		return nil, err
	}
	storages, active, err := s.maps(ctx)
	if err != nil {
		return nil, err
	}
	v := s.setView(ctx, r, storages, active, s.RestoreHold(ctx) != nil)
	return &v, nil
}

func (s *Service) backupRoots(ctx context.Context, sp BackupSetSpec, device string) ([]string, error) {
	roots := []string{s.backupsDir()}
	for _, id := range sp.Storages {
		r, err := s.storageRow(ctx, id)
		if err != nil {
			return nil, invalid("spec.storages", "storage %s not found", id)
		}
		if r.Kind == KindDevice {
			if id != device {
				return nil, invalid("spec.storages", "%s is a computer with Ingrest Desktop: it keeps only its own backup, made in the app", r.Name)
			}
			continue
		}
		if sp.Format == FormatArchive && !storageFeatures(r.Kind).Archive {
			return nil, invalid("spec.storages", "storage %s is a restic REST server; archive sets use local, S3 or SFTP storages", r.Name)
		}
		if r.Kind == KindLocal {
			v, err := s.open(r)
			if err != nil {
				return nil, err
			}
			roots = append(roots, v.cfg.Path)
		}
	}
	return roots, nil
}

func (s *Service) checkRefs(ctx context.Context, sp BackupSetSpec, device string) error {
	roots, err := s.backupRoots(ctx, sp, device)
	if err != nil {
		return err
	}
	for i, src := range sp.Sources {
		if src.Kind != SourcePath {
			continue
		}
		for _, root := range roots {
			if fsutil.Within(root, src.Path) || fsutil.Within(src.Path, root) && !slices.Contains(sp.Excludes, root) {
				return invalid("spec.sources["+itoa(i)+"]", "%s overlaps the backup location %s; exclude it or choose another path", src.Path, root)
			}
		}
	}
	if i := slices.IndexFunc(sp.Sources, func(src BackupSource) bool { return src.Kind == SourcePanel }); i >= 0 {
		if name := s.plainArchive(ctx, sp); name != "" {
			return invalid("spec.sources["+itoa(i)+"]", "%s", panelPlainMsg(name))
		}
	}
	for i, src := range sp.Sources {
		if src.Kind != SourcePG {
			continue
		}
		inst, err := s.deps.Store.Q.GetPgInstance(ctx, src.Instance)
		if err != nil || inst.NodeID != store.LocalNode {
			return invalid("spec.sources["+itoa(i)+"]", "PostgreSQL instance not found")
		}
	}
	return nil
}

func (s *Service) plainArchive(ctx context.Context, sp BackupSetSpec) string {
	if sp.Format != FormatArchive {
		return ""
	}
	for _, id := range sp.Storages {
		r, err := s.storageRow(ctx, id)
		if err != nil {
			continue
		}
		if v, err := s.open(r); err != nil || !keepsKey(v) {
			return r.Name
		}
	}
	return ""
}

func keepsKey(v storageView) bool {
	return v.kind == KindLocal || v.kind == KindRclone && v.cfg.Encrypt
}

func panelPlainMsg(storage string) string {
	return "the Ingrest source carries the master key and the panel database: archive sets keep it only on local storages or rclone storages with encryption, and " + storage + " is neither; back it up with a restic set"
}

func (s *Service) CreateSet(ctx context.Context, in BackupSetInput) (*BackupSet, error) {
	if err := normalizeSet(&in); err != nil {
		return nil, err
	}
	s.refsMu.Lock()
	defer s.refsMu.Unlock()
	if err := s.checkRefs(ctx, in.Spec, ""); err != nil {
		return nil, err
	}
	id := uuid.Must(uuid.NewV7()).String()
	spec, err := json.Marshal(in.Spec)
	if err != nil {
		return nil, err
	}
	pw, err := s.deps.Box.Seal([]byte(randutil.Token(32)), "backup-set:"+id)
	if err != nil {
		return nil, err
	}
	enabled := in.Enabled == nil || *in.Enabled
	now := store.Now()
	if err := s.deps.Store.Q.InsertBackupSet(ctx, db.InsertBackupSetParams{ID: id, NodeID: store.LocalNode, Name: in.Name, Spec: string(spec), Password: pw, Enabled: boolInt(enabled), CreatedAt: now, UpdatedAt: now}); err != nil {
		return nil, unique(err)
	}
	s.poke()
	return s.Set(ctx, id)
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func (s *Service) UpdateSet(ctx context.Context, id string, in BackupSetInput) (*BackupSet, error) {
	s.refsMu.Lock()
	defer s.refsMu.Unlock()
	r, err := s.setRow(ctx, id)
	if err != nil {
		return nil, err
	}
	old, oerr := setSpec(r)
	if oerr == nil {
		old.Keep.fill(&in.Spec.Keep, in.keepOld)
	}
	dev, isDevice, err := s.deviceOf(ctx, old)
	if err != nil {
		return nil, err
	}
	if isDevice {
		deviceSpec(&in.Spec, dev.ID)
	}
	if err := normalizeSet(&in); err != nil {
		return nil, err
	}
	if err := s.checkRefs(ctx, in.Spec, dev.ID); err != nil {
		return nil, err
	}
	if oerr == nil && old.Format != in.Spec.Format {
		return nil, invalid("spec.format", "the format is set at creation; create a new set for the other format")
	}
	spec, err := json.Marshal(in.Spec)
	if err != nil {
		return nil, err
	}
	enabled := r.Enabled == 1
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	err = s.deps.Store.Tx(ctx, func(q *db.Queries) error {
		for _, st := range old.Storages {
			if !slices.Contains(in.Spec.Storages, st) {
				if err := q.DeleteBackupRepo(ctx, db.DeleteBackupRepoParams{SetID: id, StorageID: st}); err != nil {
					return err
				}
			}
		}
		if isDevice && dev.Name != in.Name {
			if err := q.UpdateBackupStorage(ctx, db.UpdateBackupStorageParams{Name: in.Name, Config: dev.Config, Secret: dev.Secret, UpdatedAt: store.Now(), ID: dev.ID}); err != nil {
				return err
			}
		}
		return q.UpdateBackupSet(ctx, db.UpdateBackupSetParams{Name: in.Name, Spec: string(spec), Enabled: boolInt(enabled), UpdatedAt: store.Now(), ID: id})
	})
	if err != nil {
		return nil, unique(err)
	}
	s.poke()
	return s.Set(ctx, id)
}

func (s *Service) SetEnabled(ctx context.Context, id string, enabled bool) (*BackupSet, error) {
	if _, err := s.setRow(ctx, id); err != nil {
		return nil, err
	}
	if err := s.deps.Store.Q.SetBackupSetEnabled(ctx, db.SetBackupSetEnabledParams{Enabled: boolInt(enabled), UpdatedAt: store.Now(), ID: id}); err != nil {
		return nil, err
	}
	s.poke()
	return s.Set(ctx, id)
}

func (s *Service) DeleteSet(ctx context.Context, id string) (string, error) {
	r, err := s.setRow(ctx, id)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	act, err := s.deps.Store.Q.ActiveBackupRuns(ctx)
	if err != nil {
		return "", err
	}
	if slices.ContainsFunc(act, func(a db.BackupRun) bool { return a.SetID == id }) {
		return "", ErrBusy
	}
	sp, _ := setSpec(r)
	dev, isDevice, err := s.deviceOf(ctx, sp)
	if err != nil {
		return "", err
	}
	err = s.deps.Store.Tx(ctx, func(q *db.Queries) error {
		if isDevice {
			if err := q.DeleteBackupRepo(ctx, db.DeleteBackupRepoParams{SetID: id, StorageID: dev.ID}); err != nil {
				return err
			}
		}
		if err := q.DeleteBackupSet(ctx, id); err != nil || !isDevice {
			return err
		}
		return q.DeleteBackupStorage(ctx, dev.ID)
	})
	if err != nil {
		return "", err
	}
	if isDevice {
		s.dropDevice(dev.ID)
		s.forgetStorage(dev.ID)
	}
	_ = os.RemoveAll(s.backupsDir("stage", id))
	return r.Name, nil
}

func (s *Service) Runs(ctx context.Context, setID string, limit int) ([]BackupRun, error) {
	if _, err := s.setRow(ctx, setID); err != nil {
		return nil, err
	}
	rows, err := s.deps.Store.Q.ListBackupRuns(ctx, db.ListBackupRunsParams{SetID: setID, Limit: int64(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]BackupRun, 0, len(rows))
	for _, r := range rows {
		out = append(out, *runView(r))
	}
	return out, nil
}

type KeysState struct {
	ExportedAt *time.Time `json:"exported_at,omitempty"`
	Stale      bool       `json:"stale" doc:"A set was created or changed after the last export"`
}

func (s *Service) KeysState(ctx context.Context) KeysState {
	out := KeysState{ExportedAt: s.exportedAt(ctx, keysSetting)}
	if stale, known := s.exportStale(ctx, exportKeys); known {
		out.Stale = stale
		return out
	}
	sets, err := s.deps.Store.Q.ListBackupSets(ctx, store.LocalNode)
	if err != nil {
		out.Stale = true
	}
	sts, serr := s.deps.Store.Q.ListBackupStorages(ctx, store.LocalNode)
	if serr != nil {
		out.Stale = true
	}
	sets = exportedSets(sets, sts)
	for _, set := range sets {
		if out.ExportedAt == nil || set.UpdatedAt.After(*out.ExportedAt) {
			out.Stale = true
		}
	}
	for _, st := range sts {
		if st.Kind != KindRclone || out.ExportedAt != nil && !st.CreatedAt.After(*out.ExportedAt) {
			continue
		}
		if v, err := s.open(st); err == nil && v.cfg.Encrypt {
			out.Stale = true
		}
	}
	var keys []postgres.PitrKey
	if s.deps.PG != nil {
		var err error
		if keys, err = s.deps.PG.PitrKeys(ctx); err != nil {
			out.Stale = true
		}
	}
	for _, k := range keys {
		if out.ExportedAt == nil || k.UpdatedAt.After(*out.ExportedAt) {
			out.Stale = true
		}
	}
	if (len(sets) > 0 || len(keys) > 0) && out.ExportedAt == nil {
		out.Stale = true
	}
	if fi, err := os.Stat(filepath.Join(s.safetyPath(), "config")); err == nil && (out.ExportedAt == nil || fi.ModTime().After(*out.ExportedAt)) {
		out.Stale = true
	}
	return out
}

func (s *Service) ExportKeys(ctx context.Context) ([]byte, error) {
	iss, err := s.issueExport(ctx, exportKeys)
	if err != nil {
		return nil, err
	}
	if iss.complete {
		if err := s.markExport(ctx, iss); err != nil {
			return nil, err
		}
	}
	return iss.text, nil
}

func (s *Service) writeRepoKey(b *strings.Builder, set db.BackupSet, st db.BackupStorage, pw string) error {
	v, err := s.open(st)
	if err != nil {
		return err
	}
	if v.kind == KindDevice {
		b.WriteString("\n")
		writeNote(b, "Copies on the computer ", st.Name, " are in the folder ", set.ID, " that Ingrest Desktop keeps there. Their password: ", pw)
		return nil
	}
	r, err := s.repoAt(v, set.ID, pw)
	if err != nil {
		return err
	}
	b.WriteString("\n")
	writeNote(b, "set: ", set.Name, " · storage: ", st.Name, " (", st.Kind, ")")
	if v.cfg.VHost {
		b.WriteString("# The bucket is in the host name: run restic with -o s3.bucket-lookup=dns (ingrest restore --s3-bucket-lookup dns)\n")
	}
	writeVar(b, "RESTIC_REPOSITORY", r.url)
	writeVar(b, "RESTIC_PASSWORD", pw)
	return nil
}

func (s *Service) KeysFile(ctx context.Context) ([]byte, bool, error) {
	sets, err := s.deps.Store.Q.ListBackupSets(ctx, store.LocalNode)
	if err != nil {
		return nil, false, err
	}
	sts, err := s.deps.Store.Q.ListBackupStorages(ctx, store.LocalNode)
	if err != nil {
		return nil, false, err
	}
	var b strings.Builder
	b.WriteString("# Ingrest backup keys, exported " + s.now().UTC().Format(time.RFC3339) + "\n")
	b.WriteString("# Each block opens one restic repository: export the variables and run `restic snapshots`.\n")
	b.WriteString("# Storage credentials (S3 keys, SSH keys, REST passwords) are not included.\n")
	unread := false
	for _, set := range slices.DeleteFunc(sets, archiveSet) {
		pw, err := s.setPassword(set)
		if err != nil {
			return nil, false, err
		}
		sp, err := setSpec(set)
		if err != nil {
			b.WriteString("\n")
			writeNote(&b, "set: ", set.Name, " · its settings could not be read, so its repositories are missing here: ", err.Error())
			unread = true
			continue
		}
		for _, st := range sts {
			if !slices.Contains(sp.Storages, st.ID) {
				continue
			}
			if err := s.writeRepoKey(&b, set, st, pw); err != nil {
				return nil, false, err
			}
		}
	}
	for _, st := range sts {
		v, err := s.open(st)
		if err != nil {
			return nil, false, err
		}
		if v.kind != KindRclone || !v.cfg.Encrypt {
			continue
		}
		b.WriteString("\n")
		writeNote(&b, "Archive sets on storage ", st.Name, " are encrypted with rclone crypt.")
		b.WriteString("# Add the storage remote from the storage access export to rclone.conf, then these lines without the leading '# ':\n")
		for line := range strings.Lines(v.cryptRemote().Conf()) {
			writeNote(&b, strings.TrimSuffix(line, "\n"))
		}
	}
	complete, err := s.pitrKeys(ctx, &b)
	if err != nil {
		return nil, false, err
	}
	complete = complete && !unread
	raw, err := s.deps.Store.Q.GetSetting(ctx, safetySetting)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, false, err
	}
	if raw != "" {
		if _, err := os.Stat(s.safetyPath()); err == nil {
			pw, err := s.safetyPassword(ctx)
			if err != nil {
				return nil, false, err
			}
			b.WriteString("\n# Safety snapshots of volumes taken before risky changes (local)\n")
			writeVar(&b, "RESTIC_REPOSITORY", s.safetyPath())
			writeVar(&b, "RESTIC_PASSWORD", pw)
		}
	}
	return []byte(b.String()), complete, nil
}

type PgUser struct {
	ID, Name, Database string
}

func (s *Service) PgUsers(ctx context.Context, instance string) ([]PgUser, error) {
	rows, err := s.deps.Store.Q.ListBackupSets(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	var out []PgUser
	for _, r := range rows {
		sp, err := setSpec(r)
		if err != nil {
			continue
		}
		for _, src := range sp.Sources {
			if src.Kind == SourcePG && src.Instance == instance {
				out = append(out, PgUser{ID: r.ID, Name: r.Name, Database: src.Database})
			}
		}
	}
	return out, nil
}

func (s *Service) VolumeSets(ctx context.Context) (map[string][]string, error) {
	sets, err := s.deps.Store.Q.ListBackupSets(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, r := range sets {
		sp, err := setSpec(r)
		if err != nil {
			return nil, fmt.Errorf("backup set %s: %w", r.Name, err)
		}
		for _, src := range sp.Sources {
			if src.Kind != SourceVolume {
				continue
			}
			key := cmp.Or(src.Runtime, "docker") + "/" + src.Volume
			if !slices.Contains(out[key], r.Name) {
				out[key] = append(out[key], r.Name)
			}
		}
	}
	return out, nil
}

func archiveSet(set db.BackupSet) bool {
	sp, err := setSpec(set)
	return err == nil && sp.Format == FormatArchive
}
