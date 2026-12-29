package postgres

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/jackc/pgx/v5"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/cron"
	"github.com/ingrest-dev/ingrest/internal/hostres"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	JobPitrApply   = "postgres.pitr.apply"
	JobPitrBackup  = "postgres.pitr.backup"
	JobPitrRestore = "postgres.pitr.restore"
	JobPitrPull    = "postgres.pitr.pull"

	pitrDefaultSchedule = "@daily"
	pitrDefaultKeep     = 7
	pitrRetry           = 10 * time.Minute
	tombstoneKey        = "postgres.pitr_tombstones"
	flushWait           = 90 * time.Second
	pitrOverdue         = 6 * time.Hour
	promoteTick         = 2 * time.Second
	promoteStall        = 30 * time.Minute
	pitrCacheTTL        = time.Minute
	archiveTimeoutDef   = 60
	archiveTimeoutMin   = 30
	archiveTimeoutMax   = 3600
	walCompressionDef   = "zstd"
)

var walCompressions = []string{"zstd", "lz4"}

var ErrPitrOff = errors.New("PITR is not configured for this instance")

type PgPitrInput struct {
	Enabled        bool   `json:"enabled"`
	Storage        string `json:"storage" minLength:"1" maxLength:"64" doc:"Backup storage id: local, S3 or SFTP"`
	Schedule       string `json:"schedule,omitempty" maxLength:"128" doc:"Base backups: five cron fields or @daily/@weekly in the server time zone; default @daily"`
	KeepFull       int    `json:"keep_full,omitempty" minimum:"0" maximum:"100" doc:"Base backups to keep; older ones and their WAL are deleted; default 7"`
	Compression    string `json:"compression,omitempty" enum:"zstd,lz4" doc:"WAL and base backup compression; empty keeps the current one (zstd for new settings). zstd stores an almost empty WAL file in about 1 KB, lz4 in about 64 KB"`
	ArchiveTimeout int    `json:"archive_timeout,omitempty" minimum:"0" maximum:"3600" doc:"Seconds, 30 to 3600: a WAL file with changes is archived at least this often, so it bounds the data lost with the server; empty keeps the current value (60 for new settings)"`
}

type PgArchiveStat struct {
	Pushed  int64      `json:"pushed" doc:"WAL files uploaded since the panel started"`
	LastWAL string     `json:"last_wal,omitempty"`
	LastAt  *time.Time `json:"last_at,omitempty"`
	Error   string     `json:"error,omitempty"`
	ErrorAt *time.Time `json:"error_at,omitempty"`
}

type PgArchiver struct {
	Mode       string     `json:"mode" doc:"Server archive_mode"`
	Command    string     `json:"command,omitempty" doc:"Server archive_command"`
	Archived   int64      `json:"archived"`
	LastWAL    string     `json:"last_wal,omitempty"`
	LastAt     *time.Time `json:"last_at,omitempty"`
	Failed     int64      `json:"failed"`
	FailedWAL  string     `json:"failed_wal,omitempty"`
	FailedAt   *time.Time `json:"failed_at,omitempty"`
	CurrentWAL string     `json:"current_wal,omitempty"`
	Timeout    int        `json:"timeout" doc:"Server archive_timeout in seconds"`
}

type PgBaseBackup struct {
	Name       string    `json:"name"`
	WAL        string    `json:"wal"`
	Start      time.Time `json:"start"`
	Finish     time.Time `json:"finish"`
	Size       int64     `json:"size"`
	Compressed int64     `json:"compressed"`
	Permanent  bool      `json:"permanent"`
	Major      int       `json:"major" doc:"PostgreSQL major version of the backup"`
}

type PgRecoveryWindow struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

type PgPitr struct {
	Configured     bool              `json:"configured"`
	Enabled        bool              `json:"enabled"`
	Storage        string            `json:"storage,omitempty"`
	StorageName    string            `json:"storage_name,omitempty"`
	StorageKind    string            `json:"storage_kind,omitempty"`
	StorageHistory bool              `json:"storage_history,omitempty" doc:"The storage keeps earlier versions: a restore can read it as of a past time (at)"`
	Upload         *PgPitrUpload     `json:"upload,omitempty" doc:"rclone storages: WAL-G writes to a folder on this server, uploaded every 5 minutes"`
	Schedule       string            `json:"schedule"`
	KeepFull       int               `json:"keep_full"`
	Compression    string            `json:"compression"`
	ArchiveTimeout int               `json:"archive_timeout" doc:"Seconds"`
	NextBackup     *time.Time        `json:"next_backup,omitempty"`
	LastBackupAt   *time.Time        `json:"last_backup_at,omitempty"`
	LastError      string            `json:"last_error,omitempty"`
	Archiver       *PgArchiver       `json:"archiver,omitempty" doc:"pg_stat_archiver of a running instance"`
	Panel          *PgArchiveStat    `json:"panel,omitempty" doc:"WAL uploads done by the panel"`
	Backups        []PgBaseBackup    `json:"backups"`
	BackupsError   string            `json:"backups_error,omitempty"`
	Window         *PgRecoveryWindow `json:"window,omitempty" doc:"Times a restore can target"`
	NeedsRecreate  bool              `json:"needs_recreate" doc:"Enabling recreates the container to mount the WAL exchange directory"`
	Previous       string            `json:"previous,omitempty" doc:"Volume with the data replaced by the last in-place restore"`
	ApplyPending   bool              `json:"apply_pending" doc:"The requested state was not applied yet; saving the settings again retries"`
	Mismatch       string            `json:"mismatch,omitempty" doc:"How the running server differs from the requested state"`
}

type PgPitrRestoreInput struct {
	Mode      string     `json:"mode" enum:"new,inplace" doc:"new: restore into a new managed instance; inplace: replace the data of this instance"`
	Time      *time.Time `json:"time,omitempty" doc:"Point in time; omit to restore everything archived"`
	Name      string     `json:"name,omitempty" maxLength:"31" pattern:"^[a-z][a-z0-9-]*$" patternDescription:"lowercase letters, digits and dashes, starting with a letter" doc:"mode new: name of the new instance"`
	Port      int        `json:"port,omitempty" minimum:"0" maximum:"65535" doc:"mode new: port on 127.0.0.1; 0 picks a free one"`
	AcceptGap bool       `json:"accept_gap,omitempty" doc:"inplace without time: go on when the current WAL cannot be archived first; the newest transactions then stay only in the replaced data"`
	At        *time.Time `json:"at,omitempty" doc:"Read the storage as it was at this time (protected S3 storages keep earlier versions); without time everything archived by then is replayed"`
}

type PitrRestoreParams struct {
	Source    string     `json:"source"`
	Target    string     `json:"target"`
	Mode      string     `json:"mode"`
	AcceptGap bool       `json:"accept_gap,omitempty"`
	Time      *time.Time `json:"time,omitempty"`
	At        *time.Time `json:"at,omitempty"`
}

func (p PitrRestoreParams) point() *time.Time {
	if p.Time != nil {
		return p.Time
	}
	return p.At
}

type PitrBackupParams struct {
	ID        string `json:"id"`
	Scheduled bool   `json:"scheduled,omitempty"`
}

type PgPitrUpload struct {
	Remote     string     `json:"remote"`
	UploadedAt *time.Time `json:"uploaded_at,omitempty"`
	Error      string     `json:"error,omitempty"`
	Pending    int        `json:"pending" doc:"Files waiting for the next upload"`
	Size       int64      `json:"size" doc:"Bytes kept on this server"`
	Local      bool       `json:"local" doc:"The folder on this server is bound to the storage; false after a move to a new server until the files are downloaded"`
}

type PitrKey struct {
	Instance  string
	StorageID string
	Requested string
	Sub       string
	Key       string
	UpdatedAt time.Time
	Deleted   bool
}

type pitrCache struct {
	at      time.Time
	backups []walgBackup
	err     error
}

type pitrState struct {
	mu      sync.Mutex
	pending map[string]time.Time
	cache   map[string]pitrCache
	wake    chan struct{}
}

func pitrSub(id string) string { return "pitr/" + id }

func (s *Service) pitrRow(ctx context.Context, id string) (db.PgPitr, error) {
	p, err := s.deps.Store.Q.GetPgPitr(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrPitrOff
	}
	return p, err
}

func applied(p db.PgPitr) db.PgPitr {
	p.Enabled = p.AppliedEnabled
	if p.AppliedStorage != "" {
		p.StorageID = p.AppliedStorage
	}
	return p
}

func switchPending(p db.PgPitr) bool {
	return p.Enabled == 1 && (p.AppliedEnabled != 1 || p.StorageID != p.AppliedStorage)
}

func (s *Service) appliedRow(ctx context.Context, id string) (db.PgPitr, error) {
	p, err := s.pitrRow(ctx, id)
	return applied(p), err
}

func (s *Service) pitrKey(p db.PgPitr) (string, error) {
	raw, err := s.deps.Box.Open(p.Key, "pg-pitr:"+p.InstanceID)
	return string(raw), err
}

