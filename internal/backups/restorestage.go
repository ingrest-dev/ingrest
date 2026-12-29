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
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store"
)

const (
	JobPanelRestoreStage = "backups.panel_restore_stage"
	JobPanelRestoreApply = "backups.panel_restore_apply"
	panelRestoreLock     = "panel-restore"
	PurposeImport        = "import"
	restoreStageTTL      = 24 * time.Hour
	stageFile            = "stage.json"
)

var (
	ErrNoStage       = errors.New("no panel restore is prepared")
	ErrLockouts      = errors.New("the restored firewall or allow_ips would block your own address")
	ErrStageGone     = errors.New("the panel restarted after this restore was started; prepare it again")
	ErrStageChanged  = errors.New("the prepared restore changed after it was checked; check the new report")
	ErrRestoreQueued = errors.New("a panel restore job is queued or running; wait for it to finish")
	ErrStageImport   = errors.New("this stage was prepared to move sites here, not to replace the panel; prepare a panel restore")
	ErrStageReplace  = errors.New("the prepared stage replaces the panel; prepare the move again")
	ErrStageBusy     = errors.New("the prepared stage is being read; try again in a moment")
	restoreOthers    = jobs.OthersWait{Wait: 30 * time.Minute, Poll: 5 * time.Second, Stuck: 6 * time.Hour, Before: "before the panel restore", Refused: "the panel was not restored"}
	restoreStagePoll = 2 * time.Second
)

type BackupListen struct {
	PanelPort        int      `json:"panel_port"`
	Interfaces       []string `json:"interfaces,omitempty"`
	Closed           bool     `json:"closed,omitempty"`
	PublicPort       int      `json:"public_port,omitempty"`
	PublicInterfaces []string `json:"public_interfaces,omitempty"`
	Trusted          []string `json:"trusted,omitempty"`
}

func backupListen(cfg *config.Config) *BackupListen {
	port := func(addr string) int {
		_, p, err := net.SplitHostPort(addr)
		if err != nil {
			return 0
		}
		n, _ := strconv.Atoi(p)
		return n
	}
	l := &BackupListen{PanelPort: port(cfg.Listen), Interfaces: cfg.ListenInterfaces, Closed: cfg.ListenEdgeOnly, Trusted: cfg.TrustedProxies}
	if cfg.PublicListen != "" && !cfg.PublicEdgeOnly {
		l.PublicPort, l.PublicInterfaces = port(cfg.PublicListen), cfg.PublicInterfaces
	}
	return l
}

type PanelRestoreLockout struct {
	Field   string `json:"field"`
	Address string `json:"address"`
	Port    int    `json:"port,omitempty"`
	Message string `json:"message"`
}

type PanelRestoreAccount struct {
	Username  string `json:"username"`
	TwoFactor bool   `json:"two_factor"`
	Passkeys  int    `json:"passkeys"`
}

type PanelRestoreCounts struct {
	Sites int `json:"sites"`
	Apps  int `json:"apps"`
	Sets  int `json:"sets"`
	Nodes int `json:"nodes" doc:"Other servers this panel controls"`
}

type PanelRestoreReport struct {
	Set                   string                `json:"set"`
	SetID                 string                `json:"set_id"`
	Snapshot              string                `json:"snapshot"`
	Taken                 time.Time             `json:"taken"`
	PreparedAt            time.Time             `json:"prepared_at"`
	Account               PanelRestoreAccount   `json:"account" doc:"Sign in with this account once the restored panel runs"`
	Access                *PanelRestoreAccess   `json:"access,omitempty"`
	Items                 []RestoreHoldItem     `json:"items" doc:"Other items of the snapshot, restored on their own from the set afterwards"`
	Listen                string                `json:"listen" doc:"Address and port of the panel in the backup"`
	EntryPath             string                `json:"entry_path" doc:"Entry path of the panel in the backup"`
	Backup                PanelRestoreCounts    `json:"backup"`
	Current               PanelRestoreCounts    `json:"current"`
	Reconnect             []string              `json:"reconnect" doc:"Storages to connect again after the restore: their sign-in changes on every use"`
	Lockouts              []PanelRestoreLockout `json:"lockouts" doc:"Keeping this server's address"`
	LockoutsBackupAddress []PanelRestoreLockout `json:"lockouts_backup_address" doc:"Taking the address from the backup"`
	OldCopies             []string              `json:"old_copies" doc:"Copies kept by an earlier panel restore or undo; this restore removes them"`
	Stage                 string                `json:"stage" doc:"Pass it to applyPanelRestore: a stage prepared again meanwhile is refused"`
	Purpose               string                `json:"purpose,omitempty" enum:"import" doc:"import: prepared to move sites here; applyPanelRestore refuses it"`
	Notes                 []string              `json:"notes,omitempty" doc:"Differences between the backup and this server that a move works around"`
}