func (s *Service) storage(ctx context.Context, storageID, instanceID string) (*WalgStorage, error) {
	if s.deps.Storage == nil {
		return nil, errors.New("backup storages are not available")
	}
	return s.deps.Storage(ctx, storageID, pitrSub(instanceID))
}

func (s *Service) openWalg(ctx context.Context, r db.PgInstance, p db.PgPitr, log Logger) (*walg, *WalgStorage, error) {
	st, err := s.storage(ctx, p.StorageID, r.ID)
	if err != nil {
		return nil, nil, err
	}
	w, err := s.walgFor(ctx, r, p, st, log)
	if err != nil {
		return nil, nil, err
	}
	return w, st, nil
}

func (s *Service) openView(ctx context.Context, r db.PgInstance, p db.PgPitr, at time.Time, log Logger) (*walg, *WalgStorage, error) {
	if s.deps.StorageAt == nil {
		return nil, nil, invalid("at", "this storage keeps no earlier versions")
	}
	st, err := s.deps.StorageAt(ctx, p.StorageID, pitrSub(r.ID), at)
	if err != nil {
		return nil, nil, err
	}
	w, err := s.walgFor(ctx, r, p, st, log)
	if err != nil {
		st.Stop()
		return nil, nil, err
	}
	return w, st, nil
}

func (s *Service) walgFor(ctx context.Context, r db.PgInstance, p db.PgPitr, st *WalgStorage, log Logger) (*walg, error) {
	key, err := s.pitrKey(p)
	if err != nil {
		return nil, err
	}
	pw, err := s.password(r)
	if err != nil {
		return nil, err
	}
	bin, err := s.walgBin(ctx, log)
	if err != nil {
		return nil, err
	}
	tmp := filepath.Join(s.deps.Data, "postgres", "tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return nil, err
	}
	return &walg{bin: bin, env: slices.Concat(walgEnv(tmp, st.Prefix, key, pw, r, p), s.fetchEnv(), st.Env)}, nil
}

func (s *Service) viewBackups(ctx context.Context, r db.PgInstance, p db.PgPitr, at time.Time) ([]walgBackup, error) {
	w, st, err := s.viewOf(ctx, r, p, at, nil)
	if err != nil {
		return nil, err
	}
	defer st.Stop()
	return w.sortedBackups(ctx)
}

func (w *walg) sortedBackups(ctx context.Context) ([]walgBackup, error) {
	lctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	list, err := w.backups(lctx)
	slices.SortFunc(list, func(a, b walgBackup) int { return a.Finish.Compare(b.Finish) })
	return list, err
}

func (s *Service) fetchEnv() []string {
	if s.fastFail {
		return []string{"WALG_DOWNLOAD_CONCURRENCY=1", "WALG_DOWNLOAD_FILE_RETRIES=0"}
	}
	return nil
}

func walgEnv(tmp, prefix, key, pw string, r db.PgInstance, p db.PgPitr) []string {
	return []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + tmp, "TMPDIR=" + tmp, prefix,
		"WALG_LIBSODIUM_KEY=" + key, "WALG_LIBSODIUM_KEY_TRANSFORM=hex", "WALG_COMPRESSION_METHOD=" + walCompression(p.Compression),
		"WALG_UPLOAD_CONCURRENCY=4", "WALG_DOWNLOAD_CONCURRENCY=4", "WALG_DOWNLOAD_FILE_RETRIES=2",
		"PGHOST=" + r.Host, "PGPORT=" + strconv.Itoa(int(r.Port)), "PGUSER=" + r.Username, "PGPASSWORD=" + pw, "PGDATABASE=postgres", "PGSSLMODE=" + r.Sslmode,
	}
}

func (s *Service) instanceWalg(ctx context.Context, id string, log Logger) (*walg, error) {
	r, err := s.row(ctx, id)
	if err != nil {
		return nil, err
	}
	p, err := s.appliedRow(ctx, id)
	if err != nil {
		return nil, err
	}
	w, _, err := s.walgOf(ctx, r, p, log)
	return w, err
}

func (s *Service) PitrKeys(ctx context.Context) ([]PitrKey, error) {
	rows, err := s.deps.Store.Q.ListPgPitr(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	out := make([]PitrKey, 0, len(rows))
	for _, p := range rows {
		r, err := s.row(ctx, p.InstanceID)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		key, err := s.pitrKey(p)
		if err != nil {
			return nil, err
		}
		out = append(out, PitrKey{Instance: r.Name, StorageID: applied(p).StorageID, Requested: p.StorageID, Sub: pitrSub(p.InstanceID), Key: key, UpdatedAt: p.UpdatedAt})
	}
	deleted, err := tombstones(ctx, s.deps.Store.Q)
	if err != nil {
		return nil, err
	}
	for _, t := range deleted {
		raw, err := s.deps.Box.Open(t.Key, "pg-pitr:"+t.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, PitrKey{Instance: t.Instance, StorageID: t.StorageID, Sub: pitrSub(t.ID), Key: string(raw), UpdatedAt: t.UpdatedAt, Deleted: true})
	}
	return out, nil
}

type pitrTombstone struct {
	ID        string    `json:"id"`
	Instance  string    `json:"instance"`
	StorageID string    `json:"storage_id"`
	Key       []byte    `json:"key"`
	UpdatedAt time.Time `json:"updated_at"`
}

func tombstones(ctx context.Context, q *db.Queries) ([]pitrTombstone, error) {
	var out []pitrTombstone
	if _, err := store.LoadJSON(ctx, q, tombstoneKey, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Service) keepPitrKey(ctx context.Context, r db.PgInstance) error {
	p, err := s.deps.Store.Q.GetPgPitr(ctx, r.ID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !p.LastBackupAt.Valid) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.deps.Store.Tx(ctx, func(q *db.Queries) error {
		list, err := tombstones(ctx, q)
		if err != nil {
			return err
		}
		return store.SaveJSON(ctx, q, tombstoneKey, append(list, pitrTombstone{ID: r.ID, Instance: r.Name, StorageID: applied(p).StorageID, Key: p.Key, UpdatedAt: p.UpdatedAt}))
	})
}

func (s *Service) DeletePitrPrevious(ctx context.Context, id string) error {
	release, err := s.exclusive(id)
	if err != nil {
		return err
	}
	defer release()
	r, err := s.managedRow(ctx, id)
	if err != nil {
		return err
	}
	p, err := s.pitrRow(ctx, id)
	if err != nil {
		return err
	}
	if p.Previous == "" {
		return nil
	}
	cli, err := s.client(ctx, r)
	if err != nil {
		return err
	}
	if err := removeOwned(ctx, cli, p.Previous, r.ID); err != nil {
		return err
	}
	if err := s.deps.Store.Q.SetPgPitrPrevious(ctx, db.SetPgPitrPreviousParams{InstanceID: id}); err != nil {
		return err
	}
	s.changed("deletePgPitrPrevious", r.Name)
	return nil
}

func (s *Service) pitrBackups(ctx context.Context, r db.PgInstance, p db.PgPitr, fresh bool) ([]walgBackup, error) {
	s.pitr.mu.Lock()
	c, ok := s.pitr.cache[r.ID]
	s.pitr.mu.Unlock()
	if ok && !fresh && s.now().Sub(c.at) < pitrCacheTTL {
		return c.backups, c.err
	}
	w, _, err := s.walgOf(ctx, r, p, nil)
	var list []walgBackup
	if err == nil {
		lctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		list, err = w.backups(lctx)
		cancel()
	}
	slices.SortFunc(list, func(a, b walgBackup) int { return a.Finish.Compare(b.Finish) })
	s.pitr.mu.Lock()
	s.pitr.cache[r.ID] = pitrCache{at: s.now(), backups: list, err: err}
	s.pitr.mu.Unlock()
	return list, err
}

func (s *Service) dropPitrCache(id string) {
	s.pitr.mu.Lock()
	delete(s.pitr.cache, id)
	s.pitr.mu.Unlock()
}

func (s *Service) Pitr(ctx context.Context, id string) (*PgPitr, error) {
	r, err := s.managedRow(ctx, id)
	if err != nil {
		return nil, err
	}
	out := &PgPitr{Schedule: pitrDefaultSchedule, KeepFull: pitrDefaultKeep, Compression: walCompressionDef, ArchiveTimeout: archiveTimeoutDef, Backups: []PgBaseBackup{}}
	cli, cerr := s.client(ctx, r)
	if cerr == nil {
		out.NeedsRecreate = !s.hasPitrMount(ctx, cli, r)
	}
	out.Archiver = s.archiver(ctx, r)
	p, err := s.pitrRow(ctx, id)
	if errors.Is(err, ErrPitrOff) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	out.Configured, out.Enabled = true, p.Enabled == 1
	out.Storage, out.Schedule, out.KeepFull = p.StorageID, p.Schedule, int(p.KeepFull)
	out.Compression, out.ArchiveTimeout = p.Compression, int(p.ArchiveTimeout)
	out.LastBackupAt, out.LastError, out.Previous = nullTime(p.LastBackupAt), p.LastError, p.Previous
	out.ApplyPending = p.Enabled != p.AppliedEnabled || (out.Enabled && p.StorageID != p.AppliedStorage)
	out.Mismatch = pitrMismatch(out.Enabled, out.Archiver)
	if out.Mismatch == "" && out.Enabled {
		out.Mismatch = timeoutMismatch(out.Archiver, out.ArchiveTimeout)
	}
	if p.Previous != "" && cerr == nil {
		if _, err := cli.VolumeInspect(ctx, p.Previous, client.VolumeInspectOptions{}); cerrdefs.IsNotFound(err) {
			out.Previous = ""
		}
	}
	out.Panel = s.archiveStat(id)
	if out.Enabled && !switchPending(p) {
		if next, err := s.nextPitrBackup(p); err == nil {
			out.NextBackup = &next
		}
	}
	live := applied(p)
	if st, err := s.storage(ctx, live.StorageID, id); err == nil {
		out.StorageName, out.StorageKind, out.StorageHistory = st.Name, st.Kind, st.History
		if g := st.Stage; g != nil {
			out.Upload = &PgPitrUpload{Remote: g.Remote, UploadedAt: g.PushedAt, Error: g.Error, Pending: g.Pending, Size: g.Size, Local: g.Bound}
		}
	} else {
		out.BackupsError = err.Error()
		return out, nil
	}
	list, err := s.pitrBackups(ctx, r, live, false)
	if err != nil {
		out.BackupsError = err.Error()
	}
	for _, b := range list {
		out.Backups = append(out.Backups, PgBaseBackup{Name: b.Name, WAL: b.WAL, Start: b.Start, Finish: b.Finish, Size: b.Size, Compressed: b.Compressed, Permanent: b.Permanent, Major: backupMajor(b, int(r.Major))})
	}
	if own := sameMajor(list, int(r.Major)); len(own) > 0 {
		w := &PgRecoveryWindow{From: own[0].Finish, To: own[len(own)-1].Finish}
		if out.Archiver != nil && out.Archiver.LastAt != nil && out.Archiver.LastAt.After(w.To) {
			w.To = *out.Archiver.LastAt
		}
		if out.Panel != nil && out.Panel.LastAt != nil && out.Panel.LastAt.After(w.To) {
			w.To = *out.Panel.LastAt
		}
		out.Window = w
	}
	return out, nil
}

func nullTime(t sql.NullTime) *time.Time {
	if !t.Valid {
		return nil
	}
	v := t.Time.UTC()
	return &v
}

func (s *Service) archiver(ctx context.Context, r db.PgInstance) *PgArchiver {
	actx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	conn, err := s.connect(actx, r, "")
	if err != nil {
		return nil
	}
	defer closeConn(conn)
	return archiverOf(actx, conn)
}

func archiverOf(ctx context.Context, conn *pgx.Conn) *PgArchiver {
	actx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	a := &PgArchiver{}
	var last, failed sql.NullString
	var lastAt, failedAt sql.NullTime
	var cur sql.NullString
	err := conn.QueryRow(actx, `SELECT current_setting('archive_mode'), current_setting('archive_command'), archived_count, last_archived_wal, last_archived_time, failed_count, last_failed_wal, last_failed_time,
		CASE WHEN pg_is_in_recovery() THEN NULL ELSE pg_walfile_name(pg_current_wal_lsn()) END,
		(SELECT setting::int FROM pg_settings WHERE name = 'archive_timeout') FROM pg_stat_archiver`).
		Scan(&a.Mode, &a.Command, &a.Archived, &last, &lastAt, &a.Failed, &failed, &failedAt, &cur, &a.Timeout)
	if err != nil {
		return nil
	}
	a.LastWAL, a.FailedWAL, a.CurrentWAL = last.String, failed.String, cur.String
	a.LastAt, a.FailedAt = nullTime(lastAt), nullTime(failedAt)
	return a
}

func (s *Service) hasPitrMount(ctx context.Context, cli *client.Client, r db.PgInstance) bool {
	res, err := cli.ContainerInspect(ctx, ContainerName(r.Name), client.ContainerInspectOptions{})
	if err != nil {
		return false
	}
	for _, m := range res.Container.Mounts {
		if m.Destination == pitrMount {
			return true
		}
	}
	return false
}

func (s *Service) backupDue(p db.PgPitr, now time.Time) bool {
	if !p.LastBackupAt.Valid || (p.LastError != "" && p.LastBackupAt.Time.Before(p.UpdatedAt)) {
		return true
	}
	next, err := s.nextPitrBackup(p)
	return err == nil && !next.After(now)
}

func (s *Service) nextPitrBackup(p db.PgPitr) (time.Time, error) {
	base := p.CreatedAt
	if p.LastBackupAt.Valid && p.LastBackupAt.Time.After(base) {
		base = p.LastBackupAt.Time
	}
	runs, err := cron.NextRuns(p.Schedule, base.In(time.Local), 1)
	if err != nil || len(runs) == 0 {
		return time.Time{}, errors.New("no next run")
	}
	return runs[0], nil
}

func randomKey() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *Service) normPitrInput(in *PgPitrInput) error {
	in.Schedule = strings.Join(strings.Fields(in.Schedule), " ")
	if in.Schedule == "" {
		in.Schedule = pitrDefaultSchedule
	}
	if runs, err := cron.NextRuns(in.Schedule, s.now(), 1); err != nil {
		return invalid("schedule", "use five cron fields or @hourly, @daily, @weekly")
	} else if len(runs) == 0 {
		return invalid("schedule", "this schedule never runs")
	}
	if in.KeepFull == 0 {
		in.KeepFull = pitrDefaultKeep
	}
	if in.Compression != "" && !slices.Contains(walCompressions, in.Compression) {
		return invalid("compression", "use zstd or lz4")
	}
	if in.ArchiveTimeout != 0 && (in.ArchiveTimeout < archiveTimeoutMin || in.ArchiveTimeout > archiveTimeoutMax) {
		return invalid("archive_timeout", "use %d to %d seconds", archiveTimeoutMin, archiveTimeoutMax)
	}
	return nil
}

func (s *Service) SetPitr(ctx context.Context, id string, in PgPitrInput) (bool, error) {
	if err := s.writable(ctx, id); err != nil {
		return false, err
	}
	r, err := s.managedRow(ctx, id)
	if err != nil {
		return false, err
	}
	if err := s.normPitrInput(&in); err != nil {
		return false, err
	}
	release, err := s.exclusive(id)
	if err != nil {
		return false, err
	}
	defer release()
	unref := sync.OnceFunc(s.holdRefs())
	defer unref()
	if _, err := s.storage(ctx, in.Storage, id); err != nil {
		return false, invalid("storage", "%s", err.Error())
	}
	old, err := s.pitrRow(ctx, id)
	fresh := errors.Is(err, ErrPitrOff)
	if err != nil && !fresh {
		return false, err
	}
	key := old.Key
	compression, timeout := old.Compression, int(old.ArchiveTimeout)
	if fresh {
		compression, timeout = walCompressionDef, archiveTimeoutDef
	}
	if in.Compression != "" {
		compression = in.Compression
	}
	if in.ArchiveTimeout != 0 {
		timeout = in.ArchiveTimeout
	}
	if fresh {
		if key, err = s.deps.Box.Seal([]byte(randomKey()), "pg-pitr:"+id); err != nil {
			return false, err
		}
	}
	enabled := int64(0)
	if in.Enabled {
		enabled = 1
	}
	if enabled != old.AppliedEnabled || (in.Enabled && old.AppliedStorage != in.Storage) {
		if err := s.serving(ctx, id); err != nil {
			return false, err
		}
	}
	now := store.Now()
	if err := s.deps.Store.Q.UpsertPgPitr(ctx, db.UpsertPgPitrParams{InstanceID: id, StorageID: in.Storage, Enabled: enabled, Schedule: in.Schedule, KeepFull: int64(in.KeepFull), Compression: compression, ArchiveTimeout: int64(timeout), Key: key, CreatedAt: now, UpdatedAt: now}); err != nil {
		return false, err
	}
	unref()
	s.dropPitrCache(id)
	s.pokePitr()
	s.changed("setPgPitr", r.Name)
	a := s.archiver(ctx, r)
	if in.Enabled && staleTimeout(a, timeout) {
		if err := s.setArchiveTimeout(ctx, r, timeout); err != nil {
			return false, fmt.Errorf("archive_timeout: %w", err)
		}
	}
	apply := enabled != old.AppliedEnabled || (in.Enabled && old.AppliedStorage != in.Storage) || pitrMismatch(in.Enabled, a) != ""
	return apply, nil
}

func walCompression(c string) string {
	if c == "" {
		return "lz4"
	}
	return c
}

func archivesHere(a *PgArchiver) bool {
	return a != nil && (a.Mode == "on" || a.Mode == "always") && strings.Contains(a.Command, pitrMount+"/"+walgScript)
}

func staleTimeout(a *PgArchiver, want int) bool {
	return archivesHere(a) && a.Timeout != want
}

func timeoutMismatch(a *PgArchiver, want int) string {
	if !staleTimeout(a, want) {
		return ""
	}
	return fmt.Sprintf("archive_timeout is %ds on the running server, not %ds", a.Timeout, want)
}

func (s *Service) setArchiveTimeout(ctx context.Context, r db.PgInstance, sec int) error {
	return s.replSettings(ctx, r, []string{"ALTER SYSTEM SET archive_timeout = '" + strconv.Itoa(sec) + "s'"})
}

func pitrMismatch(enabled bool, a *PgArchiver) string {
	if a == nil {
		return ""
	}
	on := a.Mode == "on" || a.Mode == "always"
	ours := strings.Contains(a.Command, pitrMount+"/"+walgScript)
	switch {
	case enabled && !on:
		return "archive_mode is off on the running server"
	case enabled && !ours:
		return "archive_command does not go through the panel"
	case !enabled && on && ours:
		return "the running server still archives WAL through the panel"
	}
	return ""
}

func (s *Service) pokePitr() {
	select {
	case s.pitr.wake <- struct{}{}:
	default:
	}
}

func execPG(ctx context.Context, cli *client.Client, r db.PgInstance, script string, env ...string) error {
	var out strings.Builder
	if err := execIn(ctx, cli, ContainerName(r.Name), []string{"sh", "-c", script}, env, &out); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(out.String()))
	}
	return nil
}