type stageState struct {
	ID       string             `json:"id"`
	Report   PanelRestoreReport `json:"report"`
	Database string             `json:"database"`
	Paths    []string           `json:"paths"`
	AllowIPs []string           `json:"allow_ips,omitempty"`
	Ports    []int              `json:"ports"`
	Edge     bool               `json:"edge,omitempty"`
	Listen   *BackupListen      `json:"listen,omitempty"`
	Items    []RestoreHoldItem  `json:"items"`
}

type stageRequest struct {
	in       *restoreInputs
	src      *restoreSource
	snapshot string
	restore  *BackupRestoreInput
}

type panelRestoreState struct {
	mu   sync.Mutex
	reqs map[string]*stageRequest
	gate sync.Mutex
	tree sync.RWMutex
}

type PanelRestoreStageParams struct {
	Request  string     `json:"request"`
	Set      string     `json:"set"`
	SetID    string     `json:"set_id,omitempty"`
	Storage  string     `json:"storage,omitempty"`
	At       *time.Time `json:"at,omitempty"`
	Snapshot string     `json:"snapshot"`
	Purpose  string     `json:"purpose,omitempty"`
}

type PanelRestoreApplyParams struct {
	KeepAddress bool   `json:"keep_address"`
	Stage       string `json:"stage"`
}

func (s *Service) panelRestoreDir(parts ...string) string {
	return filepath.Join(append([]string{s.deps.Data, "restore", "stage"}, parts...)...)
}

func (s *Service) StagePanelRestore(ctx context.Context, keys, access, source, snapshot, purpose, actor string) (string, error) {
	if snapshot == "latest" || !snapshotRe.MatchString(snapshot) {
		return "", invalid("snapshot", "not a snapshot id")
	}
	if purpose != "" && purpose != PurposeImport {
		return "", invalid("purpose", "replace or import")
	}
	in, src, err := s.foreignSource(keys, access, source)
	if err != nil {
		return "", err
	}
	return s.submitRequest(ctx, &stageRequest{in: in, src: src, snapshot: snapshot}, func(id string) (*jobs.Job, error) {
		return s.submitPanelRestore(ctx, jobs.Spec{Kind: JobPanelRestoreStage, Target: src.view.Set, LockKey: panelRestoreLock, Actor: actor, Params: PanelRestoreStageParams{Request: id, Set: src.view.Set, Snapshot: snapshot, Purpose: purpose}})
	})
}

func (s *Service) StageOwnPanelRestore(ctx context.Context, setID, storage, snapshot string, at *time.Time, actor string) (string, error) {
	if snapshot == "latest" || !snapshotRe.MatchString(snapshot) {
		return "", invalid("snapshot", "not a snapshot id")
	}
	set, err := s.setRow(ctx, setID)
	if err != nil {
		return "", err
	}
	sp, err := setSpec(set)
	if err != nil {
		return "", err
	}
	if sp.Format == FormatArchive {
		return "", invalid("set", "an archive set brings the panel back with ingrest restore --archive")
	}
	if !slices.Contains(sp.Storages, storage) {
		return "", invalid("storage", "not a storage of this set")
	}
	if at != nil {
		if err := s.checkAt(ctx, storage, *at); err != nil {
			return "", err
		}
	}
	j, err := s.submitPanelRestore(ctx, jobs.Spec{Kind: JobPanelRestoreStage, Target: set.Name, LockKey: panelRestoreLock, Actor: actor, Params: PanelRestoreStageParams{Set: set.Name, SetID: set.ID, Storage: storage, At: at, Snapshot: snapshot}})
	if err != nil {
		return "", err
	}
	return j.ID, nil
}

func (s *Service) ownStageRequest(ctx context.Context, log Logger, p PanelRestoreStageParams) (context.Context, *stageRequest, func(), error) {
	set, err := s.setRow(ctx, p.SetID)
	if err != nil {
		return ctx, nil, nil, err
	}
	sp, err := setSpec(set)
	if err != nil {
		return ctx, nil, nil, err
	}
	if !slices.Contains(sp.Storages, p.Storage) {
		return ctx, nil, nil, invalid("storage", "not a storage of this set")
	}
	ctx, release, err := s.holdIDs(ctx, []string{p.Storage}, 0, log)
	if err != nil {
		return ctx, nil, nil, err
	}
	at := time.Time{}
	if p.At != nil {
		at = *p.At
	}
	t, err := s.targetOf(ctx, set, sp, p.Storage, at)
	done := func() {
		t.close()
		release()
	}
	if err != nil {
		done()
		return ctx, nil, nil, storageErr(t.view, err)
	}
	if t.repo == nil {
		done()
		return ctx, nil, nil, errors.New("the set has no restic repository on this storage")
	}
	return ctx, &stageRequest{in: &restoreInputs{}, src: &restoreSource{repo: t.repo}, snapshot: p.Snapshot}, done, nil
}

func (s *Service) dropStageRequest(ctx context.Context, id, job string, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for range t.C {
		s.panelRestore.mu.Lock()
		_, waiting := s.panelRestore.reqs[id]
		s.panelRestore.mu.Unlock()
		if !waiting {
			return
		}
		j, err := s.deps.Runner.Get(ctx, job)
		if err != nil && !errors.Is(err, jobs.ErrNotFound) || err == nil && (j.Status == jobs.StatusQueued || j.Status == jobs.StatusRunning) {
			continue
		}
		if req := s.takeStageRequest(id); req != nil {
			req.in.Close()
		}
		return
	}
}

func (s *Service) panelRestoreQueued(ctx context.Context) error {
	if s.deps.Runner == nil {
		return nil
	}
	if s.deps.Runner.Held(panelRestoreLock) {
		return ErrRestoreQueued
	}
	for _, kind := range []string{JobPanelRestoreStage, JobPanelRestoreApply, JobMigrateImport} {
		for _, st := range []jobs.Status{jobs.StatusQueued, jobs.StatusRunning} {
			js, err := s.deps.Runner.List(ctx, jobs.ListFilter{Kind: kind, Status: string(st), Limit: 1})
			if err != nil {
				return err
			}
			if len(js) > 0 {
				return ErrRestoreQueued
			}
		}
	}
	return nil
}

func (s *Service) submitPanelRestore(ctx context.Context, spec jobs.Spec) (*jobs.Job, error) {
	s.panelRestore.gate.Lock()
	defer s.panelRestore.gate.Unlock()
	if err := s.panelRestoreQueued(ctx); err != nil {
		return nil, err
	}
	return s.deps.Runner.Submit(ctx, spec)
}

func (s *Service) takeStageRequest(id string) *stageRequest {
	s.panelRestore.mu.Lock()
	defer s.panelRestore.mu.Unlock()
	req := s.panelRestore.reqs[id]
	delete(s.panelRestore.reqs, id)
	return req
}

func (s *Service) runStage(ctx context.Context, log Logger, p PanelRestoreStageParams) error {
	var req *stageRequest
	if p.SetID != "" {
		held, own, done, err := s.ownStageRequest(ctx, log, p)
		if err != nil {
			return err
		}
		defer done()
		ctx, req = held, own
	} else if req = s.takeStageRequest(p.Request); req == nil {
		return ErrStageGone
	}
	defer req.in.Close()
	s.panelRestore.tree.Lock()
	defer s.panelRestore.tree.Unlock()
	if err := os.RemoveAll(s.panelRestoreDir()); err != nil {
		return err
	}
	tree := s.panelRestoreDir("tree")
	if err := os.MkdirAll(tree, 0o700); err != nil {
		return err
	}
	err := s.stagePanelRestore(ctx, log, req, tree, p.Purpose)
	if err != nil {
		_ = os.RemoveAll(s.panelRestoreDir())
	}
	return err
}