func (s *Service) RunPitrApply(ctx context.Context, log Logger, id string) error {
	err := s.applyPitr(ctx, log, id)
	if err != nil {
		store.LogErr("record PITR error", s.deps.Store.Q.SetPgPitrError(context.WithoutCancel(ctx), db.SetPgPitrErrorParams{LastError: "apply: " + err.Error(), InstanceID: id}))
	}
	return err
}

func (s *Service) markApplied(ctx context.Context, p db.PgPitr) error {
	storage := p.StorageID
	if p.Enabled != 1 && p.AppliedStorage != "" {
		storage = p.AppliedStorage
	}
	bg := context.WithoutCancel(ctx)
	return s.deps.Store.Tx(bg, func(q *db.Queries) error {
		if err := q.SetPgPitrApplied(bg, db.SetPgPitrAppliedParams{AppliedEnabled: p.Enabled, AppliedStorage: storage, InstanceID: p.InstanceID}); err != nil {
			return err
		}
		if p.AppliedStorage == "" || storage == p.AppliedStorage {
			return nil
		}
		return q.TouchPgPitr(bg, db.TouchPgPitrParams{UpdatedAt: store.Now(), InstanceID: p.InstanceID})
	})
}

func (s *Service) applyPitr(ctx context.Context, log Logger, id string) error {
	r, err := s.row(ctx, id)
	if err != nil {
		return err
	}
	if err := s.serving(ctx, id); err != nil {
		return err
	}
	p, err := s.pitrRow(ctx, id)
	if err != nil {
		return err
	}
	defer s.dropPitrCache(id)
	cli, err := s.client(ctx, r)
	if err != nil {
		return err
	}
	if p.Enabled != 1 {
		if err := s.disablePitr(ctx, log, cli, r); err != nil {
			return err
		}
		return s.markApplied(ctx, p)
	}
	w, st, err := s.walgOf(ctx, r, p, log)
	if err != nil {
		return err
	}
	log.Logf("Checking storage %s (%s)", st.Name, st.Kind)
	if err := pullStage(ctx, log, st); err != nil {
		return err
	}
	if _, err := w.backups(ctx); err != nil {
		return fmt.Errorf("storage: %w", err)
	}
	if _, err := s.ensurePitrDir(r.ID); err != nil {
		return err
	}
	if !s.hasPitrMount(ctx, cli, r) {
		log.Logf("Recreating %s to mount %s", ContainerName(r.Name), pitrMount)
		if err := s.recreate(ctx, cli, r, log); err != nil {
			return err
		}
	}
	log.Logf("Allowing replication connections for base backups")
	mode, err := s.archiveOn(ctx, cli, r, int(p.ArchiveTimeout))
	if err != nil {
		return err
	}
	if mode != "on" {
		log.Logf("Restarting PostgreSQL to turn on WAL archiving")
		if err := s.restart(ctx, cli, r, log); err != nil {
			return err
		}
	}
	if err := s.markApplied(ctx, p); err != nil {
		return err
	}
	log.Logf("WAL archiving goes through the panel to %s", st.Name)
	return s.baseBackup(ctx, log, r, p, w, st)
}

func (s *Service) archiveOn(ctx context.Context, cli *client.Client, r db.PgInstance, timeout int) (string, error) {
	defer s.confLock(r.ID)()
	if err := execPG(ctx, cli, r, `grep -Eq '^host replication all (all|samenet) ' "$PGDATA/pg_hba.conf" || echo 'host replication all samenet scram-sha-256' >> "$PGDATA/pg_hba.conf"`); err != nil {
		return "", fmt.Errorf("pg_hba.conf: %w", err)
	}
	conn, err := s.connect(ctx, r, "")
	if err != nil {
		return "", err
	}
	var mode string
	_, err = conn.Exec(ctx, "ALTER SYSTEM SET archive_mode = 'on'")
	if err == nil {
		_, err = conn.Exec(ctx, "ALTER SYSTEM SET archive_command = 'sh "+pitrMount+"/"+walgScript+" push %p %f'")
	}
	if err == nil {
		_, err = conn.Exec(ctx, "ALTER SYSTEM SET archive_timeout = '"+strconv.Itoa(cmp.Or(timeout, archiveTimeoutDef))+"s'")
	}
	if err == nil {
		_, err = conn.Exec(ctx, "SELECT pg_reload_conf()")
	}
	if err == nil {
		err = conn.QueryRow(ctx, "SHOW archive_mode").Scan(&mode)
	}
	closeConn(conn)
	return mode, err
}

func (s *Service) disablePitr(ctx context.Context, log Logger, cli *client.Client, r db.PgInstance) error {
	if err := s.archiveOff(ctx, r); err != nil {
		return err
	}
	log.Logf("Restarting PostgreSQL to turn off WAL archiving; base backups and WAL stay in the storage")
	return s.restart(ctx, cli, r, log)
}

func (s *Service) archiveOff(ctx context.Context, r db.PgInstance) error {
	defer s.confLock(r.ID)()
	conn, err := s.connect(ctx, r, "")
	if err != nil {
		return err
	}
	for _, q := range []string{"ALTER SYSTEM SET archive_mode = 'off'", "ALTER SYSTEM RESET archive_command", "ALTER SYSTEM RESET archive_timeout"} {
		if _, err = conn.Exec(ctx, q); err != nil {
			break
		}
	}
	closeConn(conn)
	return err
}

func (s *Service) recreate(ctx context.Context, cli *client.Client, r db.PgInstance, log Logger) (err error) {
	if err := s.requireData(ctx, cli, r); err != nil {
		return err
	}
	if err := pull(ctx, cli, r.Image, log); err != nil {
		return err
	}
	done := s.holdPooler(ctx, log, r)
	defer func() { done(err == nil) }()
	if err := stopAndRemove(ctx, cli, ContainerName(r.Name)); err != nil {
		s.bringBack(ctx, cli, r, log)
		return err
	}
	return s.createContainer(ctx, cli, r, log)
}

func (s *Service) baseBackup(ctx context.Context, log Logger, r db.PgInstance, p db.PgPitr, w *walg, st *WalgStorage) error {
	err := s.stageRoom(ctx, r, st)
	if err == nil {
		log.Logf("Taking a base backup over the replication protocol")
		err = w.run(ctx, log, "backup-push")
	}
	retention := ""
	if err == nil {
		if conn, cerr := s.connect(ctx, r, ""); cerr == nil {
			_, _ = conn.Exec(ctx, "SELECT pg_switch_wal()")
			closeConn(conn)
		}
		log.Logf("Keeping %d base backups", p.KeepFull)
		if derr := w.run(ctx, log, "delete", "retain", "FULL", strconv.Itoa(int(p.KeepFull)), "--confirm"); derr != nil {
			log.Logf("Retention: %v", derr)
			retention = "retention: " + derr.Error()
		}
	}
	now := store.Now()
	last := p.LastBackupAt
	msg := retention
	if err != nil {
		msg = err.Error()
	} else {
		last = sql.NullTime{Time: now, Valid: true}
	}
	if uerr := s.deps.Store.Q.SetPgPitrBackup(context.WithoutCancel(ctx), db.SetPgPitrBackupParams{LastBackupAt: last, LastError: msg, InstanceID: r.ID}); uerr != nil && err == nil {
		err = uerr
	}
	s.dropPitrCache(r.ID)
	s.changed("pgPitrBackup", r.Name)
	return err
}

func (s *Service) RunPitrBackup(ctx context.Context, log Logger, p PitrBackupParams) (err error) {
	defer func() {
		s.pitr.mu.Lock()
		if err == nil {
			delete(s.pitr.pending, p.ID)
		} else {
			s.pitr.pending[p.ID] = s.now()
		}
		s.pitr.mu.Unlock()
	}()
	r, err := s.row(ctx, p.ID)
	if err != nil {
		return err
	}
	pr, err := s.pitrRow(ctx, p.ID)
	if err != nil {
		return err
	}
	if pr.Enabled != 1 {
		return errors.New("PITR is turned off for this instance")
	}
	if switchPending(pr) {
		return errors.New("the PITR settings are not applied yet: base backups wait until the apply job succeeds")
	}
	if p.Scheduled && s.scheduleHeld(ctx) {
		log.Logf("Scheduled base backups are paused since the panel was restored from a backup; resume them on the Backups page")
		return nil
	}
	if p.Scheduled && !s.backupDue(pr, s.now()) {
		log.Logf("A base backup was taken meanwhile, nothing to do")
		return nil
	}
	w, st, err := s.walgOf(ctx, r, pr, log)
	if err != nil {
		store.LogErr("record PITR error", s.deps.Store.Q.SetPgPitrError(context.WithoutCancel(ctx), db.SetPgPitrErrorParams{LastError: err.Error(), InstanceID: r.ID}))
		return err
	}
	return s.baseBackup(ctx, log, r, pr, w, st)
}

func (s *Service) RunPitr(ctx context.Context) {
	st := s.rpc()
	every := rpcInterval
	watch := newQueueWatch(st.poke)
	if watch != nil {
		defer watch.close()
		every = 5 * time.Second
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	var (
		rows     []db.PgPitr
		enabled  map[string]bool
		loaded   time.Time
		schedule time.Time
	)
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.pitr.wake:
			loaded = time.Time{}
		case <-tick.C:
		case <-st.poke:
		}
		reload := 5 * time.Second
		if len(enabled) == 0 {
			reload = time.Minute
		}
		if time.Since(loaded) > reload {
			list, err := s.deps.Store.Q.ListPgPitr(ctx, store.LocalNode)
			if err == nil {
				rows, enabled = list, map[string]bool{}
				for _, p := range rows {
					if p.Enabled == 1 || p.AppliedEnabled == 1 {
						enabled[p.InstanceID] = true
					}
				}
			}
			loaded = time.Now()
		}
		ids := s.pollQueues(ctx, enabled)
		if watch != nil {
			watch.sync(ids, s.pitrDir)
		}
		if time.Since(schedule) > 30*time.Second {
			schedule = time.Now()
			s.schedulePitr(ctx, rows)
		}
	}
}

func (s *Service) schedulePitr(ctx context.Context, rows []db.PgPitr) {
	if s.runner == nil || s.scheduleHeld(ctx) {
		return
	}
	now := s.now()
	for _, p := range rows {
		if p.Enabled != 1 || switchPending(p) {
			continue
		}
		if !s.backupDue(p, now) || s.runner.Held("pg:"+p.InstanceID) || s.serving(ctx, p.InstanceID) != nil {
			continue
		}
		s.pitr.mu.Lock()
		last, busy := s.pitr.pending[p.InstanceID]
		if busy && now.Sub(last) < pitrRetry {
			s.pitr.mu.Unlock()
			continue
		}
		s.pitr.pending[p.InstanceID] = now
		s.pitr.mu.Unlock()
		r, err := s.row(ctx, p.InstanceID)
		if err != nil {
			continue
		}
		if _, err := s.runner.Submit(ctx, jobs.Spec{Kind: JobPitrBackup, Target: r.Name, LockKey: "pg:" + r.ID, Params: PitrBackupParams{ID: r.ID, Scheduled: true}, Actor: "system"}); err != nil && ctx.Err() == nil {
			slog.Error("schedule PITR base backup", "instance", r.Name, "err", err)
		}
	}
}

func chooseBackup(list []walgBackup, at *time.Time) (walgBackup, error) {
	if len(list) == 0 {
		return walgBackup{}, invalid("time", "there are no base backups yet")
	}
	if at == nil {
		return list[len(list)-1], nil
	}
	for i := len(list) - 1; i >= 0; i-- {
		if !list[i].Finish.After(*at) {
			return list[i], nil
		}
	}
	return walgBackup{}, invalid("time", "the oldest base backup finished at %s", list[0].Finish.UTC().Format(time.RFC3339))
}

func backupMajor(b walgBackup, current int) int {
	if b.PgVersion == 0 {
		return current
	}
	return b.PgVersion / 10000
}

func sameMajor(list []walgBackup, major int) []walgBackup {
	out := make([]walgBackup, 0, len(list))
	for _, b := range list {
		if backupMajor(b, major) == major {
			out = append(out, b)
		}
	}
	return out
}

func outsideRanges(list []walgBackup, abandoned []pitrRange) []walgBackup {
	out := make([]walgBackup, 0, len(list))
	for _, b := range list {
		if !slices.ContainsFunc(abandoned, func(r pitrRange) bool {
			return b.Finish.After(r.From) && !b.Finish.After(r.To)
		}) {
			out = append(out, b)
		}
	}
	return out
}

func pickBackup(list []walgBackup, at *time.Time, major int, mode string, abandoned []pitrRange) (walgBackup, error) {
	live := outsideRanges(list, abandoned)
	if len(list) > 0 && len(live) == 0 {
		return walgBackup{}, invalid("time", "every base backup belongs to an abandoned branch, take a new base backup")
	}
	list = live
	if at == nil {
		own := sameMajor(list, major)
		if len(list) > 0 && len(own) == 0 {
			return walgBackup{}, invalid("time", "there are no base backups of PostgreSQL %d yet", major)
		}
		return chooseBackup(own, nil)
	}
	b, err := chooseBackup(list, at)
	if err != nil {
		return b, err
	}
	if m := backupMajor(b, major); m != major && mode != "new" {
		return b, invalid("time", "that time belongs to PostgreSQL %d; restore it into a new instance", m)
	}
	return b, nil
}

type pitrRange struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

func parseRanges(raw string) []pitrRange {
	var out []pitrRange
	_ = json.Unmarshal([]byte(raw), &out)
	return out
}

func checkAbandoned(raw string, at *time.Time) error {
	if at == nil {
		return nil
	}
	for _, g := range parseRanges(raw) {
		if at.After(g.From) && at.Before(g.To) {
			return invalid("time", "an in-place restore abandoned the history from %s to %s; choose a time outside it", g.From.UTC().Format(time.RFC3339), g.To.UTC().Format(time.RFC3339))
		}
	}
	return nil
}

func restoreImage(r db.PgInstance, major int) (string, bool) {
	if major == int(r.Major) {
		return r.Image, true
	}
	if image, ok := CurrentImage(major); ok {
		return image, true
	}
	if major == int(r.PrevMajor) && r.PrevImage != "" {
		return r.PrevImage, true
	}
	return "", false
}

func (s *Service) PreparePitrRestore(ctx context.Context, id string, in PgPitrRestoreInput) (*PitrRestoreParams, string, error) {
	if err := s.writable(ctx, id); err != nil {
		return nil, "", err
	}
	r, err := s.managedRow(ctx, id)
	if err != nil {
		return nil, "", err
	}
	p, err := s.appliedRow(ctx, id)
	if err != nil {
		return nil, "", err
	}
	if in.Time != nil {
		t := in.Time.UTC()
		if t.After(s.now()) {
			return nil, "", invalid("time", "the time is in the future")
		}
		in.Time = &t
	}
	if in.At != nil {
		at := in.At.UTC()
		switch {
		case at.After(s.now()):
			return nil, "", invalid("at", "the time is in the future")
		case in.Time != nil && in.Time.After(at):
			return nil, "", invalid("time", "the point in time is after the storage view")
		}
		in.At = &at
	}
	if err := checkAbandoned(p.Abandoned, in.Time); err != nil {
		return nil, "", err
	}
	var list []walgBackup
	if in.At != nil {
		list, err = s.viewBackups(ctx, r, p, *in.At)
	} else {
		list, err = s.pitrBackups(ctx, r, p, true)
	}
	if err != nil {
		return nil, "", err
	}
	b, err := pickBackup(list, in.Time, int(r.Major), in.Mode, parseRanges(p.Abandoned))
	if err != nil {
		return nil, "", err
	}
	out := &PitrRestoreParams{Source: id, Target: id, Mode: in.Mode, Time: in.Time, AcceptGap: in.AcceptGap, At: in.At}
	if in.Mode == "inplace" {
		if err := s.noReplicas(ctx, id, "an in-place restore"); err != nil {
			return nil, "", err
		}
		if err := s.startable(ctx, id); err != nil {
			return nil, "", err
		}
		return out, r.Name, nil
	}
	if in.Mode != "new" {
		return nil, "", invalid("mode", "use new or inplace")
	}
	major := backupMajor(b, int(r.Major))
	image, ok := restoreImage(r, major)
	if !ok {
		return nil, "", invalid("time", "PostgreSQL %d is not supported any more", major)
	}
	inst, err := s.prepareManaged(ctx, PgCreateInput{Name: in.Name, Major: major, Port: in.Port, Runtime: r.Runtime}, image)
	if err != nil {
		return nil, "", err
	}
	pw, err := s.password(r)
	if err == nil {
		var sealed []byte
		sealed, err = s.deps.Box.Seal([]byte(pw), "pg-instance:"+inst.ID)
		if err == nil {
			err = s.deps.Store.Q.UpdatePgInstance(ctx, db.UpdatePgInstanceParams{Name: inst.Name, Major: int64(major), Image: image, Host: "127.0.0.1", Port: int64(inst.Port), Username: r.Username, Password: sealed, Sslmode: "disable", Dbname: "postgres", UpdatedAt: store.Now(), ID: inst.ID})
		}
	}
	if err == nil {
		err = s.saveIntent(ctx, inst.ID, &pgIntent{Op: opPitrNew})
	}
	if err != nil {
		_, _ = s.Forget(context.WithoutCancel(ctx), inst.ID)
		return nil, "", err
	}
	out.Target = inst.ID
	return out, inst.Name, nil
}