func (s *Service) stagePanelRestore(ctx context.Context, log Logger, req *stageRequest, tree, purpose string) error {
	r := req.src.repo
	snap, stageP, m, err := s.foreignSnapshot(ctx, log, r, req.snapshot)
	if err != nil {
		return err
	}
	data, err := stageData(stageP)
	if err != nil {
		return err
	}
	var notes []string
	differs := func(msg string) error {
		if purpose != PurposeImport {
			return errors.New(msg + ": restore it with ingrest restore")
		}
		notes = append(notes, msg)
		return nil
	}
	if data != s.deps.Data {
		if err := differs(fmt.Sprintf("the backup keeps the panel data in %s, this server in %s", data, s.deps.Data)); err != nil {
			return err
		}
	}
	idx := slices.IndexFunc(m.Items, func(it BackupItem) bool { return it.Kind == SourcePanel })
	if idx < 0 {
		return errors.New("the snapshot has no panel")
	}
	it := m.Items[idx]
	dbFile := filepath.Join(stageP, "panel", "ingrest.db")
	if !slices.Contains(it.Paths, dbFile) {
		return errors.New("the snapshot has no panel database")
	}
	var paths []string
	for _, p := range it.Paths {
		if p == dbFile {
			continue
		}
		if !slices.Contains(s.deps.Panel, p) {
			if err := differs(fmt.Sprintf("the backup has the panel file %s that this server keeps elsewhere", p)); err != nil {
				return err
			}
		}
		paths = append(paths, p)
	}
	args := []string{"restore", snap.ID, "--target", tree}
	for _, p := range it.Paths {
		args = append(args, "--include", p)
	}
	log.Logf("Restoring the panel files of snapshot %s", snap.ShortID)
	if err := s.restic(ctx, r, log, log, args...); err != nil {
		return err
	}
	if err := stagedPlain(tree, dbFile, false); err != nil {
		return err
	}
	if err := stagedPlain(tree, s.deps.ConfigPath, false); err != nil {
		return err
	}
	for _, p := range paths {
		if err := stagedPlain(tree, p, true); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	staged := filepath.Join(tree, dbFile)
	if err := store.CheckChain(ctx, staged); err != nil {
		return fmt.Errorf("the panel database in the backup: %w", err)
	}
	migrated, err := store.OpenMigrated(ctx, staged)
	if err != nil {
		return fmt.Errorf("the panel database in the backup: %w", err)
	}
	if err := migrated.Close(); err != nil {
		return err
	}
	cfg, err := config.Load(filepath.Join(tree, s.deps.ConfigPath))
	if err != nil {
		return fmt.Errorf("the panel config in the backup: %w", err)
	}
	if cfg.Paths != s.currentPaths() {
		if err := differs("the backup config.yaml has other panel folders than this server"); err != nil {
			return err
		}
	}
	rep := PanelRestoreReport{
		Set: m.Set, SetID: filepath.Base(stageP), Snapshot: snap.ID, Taken: snap.Time.UTC(), PreparedAt: s.now().UTC(),
		Items: holdItems(m.Items), Listen: cfg.Listen, EntryPath: cfg.EntryPath, Reconnect: []string{}, Purpose: purpose, Notes: notes,
	}
	if err := s.reportFrom(ctx, staged, &rep); err != nil {
		return err
	}
	ports, edge := backupPorts(cfg)
	st := stageState{ID: uuid.Must(uuid.NewV7()).String(), Report: rep, Database: dbFile, Paths: paths, AllowIPs: cfg.AllowIPs, Ports: ports, Edge: edge, Listen: backupListen(cfg), Items: rep.Items}
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if purpose == PurposeImport {
		log.Logf("The move is prepared: choose what to bring here")
	} else {
		log.Logf("The restore is prepared: check the report, then restore")
	}
	return fsutil.WriteFileAtomic(s.panelRestoreDir(stageFile), raw, 0o600)
}

func stagedPlain(tree, path string, dirOK bool) error {
	cur := tree
	parts := strings.Split(strings.Trim(filepath.Clean(path), "/"), "/")
	for i, part := range parts {
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if err != nil {
			return err
		}
		last := i == len(parts)-1
		if fi.IsDir() && (!last || dirOK) || last && fi.Mode().IsRegular() {
			continue
		}
		return fmt.Errorf("the backup has %s as a link or special file where %s needs a plain one: restore it with ingrest restore", filepath.Join("/", filepath.Join(parts[:i+1]...)), path)
	}
	return nil
}

func backupPorts(cfg *config.Config) ([]int, bool) {
	out := []int{}
	edge := false
	for _, l := range []struct {
		addr     string
		edgeOnly bool
	}{{cfg.Listen, cfg.ListenEdgeOnly}, {cfg.PublicListen, cfg.PublicEdgeOnly}} {
		if l.addr == "" {
			continue
		}
		if l.edgeOnly {
			edge = true
			continue
		}
		host, port, err := net.SplitHostPort(l.addr)
		if err != nil {
			continue
		}
		if ip, err := netip.ParseAddr(host); err == nil && ip.IsLoopback() || host == "localhost" {
			continue
		}
		if n, err := strconv.Atoi(port); err == nil && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out, edge
}

func (s *Service) currentPaths() config.Paths {
	cfg, err := config.Load(s.deps.ConfigPath)
	if err != nil {
		return config.Paths{}
	}
	return cfg.Paths
}

func countsOf(ctx context.Context, q *sql.DB) (PanelRestoreCounts, error) {
	var c PanelRestoreCounts
	for _, x := range []struct {
		sql string
		to  *int
	}{
		{"SELECT count(*) FROM sites WHERE node_id = 'local'", &c.Sites},
		{"SELECT count(*) FROM apps WHERE node_id = 'local'", &c.Apps},
		{"SELECT count(*) FROM backup_sets WHERE node_id = 'local'", &c.Sets},
		{"SELECT count(*) FROM nodes WHERE id != 'local'", &c.Nodes},
	} {
		if err := q.QueryRowContext(ctx, x.sql).Scan(x.to); err != nil {
			return c, err
		}
	}
	return c, nil
}

func (s *Service) reportFrom(ctx context.Context, staged string, rep *PanelRestoreReport) error {
	st, err := store.Open(ctx, staged)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.DB.QueryRowContext(ctx, "SELECT username, totp_enabled FROM admin LIMIT 1").Scan(&rep.Account.Username, &rep.Account.TwoFactor); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	access, err := restoredAccess(ctx, st.DB, s.deps.Store.DB)
	if err != nil {
		return err
	}
	rep.Access, rep.Account.Passkeys = &access, access.passkeys
	if rep.Backup, err = countsOf(ctx, st.DB); err != nil {
		return err
	}
	if rep.Current, err = countsOf(ctx, s.deps.Store.DB); err != nil {
		return err
	}
	rows, err := st.Q.ListBackupStorages(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	for _, r := range rows {
		var c storageConfig
		if json.Unmarshal([]byte(r.Config), &c) == nil && rotatingProvider(r.Kind, c.Provider) {
			rep.Reconnect = append(rep.Reconnect, r.Name)
		}
	}
	return nil
}

func (s *Service) loadStage() (*stageState, error) {
	raw, err := os.ReadFile(s.panelRestoreDir(stageFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNoStage
	}
	if err != nil {
		return nil, err
	}
	var st stageState
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

func (s *Service) PanelRestoreReport(ctx context.Context) (*PanelRestoreReport, error) {
	if !s.panelRestore.tree.TryRLock() {
		return nil, ErrNoStage
	}
	defer s.panelRestore.tree.RUnlock()
	st, err := s.loadStage()
	if err != nil {
		return nil, err
	}
	return s.reportOf(ctx, st)
}

func (s *Service) reportOf(ctx context.Context, st *stageState) (*PanelRestoreReport, error) {
	var err error
	rep := st.Report
	rep.Stage = st.ID
	rep.Lockouts, rep.LockoutsBackupAddress = []PanelRestoreLockout{}, []PanelRestoreLockout{}
	if rep.Purpose == PurposeImport {
		return &rep, nil
	}
	rep.OldCopies = s.oldCopies(st)
	if s.deps.Lockouts != nil {
		db := s.panelRestoreDir("tree", st.Database)
		if rep.Lockouts, err = s.deps.Lockouts(ctx, db, nil, nil, false, nil); err != nil {
			return nil, err
		}
		if rep.LockoutsBackupAddress, err = s.backupAddressLockouts(ctx, db, st); err != nil {
			return nil, err
		}
	}
	return &rep, nil
}

func (s *Service) backupAddressLockouts(ctx context.Context, db string, st *stageState) ([]PanelRestoreLockout, error) {
	ports := st.Ports
	if ports == nil {
		ports = []int{}
	}
	if len(ports) == 0 && !st.Edge {
		return []PanelRestoreLockout{{Field: "listen", Message: fmt.Sprintf("the panel in the backup listens only on this server (%s): reach it through an SSH tunnel", st.Report.Listen)}}, nil
	}
	out, err := s.deps.Lockouts(ctx, db, st.AllowIPs, ports, false, st.Listen)
	if err != nil || !st.Edge {
		return out, err
	}
	edge, err := s.deps.Lockouts(ctx, db, st.AllowIPs, []int{443}, true, st.Listen)
	if err != nil {
		return nil, err
	}
	for _, l := range edge {
		if !slices.ContainsFunc(out, func(o PanelRestoreLockout) bool { return o.Field == l.Field && o.Port == l.Port }) {
			out = append(out, l)
		}
	}
	return out, nil
}

func (s *Service) oldCopies(st *stageState) []string {
	w := newSwapper(s.deps.Data)
	db := filepath.Join(s.deps.Data, "ingrest.db")
	out := []string{}
	for _, p := range append(slices.Clone(st.Paths), db, db+"-wal", db+"-shm", filepath.Join(w.dir(), "updates-previous")) {
		for _, old := range []string{preRestore, postRestore} {
			if _, err := os.Lstat(p + old); err == nil {
				out = append(out, p+old)
			}
		}
	}
	return out
}

func (s *Service) DropPanelRestore(ctx context.Context) error {
	s.panelRestore.gate.Lock()
	defer s.panelRestore.gate.Unlock()
	if err := s.panelRestoreQueued(ctx); err != nil {
		return err
	}
	if j, err := newSwapper(s.deps.Data).load(); err == nil && j != nil && j.State == swapPrepared {
		_, _ = UndoSwap(ctx, s.deps.Data, "")
	}
	if !s.panelRestore.tree.TryLock() {
		return ErrStageBusy
	}
	defer s.panelRestore.tree.Unlock()
	return os.RemoveAll(s.panelRestoreDir())
}

func (s *Service) sweepStage(ctx context.Context) {
	if !exists(s.panelRestoreDir()) {
		return
	}
	s.panelRestore.gate.Lock()
	defer s.panelRestore.gate.Unlock()
	if s.panelRestoreQueued(ctx) != nil {
		return
	}
	if fi, err := os.Stat(s.panelRestoreDir(stageFile)); err == nil && s.now().Sub(fi.ModTime()) < restoreStageTTL || err != nil && !errors.Is(err, os.ErrNotExist) {
		return
	}
	if !s.panelRestore.tree.TryLock() {
		return
	}
	defer s.panelRestore.tree.Unlock()
	_ = os.RemoveAll(s.panelRestoreDir())
}

type PanelRestoreStarted struct {
	Job   string
	Entry *http.Cookie
}

func (s *Service) ApplyPanelRestore(ctx context.Context, stage string, keepAddress, confirmLockouts bool, actor string) (PanelRestoreStarted, error) {
	st, rep, entry, err := s.applyCheck(ctx, stage, keepAddress, confirmLockouts)
	if err == nil {
		err = s.swapFree()
	}
	if err != nil {
		return PanelRestoreStarted{}, err
	}
	j, err := s.submitPanelRestore(ctx, jobs.Spec{Kind: JobPanelRestoreApply, Target: rep.Set, LockKey: panelRestoreLock, Actor: actor, Params: PanelRestoreApplyParams{KeepAddress: keepAddress, Stage: st.ID}})
	if err != nil {
		return PanelRestoreStarted{}, err
	}
	return PanelRestoreStarted{Job: j.ID, Entry: entry}, nil
}

func (s *Service) applyCheck(ctx context.Context, stage string, keepAddress, confirmLockouts bool) (*stageState, *PanelRestoreReport, *http.Cookie, error) {
	if !s.panelRestore.tree.TryRLock() {
		return nil, nil, nil, ErrRestoreQueued
	}
	defer s.panelRestore.tree.RUnlock()
	st, err := s.loadStage()
	if err != nil {
		return nil, nil, nil, err
	}
	if st.ID != stage {
		return nil, nil, nil, ErrStageChanged
	}
	if st.Report.Purpose == PurposeImport {
		return nil, nil, nil, ErrStageImport
	}
	rep, err := s.reportOf(ctx, st)
	if err != nil {
		return nil, nil, nil, err
	}
	locks := rep.Lockouts
	if !keepAddress {
		locks = rep.LockoutsBackupAddress
	}
	if len(locks) > 0 && !confirmLockouts {
		return nil, nil, nil, ErrLockouts
	}
	return st, rep, s.restoredEntry(st, keepAddress), nil
}

func (s *Service) swapFree() error {
	if j, err := newSwapper(s.deps.Data).load(); err != nil {
		return err
	} else if j != nil && slices.Contains([]string{swapSwapping, swapSwapped, swapUndoing}, j.State) {
		return ErrSwapBusy
	}
	w := newSwapper(s.deps.Data)
	unlockUpdates, err := w.updatesLock()
	if err != nil {
		return err
	}
	unconfirmed := exists(w.previous()) && !previousConfirmed(w.previous())
	unlockUpdates()
	if unconfirmed {
		return ErrUpdateUnconfirmed
	}
	return nil
}

func (s *Service) restoredEntry(st *stageState, keepAddress bool) *http.Cookie {
	if s.deps.EntryNext == nil {
		return nil
	}
	path := st.Report.EntryPath
	if keepAddress {
		cur, err := config.Load(s.deps.ConfigPath)
		if err != nil {
			slog.Warn("entry cookie of the restored panel", "err", err)
			return nil
		}
		path = cur.EntryPath
	}
	key, err := s.stagedKey()
	if err != nil {
		return nil
	}
	c, err := s.deps.EntryNext(key, path)
	if err != nil {
		slog.Warn("entry cookie of the restored panel", "err", err)
		return nil
	}
	return c
}

func (s *Service) stagedKey() ([]byte, error) {
	root, err := os.OpenRoot(s.panelRestoreDir("tree"))
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	name := strings.TrimPrefix(s.deps.MasterKey, "/")
	link, err := root.Lstat(name)
	if err != nil || !link.Mode().IsRegular() {
		return nil, cmp.Or(err, errors.New("not a file"))
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if fi, err := f.Stat(); err != nil || !os.SameFile(link, fi) {
		return nil, cmp.Or(err, errors.New("the key changed while it was read"))
	}
	return io.ReadAll(io.LimitReader(f, 1024))
}

func (s *Service) runApply(ctx context.Context, run *jobs.Run, params PanelRestoreApplyParams) error {
	if s.deps.StartSwap == nil {
		return errors.New("the panel does not run under systemd; restore with ingrest restore")
	}
	release, err := run.Exclusive(ctx, restoreOthers)
	if err != nil {
		return err
	}
	defer release()
	st, err := s.loadStage()
	if err != nil {
		return err
	}
	if st.ID != params.Stage {
		return ErrStageChanged
	}
	if st.Report.Purpose == PurposeImport {
		return ErrStageImport
	}
	var made []string
	ok := false
	defer func() {
		if !ok {
			for _, p := range made {
				_ = os.RemoveAll(p)
			}
		}
	}()
	dst := filepath.Join(s.deps.Data, "ingrest.db")
	newDB := dst + restoreNew
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(newDB + suffix)
	}
	made = append(made, newDB, newDB+"-wal", newDB+"-shm")
	tree := s.panelRestoreDir("tree")
	if err := stagedPlain(tree, st.Database, false); err != nil {
		return err
	}
	if err := stagedPlain(tree, s.deps.ConfigPath, false); err != nil {
		return err
	}
	staged, err := store.Open(ctx, s.panelRestoreDir("tree", st.Database))
	if err != nil {
		return err
	}
	err = staged.Backup(ctx, newDB)
	_ = staged.Close()
	if err != nil {
		return err
	}
	rep := st.Report
	hold := RestoreHold{SetID: rep.SetID, Set: rep.Set, Snapshot: short8(rep.Snapshot), Taken: rep.Taken, Actor: run.Actor(), Items: st.Items}
	settleAccess(ctx, run, newDB, dst, s.deps.CarryRevoked)
	if err := markRestored(ctx, newDB, hold); err != nil {
		return fmt.Errorf("update the panel database from the backup: %w", err)
	}
	var dirs []SwapDir
	cfgDir := filepath.Dir(s.deps.ConfigPath)
	for _, dir := range st.Paths {
		p := dir
		from := s.panelRestoreDir("tree", p)
		if err := stagedPlain(tree, p, true); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		if err := os.RemoveAll(p + restoreNew); err != nil {
			return err
		}
		made = append(made, p+restoreNew)
		run.Logf("Copying %s", p)
		if err := cloneTree(from, p+restoreNew); err != nil {
			return err
		}
		if p == cfgDir {
			if err := s.mergeConfig(p+restoreNew, params.KeepAddress); err != nil {
				return err
			}
		}
		dirs = append(dirs, SwapDir{Path: p})
	}
	if err := PrepareSwap(ctx, s.deps.Data, SwapJournal{Actor: run.Actor(), SetID: rep.SetID, Set: rep.Set, Snapshot: short8(rep.Snapshot), Database: dst, Dirs: dirs}); err != nil {
		return err
	}
	run.Logf("Stopping the panel and putting the restored files in place; the restored panel starts in a minute")
	if err := s.deps.StartSwap(ctx); err != nil {
		_, _ = UndoSwap(ctx, s.deps.Data, "the restore helper did not start: "+err.Error())
		return err
	}
	ok = true
	s.panelRestore.tree.Lock()
	defer s.panelRestore.tree.Unlock()
	if err := os.Remove(s.panelRestoreDir(stageFile)); err != nil {
		run.Logf("Could not remove the prepared restore: %v", err)
	}
	_ = os.RemoveAll(s.panelRestoreDir())
	return nil
}

func (s *Service) mergeConfig(dir string, keepAddress bool) error {
	cur, err := config.Load(s.deps.ConfigPath)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, filepath.Base(s.deps.ConfigPath))
	next, err := config.Load(path)
	if err != nil {
		return err
	}
	next.Update, next.Dev, next.RuntimeSockets = cur.Update, cur.Dev, cur.RuntimeSockets
	if keepAddress {
		next.Listen, next.ListenFamily, next.ListenInterfaces, next.ListenEdgeOnly = cur.Listen, cur.ListenFamily, cur.ListenInterfaces, cur.ListenEdgeOnly
		next.PublicListen, next.PublicEdgeOnly, next.PublicInterfaces, next.PublicPath, next.PublicTLS = cur.PublicListen, cur.PublicEdgeOnly, cur.PublicInterfaces, cur.PublicPath, cur.PublicTLS
		next.EntryPath, next.AllowIPs, next.TrustedProxies, next.Origins, next.TLS = cur.EntryPath, cur.AllowIPs, cur.TrustedProxies, cur.Origins, cur.TLS
		tls := filepath.Join(dir, "tls")
		if err := os.RemoveAll(tls); err != nil {
			return err
		}
		if _, err := os.Lstat(filepath.Join(cur.Dir(), "tls")); err == nil {
			if err := cloneTree(filepath.Join(cur.Dir(), "tls"), tls); err != nil {
				return err
			}
		}
	}
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if err := next.Save(path); err != nil {
		return err
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return os.Lchown(path, int(st.Uid), int(st.Gid))
	}
	return nil
}

func cloneTree(src, dst string) error {
	sr, err := os.OpenRoot(src)
	if err != nil {
		return err
	}
	defer func() { _ = sr.Close() }()
	if err := os.Mkdir(dst, 0o700); err != nil {
		return err
	}
	dr, err := os.OpenRoot(dst)
	if err != nil {
		return err
	}
	defer func() { _ = dr.Close() }()
	return walkRoot(sr, func(name string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := sr.Lstat(name)
		if err != nil {
			return err
		}
		switch {
		case fi.Mode()&fs.ModeSymlink != 0:
			target, err := sr.Readlink(name)
			if err != nil {
				return err
			}
			if err := dr.Symlink(target, name); err != nil {
				return err
			}
		case fi.IsDir():
			if name != "." {
				if err := dr.Mkdir(name, 0o700); err != nil {
					return err
				}
			}
		case fi.Mode().IsRegular():
			if err := copyRegular(sr, dr, name); err != nil {
				return err
			}
		default:
			return fmt.Errorf("%s is not a file, folder or link", filepath.Join(src, name))
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			if err := dr.Lchown(name, int(st.Uid), int(st.Gid)); err != nil {
				return err
			}
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			return nil
		}
		if err := dr.Chmod(name, fi.Mode()&(fs.ModePerm|fs.ModeSetgid|fs.ModeSetuid|fs.ModeSticky)); err != nil {
			return err
		}
		return dr.Chtimes(name, fi.ModTime(), fi.ModTime())
	})
}

func copyRegular(sr, dr *os.Root, name string) error {
	in, err := sr.Open(name)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := dr.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return errors.Join(out.Sync(), out.Close())
}