func pgdataRel(major int) string {
	if major >= 18 {
		return strconv.Itoa(major) + "/docker"
	}
	return ""
}

func volumePath(ctx context.Context, cli *client.Client, name string) (string, error) {
	res, err := cli.VolumeInspect(ctx, name, client.VolumeInspectOptions{})
	if err != nil {
		return "", err
	}
	if res.Volume.Mountpoint == "" {
		return "", fmt.Errorf("volume %s has no mount point", name)
	}
	return res.Volume.Mountpoint, nil
}

func moveEntries(src, dst string) error {
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := os.Rename(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

func clearDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

func chownTree(dir string, uid int) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return fs.WalkDir(root.FS(), ".", func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return root.Lchown(p, uid, uid)
	})
}

func recoveryConf(at *time.Time, timeline uint64, archiveOff bool) string {
	var b strings.Builder
	b.WriteString("\nrestore_command = 'sh " + pitrMount + "/" + walgScript + " fetch %p %f'\n")
	target := "latest"
	if timeline > 0 {
		target = strconv.FormatUint(timeline, 10)
	}
	b.WriteString("recovery_target_action = 'promote'\nrecovery_target_timeline = '" + target + "'\n")
	if at != nil {
		b.WriteString("recovery_target_time = '" + at.UTC().Format("2006-01-02 15:04:05.999999") + "+00'\n")
	}
	if archiveOff {
		b.WriteString("archive_mode = 'off'\n")
	}
	return b.String()
}

func recoveryResets(archiveOff bool) []string {
	out := []string{"restore_command", "recovery_target_action", "recovery_target_timeline", "recovery_target_time"}
	if archiveOff {
		out = append(out, "archive_mode", "archive_command", "archive_timeout")
	}
	return out
}

func walTimeline(pgdata string) uint64 {
	entries, err := os.ReadDir(filepath.Join(pgdata, "pg_wal"))
	if err != nil {
		return 0
	}
	var top uint64
	for _, e := range entries {
		if !segmentRe.MatchString(e.Name()) {
			continue
		}
		if tl, err := strconv.ParseUint(e.Name()[:8], 16, 32); err == nil {
			top = max(top, tl)
		}
	}
	return top
}

func walArchived(pgdata string) string {
	entries, err := os.ReadDir(filepath.Join(pgdata, "pg_wal", "archive_status"))
	if err != nil {
		return ""
	}
	top := ""
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".done")
		if ok && segmentRe.MatchString(name) && (top == "" || name[8:] > top[8:]) {
			top = name
		}
	}
	return top
}

func sourceWAL(ctx context.Context, cli *client.Client, src db.PgInstance, b walgBackup, log Logger) (uint64, string) {
	major := int(src.Major)
	if backupMajor(b, major) != major {
		return 0, ""
	}
	path, err := volumePath(ctx, cli, ContainerName(src.Name))
	if err != nil {
		log.Logf("Recovering the latest archived timeline: %v", err)
		return 0, ""
	}
	pgdata := filepath.Join(path, pgdataRel(major))
	tl := walTimeline(pgdata)
	if tl == 0 {
		log.Logf("Recovering the latest archived timeline: the source data has no WAL")
	}
	return tl, walArchived(pgdata)
}

func (s *Service) checkReplayed(ctx context.Context, cli *client.Client, r db.PgInstance, archived string) error {
	if archived == "" {
		return nil
	}
	wal, err := s.currentWAL(ctx, cli, r)
	if err != nil {
		return fmt.Errorf("check the end of recovery: %w", err)
	}
	if !segmentRe.MatchString(wal) || wal[8:] <= archived[8:] {
		return fmt.Errorf("recovery stopped at %s, the source had archived %s: a WAL segment is missing from the archive", wal, archived)
	}
	return nil
}

func (s *Service) lastReplay(ctx context.Context, cli *client.Client, r db.PgInstance) (time.Time, error) {
	var out strings.Builder
	cmd := []string{"psql", "-XAtq", "-h", "/var/run/postgresql", "-U", r.Username, "-d", "postgres", "-c", "SELECT (extract(epoch FROM pg_last_xact_replay_timestamp()) * 1000000)::bigint"}
	if err := execIn(ctx, cli, ContainerName(r.Name), cmd, nil, &out); err != nil {
		return time.Time{}, err
	}
	v := strings.TrimSpace(out.String())
	if v == "" {
		return time.Time{}, errors.New("no transaction was replayed")
	}
	us, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return time.Time{}, err
	}
	return time.UnixMicro(us).UTC(), nil
}

func (s *Service) walInsertSegment(ctx context.Context, cli *client.Client, r db.PgInstance) (string, error) {
	var out strings.Builder
	cmd := []string{"psql", "-XAtq", "-h", "/var/run/postgresql", "-U", r.Username, "-d", "postgres", "-c", "SELECT pg_walfile_name(pg_current_wal_lsn())"}
	if err := execIn(ctx, cli, ContainerName(r.Name), cmd, nil, &out); err != nil {
		return "", err
	}
	return strings.TrimSpace(out.String()), nil
}

func writeRecovery(pgdata string, at *time.Time, timeline uint64, archiveOff bool) error {
	root, err := os.OpenRoot(pgdata)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	for _, name := range []string{"postgresql.conf" + goodSuffix, "postgresql.auto.conf" + goodSuffix} {
		if err := root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	f, err := root.OpenFile("postgresql.auto.conf", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(recoveryConf(at, timeline, archiveOff))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return root.WriteFile("recovery.signal", nil, 0o600)
}

var errServerDown = errors.New("the server is not running")

func (s *Service) flushWAL(ctx context.Context, log Logger, r db.PgInstance) error {
	conn, err := s.connect(ctx, r, "")
	if err != nil {
		if s.serverRunning(ctx, r) {
			return err
		}
		return fmt.Errorf("%w: %w", errServerDown, err)
	}
	defer closeConn(conn)
	var wal string
	if err := conn.QueryRow(ctx, "SELECT pg_walfile_name(pg_switch_wal() - 1)").Scan(&wal); err != nil {
		return err
	}
	log.Logf("Waiting for %s to reach the archive", wal)
	deadline := time.Now().Add(flushWait)
	for time.Now().Before(deadline) {
		var last sql.NullString
		if err := conn.QueryRow(ctx, "SELECT last_archived_wal FROM pg_stat_archiver").Scan(&last); err != nil {
			return err
		}
		if last.String >= wal {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return fmt.Errorf("%s is not archived yet", wal)
}

func (s *Service) serverRunning(ctx context.Context, r db.PgInstance) bool {
	cli, err := s.client(ctx, r)
	if err != nil {
		return false
	}
	res, err := cli.ContainerInspect(ctx, ContainerName(r.Name), client.ContainerInspectOptions{})
	return err == nil && res.Container.State != nil && res.Container.State.Running
}

func gapCheck(log Logger, inplace bool, at *time.Time, accept bool, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errServerDown):
		log.Logf("warning: %v; WAL that was not archived stays in the replaced data", err)
		return nil
	case inplace && at == nil && !accept:
		return fmt.Errorf("the current WAL could not be archived (%w); the newest transactions would be lost from the live instance, fix archiving or repeat with accept_gap", err)
	}
	log.Logf("warning: %v; the restore uses what is in the storage", err)
	return nil
}

type pitrRun struct {
	p          PitrRestoreParams
	log        Logger
	bg         context.Context
	inplace    bool
	src        db.PgInstance
	sp         db.PgPitr
	w, rw      *walg
	st, rst    *WalgStorage
	view       *WalgStorage
	b          walgBackup
	target     db.PgInstance
	cli        *client.Client
	name       string
	archiveOff bool
	unarchived bool
	timeline   uint64
	archived   string
	swap       *dataSwap
	rollback   func() error
}

func (run *pitrRun) stopView() {
	if run.view != nil {
		run.view.Stop()
	}
}

func (s *Service) RunPitrRestore(ctx context.Context, log Logger, p PitrRestoreParams) error {
	run := &pitrRun{p: p, log: log, bg: context.WithoutCancel(ctx), inplace: p.Mode == "inplace"}
	if err := s.restorePitr(ctx, run); err != nil {
		return err
	}
	switch {
	case !run.inplace || run.sp.Enabled != 1:
	case run.unarchived:
		log.Logf("No base backup after the restore: WAL archiving fails and a base backup would wait for it; the schedule takes one once archiving works")
	default:
		if err := s.baseBackup(ctx, log, run.target, run.sp, run.w, run.st); err != nil {
			log.Logf("Base backup after the restore failed: %v", err)
		}
	}
	return nil
}

func (s *Service) restorePitr(ctx context.Context, run *pitrRun) (err error) {
	p, log := run.p, run.log
	defer func() {
		if err != nil && run.rollback == nil && !run.inplace {
			name, ferr := s.Forget(run.bg, p.Target)
			err = errors.Join(err, ferr)
			s.changed("deletePgInstance", name)
		}
	}()
	if !run.inplace {
		release, err := s.Hold(ctx, log, p.Source)
		if err != nil {
			return err
		}
		defer release()
	}
	defer run.stopView()
	if err = s.openPitrRun(ctx, run); err != nil {
		return err
	}
	if err = s.choosePitrBackup(ctx, run); err != nil {
		return err
	}
	done := s.holdPooler(ctx, log, run.target)
	defer func() { done(err == nil) }()
	defer func() {
		if err != nil && run.rollback != nil {
			log.Logf("Restore failed: %v", err)
			if rerr := run.rollback(); rerr != nil {
				err = errors.Join(err, rerr)
			}
		}
	}()
	if run.inplace {
		err = s.stashForRestore(ctx, run)
	} else {
		err = s.prepareRestoreCopy(ctx, run)
	}
	if err != nil {
		return err
	}
	if err = s.fetchBase(ctx, run); err != nil {
		return err
	}
	defer s.serveFetch(run.target.ID, run.rw)()
	if err = s.replay(ctx, run); err != nil {
		return err
	}
	if run.inplace {
		return s.finishInplace(run)
	}
	return s.finishCopy(run)
}

func (s *Service) openPitrRun(ctx context.Context, run *pitrRun) error {
	p := run.p
	src, err := s.row(ctx, p.Source)
	if err != nil {
		return err
	}
	if run.src, err = s.settle(ctx, run.log, src); err != nil {
		return err
	}
	if run.sp, err = s.appliedRow(ctx, p.Source); err != nil {
		return err
	}
	if run.w, run.st, err = s.walgOf(ctx, run.src, run.sp, run.log); err != nil {
		return err
	}
	if err := pullStage(ctx, run.log, run.st); err != nil {
		return err
	}
	run.rw, run.rst = run.w, run.st
	if p.At == nil {
		return nil
	}
	if run.rw, run.rst, err = s.viewOf(ctx, run.src, run.sp, *p.At, run.log); err != nil {
		return err
	}
	run.view = run.rst
	run.log.Logf("Reading storage %s as it was at %s", run.rst.Name, p.At.UTC().Format(time.RFC3339))
	return nil
}

func (s *Service) choosePitrBackup(ctx context.Context, run *pitrRun) error {
	p, src, sp := run.p, run.src, run.sp
	if run.inplace {
		if err := s.noReplicas(ctx, src.ID, "an in-place restore"); err != nil {
			return err
		}
		if err := s.startable(ctx, src.ID); err != nil {
			return err
		}
	}
	if err := checkAbandoned(sp.Abandoned, p.Time); err != nil {
		return err
	}
	if sp.Enabled == 1 {
		ferr := s.flushWAL(ctx, run.log, src)
		if err := gapCheck(run.log, run.inplace, p.point(), p.AcceptGap, ferr); err != nil {
			return err
		}
		run.unarchived = ferr != nil && !errors.Is(ferr, errServerDown)
	}
	var list []walgBackup
	var err error
	if p.At != nil {
		list, err = run.rw.sortedBackups(ctx)
	} else {
		list, err = s.pitrBackups(ctx, src, sp, true)
	}
	if err != nil {
		return err
	}
	if run.b, err = pickBackup(list, p.Time, int(src.Major), p.Mode, parseRanges(sp.Abandoned)); err != nil {
		return err
	}
	run.target = src
	if !run.inplace {
		if run.target, err = s.row(ctx, p.Target); err != nil {
			return err
		}
	}
	if m := backupMajor(run.b, int(run.target.Major)); m != int(run.target.Major) {
		return fmt.Errorf("base backup %s belongs to PostgreSQL %d, the target runs %d", run.b.Name, m, run.target.Major)
	}
	run.archiveOff = !run.inplace || sp.Enabled != 1
	if run.cli, err = s.client(ctx, run.target); err != nil {
		return err
	}
	if err = s.checkRestoreSpace(ctx, run); err != nil {
		return err
	}
	run.timeline, run.archived = sourceWAL(ctx, run.cli, src, run.b, run.log)
	if p.point() != nil {
		run.archived = ""
	}
	if p.At != nil {
		run.timeline = 0
	}
	run.name = ContainerName(run.target.Name)
	return nil
}

func (s *Service) stashForRestore(ctx context.Context, run *pitrRun) error {
	cli, target, name, bg := run.cli, run.target, run.name, run.bg
	prev := name + ".prev." + strconv.FormatInt(s.now().Unix(), 10)
	if _, err := s.ensurePitrDir(target.ID); err != nil {
		return err
	}
	if err := s.helperVolumes(ctx, cli, target, prev); err != nil {
		_ = removeOwned(bg, cli, prev, target.ID)
		return err
	}
	swap, err := s.newSwap(ctx, cli, target, pgIntent{Op: opPitrRestore, Keep: prev})
	if err != nil {
		_ = removeOwned(bg, cli, prev, target.ID)
		return err
	}
	run.swap = swap
	run.rollback = func() error {
		return s.undoSwap(bg, cli, swap, name, target, run.log, "Previous data is back, starting "+name)
	}
	if err := swap.phase(bg, phaseMoving); err != nil {
		return err
	}
	run.log.Logf("Stopping %s", name)
	if err := stopAndRemove(ctx, cli, name); err != nil {
		return err
	}
	run.log.Logf("Moving the current data to volume %s", prev)
	return swap.stash(bg)
}

func (s *Service) prepareRestoreCopy(ctx context.Context, run *pitrRun) error {
	cli, target, name, bg := run.cli, run.target, run.name, run.bg
	run.rollback = func() error {
		_, _ = cli.ContainerRemove(bg, name, client.ContainerRemoveOptions{Force: true})
		_, _ = cli.NetworkRemove(bg, name, client.NetworkRemoveOptions{})
		if _, err := cli.VolumeRemove(bg, name, client.VolumeRemoveOptions{Force: true}); err != nil && !cerrdefs.IsNotFound(err) {
			return fmt.Errorf("volume %s stays until the next recovery of %s: %w", name, target.Name, err)
		}
		_, ferr := s.Forget(bg, target.ID)
		s.changed("deletePgInstance", target.Name)
		return ferr
	}
	if err := s.saveIntent(bg, target.ID, &pgIntent{Op: opPitrNew}); err != nil {
		return err
	}
	return s.prepareContainer(ctx, cli, target, run.log)
}

func (s *Service) fetchBase(ctx context.Context, run *pitrRun) error {
	p, b := run.p, run.b
	dataPath, err := volumePath(ctx, run.cli, run.name)
	if err != nil {
		return err
	}
	pgdata, err := preparePgdata(dataPath, pgdataRel(int(run.target.Major)))
	if err != nil {
		return err
	}
	if err := s.chownData(dataPath, pgUID); err != nil {
		return err
	}
	run.log.Logf("Fetching base backup %s (finished %s) from %s", b.Name, b.Finish.UTC().Format(time.RFC3339), run.rst.Name)
	if err := s.unpack(ctx, baseFetch{cli: run.cli, target: run.target, w: run.rw, backup: b.Name, log: run.log}); err != nil {
		return err
	}
	if err := s.copyWALTail(ctx, run, dataPath); err != nil {
		return err
	}
	if err := writeRecovery(pgdata, p.Time, run.timeline, run.archiveOff); err != nil {
		return err
	}
	if err := s.chownData(dataPath, pgUID); err != nil {
		return err
	}
	if p.Time != nil {
		run.log.Logf("Replaying WAL up to %s", p.Time.UTC().Format(time.RFC3339Nano))
	} else {
		run.log.Logf("Replaying all archived WAL")
	}
	return nil
}

func preparePgdata(volume, rel string) (string, error) {
	root, err := os.OpenRoot(volume)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	if rel != "" {
		if err := root.MkdirAll(rel, 0o700); err != nil {
			return "", err
		}
	}
	return filepath.Join(volume, rel), nil
}

func (s *Service) replay(ctx context.Context, run *pitrRun) error {
	if err := s.startContainer(ctx, run.cli, run.target, run.log); err != nil {
		return err
	}
	if err := s.recovered(ctx, run.cli, run.target, run.log, recoveryResets(run.archiveOff)); err != nil {
		return err
	}
	return s.checkReplayed(ctx, run.cli, run.target, run.archived)
}

func (s *Service) abandonedFrom(run *pitrRun) *time.Time {
	if run.p.Time != nil {
		return run.p.Time
	}
	end := run.b.Finish.UTC()
	t, err := s.replayEnd(run.bg, run.cli, run.target)
	switch {
	case err != nil && run.p.At == nil:
		run.log.Logf("warning: the end of recovery is unknown (%v); no history is marked as abandoned", err)
		return nil
	case err != nil:
		run.log.Logf("warning: the end of recovery is unknown (%v); the history after the base backup is marked as abandoned", err)
	case t.After(end):
		end = t
	}
	return &end
}

func (s *Service) finishInplace(run *pitrRun) error {
	bg, target, sp := run.bg, run.target, run.sp
	pt := s.abandonedFrom(run)
	if err := s.deps.Store.Tx(bg, func(q *db.Queries) error {
		if err := q.SetPgPitrPrevious(bg, db.SetPgPitrPreviousParams{Previous: run.swap.in.Keep, InstanceID: target.ID}); err != nil {
			return err
		}
		if pt != nil {
			raw, err := json.Marshal(append(parseRanges(sp.Abandoned), pitrRange{From: *pt, To: s.now().UTC()}))
			if err != nil {
				return err
			}
			if err := q.SetPgPitrAbandoned(bg, db.SetPgPitrAbandonedParams{Abandoned: string(raw), InstanceID: target.ID}); err != nil {
				return err
			}
		}
		return q.SetPgIntent(bg, db.SetPgIntentParams{ID: target.ID})
	}); err != nil {
		return err
	}
	run.rollback = nil
	s.dropPitrCache(run.src.ID)
	if sp.Previous != "" {
		if err := removeOwned(bg, run.cli, sp.Previous, target.ID); err != nil {
			run.log.Logf("warning: the older volume %s stays: %v", sp.Previous, err)
		}
	}
	run.log.Logf("Restored in place; the replaced data is kept in volume %s", run.swap.in.Keep)
	s.changed("restorePgPitr", target.Name)
	return nil
}

func (s *Service) finishCopy(run *pitrRun) error {
	if err := s.saveIntent(run.bg, run.target.ID, nil); err != nil {
		return err
	}
	run.rollback = nil
	s.dropPitrCache(run.src.ID)
	run.log.Logf("Restored into the new instance %s on 127.0.0.1:%d", run.target.Name, run.target.Port)
	s.changed("createPgInstance", run.target.Name)
	return nil
}

func (s *Service) checkRestoreSpace(ctx context.Context, run *pitrRun) error {
	path, err := volumePath(ctx, run.cli, ContainerName(run.src.Name))
	if err != nil {
		return err
	}
	need := run.b.Size + run.b.Size/10
	if err := hostres.CheckFree(path, "restore", need); err != nil {
		return err
	}
	extra, err := copySize(run.rw, run.b.Name)
	if err != nil || extra == 0 {
		return err
	}
	tmp := filepath.Dir(filepath.Dir(s.walTmpBase()))
	if sameDisk(path, tmp) {
		extra += need
	}
	return hostres.CheckFree(tmp, "restore with a copy of the base backup", extra)
}

func sameDisk(a, b string) bool {
	var x, y syscall.Stat_t
	return syscall.Stat(a, &x) == nil && syscall.Stat(b, &y) == nil && x.Dev == y.Dev
}

func (s *Service) finishRecovery(ctx context.Context, cli *client.Client, r db.PgInstance, log Logger, resets []string) error {
	if err := s.waitPromoted(ctx, cli, r, log); err != nil {
		return err
	}
	unlock, err := s.lockRoles(ctx, r.ID)
	if err != nil {
		return err
	}
	defer unlock()
	if r, err = s.row(ctx, r.ID); err != nil {
		return err
	}
	conn, err := s.connect(ctx, r, "")
	if authFailed(err) {
		log.Logf("The restored server has an older password for %s, setting the stored one", r.Username)
		pw, err := s.password(r)
		if err != nil {
			return err
		}
		if err := s.setLogin(ctx, cli, r, pw); err != nil {
			return err
		}
	} else if err == nil {
		closeConn(conn)
	}
	return s.resetSettings(ctx, r, resets)
}

func recoveryStopped(logs string) error {
	if strings.Contains(logs, "recovery ended before configured recovery target was reached") {
		return errors.New("the archive ends before the requested time; choose an earlier time or omit it to restore everything archived")
	}
	return fmt.Errorf("PostgreSQL stopped during recovery: %s", logs)
}

func (s *Service) recoveryState(ctx context.Context, cli *client.Client, r db.PgInstance) (bool, string, error) {
	var out strings.Builder
	cmd := []string{"psql", "-XAtq", "-h", "/var/run/postgresql", "-U", r.Username, "-d", "postgres", "-c", "SELECT pg_is_in_recovery(), pg_last_wal_replay_lsn()"}
	if err := execIn(ctx, cli, ContainerName(r.Name), cmd, nil, &out); err != nil {
		return false, "", err
	}
	state, lsn, ok := strings.Cut(strings.TrimSpace(out.String()), "|")
	if !ok {
		return false, "", errors.New("unexpected answer from psql")
	}
	return state == "t", lsn, nil
}

func (s *Service) waitPromoted(ctx context.Context, cli *client.Client, r db.PgInstance, log Logger) error {
	name := ContainerName(r.Name)
	report := time.Now()
	moved := time.Now()
	progress := ""
	first := -1
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(s.promoteTick):
		}
		res, err := cli.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
		if err != nil {
			return err
		}
		if first < 0 {
			first = res.Container.RestartCount
		}
		st := res.Container.State
		if (st != nil && (!st.Running || st.Restarting)) || res.Container.RestartCount > first {
			return recoveryStopped(s.containerLogs(context.WithoutCancel(ctx), cli, name, "20"))
		}
		recovering, lsn, err := s.probe(ctx, cli, r)
		if err == nil && !recovering {
			log.Logf("Recovery finished, the server is promoted")
			return nil
		}
		if now := fmt.Sprintf("%s/%d", lsn, s.fetched(r.ID)); now != progress {
			progress, moved = now, time.Now()
		}
		if time.Since(moved) > s.stall {
			return fmt.Errorf("WAL replay made no progress for %s", s.stall)
		}
		if time.Since(report) > 10*time.Second && lsn != "" {
			log.Logf("Replayed up to %s", lsn)
			report = time.Now()
		}
	}
}

func (s *Service) containerLogsSince(ctx context.Context, cli *client.Client, name string, since time.Time) string {
	return s.readLogs(ctx, cli, name, client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true, Tail: "40", Since: strconv.FormatInt(since.Unix(), 10)})
}

func (s *Service) containerLogs(ctx context.Context, cli *client.Client, name, tail string) string {
	return s.readLogs(ctx, cli, name, client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true, Tail: tail})
}

func (s *Service) readLogs(ctx context.Context, cli *client.Client, name string, opts client.ContainerLogsOptions) string {
	rc, err := cli.ContainerLogs(ctx, name, opts)
	if err != nil {
		return err.Error()
	}
	defer rc.Close()
	var out strings.Builder
	_, _ = stdcopy.StdCopy(&out, &out, rc)
	return strings.TrimSpace(out.String())
}

func (s *Service) resetSettings(ctx context.Context, r db.PgInstance, names []string) error {
	defer s.confLock(r.ID)()
	conn, err := s.connect(ctx, r, "")
	if err != nil {
		return err
	}
	defer closeConn(conn)
	for _, n := range names {
		if _, err := conn.Exec(ctx, "ALTER SYSTEM RESET "+n); err != nil {
			return err
		}
	}
	_, err = conn.Exec(ctx, "SELECT pg_reload_conf()")
	return err
}

func pullStage(ctx context.Context, log Logger, st *WalgStorage) error {
	if st == nil || st.Stage == nil || st.Stage.Pull == nil {
		return nil
	}
	return st.Stage.Pull(ctx, log)
}

func (s *Service) stageRoom(ctx context.Context, r db.PgInstance, st *WalgStorage) error {
	if st == nil || st.Stage == nil {
		return nil
	}
	return hostres.CheckFree(st.Stage.Dir, "base backup staged on this server for "+st.Name, s.clusterSize(ctx, r)/2)
}

func (s *Service) clusterSize(ctx context.Context, r db.PgInstance) int64 {
	conn, err := s.connect(ctx, r, "")
	if err != nil {
		return 0
	}
	defer closeConn(conn)
	var size int64
	_ = conn.QueryRow(ctx, "SELECT coalesce(sum(pg_database_size(datname)), 0)::bigint FROM pg_database").Scan(&size)
	return size
}

func (s *Service) RunPitrPull(ctx context.Context, log Logger, id string) error {
	r, err := s.row(ctx, id)
	if err != nil {
		return err
	}
	p, err := s.appliedRow(ctx, id)
	if err != nil {
		return err
	}
	st, err := s.storage(ctx, p.StorageID, r.ID)
	if err != nil {
		return err
	}
	if st.Stage == nil {
		return fmt.Errorf("%s keeps WAL-G files itself, there is nothing to download", st.Name)
	}
	defer s.dropPitrCache(id)
	defer s.changed("pullPgPitr", r.Name)
	return st.Stage.Pull(ctx, log)
}

func (s *Service) holdRefs() func() {
	if s.deps.HoldRefs == nil {
		return func() {}
	}
	return s.deps.HoldRefs()
}
